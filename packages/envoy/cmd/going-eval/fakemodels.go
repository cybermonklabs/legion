package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/eval"
)

var issueKey = regexp.MustCompile(`\b[A-Z][A-Z0-9]+-[0-9]+\b`)

var firstNumber = regexp.MustCompile(`\b[0-9]+\b`)

func anthropicSSE(text string, input, output int) []byte {
	var out bytes.Buffer
	event := func(name string, value any) {
		data, _ := json.Marshal(value)
		fmt.Fprintf(&out, "event: %s\ndata: %s\n\n", name, data)
	}
	event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_fake", "type": "message", "role": "assistant", "model": "fake", "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": input, "output_tokens": 1},
	}})
	event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
		"usage": map[string]int{"input_tokens": input, "output_tokens": output}})
	event("message_stop", map[string]any{"type": "message_stop"})
	return out.Bytes()
}

type messagesRequest struct {
	System   json.RawMessage `json:"system"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Stream       bool `json:"stream"`
	OutputConfig struct {
		Format struct {
			Schema json.RawMessage `json:"schema"`
		} `json:"format"`
	} `json:"output_config"`
}

func contentText(raw json.RawMessage) string {
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return plain
	}
	var blocks []struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	_ = json.Unmarshal(raw, &blocks)
	var text []string
	for _, block := range blocks {
		if block.Text != "" {
			text = append(text, block.Text)
		}
		if len(block.Content) > 0 {
			text = append(text, contentText(block.Content))
		}
	}
	return strings.Join(text, "\n")
}

func fakeChatHandler(answer func(system, user string) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request messagesRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"no JSON"}}`, http.StatusBadRequest)
			return
		}
		var user []string
		for _, message := range request.Messages {
			if message.Role == "user" {
				user = append(user, contentText(message.Content))
			}
		}
		text := answer(contentText(request.System), strings.Join(user, "\n"))
		if len(request.OutputConfig.Format.Schema) > 0 {
			var schema map[string]any
			_ = json.Unmarshal(request.OutputConfig.Format.Schema, &schema)
			instance, _ := json.Marshal(schemaInstance(schema, text))
			text = string(instance)
		}
		input := 0
		for _, part := range user {
			input += len(part) / 4
		}
		output := len(text)/4 + 1
		if !request.Stream {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "msg_fake", "type": "message", "role": "assistant", "model": "fake",
				"content":     []map[string]string{{"type": "text", "text": text}},
				"stop_reason": "end_turn", "usage": map[string]int{"input_tokens": input, "output_tokens": output},
			})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(anthropicSSE(text, input, output))
	})
}

func schemaInstance(schema map[string]any, text string) any {
	if values, ok := schema["enum"].([]any); ok && len(values) > 0 {
		if slices.Contains(values, any("none")) {
			return "none"
		}
		return values[0]
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if options, ok := schema[key].([]any); ok && len(options) > 0 {
			if first, ok := options[0].(map[string]any); ok {
				return schemaInstance(first, text)
			}
		}
	}
	kind := schema["type"]
	if kinds, ok := kind.([]any); ok && len(kinds) > 0 {
		kind = kinds[0]
	}
	switch kind {
	case "object":
		out := map[string]any{}
		properties, _ := schema["properties"].(map[string]any)
		for name, property := range properties {
			if nested, ok := property.(map[string]any); ok {
				out[name] = schemaInstance(nested, text)
			}
		}
		return out
	case "array":
		return []any{}
	case "string":
		return text
	case "integer", "number":
		return 0
	case "boolean":
		return false
	}
	return nil
}

func fakeAnswer(system, user string) string {
	if strings.HasPrefix(system, "You grade an answer") {
		return fakeJudgement(user)
	}
	var keys []string
	for _, key := range issueKey.FindAllString(user, -1) {
		if !slices.Contains(keys, key) && len(keys) < 8 {
			keys = append(keys, key)
		}
	}
	links := make([]string, len(keys))
	for i, key := range keys {
		links[i] = "[" + key + "](/issues/" + key + ")"
	}
	if len(links) == 0 {
		return "The fake model read the request and names no issue."
	}
	return "The fake model read: " + strings.Join(links, ", ") + "."
}

