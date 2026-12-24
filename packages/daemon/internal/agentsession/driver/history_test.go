package driver

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestRefusedHistoryIsNotSentByTheNextDriver(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	var calls atomic.Int32
	var wire = make(chan string, 10)
	config := func(c *Config) {
		p := c.Deployment.Providers["fake"]
		p.API = agentloop.AnthropicMessages
		c.Deployment.Providers = map[string]agentdef.Provider{"fake": p}
		c.Model = func(_ context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
			var text strings.Builder
			for _, list := range [][]agentloop.Message{req.History, req.Input} {
				for _, message := range list {
					for _, b := range message.Blocks {
						text.WriteString(b.Text)
						text.WriteString(b.Signature)
					}
				}
			}
			wire <- text.String()
			switch calls.Add(1) {
			case 1:
				return agentloop.CallResult{Step: agentloop.Step{Blocks: []agentloop.Block{
					{Kind: agentloop.ThinkingBlock, Text: "thinking", Signature: "bad-signature"},
					{Kind: agentloop.TextBlock, Text: "first answer"},
				}}}, nil
			case 2, 3:
				return agentloop.CallResult{Fault: agentloop.FaultProviderError, Status: 400, Detail: "messages.1.content.0: rejected history"}, nil
			default:
				return agentloop.CallResult{Step: agentloop.Step{Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "fresh answer"}}}}, nil
			}
		}
	}
	_, stop := r.start("first-driver", config)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "first", "first question")
	r.await(sid, "first turn to end", turnEnded(1))
	r.send(sid, "second", "second question")
	end := decode[event.TurnEnded](t, r.await(sid, "history refusal to end the turn", turnEnded(2)))
	if end.Code != event.CodeHistoryRefused || calls.Load() != 3 {
		t.Fatalf("turn ended %q after %d requests; want history_refused after one changed retry", end.Code, calls.Load())
	}
	stop()
	r.start("second-driver", config)
	r.send(sid, "third", "third question")
	end = decode[event.TurnEnded](t, r.await(sid, "next turn to end", turnEnded(3)))
	if end.Code != event.CodeDone || calls.Load() != 4 {
		t.Fatalf("next turn ended %q after %d total requests", end.Code, calls.Load())
	}
	<-wire
	first, retry, next := <-wire, <-wire, <-wire
	if !strings.Contains(first, "bad-signature") || strings.Contains(retry, "bad-signature") ||
		!strings.Contains(retry, "first answer") || strings.Contains(next, "first answer") || !strings.Contains(next, "third question") {
		t.Fatalf("request bodies: initial %q, retry %q, next %q", first, retry, next)
	}
}
