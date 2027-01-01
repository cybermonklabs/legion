//go:build linux

package driver

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTwoDriversSetAsideOnePoisonedSession(t *testing.T) {
	for _, kind := range []string{"future kind", "future version", "malformed input", "panic loading"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, rigOptions{lease: 2 * time.Second})
			r.agent("coder", "You code.")
			parent := r.session(sessionlog.SessionSpec{Agent: "coder"})
			ctx := testwait.Context(t)
			epoch, err := r.log.Acquire(ctx, parent, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			bad, err := r.log.CreateWithOpts(ctx, testOwner, sessionlog.SessionSpec{Agent: "coder", Parent: &parent}, sessionlog.CreateOpts{ParentEpoch: &epoch})
			if err != nil {
				t.Fatal(err)
			}
			r.made = append(r.made, bad)
			if err := r.log.Release(ctx, parent, epoch); err != nil {
				t.Fatal(err)
			}
			seq := r.send(bad, "poison", "trigger the bad session")
			pool, err := pgxpool.New(testwait.Context(t), r.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			future := kind == "future kind" || kind == "future version"
			var original []byte
			if err := pool.QueryRow(ctx, `select body from events where session_id = $1 and seq = $2`, bad, seq).Scan(&original); err != nil {
				t.Fatal(err)
			}
			restore := func() {
				t.Helper()
				if _, err := pool.Exec(ctx, `update events set kind = 'input', body_version = 0, actor = $3, body = $4
					where session_id = $1 and seq = $2`, bad, seq, testOwner.String(), string(original)); err != nil {
					t.Fatal(err)
				}
			}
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
			r.model.script = func(_ context.Context, _ request) (agentloop.CallResult, error) {
				return say("healthy session finished"), nil
			}
			switch kind {
			case "future kind":
				if _, err := pool.Exec(testwait.Context(t), `alter table events drop constraint events_kind_check`); err != nil {
					t.Fatal(err)
				}
				_, err = pool.Exec(testwait.Context(t), `update events set kind = 'future_event', actor = null where session_id = $1 and seq = $2`, bad, seq)
				want = "unknown log kind"
			case "future version":
				_, err = pool.Exec(testwait.Context(t), `update events set body_version = 2 where session_id = $1 and seq = $2`, bad, seq)
				want = "unsupported version 2"
			case "malformed input":
				_, err = pool.Exec(ctx, `update events set body = '"not an input object"'::jsonb where session_id = $1 and seq = $2`, bad, seq)
				want = "decode event.Input"
			default:
				want = "panic in "
			}
			if err != nil {
				t.Fatal(err)
			}
			d1, stopFirst := r.start("first", tweak)
			goodA := r.session(sessionlog.SessionSpec{Agent: "coder"})
			r.send(goodA, "good-a", "run beside the fault")
			r.await(goodA, "the first healthy turn to end", turnEnded(1))
			first := testwait.Until(t, "the first driver to record the failure", func() (sessionlog.Head, bool) {
				h, err := r.log.Head(testwait.Context(t), bad)
				return h, err == nil && h.Epoch > 0 && d1.Held() == 0
			})
			wantCount := 1
			if future {
				wantCount = 0
			}
			if first.FaultCount != wantCount || first.QuarantineReason != "" || first.LeaseOwner != "" {
				t.Fatalf("first observation: count %d reason %q owner %q; want %d, none, and the lease released", first.FaultCount, first.QuarantineReason, first.LeaseOwner, wantCount)
			}
			stopFirst()
			d, _ := r.start("second", tweak)
			goodB := r.session(sessionlog.SessionSpec{Agent: "coder"})
			r.send(goodB, "good-b", "run during the retry")
			r.await(goodB, "the second healthy turn to end", turnEnded(1))
			if future {
				if testwait.Holds(3*time.Second, 50*time.Millisecond, func() bool {
					h, err := r.log.Head(ctx, bad)
					return err != nil || h.Epoch != first.Epoch
				}) {
					t.Fatal("the build that could not read the session took it again")
				}
				if h, err := r.log.Head(ctx, bad); err != nil || h.FaultCount != 0 || h.QuarantineReason != "" {
					t.Fatalf("unsupported event layout counted against the session: %+v, %v", h, err)
				}
				restore()
				newer, err := sessionlog.Open(ctx, r.dsn, sessionlog.Config{Lease: 2 * time.Second, DriverRevision: "newer"})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(newer.Close)
				r.start("newer", func(c *Config) { c.Log = newer })
				r.await(bad, "a reader of the layout to finish the session without a release", turnEnded(1))
				return
			}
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
			if kind == "malformed input" {
				restore()
				if err := r.log.ClearQuarantine(testwait.Context(t), bad, testOwner, "repaired the input encoding"); err != nil {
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
		if err != nil || h.FaultCount != 0 || h.QuarantineReason != "" || h.LeaseOwner != "" {
			t.Fatalf("counted a database outage against a session or kept its lease: count=%d reason=%q owner=%q error=%v",
				h.FaultCount, h.QuarantineReason, h.LeaseOwner, err)
		}
		clk.Advance(30 * time.Second)
	}
	d.Wait()
}

func TestNewBuildRetriesQuarantineWithoutOperator(t *testing.T) {
	t.Parallel()
	const lease = 2 * time.Second
	r := newRig(t, rigOptions{lease: lease})
	r.agent("coder", "You code.")
	r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("done"), nil }
	ctx := testwait.Context(t)
	open := func(build string) *sessionlog.PG {
		t.Helper()
		l, err := sessionlog.Open(ctx, r.dsn, sessionlog.Config{Lease: lease, DriverRevision: build})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		return l
	}
	old, updated := open("old-build"), open("new-build")
	var recoverable [5]uuid.UUID
	for i := range recoverable {
		recoverable[i] = r.session(sessionlog.SessionSpec{Agent: "coder"})
		r.send(recoverable[i], "first", "start my turn")
	}
	bad := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(bad, "first", "start my turn")
	panicReadingInput := func(id uuid.UUID, _ core.State, e core.Event) {
		if _, ok := e.(core.Input); ok {
			panic("failed while replaying this input")
		}
	}
	r.start("old-driver", func(c *Config) { c.Log, c.Stepped = old, panicReadingInput })
	testwait.Eventually(t, "initial fault before queued traffic", func() bool {
		h, err := r.log.Head(ctx, bad)
		return err == nil && h.FaultCount > 0
	})
	r.send(bad, "queued", "more ordinary traffic")
	testwait.Eventually(t, "all six sessions to exhaust the old build", func() bool {
		rows, err := old.ListQuarantined(ctx)
		return err == nil && len(rows) == 6
	})
	r.start("new-driver", func(c *Config) {
		c.Log = updated
		c.Stepped = func(sid uuid.UUID, state core.State, e core.Event) {
			if sid == bad {
				panicReadingInput(sid, state, e)
			}
		}
	})
	for _, sid := range recoverable {
		r.await(sid, "the new build to finish the turn without a release", turnEnded(1))
	}
	testwait.Eventually(t, "only the poison to exhaust both builds; the old build stays out of the rest", func() bool {
		rows, err := updated.ListQuarantined(ctx)
		if err != nil || len(rows) != 6 {
			return false
		}
		for _, row := range rows {
			want := []string{"old-build"}
			if row.Session == bad {
				want = []string{"new-build", "old-build"}
				if row.Since == nil {
					return false
				}
			}
			if !slices.Equal(row.Builds, want) {
				return false
			}
		}
		return true
	})
	for _, log := range []*sessionlog.PG{old, updated} {
		if _, err := log.Acquire(ctx, bad, "exhausted"); !errors.Is(err, sessionlog.ErrHeld) {
			t.Fatalf("an exhausted build acquired the poisoned session: %v", err)
		}
	}
	h := r.head(bad)
	if h.Epoch != 6 || h.FaultCount != 3 {
		t.Fatalf("poison ran past either build's budget: epoch=%d count=%d", h.Epoch, h.FaultCount)
	}
}

type blockedResume struct {
	sessionlog.Log
	started chan struct{}
}

func (l blockedResume) Load(ctx context.Context, _ uuid.UUID) (sessionlog.Snapshot, error) {
	close(l.started)
	<-ctx.Done()
	return sessionlog.Snapshot{}, ctx.Err()
}

func TestShutdownReleasesLeaseDuringBlockedResume(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "pending", "work remains")
	started := make(chan struct{})
	_, stop := r.start("stopping", func(c *Config) {
		c.Log = blockedResume{Log: r.log, started: started}
	})
	testwait.Receive(t, "the driver to start loading under its lease", started)
	stop()
	h := r.head(sid)
	if h.Epoch != 1 || h.LeaseOwner != "" || h.FaultCount != 0 {
		t.Fatalf("shutdown kept or charged the lease: epoch %d owner %q count %d", h.Epoch, h.LeaseOwner, h.FaultCount)
	}
}

func TestModelWorkerPanicEndsAnAttemptWithoutQuarantine(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("coder", "You code.")
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "fault" {
			panic("uncommitted provider response")
		}
		return say("recovered"), nil
	}
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.start("driver", nil)
	r.send(sid, "first", "fault")
	first := decode[event.TurnEnded](t, r.await(sid, "the failed model turn to end", turnEnded(1)))
	if first.Code != event.CodeProviderError {
		t.Fatalf("model panic ended with %s, want provider_error", first.Code)
	}
	r.send(sid, "second", "ordinary request")
	second := decode[event.TurnEnded](t, r.await(sid, "the next turn to finish", turnEnded(2)))
	if h := r.head(sid); second.Code != event.CodeDone || h.FaultCount != 0 || h.QuarantineReason != "" {
		t.Fatalf("model panic damaged later work: code=%s count=%d reason=%q", second.Code, h.FaultCount, h.QuarantineReason)
	}
}

