package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

type slackExample struct {
	slack  *slackposttest.Slack
	broker *slackposttest.Broker
}

func slackExampleFixture(t *testing.T, r *envoyopstest.Rig) slackExample {
	t.Helper()
	answer := func(value any) func(string) slackposttest.Answer {
		return slackposttest.Fixed(slackposttest.JSON(value))
	}
	f := slackExample{
		slack: slackposttest.NewSlack(t,
			answer(map[string]any{"ok": true, "channel": "C01234567", "ts": "1700000000.000200"}),
			answer(map[string]any{"ok": true, "channel": map[string]any{"id": "C01234567", "is_channel": true, "is_im": false, "is_mpim": false}})),
		broker: slackposttest.NewBroker(t),
	}
	env := append(f.broker.Env("granted", f.slack.URL), "SLACK_POST_SECRET_NAME="+slackposttest.SecretName, "SLACK_POST_BOT_TOKEN="+slackposttest.Token)
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		r.Env[name] = value
	}
	return f
}

func (f slackExample) stdin(args []string) string {
	switch {
	case slices.Equal(args, []string{"mcp", "serve"}):
		return `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"envoy-example","version":"1"}}}` + "\n"
	case slices.Equal(args, []string{"slack-poster", "serve"}):
		return fmt.Sprintf(`{"api":%q,"channel":"C01234567","text":"hello"}`, f.slack.URL)
	}
	return "hello"
}

func (f slackExample) reached(t *testing.T) []string {
	t.Helper()
	var reached []string
	for _, call := range f.broker.Calls(t) {
		reached = append(reached, "agent-secrets "+strings.Join(call, " "))
	}
	for _, read := range f.slack.Reads() {
		reached = append(reached, "slack conversations.info "+read.Channel)
	}
	for _, call := range f.slack.Calls() {
		reached = append(reached, "slack "+call.Method+" "+call.Path+" "+string(call.Body))
	}
	return reached
}
