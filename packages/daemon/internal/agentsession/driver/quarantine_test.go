package driver

import (
	"context"
	"errors"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTwoDriversSetAsideOnePoisonedSession(t *testing.T) {
	for _, kind := range []string{"future kind", "future version", "panic loading", "panic modeling"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, rigOptions{lease: 2 * time.Second})
			r.agent("coder", "You code.")
			parent := r.session(sessionlog.SessionSpec{Agent: "coder"})
			bad := r.session(sessionlog.SessionSpec{Agent: "coder", Parent: &parent})
			seq := r.send(bad, "poison", "trigger the bad session")
			pool, err := pgxpool.New(testwait.Context(t), r.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			var want string
			tweak := func(c *Config) {
				if kind == "panic loading" {
					c.Stepped = func(id uuid.UUID, _ core.State, ev core.Event) {
						if _, input := ev.(core.Input); id == bad && input {
							panic("this value is not a client diagnostic")
						}
					}
				}
			}
			r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
				if kind == "panic modeling" && req.lastUser() == "trigger the bad session" {
					panic("this value is not a client diagnostic")
				}
				return say("healthy session finished"), nil
			}
			switch kind {
			case "future kind":
				// This fixture emulates a newer schema that knows the added kind.
				if _, err := pool.Exec(testwait.Context(t), `alter table events drop constraint events_kind_check`); err != nil {
					t.Fatal(err)
				}
				_, err = pool.Exec(testwait.Context(t), `update events set kind = 'future_event', actor = null where session_id = $1 and seq = $2`, bad, seq)
				want = "unknown log kind"
			case "future version":
				_, err = pool.Exec(testwait.Context(t), `update events set body_version = 2 where session_id = $1 and seq = $2`, bad, seq)
				want = "unsupported version 2"
			default:
				want = "panic in "
			}
			if err != nil {
				t.Fatal(err)
			}
			_, stopFirst := r.start("first", tweak)
			goodA := r.session(sessionlog.SessionSpec{Agent: "coder"})
			r.send(goodA, "good-a", "run beside the fault")
			r.await(goodA, "the first healthy turn to end", turnEnded(1))
			first := testwait.Until(t, "the first driver to record the failure", func() (sessionlog.Head, bool) {
				h, err := r.log.Head(testwait.Context(t), bad)
				return h, err == nil && h.FaultCount > 0
			})
			if first.FaultCount != 1 || first.QuarantineReason != "" || first.LeaseOwner != "first" {
				t.Fatalf("first observation: count %d reason %q owner %q", first.FaultCount, first.QuarantineReason, first.LeaseOwner)
			}
			stopFirst()
			d, _ := r.start("second", tweak)
			goodB := r.session(sessionlog.SessionSpec{Agent: "coder"})
			r.send(goodB, "good-b", "run during the retry")
			r.await(goodB, "the second healthy turn to end", turnEnded(1))
			setAside := testwait.Until(t, "the second driver to set aside the poisoned session", func() (sessionlog.Head, bool) {
				h, err := r.log.Head(testwait.Context(t), bad)
				return h, err == nil && h.QuarantineReason != ""
			})
			if setAside.FaultCount != 3 || setAside.LeaseOwner != "" || !strings.Contains(setAside.QuarantineReason, want) {
				t.Fatalf("quarantine: count %d owner %q reason %q; want 3, no owner, and %q", setAside.FaultCount, setAside.LeaseOwner, setAside.QuarantineReason, want)
			}
			if strings.Contains(setAside.QuarantineReason, "not a client diagnostic") {
				t.Fatal("a panic value leaked into the quarantine reason")
			}
			if _, err := r.log.Acquire(testwait.Context(t), bad, "third"); !errors.Is(err, sessionlog.ErrHeld) {
				t.Fatalf("another driver can take a quarantined session: %v", err)
			}
			notice := r.await(parent, "the parent to receive the lifecycle input", func(ev event.Event) bool {
				return ev.Kind == event.KindInput && decode[event.Input](t, ev).Source == event.SourceChildQuarantined
			})
			in := decode[event.Input](t, notice)
			if !in.Wake || len(in.Items) != 1 || !strings.Contains(in.Items[0].Content[0].Text, setAside.QuarantineReason) {
				t.Fatalf("parent input does not explain the suspension: %+v", in)
			}
			r.await(parent, "the parent to consume the lifecycle input", turnEnded(1))
			// The operator corrects the stored layout, then releases it without replacing its input.
			if kind == "future kind" || kind == "future version" {
				if _, err := pool.Exec(testwait.Context(t), `update events set kind = 'input', body_version = 0, actor = $3 where session_id = $1 and seq = $2`, bad, seq, testOwner.String()); err != nil {
					t.Fatal(err)
				}
				if err := r.log.ClearQuarantine(testwait.Context(t), bad); err != nil {
					t.Fatal(err)
				}
				r.await(bad, "the released session to finish", turnEnded(1))
			} else {
				d.Kick(testwait.Context(t), bad)
				if h := r.head(bad); h.Epoch != setAside.Epoch {
					t.Fatalf("quarantined session acquired a new epoch: %d to %d", setAside.Epoch, h.Epoch)
				}
			}
		})
	}
}

type offlineLoad struct {
	*sessionlog.PG
	failure error
}

func (l offlineLoad) Load(ctx context.Context, sid uuid.UUID) (sessionlog.Snapshot, error) {
	// The database goes away after the head was read but before the tail arrived.
	// Not having a revision at all would hide a bad classifier.
	head, err := l.Head(ctx, sid)
	if err != nil {
		return sessionlog.Snapshot{}, err
	}
	return sessionlog.Snapshot{Head: head}, l.failure
}

func TestFiveMinutesOfDatabaseReadOutageDoesNotSetAside(t *testing.T) {
	r := newRig(t, rigOptions{})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "healthy", "a stored input")
	clk := clocktest.New(time.Now())
	ctx := testwait.Context(t)
	failed := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	d, err := unitDriver(Config{Log: offlineLoad{PG: r.log, failure: failed}, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	start := clk.Now()
	for clk.Now().Sub(start) < 5*time.Minute {
		if err := d.runSession(ctx, sid, &entry{kick: make(chan struct{}, 1)}); !errors.Is(err, failed) {
			t.Fatalf("did not exercise the resume read failure: %v", err)
		}
		h, err := r.log.Head(ctx, sid)
		if err != nil || h.FaultCount != 0 || h.QuarantineReason != "" {
			t.Fatalf("counted a database outage against a session: count=%d reason=%q error=%v", h.FaultCount, h.QuarantineReason, err)
		}
		// Postgres uses its own clock for leases. Releasing here stands in for
		// advancing that clock to the next Wake sweep.
		if err := r.log.Release(ctx, sid, h.Epoch); err != nil {
			t.Fatal(err)
		}
		clk.Advance(30 * time.Second)
	}
	d.Wait()
}
