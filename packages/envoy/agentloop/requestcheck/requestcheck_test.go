package requestcheck

import (
	"strings"
	"testing"
)

func TestProviderHistoryChecks(t *testing.T) {
	for _, tc := range []struct {
		name                string
		check               func([]byte) error
		valid, call, result string
	}{
		{"anthropic", AnthropicMessages, `{"messages":[{"role":"user","content":"start"},{"role":"assistant","content":[CALL]},{"role":"user","content":[RESULT,{"type":"text","text":"next"}]}]}`,
			`{"type":"tool_use","id":"a","name":"read","input":{}}`, `{"type":"tool_result","tool_use_id":"a","content":""}`},
		{"responses", OpenAIResponses, `{"input":[{"role":"user","content":"start"},CALL,RESULT,{"role":"user","content":"next"}]}`,
			`{"type":"function_call","call_id":"a","name":"read","arguments":"{}"}`, `{"type":"function_call_output","call_id":"a","output":""}`},
		{"chat", OpenAIChatCompletions, `{"messages":[{"role":"user","content":"start"},{"role":"assistant","tool_calls":[CALL]},RESULT,{"role":"user","content":"next"}]}`,
			`{"id":"a","type":"function","function":{"name":"read","arguments":"{}"}}`, `{"role":"tool","tool_call_id":"a","content":""}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expand := func(s string) []byte {
				return []byte(strings.NewReplacer("CALL", tc.call, "RESULT", tc.result).Replace(s))
			}
			for _, c := range []struct{ name, body, want string }{
				{"known good", tc.valid, ""},
				{"wrong result", strings.Replace(tc.valid, "RESULT", strings.ReplaceAll(tc.result, `"a"`, `"b"`), 1), "no unanswered call"},
				{"repeated result", strings.Replace(tc.valid, "RESULT", "RESULT,RESULT", 1), "no unanswered call"},
				{"repeated call", strings.Replace(tc.valid, "CALL", "CALL,CALL", 1), "duplicate tool call id"},
				{"missing result", strings.Replace(tc.valid, "RESULT,", "", 1), "tool"},
				{"invalid name", strings.Replace(tc.valid, "CALL", strings.Replace(tc.call, `"read"`, `"read.file"`, 1), 1), "tool name"},
				{"long id", strings.Replace(tc.valid, "CALL", strings.Replace(tc.call, `"a"`, `"`+strings.Repeat("a", 65)+`"`, 1), 1), "invalid tool call id"},
				{"empty text", strings.Replace(tc.valid, `"start"`, `" "`, 1), "empty text block"},
			} {
				err := tc.check(expand(c.body))
				if (c.want == "" && err != nil) || (c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want))) {
					t.Errorf("%s: got %v, want error containing %q", c.name, err, c.want)
				}
			}
		})
	}
	if err := OpenAIResponses([]byte(`{"input":[{"type":"reasoning","id":"rs_x","encrypted_content":"x"},{"role":"user","content":"next"}]}`)); err == nil || !strings.Contains(err.Error(), "missing following") {
		t.Fatalf("trailing reasoning: %v", err)
	}
}

func TestChatRejectsTopLevelReasoning(t *testing.T) {
	for _, body := range []string{
		`{"messages":[{"role":"reasoning","encrypted_content":"x"}]}`,
		`{"messages":[{"role":"assistant","type":"reasoning","encrypted_content":"x"}]}`,
	} {
		if err := OpenAIChatCompletions([]byte(body)); err == nil {
			t.Fatalf("Chat Completions accepted a Responses reasoning item: %s", body)
		}
	}
}

func TestAnthropicCacheAndThinkingLimits(t *testing.T) {
	cache := `{"type":"text","text":"cached","cache_control":{"type":"ephemeral"}}`
	thinking := `{"type":"thinking","thinking":"thought","signature":"signed"}`
	text := `{"type":"text","text":"answer"}`
	messages := func(content string) []byte {
		return []byte(`{"messages":[{"role":"user","content":"question"},{"role":"assistant","content":[` + content + `]}]}`)
	}
	for _, tc := range []struct {
		body      []byte
		errorText string
	}{
		{messages(thinking + "," + text), ""},
		{messages(text + "," + thinking + "," + text), "before other assistant content"},
		{messages(thinking), "ends with thinking"},
		{messages(strings.TrimSuffix(thinking, "}") + `,"cache_control":{"type":"ephemeral"}},` + text), "cannot cache thinking"},
		{[]byte(`{"system":[` + cache + `],"tools":[{"name":"read","input_schema":{},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[` + cache + "," + cache + `]}]}`), ""},
		{[]byte(`{"system":[` + cache + `],"tools":[{"name":"read","input_schema":{},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[` + cache + "," + cache + "," + cache + `]}]}`), "four cache breakpoints"},
	} {
		err := AnthropicMessages(tc.body)
		if tc.errorText == "" && err != nil || tc.errorText != "" && (err == nil || !strings.Contains(err.Error(), tc.errorText)) {
			t.Errorf("body %s: got %v, want %q", tc.body, err, tc.errorText)
		}
	}
}

func TestChatContentFitsItsMessageRole(t *testing.T) {
	for _, tc := range []struct{ message, errorText string }{
		{`{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/image.png"}}]}`, ""},
		{`{"role":"assistant","content":[{"type":"refusal","refusal":"I cannot do that."}]}`, ""},
		{`{"role":"assistant","content":null}`, "needs content or tool_calls"},
		{`{"role":"assistant","content":[{"type":"image_url","image_url":{"url":"https://example.com/image.png"}}]}`, "not allowed for assistant"},
		{`{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"read"}}]},{"role":"tool","tool_call_id":"call_1","content":[{"type":"image_url","image_url":{"url":"https://example.com/image.png"}}]}`, "not allowed for tool"},
	} {
		body := `{"messages":[{"role":"user","content":"question"},` + tc.message + `]}`
		err := OpenAIChatCompletions([]byte(body))
		if tc.errorText == "" && err != nil || tc.errorText != "" && (err == nil || !strings.Contains(err.Error(), tc.errorText)) {
			t.Errorf("body %s: got %v, want %q", body, err, tc.errorText)
		}
	}
}
