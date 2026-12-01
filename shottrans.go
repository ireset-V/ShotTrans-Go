package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/lxn/walk"
	"github.com/lxn/win"
	"github.com/otiai10/gosseract/v2"
)

const configPath = "config.json"

type TransService struct {
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	APIKey  string `json:"api_key"`
	Prompt  string `json:"prompt"`
}

type Config struct {
	DefaultService int           `json:"default_service"`
	Services       []TransService `json:"services"`
}

var defaultCfg = Config{
	DefaultService: 0,
	Services: []TransService{
		{
			Name:    "Index-Translate B站公共",
			BaseURL: "https://index-translate.bilibili.com/v1",
			Model:   "Index-Translate-35B-A3B",
			APIKey:  "test123",
			Prompt:  "翻译成中文，直接输出译文，不要额外解释：{text}",
		},
	},
}

var gCfg Config
var tray *walk.NotifyIcon
var mu sync.Mutex

func loadConfig() Config {
	b, err := os.ReadFile(configPath)
	if err != nil {
		return defaultCfg
	}
	var c Config
	_ = json.Unmarshal(b, &c)
	return c
}

func saveConfig(c Config) {
	b, _ := json.MarshalIndent(c, "", "  ")
	_ = os.WriteFile(configPath, b, 0644)
}

type drawItem struct {
	kind  string // rect / arrow
	rect  walk.Rect
	start walk.Point
	end   walk.Point
}

type CaptureOverlay struct {
	*walk.Window
	screenBmp *walk.Bitmap
	startPt   walk.Point
	selRect   walk.Rect
	dragging  bool
	tool      string // select, rect, arrow
	ocrText   string
	transText string
	drawList  []drawItem
}

func NewCaptureOverlay() (*CaptureOverlay, error) {
	ov, err := walk.NewWindow(walk.WindowStyle{
		Borderless: true,
		TopMost:    true,
	})
	if err != nil {
		return nil, err
	}
	ov.SetFullScreen(true)
	ov.SetBackground(walk.SolidColorBrush(walk.Color(0x80000000)))

	co := &CaptureOverlay{
		Window: ov,
		tool:   "select",
	}
	bmp, err := walk.CaptureScreen()
	if err != nil {
		return nil, err
	}
	co.screenBmp = bmp

	ov.Paint().Bind(func(painter *walk.Painter) {
		if !co.selRect.IsEmpty() {
			painter.DrawImage(co.screenBmp, co.selRect, co.selRect)
			painter.DrawRectangle(walk.NewPen(walk.RGB(25, 120, 255), 2), co.selRect)
			if co.transText != "" {
				txtRect := walk.Rect{
					X: co.selRect.X,
					Y: co.selRect.Y - 34,
					Width: co.selRect.Width,
					Height: 30,
				}
				painter.FillRectangle(walk.SolidColorBrush(walk.RGB(20, 20, 20)), txtRect)
				painter.DrawText(co.transText, txtRect, walk.TextAlignHCenter|walk.TextAlignVCenter, walk.NewFont("微软雅黑", 10))
			}
		}
		for _, it := range co.drawList {
			pen := walk.NewPen(walk.RGB(255, 50, 50), 2)
			switch it.kind {
			case "rect":
				painter.DrawRectangle(pen, it.rect)
			case "arrow":
				painter.DrawLine(pen, it.start, it.end)
			}
		}
		// 底部工具栏
		if !co.selRect.IsEmpty() {
			barY := co.selRect.Bottom() + 6
			barRect := walk.Rect{X: co.selRect.X, Y: barY, Width: co.selRect.Width, Height: 36}
			painter.FillRectangle(walk.SolidColorBrush(walk.RGB(28, 28, 28)), barRect)
			painter.DrawText("【R】矩形 【A】箭头 【T】翻译 【C】复制 【S】保存 【ESC】取消", barRect, walk.TextAlignHCenter|walk.TextAlignVCenter, walk.NewFont("微软雅黑", 9))
		}
	})

	ov.MouseDown().Bind(func(x, y int, btn walk.MouseButton) {
		if btn == walk.LeftButton {
			co.startPt = walk.Point{X: x, Y: y}
			if co.tool == "select" {
				co.selRect = walk.Rect{X: x, Y: y, Width: 0, Height: 0}
			}
			co.dragging = true
		}
	})
	ov.MouseMove().Bind(func(x, y int, btn walk.MouseButton) {
		if !co.dragging {
			return
		}
		if co.tool == "select" {
			co.selRect = normalizeRect(co.startPt.X, co.startPt.Y, x, y)
		}
		co.Invalidate()
	})
	ov.MouseUp().Bind(func(x, y int, btn walk.MouseButton) {
		if !co.dragging || btn != walk.LeftButton {
			return
		}
		co.dragging = false
		if co.tool == "select" && !co.selRect.IsEmpty() {
			go co.doOCRAndTranslate()
		} else if co.tool == "rect" {
			r := normalizeRect(co.startPt.X, co.startPt.Y, x, y)
			co.drawList = append(co.drawList, drawItem{kind: "rect", rect: r})
		} else if co.tool == "arrow" {
			co.drawList = append(co.drawList, drawItem{kind: "arrow", start: co.startPt, end: walk.Point{X: x, Y: y}})
		}
		co.Invalidate()
	})

	ov.KeyDown().Bind(func(k walk.Key) {
		switch k {
		case walk.KeyEscape:
			ov.Close()
		case walk.KeyR:
			co.tool = "rect"
		case walk.KeyA:
			co.tool = "arrow"
		case walk.KeyT:
			go co.doOCRAndTranslate()
		case walk.KeyC:
			co.copyClip()
		case walk.KeyS:
			co.saveImage()
		}
	})
	return co, nil
}

