package e2e

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

type streamWriter struct {
	log     *sessionlog.PG
	sid     uuid.UUID
	epoch   int64
	head    atomic.Int64
	steps   int
	padding int
}

func (r *rig) streamSession() (uuid.UUID, *streamWriter) {
	r.t.Helper()
	sid, err := r.log.Create(r.ctx, event.Person("e2e-owner@example.com"), sessionlog.SessionSpec{
		Agent: "worker", Workspace: &event.WorkspaceRef{ExecutorID: executorID, Dir: r.workDir},
	})
	if err != nil {
		r.t.Fatalf("create the session: %v", err)
	}
	r.mu.Lock()
	r.sessions = append(r.sessions, sid)
	r.mu.Unlock()
	log, err := sessionlog.Open(r.ctx, r.dsn, sessionlog.Config{Lease: time.Hour})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(log.Close)
	epoch, err := log.Acquire(r.ctx, sid, "stream-writer")
	if err != nil {
		r.t.Fatalf("take the session's lease: %v", err)
	}
	return sid, &streamWriter{log: log, sid: sid, epoch: epoch}
}

func (w *streamWriter) replies(t *testing.T, n int) []event.Event {
	t.Helper()
	evs := make([]event.Event, n)
	for i := range evs {
		w.steps++
		evs[i] = auditEvent(t, event.KindModelReply, event.ModelReply{
			Turn: 1, Step: w.steps, Provider: "mock", API: "anthropic-messages", Model: "mock-model",
			Items: []event.Item{{Type: event.ItemMessage, Role: event.RoleAssistant,
				Content: event.Parts{{Type: "output_text", Text: fmt.Sprintf("reply #%d. %s", w.steps, strings.Repeat("x", w.padding))}}}},
		})
	}
	return evs
}

func (w *streamWriter) write(ctx context.Context, ev event.Event) (int64, error) {
	seqs, err := w.log.Write(ctx, w.sid, w.epoch, ev)
	if err != nil {
		return 0, err
	}
	w.head.Store(seqs[0])
	return seqs[0], nil
}

func (w *streamWriter) commit(t *testing.T, ctx context.Context, evs ...event.Event) []int64 {
	t.Helper()
	seqs := make([]int64, 0, len(evs))
	for _, ev := range evs {
		seq, err := w.write(ctx, ev)
		if err != nil {
			t.Fatalf("commit %s: %v", ev.Kind, err)
		}
		seqs = append(seqs, seq)
	}
	return seqs
}

func (w *streamWriter) checkpoint(t *testing.T, ctx context.Context, covers int64) int64 {
	t.Helper()
	return w.commit(t, ctx, auditEvent(t, event.KindCheckpoint, event.Checkpoint{
		Method: event.MethodSoft, CoversToSeq: covers, WindowItems: []event.Item{event.Text(event.RoleUser, "summary")},
	}))[0]
}

type burstResult struct {
	seqs []int64
	err  error
}

type burstGate func(context.Context) error

func (w *streamWriter) burst(ctx context.Context, evs []event.Event, gates map[int64]burstGate) <-chan burstResult {
	done := make(chan burstResult, 1)
	go func() {
		var res burstResult
		defer func() { done <- res }()
		for _, ev := range evs {
			seq, err := w.write(ctx, ev)
			if err != nil {
				res.err = fmt.Errorf("commit reply %d of the burst: %w", len(res.seqs)+1, err)
				return
			}
			res.seqs = append(res.seqs, seq)
			if g := gates[seq]; g != nil {
				if err := g(ctx); err != nil {
					res.err = fmt.Errorf("the writer's gate after seq %d: %w", seq, err)
					return
				}
			}
		}
	}()
	return done
}

func waitFor(ch <-chan struct{}) burstGate {
	return func(ctx context.Context) error {
		select {
		case <-ch:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
