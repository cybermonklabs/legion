package e2e

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

const forkTestBound = 45 * time.Second

func newForkRig(t *testing.T, m mode) *rig {
	t.Helper()
	r := newConfiguredRig(t, m, rigOptions{
		untilTeardown: true,
		restrictReads: true,
		scenario:      func(*rig) string { return filepath.Join("testdata", "fork-scenario.yaml") },
	})
	token := filepath.Join(r.dir, "model-token")
	r.modelsFile = r.file("fork-models.yaml", fmt.Sprintf(`providers:
  mock:
    api: anthropic-messages
    base_url: %[1]s
    token_file: %[2]s
    account: e2e
    api_version: "2023-06-01"
    models:
      mock-model: {tool_changes: true}
      mock-basic: {}
  responses:
    api: openai-responses
    base_url: %[1]s
    token_file: %[2]s
    account: e2e
    models:
      mock-model: {tool_changes: true}
      mock-basic: {}
roles:
  default: [mock/mock-model]
`, r.model.url, token))
	return r
}

func (r *rig) trackSession(sid uuid.UUID) {
	r.mu.Lock()
	r.sessions = append(r.sessions, sid)
	r.mu.Unlock()
}

func (r *rig) killForkProcess(role string) {
	r.t.Helper()
	p := r.proc(role)
	r.kill9(role)
	status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		r.t.Fatalf("%s did not exit by SIGKILL: %s", role, p.cmd.ProcessState)
	}
}

// Subscribe before the first Range so a commit between reading and waiting cannot be missed.
func (r *rig) waitForkEvent(sid uuid.UUID, kind event.Kind, match func(event.Event) bool) event.Event {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.ctx, forkTestBound)
	defer cancel()
	notices, err := r.log.Follow(ctx, "fork-test")
	if err != nil {
		r.t.Fatal(err)
	}
	from := int64(1)
	for {
		evs, err := r.log.Range(ctx, sid, from, math.MaxInt64)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, ev := range evs {
			if ev.Kind == kind && (match == nil || match(ev)) {
				return ev
			}
			from = ev.Seq + 1
		}
		for n := range notices {
			if n.Session == uuid.Nil || n.Session == sid && n.Seq >= from {
				break
			}
		}
		if err := ctx.Err(); err != nil {
			r.t.Fatalf("waiting for %s on %s from seq %d: %v", kind, sid, from, err)
		}
	}
}

func requireDeliveries(r *rig, sid uuid.UUID, ids ...string) {
	r.t.Helper()
	counts := map[string]int{}
	for _, ev := range ofKind(r.events(sid), event.KindInput) {
		counts[decode[event.Input](r.t, ev).DeliveryID]++
	}
	for _, id := range ids {
		if counts[id] != 1 {
			r.t.Errorf("session %s logged delivery %q %d times, want once", sid, id, counts[id])
		}
	}
}

func requireUniqueStarts(r *rig, sid uuid.UUID) {
	r.t.Helper()
	seen := map[string]bool{}
	for _, ev := range ofKind(r.events(sid), event.KindToolStarted) {
		call := decode[event.ToolStarted](r.t, ev).CallID
		if seen[call] {
			r.t.Errorf("session %s started %q twice", sid, call)
		}
		seen[call] = true
	}
}