func normalizeRect(x1, y1, x2, y2 int) walk.Rect {
	xmin, xmax := x1, x2
	if x2 < x1 {
		xmin, xmax = x2, x1
	}
	ymin, ymax := y1, y2
	if y2 < y1 {
		ymin, ymax = y2, y1
	}
	return walk.Rect{X: xmin, Y: ymin, Width: xmax - xmin, Height: ymax - ymin}
}

func (co *CaptureOverlay) doOCRAndTranslate() {
	crop, err := co.screenBmp.Copy(co.selRect)
	if err != nil {
		co.transText = "裁剪失败"
		co.Invalidate()
		return
	}
	co.ocrText, err = ocrBitmap(crop)
	if err != nil || co.ocrText == "" {
		co.transText = "未识别文字"
		co.Invalidate()
		return
	}
	svc := gCfg.Services[gCfg.DefaultService]
	co.transText, err = requestTranslate(svc, co.ocrText)
	if err != nil {
		co.transText = fmt.Sprintf("翻译失败：%v", err)
	}
	co.Invalidate()
}

func ocrBitmap(bmp *walk.Bitmap) (string, error) {
	tmpPNG := "tmp_ocr.png"
	err := bmp.Save(tmpPNG, walk.BitmapFormatPNG)
	if err != nil {
		return "", err
	}
	client := gosseract.NewClient()
	defer client.Close()
	client.SetImage(tmpPNG)
	txt, err := client.Text()
	os.Remove(tmpPNG)
	return txt, err
}

func requestTranslate(svc TransService, text string) (string, error) {
	prompt := strings.ReplaceAll(svc.Prompt, "{text}", text)
	payload := map[string]any{
		"model": svc.Model,
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
		"temperature": 0.1,
	}
	body, _ := json.Marshal(payload)
	req, _ := http.NewRequest("POST", svc.BaseURL+"/chat/completions", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+svc.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var res struct {
		Choices []struct {
			消息 struct {
				Content string
			}
		}
	}
	err = json.NewDecoder(resp.Body).Decode(&res)
	if err != nil || len(res.Choices) == 0 {
		return "", fmt.Errorf("接口返回异常")
	}
	return res.Choices[0].Message.Content, nil
}

func (co *CaptureOverlay) copyClip() {
	walk.Clipboard().SetImage(co.screenBmp)
}

func (co *CaptureOverlay) saveImage() {
	_ = co.screenBmp.Save("shot.png", walk.BitmapFormatPNG)
	walk.MsgBox(co, "保存成功", "已保存 shot.png", walk.MsgBoxIconInformation)
}

func openSettingDlg() {
	dlg, err := walk.NewDialog(nil, walk.DialogStyle{})
	if err != nil {
		return
	}
	dlg.SetTitle("翻译服务设置")
	dlg.SetSize(walk.Size{Width: 520, Height: 360})
	ly := walk.NewVBoxLayout()
	dlg.SetLayout(ly)
	walk.NewLabel(dlg).SetText("当前仅支持修改配置文件config.json，下一版本做可视化编辑")
	walk.NewPushButton(dlg).SetText("关闭").Clicked().Bind(dlg.Accept)
	dlg.Run()
}

func registerHotkey() {
	// 测试版临时方案：使用托盘菜单手动触发截图，热键在下一版补齐
}

func main() {
	gCfg = loadConfig()
	mw, err := walk.NewMainWindow()
	if err != nil {
		panic(err)
	}
	mw.SetVisible(false)

	tray, err = walk.NewNotifyIcon(mw)
	if err != nil {
		panic(err)
	}
	tray.SetIcon(walk.IconID(win.IDI_APPLICATION))
	tray.SetToolTip("ShotTrans-Go 截图翻译测试版")
	menu := walk.NewMenu()
	menu.AddAction("截图").Triggered().Bind(func() {
		ov, err := NewCaptureOverlay()
		if err != nil {
			walk.MsgBox(nil, "错误", err.Error(), walk.MsgBoxIconError)
			return
		}
		ov.Show()
	})
	menu.AddAction("设置").Triggered().Bind(openSettingDlg)
	menu.AddAction("退出").Triggered().Bind(func() {
		walk.App().Exit(0)
	})
	tray.SetContextMenu(menu)
	tray.SetVisible(true)
	walk.App().Run()
}