// A checkpoint of a later release is no fault of the session: each of two old builds meets it once
// and gives the lease up at once, neither takes the session again, also after new input, nothing
// is counted, and a third build takes it. Control: a build that only releases takes the session
// again at every sweep.
func TestOldBuildsMeetANewerCheckpointOnceEach(t *testing.T) {
	t.Parallel()
	const lease = 2 * time.Second
	r := newRig(t, rigOptions{lease: lease})
	r.agent("a", "role")
	db := newCrashLog(t, r)
	ctx := testwait.Context(t)
	open := func(build string) *sessionlog.PG {
		t.Helper()
		l, err := sessionlog.Open(ctx, r.dsn, sessionlog.Config{Lease: lease, DriverRevision: build})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		return l
	}
	sid := r.session(sessionlog.SessionSpec{Agent: "a"})
	epoch, err := r.log.Acquire(ctx, sid, "a-later-release")
	if err != nil {
		t.Fatal(err)
	}
	later := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodOpen, CoreStateVersion: core.StateVersion + 1, CoreState: []byte{0}, WindowHead: &event.WindowHead{},
	})
	if _, err := r.log.Write(ctx, sid, epoch, later); err != nil {
		t.Fatal(err)
	}
	if err := r.log.Release(ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	r.send(sid, "wake", "hello")
	meets := func(build string) {
		t.Helper()
		log := open(build)
		r.start(build, func(c *Config) { c.Log = log })
		epoch++
		testwait.Eventually(t, build+" to meet the newer checkpoint and give the lease up", func() bool {
			h, err := r.log.Head(ctx, sid)
			return err == nil && h.Epoch == epoch && h.LeaseOwner == ""
		})
	}
	meets("old-a")
	meets("old-b")
	r.send(sid, "again", "new input changes no driver decision")
	if testwait.Holds(3*time.Second, 50*time.Millisecond, func() bool {
		h, err := r.log.Head(ctx, sid)
		return err != nil || h.Epoch != epoch
	}) {
		t.Fatalf("an old build took the session again: %+v", r.head(sid))
	}
	for _, build := range []string{"old-a", "old-b"} {
		if _, err := open(build).AcquireLease(ctx, sid, build, true); !errors.Is(err, sessionlog.ErrHeld) {
			t.Fatalf("%s took the session it could not read: %v", build, err)
		}
	}
	if h, err := r.log.Head(ctx, sid); err != nil || h.FaultCount != 0 || h.QuarantineReason != "" || db.crashes(sid) != 0 {
		t.Fatalf("a newer checkpoint was counted: %+v, %d deaths, %v", h, db.crashes(sid), err)
	}
	meets("newer")
}
