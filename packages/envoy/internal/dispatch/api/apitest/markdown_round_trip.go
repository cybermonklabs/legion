//go:build testhooks

package apitest

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	MarkdownRoundTripPattern = "/api/v1/markdown/round-trip"
	FileRoundTripPattern     = "/api/v1/markdown/file-round-trip"
)

type RoundTripRefusal struct {
	Name, Text         string
	Sent               []string
	Status             int
	Code, Words, Scope string
	Replaced           RoundTripReplaced
}

const (
	UploadScope      = "upload"
	NewDocumentScope = "new-document"
)

type RoundTripReplaced struct {
	Status      int
	Code, Words string
	Rendering   string
}

const TextRefusalsFile = "../../testdata/text-refusals.json"

type TextRefusalRow struct {
	Name     string            `json:"name"`
	Text     []textRefusalPart `json:"text"`
	Sent     []string          `json:"sent"`
	Command  []string          `json:"command"`
	Status   int               `json:"status"`
	Code     string            `json:"code"`
	Words    string            `json:"words"`
	Scope    string            `json:"scope"`
	Replaced struct {
		Status    int    `json:"status"`
		Code      string `json:"code"`
		Words     string `json:"words"`
		Rendering string `json:"rendering"`
	} `json:"replaced"`
}

type textRefusalPart struct {
	Text   *string `json:"text"`
	Base64 *string `json:"base64"`
	Repeat string  `json:"repeat"`
	Times  int     `json:"times"`
	Bytes  int     `json:"bytes"`
}

func TextRefusalText(parts []textRefusalPart) (string, error) {
	var text strings.Builder
	for index, part := range parts {
		literal, encoded, repeated := part.Text != nil, part.Base64 != nil, part.Repeat != ""
		switch {
		case literal && !encoded && !repeated && part.Times == 0 && part.Bytes == 0:
			text.WriteString(*part.Text)
		case encoded && !literal && !repeated && part.Times == 0 && part.Bytes == 0:
			decoded, err := base64.StdEncoding.DecodeString(*part.Base64)
			if err != nil {
				return "", fmt.Errorf("part %d: %w", index, err)
			}
			text.Write(decoded)
		case repeated && !literal && !encoded && part.Times > 0 && part.Bytes == 0:
			text.WriteString(strings.Repeat(part.Repeat, part.Times))
		case repeated && !literal && !encoded && part.Bytes > 0 && part.Times == 0:
			text.WriteString(strings.Repeat(part.Repeat, part.Bytes/len(part.Repeat)+1)[:part.Bytes])
		default:
			return "", fmt.Errorf(`part %d is none of {"text": s}, {"base64": s}, {"repeat": s, "times": n} and {"repeat": s, "bytes": n}, s not empty and n above 0`, index)
		}
	}
	return text.String(), nil
}

func RoundTripOf(t *testing.T, handler http.Handler, kind, text string, newDocument bool) *httptest.ResponseRecorder {
	t.Helper()
	pattern, body := MarkdownRoundTripPattern, map[string]any{"markdown": text}
	if kind == "file" {
		pattern, body = FileRoundTripPattern, map[string]any{"file": []byte(text)}
	}
	if newDocument {
		body["new_document"] = true
	}
	return DispatchRequest(t, handler, http.MethodPost, pattern, body, "alice")
}

// MarkdownRoundTrip sends the text to the /api/v2 round trip of its kind, "inline" or "file".
func MarkdownRoundTrip(t *testing.T, handler http.Handler, kind, text string, newDocument bool) *httptest.ResponseRecorder {
	t.Helper()
	target, body := "/api/v2/markdown-round-trips", map[string]any{"markdown": text}
	if kind == "file" {
		target, body = "/api/v2/markdown-file-round-trips", map[string]any{"file": []byte(text)}
	}
	if newDocument {
		body["new_document"] = true
	}
	return DispatchRequest(t, handler, http.MethodPost, target, body, "alice")
}
