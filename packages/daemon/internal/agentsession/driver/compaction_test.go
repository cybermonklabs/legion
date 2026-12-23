package driver

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A driver whose deployment sets no shake size clears no output smaller than DefaultShakeMinBytes:
// a shake replaces a small output with a placeholder that costs as much as it saves.
func TestADriverClearsNoSmallOutputByDefault(t *testing.T) {
	d, err := New(Config{Log: &sessionlog.PG{}, Owner: "driver", Agents: func(string) ([]byte, string, error) { return nil, "", nil },
		Executor: func(context.Context, string) (executor.Commander, error) { return nil, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if d.cfg.ShakeMinBytes != DefaultShakeMinBytes || DefaultShakeMinBytes <= 0 {
		t.Fatalf("a driver with no shake size clears outputs of %d bytes or more; want %d", d.cfg.ShakeMinBytes, DefaultShakeMinBytes)
	}
}

// A first route whose context window the model table does not give still compacts by itself, at
// windowShare of DefaultContextWindow, rather than never.
func TestAnUnknownContextWindowStillCompactsByItself(t *testing.T) {
	s := &session{d: &Driver{cfg: Config{CompactAt: CompactAtWindow}}, routes: []modelcall.Route{{}}}
	if got, want := s.compactAt(), int(float64(DefaultContextWindow)*windowShare); got != want {
		t.Fatalf("a route of unknown window compacts at %d tokens; want %d", got, want)
	}
}

// A compaction asked for before a model call leaves the result the call is about to show out of
// the checkpoint, so the request shows it as the executor recorded it for the model: a shake that
// covered it would have shown a placeholder the model never saw the output behind. The output is
// larger than the executor keeps for the model of one output, so only that cap clips it, never a
// compaction boundary; a small output is shown whole.
func TestACompactionLeavesAnUnreadResultForTheModel(t *testing.T) {
	t.Parallel()
	for _, size := range []int{3000, 64 << 10} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, rigOptions{lease: 2 * time.Second})
			r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake]\n---\nYou code.\n")
			var mu sync.Mutex
			var shown []string
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				results := req.results()
				if len(results) == 0 {
					return calls(toolCall{"c", "bash", fmt.Sprintf(`{"command":"head -c %d /dev/zero | tr '\\0' x"}`, size)}), nil
				}
				mu.Lock()
				shown = append(shown, results[len(results)-1].text)
				mu.Unlock()
				return say("done"), nil
			}
			r.start("driver", func(c *Config) { c.CompactAt = 1 })
			sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
			r.send(sid, "d1", "make output")
			r.await(sid, "turn 1 to end", turnEnded(1))
			var compacted bool
			var recorded string
			for _, ev := range r.events(sid) {
				switch ev.Kind {
				case event.KindCheckpoint:
					compacted = compacted || decode[event.Checkpoint](t, ev).Method == event.MethodShake
				case event.KindToolResult:
					for _, c := range decode[event.ToolResult](t, ev).Result.Content {
						recorded += c.Text
					}
				}
			}
			mu.Lock()
			defer mu.Unlock()
			whole := strings.Repeat("x", size)
			if !compacted || len(shown) != 1 || shown[0] != recorded || strings.Contains(shown[0], "cleared at a compaction") ||
				(size < 16<<10) != (shown[0] == whole) {
				t.Fatalf("shaken %v; the step after the call was shown %d bytes %.120q; want a shake before it and the result as recorded for the model (%d bytes), whole when small",
					compacted, len(strings.Join(shown, "")), shown, len(recorded))
			}
		})
	}
}

// softSummaryRig starts a session whose compaction is soft only and runs before every model call:
// its first reply calls a tool, so the second step's compaction asks for a summary, which summary
// answers.
func softSummaryRig(t *testing.T, summary func(ctx context.Context) (agentloop.CallResult, error), tweak func(*Config)) (*rig, uuid.UUID) {
	r := newRig(t, rigOptions{lease: 2 * time.Second})
	const prompt = "You code."
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\n" + prompt + "\n")
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.system != prompt {
			return summary(ctx)
		}
		if len(req.results()) == 0 {
			return calls(toolCall{"c", "bash", `{"command":"printf ok"}`}), nil
		}
		return say("done"), nil
	}
	r.start("driver", func(c *Config) {
		c.CompactAt = 1
		tweak(c)
	})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "d1", "go")
	return r, sid
}