func fakeJudgement(user string) string {
	head, facts, _ := strings.Cut(user, "\n\nThe facts:\n")
	_, answer, _ := strings.Cut(head, "The answer:\n")
	type read struct {
		Fact   int    `json:"fact"`
		Stated bool   `json:"stated"`
		Why    string `json:"why"`
	}
	var reading []read
	for line := range strings.Lines(facts) {
		number, fact, found := strings.Cut(strings.TrimSpace(line), ". ")
		at, err := strconv.Atoi(number)
		if !found || err != nil {
			continue
		}
		stated, why := false, "the fact names no issue key or number the answer gives"
		if keys := issueKey.FindAllString(fact, -1); len(keys) > 0 {
			stated = true
			for _, key := range keys {
				stated = stated && strings.Contains(answer, key)
			}
			why = "the fake judge looks for every issue key of the fact in the answer"
		} else if number := firstNumber.FindString(fact); number != "" {
			stated = slices.Contains(firstNumber.FindAllString(answer, -1), number)
			why = "the fake judge looks for the fact's first number in the answer"
		}
		reading = append(reading, read{Fact: at, Stated: stated, Why: why})
	}
	out, _ := json.Marshal(map[string]any{"facts": reading})
	return string(out)
}

type fakeDecisions struct {
	byWords map[string]eval.Kind
	allAsk  bool
}

func newFakeDecisions(tasks []eval.Task, checks map[string]answerCheck, allAsk bool) *fakeDecisions {
	d := &fakeDecisions{byWords: map[string]eval.Kind{}, allAsk: allAsk}
	for _, task := range tasks {
		d.byWords[typedWords(task, checks[task.ID])] = task.Kind
	}
	return d
}

func (d *fakeDecisions) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		State     map[string]any                `json:"state"`
		Questions map[string]agentloop.Question `json:"questions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		http.Error(w, "the decision request is no JSON", http.StatusBadRequest)
		return
	}
	words, _ := asked.State["request"].(string)
	kind, known := d.byWords[words]
	answers := map[string]agentloop.Decision{}
	for id, question := range asked.Questions {
		decision := agentloop.Decision{Type: question.Type, Confidence: 1}
		yes := false
		switch id {
		case "asks":
			yes = d.allAsk || known && !kind.Changes()
		case "op:create":
			yes = !d.allAsk && known && kind == eval.KindNewIssue
		case "beyond":
			yes = !d.allAsk && known && kind.Changes() && kind != eval.KindNewIssue
		}
		if yes {
			decision.Noul = 1
		}
		answers[id] = decision
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"model": "jev-latest", "answers": answers,
		"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
}

type fakeModels struct {
	chat, decision         *http.Server
	chatURL, decisionURL   string
	bundle, decisionKey    string
	chatKey                string
	chatList, decisionList net.Listener
}

func startFakeModels(dir string, tasks []eval.Task, checks map[string]answerCheck, allAsk bool) (*fakeModels, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	certificate, certPEM, err := selfSigned()
	if err != nil {
		return nil, err
	}
	system, err := systemAuthorities()
	if err != nil {
		return nil, err
	}
	f := &fakeModels{bundle: filepath.Join(dir, "authorities.pem"), decisionKey: filepath.Join(dir, "fake-decision-key"), chatKey: filepath.Join(dir, "fake-chat-key")}
	for path, data := range map[string][]byte{
		f.bundle: append(append(system, '\n'), certPEM...), f.decisionKey: []byte("fake-decision-key\n"), f.chatKey: []byte("fake-chat-key\n"),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return nil, err
		}
	}
	if f.chatList, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		return nil, err
	}
	if f.decisionList, err = tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}); err != nil {
		_ = f.chatList.Close()
		return nil, err
	}
	f.chat = &http.Server{Handler: fakeChatHandler(fakeAnswer), ReadHeaderTimeout: 10 * time.Second}
	f.decision = &http.Server{Handler: newFakeDecisions(tasks, checks, allAsk), ReadHeaderTimeout: 10 * time.Second}
	f.chatURL, f.decisionURL = "http://"+f.chatList.Addr().String(), "https://"+f.decisionList.Addr().String()
	go func() { _ = f.chat.Serve(f.chatList) }()
	go func() { _ = f.decision.Serve(f.decisionList) }()
	return f, nil
}

func (f *fakeModels) close() {
	_ = f.chat.Close()
	_ = f.decision.Close()
}

func systemAuthorities() ([]byte, error) {
	candidates := []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/ca-bundle.pem", "/etc/pki/tls/cacert.pem", "/etc/ssl/cert.pem"}
	if own := os.Getenv("SSL_CERT_FILE"); own != "" {
		candidates = []string{own}
	}
	for _, path := range candidates {
		if data, err := os.ReadFile(path); err == nil {
			return data, nil
		}
	}
	return nil, fmt.Errorf("found no bundle of certificate authorities; set SSL_CERT_FILE")
}
