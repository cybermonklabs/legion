//go:build testhooks

package acpview

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
)

const (
	claudeOptions = `[{"id":"mode","name":"Mode","category":"mode","type":"select","currentValue":"default","options":[{"value":"default","name":"Default"}]},` +
		`{"id":"ultracode","name":"Ultracode","category":"model_config","type":"select","currentValue":"off","options":[{"value":"on","name":"On"},{"value":"off","name":"Off"}]},` +
		`{"id":"model","name":"Model","category":"model","type":"select","currentValue":"opus","options":[{"value":"default","name":"Default (recommended)"},{"value":"opus","name":"Opus"},{"value":"haiku","name":"Haiku"}]},` +
		`{"id":"effort","name":"Effort","category":"thought_level","type":"select","currentValue":"default","options":[{"value":"default","name":"Default"},{"value":"low","name":"Low"},{"value":"max","name":"Max"}]},` +
		`{"id":"agent","name":"Agent","category":null,"type":"select","currentValue":"general-purpose","options":[{"value":"general-purpose","name":"general-purpose"}]}]`
	codexOptions = `[{"id":"model","name":"Model","category":"model","type":"select","currentValue":"openai/gpt-5.4-nano","options":[{"value":"openai/gpt-5.4-nano","name":"openai/gpt-5.4-nano"},{"value":"gpt-5.6","name":"5.6"}]},` +
		`{"id":"mode","name":"Mode","category":"mode","type":"select","currentValue":"agent-full-access","options":[{"value":"read-only","name":"Read-only"},{"value":"agent-full-access","name":"Full access"}]},` +
		`{"id":"reasoning_effort","name":"Reasoning effort","category":"thought_level","type":"select","currentValue":"low","options":[{"value":"low","name":"Low"},{"value":"high","name":"High"}]}]`
	ohMyPiOptions = `[{"id":"mode","name":"Mode","category":"mode","type":"select","currentValue":"default","options":[{"value":"default","name":"Default"},{"value":"plan","name":"Plan"}]},` +
		`{"id":"model","name":"Model","category":"model","type":"select","currentValue":"gateway/openai/gpt-5.4-nano","options":[{"value":"gateway/openai/gpt-5.4-nano","name":"the model"},{"value":"anth/anthropic/claude-haiku-5-5","name":"the reasoning model"}]},` +
		`{"id":"thinking","name":"Thinking","category":"thought_level","type":"select","currentValue":"high","options":[{"value":"off","name":"Off"},{"value":"auto","name":"Auto"},{"value":"high","name":"high"}]}]`
	onlyAMode = `[{"id":"mode","name":"Mode","category":"mode","type":"select","currentValue":"default","options":[{"value":"default","name":"Default"}]}]`

	ana = "person:ana@example.com"
)

func (l *launcher) offers(options string) {
	l.options = json.RawMessage(options)
	set := `,"update":{"sessionUpdate":"config_option_update","configOptions":`
	l.state = []json.RawMessage{
		json.RawMessage(`{"sessionId":"root"` + set + options + `},"_meta":{"dev.theorem.legion/line":1}}`),
		json.RawMessage(`{"sessionId":"kid"` + set + `[{"id":"model-of-a-subagent","category":"model"},{"id":"effort-of-a-subagent","category":"thought_level"}]},"_meta":{"dev.theorem.legion/line":2}}`),
	}
}

func (l *launcher) changes() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sets)
}

func TestAPersonChangesASetting(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ options, setting, value, asked string }{
		"the model of Claude Code":          {claudeOptions, "model", "haiku", "root model=haiku"},
		"the thinking level of Claude Code": {claudeOptions, "thinking", "max", "root effort=max"},
		"the model of Codex":                {codexOptions, "model", "gpt-5.6", "root model=gpt-5.6"},
		"the thinking level of Codex":       {codexOptions, "thinking", "high", "root reasoning_effort=high"},
		"the model of Oh My Pi":             {ohMyPiOptions, "model", "anth/anthropic/claude-haiku-5-5", "root model=anth/anthropic/claude-haiku-5-5"},
		"the thinking level of Oh My Pi":    {ohMyPiOptions, "thinking", "auto", "root thinking=auto"},
		"a value that no list has":          {codexOptions, "model", "gpt-9", "root model=gpt-9"},
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.offers(row.options)
			source := newSource(t, l, agentstream.NewMemory())
			if err := source.Set(t.Context(), dispatchSession, row.setting, row.value, ana); err != nil {
				t.Errorf("Set = %v", err)
			}
			if got := l.changes(); len(got) != 1 || got[0] != "write "+ana+" sets "+row.asked {
				t.Errorf("the launcher got %q, want one request for %q", got, row.asked)
			}
		})
	}
}

func TestAnAgentThatRefusesASetting(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("no ", 1000)
	for name, row := range map[string]struct{ options, setting, answer, want string }{
		"with a message alone":          {codexOptions, "model", `{"code":-32602,"message":"Invalid params"}`, "Invalid params"},
		"with its words in details":     {ohMyPiOptions, "thinking", `{"code":-32603,"message":"Internal error","data":{"details":"Unknown thinking level"}}`, "Unknown thinking level"},
		"with its words in detail":      {codexOptions, "model", `{"code":-32602,"message":"Invalid params","data":{"code":"invalid_params","detail":"This gateway has no such model"}}`, "This gateway has no such model"},
		"with data of another form":     {codexOptions, "model", `{"code":-32602,"message":"Invalid params","data":["a"]}`, "Invalid params"},
		"with a message that is long":   {codexOptions, "model", `{"code":-32603,"message":"` + long + `"}`, long[:200] + "\n… truncated"},
		"that has no model setting":     {onlyAMode, "model", "", "The agent has no such setting."},
		"that has no thinking level":    {onlyAMode, "thinking", "", "The agent has no such setting."},
		"that has said nothing of them": {"", "model", "", "The agent has no such setting."},
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			if row.options != "" {
				l.offers(row.options)
			}
			l.refusal = row.answer
			err := newSource(t, l, agentstream.NewMemory()).Set(t.Context(), dispatchSession, row.setting, "x", ana)
			var refused *agentstream.Refused
			if !errors.As(err, &refused) || refused.Reason != row.want {
				t.Errorf("Set = %v, want the refusal %q", err, row.want)
			}
			if asked := len(l.changes()); (asked != 0) != (row.answer != "") {
				t.Errorf("the launcher got %d requests", asked)
			}
		})
	}
}

func TestASettingThatNobodyConfirms(t *testing.T) {
	t.Parallel()
	for name, lost := range map[string]bool{"in time": false, "because the connection ended": true} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.offers(codexOptions)
			l.silent, l.hangsUp = !lost, lost
			source := newSource(t, l, agentstream.NewMemory())
			ctx, giveUp := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer giveUp()
			if lost {
				ctx = t.Context()
			}
			if err := source.Set(ctx, dispatchSession, "model", "gpt-5.6", ana); !errors.Is(err, agentstream.ErrNoAnswer) {
				t.Errorf("Set = %v, want %v", err, agentstream.ErrNoAnswer)
			}
		})
	}
}

func TestASettingOfASessionThatNobodyServes(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.gone = true
	if err := newSource(t, l, agentstream.NewMemory()).Set(t.Context(), dispatchSession, "model", "x", ana); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("Set = %v, want %v", err, agentstream.ErrNoResponder)
	}
}
