// azure-translator-bridge.go
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type AzureConfig struct {
	密钥    string
	Region string
}

var cfg = AzureConfig{
	Key:    "你的Azure翻译Key",
	Region: "global",
}

type ChatReq struct {
	模型    string
	Messages []struct {
		Role    string
		Content string
	}
	Temperature float64
}

type ChatResp struct {
	Choices []struct {
		消息 struct {
			Content string
		}
	}
}

func azureTranslate(from, to, text string) (string, error) {
	url := fmt.Sprintf("https://api.cognitive.microsofttranslator.com/translate?api-version=3.0&from=%s&to=%s", from, to)
	payload := []byte(fmt.Sprintf(`[{"text":%q}]`, text))
	req, _ := http.NewRequest("POST", url, bytes.NewBuffer(payload))
	req.Header.Set("Ocp-Apim-Subscription-Key", cfg.Key)
	req.Header.Set("Ocp-Apim-Subscription-Region", cfg.Region)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.正文.Close()
	var data []struct {
		Translations []struct {
			Text string
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return "", err
	}
	if len(data) == 0 || len(data[0].Translations) == 0 {
		return "", fmt.Errorf("azure返回空")
	}
	return data[0].Translations[0].Text, nil
}

func handler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" {
		w.WriteHeader(404)
		return
	}
	var req ChatReq
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &req)
	userText := ""
	for _, m := range req.Messages {
		if m.Role == "user" {
			userText = m.Content
		}
	}
	// 简单prompt解析：你可以自己调整默认语种
	from, to := "en", "zh-Hans"
	trans, err := azureTranslate(from, to, userText)
	if err != nil {
		w.WriteHeader(500)
		json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
		return
	}
	out := ChatResp{
		Choices: []struct {
			消息 struct {
				Content string
			}
		}{{Message: struct{Content string}{Content: trans}}},
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func main() {
	http.HandleFunc("/v1/chat/completions", handler)
	fmt.Println("Azure bridge running on http://127.0.0.1:8787")
	http.ListenAndServe("127.0.0.1:8787", nil)
}
