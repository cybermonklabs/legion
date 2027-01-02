package gateway

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestNarrowedForkStaysNarrowAfterSoftCompaction(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initializePlain()
	source, err := r.log.Create(r.ctx, event.Person(testOwner), sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := driver.New(driver.Config{
		Log: r.log, Owner: "fork-compaction-test",
		Agents: func(string) (agentdef.Definition, error) {
			body := []byte("---\nname: default\nmodel: [fake/m1]\ntools: [notes, history]\ncompaction: [soft]\n---\nUse only the tools you are offered.\n")
			def, err := agentdef.Parse(body)
			def.Path, def.Raw = forkDefinitionOrigin, body
			return def, err
		},
		Deployment: agentdef.Deployment{Providers: map[string]agentdef.Provider{
			"fake": {API: agentloop.OpenAIResponses, BaseURL: "http://127.0.0.1:9", TokenFile: "/nonexistent"},
		}},
		Executor: func(context.Context, string) (executor.Commander, error) { return nil, sessionlog.ErrNoExecutor },
		Model: func(context.Context, agentloop.CallRequest) (agentloop.CallResult, error) {
			return agentloop.CallResult{Step: agentloop.Step{Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "A summary or reply for the fixture."}}, Finish: "stop"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	c.prompt(source, "source exchange", "source").wait(t)
	started := r.waitEvent(source, event.KindCheckpoint, nil)
	readCP := func(ev event.Event) event.Checkpoint {
		t.Helper()
		b, err := event.Decode[event.Checkpoint](ev.Body)
		if err != nil || b.WindowHead == nil {
			t.Fatalf("checkpoint at %d has no head: %v", ev.Seq, err)
		}
		return b
	}
	toolNames := func(cp event.Checkpoint) []string {
		var names []string
		for _, spec := range cp.WindowHead.Tools {
			names = append(names, spec.Name)
		}
		return names
	}
	initial := toolNames(readCP(started))
	if !slices.Contains(initial, "notes") || !slices.Contains(initial, "history") {
		t.Fatalf("source did not offer both tools: %v", initial)
	}
	first := forkRequest(t, source, "", "narrow", true)
	setForkMeta(t, &first.Meta, legionacp.KeyTools, []string{"history"})
	result, err := c.conn.UnstableForkSession(r.ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	parent := uuid.MustParse(string(result.SessionId))
	// The inherited checkpoint predates the withdrawal, so the nested fork needs the stored bound.
	second := forkRequest(t, parent, fmt.Sprintf("after:%d", started.Seq), "nested", true)
	result, err = c.conn.UnstableForkSession(r.ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	nested := uuid.MustParse(string(result.SessionId))
	c.prompt(nested, "a new exchange", "nested-exchange").wait(t)
	if _, err := c.conn.CallExtension(r.ctx, legionacp.MethodCompact, legionacp.CompactParams{SessionID: nested.String(), Method: "soft", DeliveryID: "compact-fork"}); err != nil {
		t.Fatal(err)
	}
	soft := r.waitEvent(nested, event.KindCheckpoint, func(ev event.Event) bool { return readCP(ev).Method == event.MethodSoft })
	if got := toolNames(readCP(soft)); !slices.Equal(got, []string{"history"}) {
		t.Fatalf("after soft compaction the nested fork offered %v, want only history", got)
	}
}