// A cancel request read while a soft compaction's summary call runs stops the summary at once, as
// it stops a model call: the summary runs beside the session's loop, which goes on reading the log.
// The compaction ends compaction_failed and the turn ends cancelled, long before the summary's
// time bound.
func TestACancelStopsASoftSummaryAtOnce(t *testing.T) {
	t.Parallel()
	started, stopped := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r, sid := softSummaryRig(t, func(ctx context.Context) (agentloop.CallResult, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		close(stopped)
		return agentloop.CallResult{}, ctx.Err()
	}, func(c *Config) { c.ModelTime = 30 * time.Second })
	testwait.Receive(t, "the soft compaction's summary call", started)
	if _, _, err := r.log.AppendInput(testwait.Context(t), sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway,
		event.CancelRequested{DeliveryID: "stop"}), sessionlog.AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	testwait.ReceiveWithin(t, 5*time.Second, "the summary call's end", "a cancel stops the summary call as it stops a model call", stopped)
	var end event.TurnEnded
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "turn 1 to end", func() bool {
		for _, ev := range r.events(sid) {
			if turnEnded(1)(ev) {
				end = decode[event.TurnEnded](t, ev)
				return true
			}
		}
		return false
	})
	var failed *event.CompactionFailed
	for _, ev := range r.events(sid) {
		if f, ok := ranCompactionFailed(t, ev); ok {
			failed = &f
		}
	}
	if end.Code != event.CodeCancelled || failed == nil || !strings.Contains(failed.Reason, "cancel") {
		t.Fatalf("turn 1 ended %s, compaction failed %+v; want cancelled, after a compaction_failed naming the cancel", end.Code, failed)
	}
}

// A soft compaction whose summary never comes ends at its time bound, the bound of one model
// attempt, with compaction_failed naming it: the loop is not held past it.
func TestASoftCompactionEndsAtItsTimeBound(t *testing.T) {
	t.Parallel()
	const bound = 500 * time.Millisecond
	started := make(chan time.Time, 1)
	r, sid := softSummaryRig(t, func(ctx context.Context) (agentloop.CallResult, error) {
		select {
		case started <- time.Now():
		default:
		}
		<-ctx.Done()
		return agentloop.CallResult{}, ctx.Err()
	}, func(c *Config) { c.ModelTime = bound })
	began := testwait.Receive(t, "the soft compaction's summary call", started)
	var failed event.CompactionFailed
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the compaction to fail", func() bool {
		for _, ev := range r.events(sid) {
			if f, ok := ranCompactionFailed(t, ev); ok {
				failed = f
				return true
			}
		}
		return false
	})
	took := time.Since(began)
	if !strings.Contains(failed.Reason, bound.String()) || took > bound+3*time.Second {
		t.Fatalf("the compaction failed after %s with %q; want it ended at its %s bound, naming it", took, failed.Reason, bound)
	}
	if b := decode[event.TurnEnded](t, r.await(sid, "turn 1 to end", turnEnded(1))); b.Code != event.CodeContextOverflow {
		t.Fatalf("turn 1 ended %s; want context_overflow after its compaction failed", b.Code)
	}
}

// ranCompactionFailed is ev's compaction_failed when it records a compaction that ran, not one the
// core skipped as having nothing to compact.
func ranCompactionFailed(t *testing.T, ev event.Event) (event.CompactionFailed, bool) {
	if ev.Kind != event.KindCompactionFailed {
		return event.CompactionFailed{}, false
	}
	f := decode[event.CompactionFailed](t, ev)
	return f, f.Reason != event.ReasonNothingToCompact
}
