package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
)

const (
	fixtureInitialKey  = "synthetic-initial"
	fixtureRotatedKey  = "synthetic-rotated"
	fixtureChildAnswer = "native-child-delivered-the-proof"
	fixtureSpawnCall   = "call_legion_fixture_spawn"
	fixtureWaitCall    = "call_legion_fixture_wait"
)

type fixtureTool struct {
	Type        string        `json:"type"`
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Tools       []fixtureTool `json:"tools"`
}

type fixtureModelRequest struct {
	Model string `json:"model"`
	Input []struct {
		Type      string          `json:"type"`
		Author    string          `json:"author"`
		Recipient string          `json:"recipient"`
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		CallID    string          `json:"call_id"`
		Output    json.RawMessage `json:"output"`
		Tools     []fixtureTool   `json:"tools"`
	} `json:"input"`
	Tools []fixtureTool `json:"tools"`
}

func (b fixtureModelRequest) advertisedTools() []fixtureTool {
	tools := append([]fixtureTool(nil), b.Tools...)
	for _, entry := range b.Input {
		if entry.Type == "additional_tools" && entry.Role == "developer" {
			tools = append(tools, entry.Tools...)
		}
	}
	return tools
}

func (b fixtureModelRequest) tool(name string) (fixtureTool, string, bool) {
	for _, tool := range b.advertisedTools() {
		if tool.Name == name {
			return tool, "", true
		}
		for _, child := range tool.Tools {
			if child.Name == name {
				return child, tool.Name, true
			}
		}
	}
	return fixtureTool{}, "", false
}

func (b fixtureModelRequest) output(call string) string {
	for _, entry := range b.Input {
		if entry.CallID == call && len(entry.Output) != 0 {
			return string(entry.Output)
		}
	}
	return ""
}

func (b fixtureModelRequest) agentMessage(author, recipient, text string) bool {
	for _, entry := range b.Input {
		if entry.Type == "agent_message" && entry.Author == author && entry.Recipient == recipient &&
			strings.Contains(string(entry.Content), text) {
			return true
		}
	}
	return false
}

func (b fixtureModelRequest) toolNames() string {
	var names []string
	for _, tool := range b.advertisedTools() {
		if tool.Name == "" {
			names = append(names, tool.Type)
		} else {
			names = append(names, tool.Type+":"+tool.Name)
		}
		for _, child := range tool.Tools {
			names = append(names, tool.Name+"."+child.Name)
		}
	}
	return strings.Join(names, ", ")
}

func fixtureAssistant(text string) map[string]any {
	return map[string]any{
		"type": "message", "id": "msg_scripted", "role": "assistant", "status": "completed",
		"content": []map[string]any{{"type": "output_text", "text": text, "annotations": []any{}}},
	}
}

func (b fixtureModelRequest) delegationCall(id, name string, args any) map[string]any {
	encoded, _ := json.Marshal(args)
	if tool, namespace, offered := b.tool(name); offered && tool.Type == "function" {
		item := map[string]any{"type": "function_call", "id": "fc_" + id, "call_id": id,
			"name": name, "arguments": string(encoded)}
		if namespace != "" {
			item["namespace"] = namespace
		}
		return item
	}
	exec, namespace, offered := b.tool("exec")
	symbol := "collaboration__" + name
	if offered && exec.Type == "custom" && b.codeModeDeclares(exec.Description, symbol) {
		item := map[string]any{"type": "custom_tool_call", "id": "ctc_" + id, "call_id": id,
			"name": "exec", "input": "text(await tools." + symbol + "(" + string(encoded) + "));"}
		if namespace != "" {
			item["namespace"] = namespace
		}
		return item
	}
	return nil
}

func (b fixtureModelRequest) codeModeDeclares(execDescription, symbol string) bool {
	if strings.Contains(execDescription, symbol) {
		return true
	}
	for _, entry := range b.Input {
		if entry.Type == "message" && entry.Role == "developer" && strings.Contains(string(entry.Content), symbol) {
			return true
		}
	}
	return false
}

func fixtureSSE(w http.ResponseWriter, item map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_scripted"}},
		{"type": "response.output_item.done", "item": item},
		{"type": "response.completed", "response": map[string]any{"id": "resp_scripted", "usage": map[string]any{
			"input_tokens": 1, "input_tokens_details": map[string]int{"cached_tokens": 0},
			"output_tokens": 1, "output_tokens_details": map[string]int{"reasoning_tokens": 0}, "total_tokens": 2,
		}}},
	} {
		data, _ := json.Marshal(event)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
	}
}

func fixtureModelAuth(w http.ResponseWriter, request *http.Request, latest, token, nextToken string, rotations chan<- string) bool {
	rotation := strings.Contains(latest, "native-token-rotation")
	if rotation && request.Header.Get("Authorization") == "Bearer "+fixtureInitialKey {
		if err := os.Rename(nextToken, token); err != nil {
			http.Error(w, "fixture could not rotate the token file", 500)
			return false
		}
		noteFixture(request.Context(), rotations, "old token rejected")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"error":{"type":"authentication_error","message":"rotate fixture credential"}}`)
		return false
	}
	value, err := os.ReadFile(token)
	if err != nil || request.Header.Get("Authorization") != "Bearer "+strings.TrimSpace(string(value)) {
		http.Error(w, "unexpected fixture authorization", http.StatusForbidden)
		return false
	}
	if rotation {
		noteFixture(request.Context(), rotations, "new token accepted")
	}
	return true
}

func noteFixture(ctx context.Context, ch chan<- string, event string) {
	select {
	case ch <- event:
	case <-ctx.Done():
	}
}

func fixtureDelegation(ctx context.Context, w http.ResponseWriter, latest string, body fixtureModelRequest, evidence chan<- string, releaseParent <-chan struct{}) bool {
	refuse := func(message string) bool {
		noteFixture(ctx, evidence, message)
		http.Error(w, message, http.StatusBadRequest)
		return true
	}
	switch {
	case body.agentMessage("/root", "/root/fixture_child", "native-delegate-child"):
		noteFixture(ctx, evidence, "child reached the gateway")
		fixtureSSE(w, fixtureAssistant(fixtureChildAnswer))
	case strings.Contains(latest, "native-delegate-parent"):
		if body.agentMessage("/root/fixture_child", "/root", fixtureChildAnswer) {
			noteFixture(ctx, evidence, "parent received the child answer")
			select {
			case <-releaseParent:
			case <-ctx.Done():
				return true
			}
			fixtureSSE(w, fixtureAssistant("native parent saw the child answer"))
			return true
		}
		if body.output(fixtureWaitCall) != "" {
			return refuse("native parent did not receive its child answer")
		}
		if spawn := body.output(fixtureSpawnCall); spawn != "" {
			item := body.delegationCall(fixtureWaitCall, "wait_agent", map[string]int{"timeout_ms": 10000})
			if item == nil {
				return refuse("native wait_agent was not offered among: " + body.toolNames())
			}
			fixtureSSE(w, item)
			return true
		}
		args := map[string]string{"message": "native-delegate-child", "task_name": "fixture_child", "fork_turns": "none"}
		item := body.delegationCall(fixtureSpawnCall, "spawn_agent", args)
		if item == nil {
			return refuse("native spawn_agent was not offered among: " + body.toolNames())
		}
		fixtureSSE(w, item)
	default:
		return false
	}
	return true
}
