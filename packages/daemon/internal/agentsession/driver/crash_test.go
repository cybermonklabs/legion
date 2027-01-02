//go:build linux

package driver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var errProcessGone = errors.New("test: this driver process is gone")

type dyingLog struct {
	sessionlog.Log
	dead, brownout *atomic.Bool
	killOnMark     bool
}

func newDyingLog(log sessionlog.Log) dyingLog {
	return dyingLog{Log: log, dead: new(atomic.Bool), brownout: new(atomic.Bool)}
}

func (l dyingLog) gone() error {
	if l.dead.Load() {
		return errProcessGone
	}
	return nil
}

func (l dyingLog) Write(ctx context.Context, sid uuid.UUID, epoch int64, evs ...event.Event) ([]int64, error) {
	if err := l.gone(); err != nil {
		return nil, err
	}
	return l.Log.Write(ctx, sid, epoch, evs...)
}

func (l dyingLog) AcquireLease(ctx context.Context, sid uuid.UUID, owner string, alone bool) (sessionlog.Taken, error) {
	if err := l.gone(); err != nil {
		return sessionlog.Taken{}, err
	}
	return l.Log.AcquireLease(ctx, sid, owner, alone)
}

func (l dyingLog) Renew(ctx context.Context, held ...sessionlog.Held) ([]uuid.UUID, error) {
	for _, h := range held {
		if l.killOnMark && h.Resumed {
			l.dead.Store(true)
		}
	}
	if err := l.gone(); err != nil {
		return nil, err
	}
	if l.brownout.Load() {
		return nil, errors.New("test: the database does not answer")
	}
	return l.Log.Renew(ctx, held...)
}

func (l dyingLog) Release(ctx context.Context, sid uuid.UUID, epoch int64) error {
	if err := l.gone(); err != nil {
		return err
	}
	return l.Log.Release(ctx, sid, epoch)
}

func (l dyingLog) ForgetLostLease(ctx context.Context, sid uuid.UUID, epoch int64) error {
	if err := l.gone(); err != nil {
		return err
	}
	if l.brownout.Load() {
		return errors.New("test: the database does not answer")
	}
	return l.Log.ForgetLostLease(ctx, sid, epoch)
}

func (l dyingLog) RecordSessionFault(ctx context.Context, sid uuid.UUID, epoch, head, failedAt int64, unreadable bool, reason string) error {
	if err := l.gone(); err != nil {
		return err
	}
	return l.Log.RecordSessionFault(ctx, sid, epoch, head, failedAt, unreadable, reason)
}

func (l dyingLog) RecordAgentDefinition(ctx context.Context, sid uuid.UUID, epoch int64, origin, digest string) error {
	if err := l.gone(); err != nil {
		return err
	}
	return l.Log.RecordAgentDefinition(ctx, sid, epoch, origin, digest)
}

func (l dyingLog) ReserveAutomaticCompaction(ctx context.Context, sid uuid.UUID, epoch int64, w sessionlog.AutomaticWindow) (sessionlog.AutomaticReservation, error) {
	if err := l.gone(); err != nil {
		return sessionlog.AutomaticReservation{}, err
	}
	return l.Log.ReserveAutomaticCompaction(ctx, sid, epoch, w)
}

func (l dyingLog) CommitAutomaticCompaction(ctx context.Context, sid uuid.UUID, epoch int64, id uuid.UUID, ev event.Event) (int64, error) {
	if err := l.gone(); err != nil {
		return 0, err
	}
	return l.Log.CommitAutomaticCompaction(ctx, sid, epoch, id, ev)
}

func (l dyingLog) AbandonAutomaticCompaction(ctx context.Context, sid uuid.UUID, epoch int64, id uuid.UUID) (int64, error) {
	if err := l.gone(); err != nil {
		return 0, err
	}
	return l.Log.AbandonAutomaticCompaction(ctx, sid, epoch, id)
}

func (l dyingLog) WriteChunks(ctx context.Context, sid uuid.UUID, epoch int64, callID string, from int, chunks [][]byte) error {
	if err := l.gone(); err != nil {
		return err
	}
	return l.Log.WriteChunks(ctx, sid, epoch, callID, from, chunks)
}

func (l dyingLog) ReleaseUnreadable(ctx context.Context, sid uuid.UUID, epoch int64, reason string) error {
	if err := l.gone(); err != nil {
		return err
	}
	return l.Log.ReleaseUnreadable(ctx, sid, epoch, reason)
}

func (l dyingLog) CreateTaskChild(ctx context.Context, s sessionlog.SessionSpec, parentEpoch int64, task string) (uuid.UUID, error) {
	if err := l.gone(); err != nil {
		return uuid.Nil, err
	}
	return l.Log.CreateTaskChild(ctx, s, parentEpoch, task)
}

func (l dyingLog) AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error) {
	if err := l.gone(); err != nil {
		return nil, err
	}
	return l.Log.AppendResult(ctx, sid, evs...)
}

type crashLog struct {
	t    *testing.T
	pool *pgxpool.Pool
}

func newCrashLog(t *testing.T, r *rig) crashLog {
	t.Helper()
	pool, err := pgxpool.New(testwait.Context(t), r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return crashLog{t, pool}
}

func (c crashLog) crashes(sid uuid.UUID) int {
	c.t.Helper()
	var n int
	if err := c.pool.QueryRow(testwait.Context(c.t), `select coalesce((select sum((value ->> 'crashes')::int)
		from jsonb_each(fault_builds)), 0) from sessions where id = $1`, sid).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

func (c crashLog) awaitMarked(sid uuid.UUID) {
	c.t.Helper()
	testwait.Eventually(c.t, "the mark of "+sid.String()+" to be stored", func() bool {
		var marked bool
		err := c.pool.QueryRow(testwait.Context(c.t), `select lease_resumed and lease_owner is not null from sessions where id = $1`, sid).Scan(&marked)
		return err == nil && marked
	})
}

func blockingModel(r *rig, finish *atomic.Bool, called chan<- string) {
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if finish.Load() {
			return say("done"), nil
		}
		called <- req.lastUser()
		<-ctx.Done()
		return agentloop.CallResult{}, ctx.Err()
	}
}

// A healthy session in a long model call is on a driver process that dies six times. Its leases
// were marked once its request was built, so no death counts, and the seventh driver finishes its
// turn. Control: counting an unmarked or marked expired lease alike charges each death and sets
// the session aside at the fifth.
func TestSixProcessDeathsDoNotSetAsideAHealthySession(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	r.agent("coder", "You code.")
	db := newCrashLog(t, r)
	finish := new(atomic.Bool)
	called := make(chan string, 16)
	blockingModel(r, finish, called)
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "work", "a long model call")
	for i := range 6 {
		log := newDyingLog(r.log)
		_, stop := r.start(fmt.Sprintf("driver-%d", i), func(c *Config) { c.Log = log })
		testwait.Receive(t, fmt.Sprintf("driver %d's model call", i), called)
		if got := db.crashes(sid); got != 0 {
			t.Fatalf("driver %d took the session with %d deaths charged, want 0", i, got)
		}
		db.awaitMarked(sid)
		log.dead.Store(true)
		stop()
	}
	finish.Store(true)
	r.start("driver-6", nil)
	r.await(sid, "the seventh driver to finish the turn", turnEnded(1))
	if h := r.head(sid); h.QuarantineReason != "" {
		t.Fatalf("a healthy session was set aside: %q", h.QuarantineReason)
	}
}

// A live driver loses its lease to six database brownouts. In a model call the lease was marked;
// before the mark (its resume held up past Stop) the driver tells the log, once it answers again,
// that no process died. Neither counts, and the turn finishes. Control: counting a marked lease, or
// a driver that does not take back its unmarked lost lease, sets the session aside.
func TestSixBrownoutsUnderALiveDriverDoNotCount(t *testing.T) {
	t.Parallel()
	const lease, brownout = 2 * time.Second, 1200 * time.Millisecond
	t.Run("in a model call", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, rigOptions{lease: lease})
		r.agent("coder", "You code.")
		db := newCrashLog(t, r)
		finish := new(atomic.Bool)
		called := make(chan string, 16)
		blockingModel(r, finish, called)
		log := newDyingLog(r.log)
		r.start("live", func(c *Config) { c.Log = log })
		sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
		r.send(sid, "work", "a long model call")
		for i := range 6 {
			testwait.Receive(t, fmt.Sprintf("model call %d", i), called)
			if got := db.crashes(sid); got != 0 {
				t.Fatalf("brownout %d: %d deaths charged, want 0", i, got)
			}
			db.awaitMarked(sid)
			log.brownout.Store(true)
			time.Sleep(brownout)
			log.brownout.Store(false)
		}
		testwait.Receive(t, "the model call after six brownouts", called)
		finish.Store(true)
		if got := db.crashes(sid); got != 0 {
			t.Fatalf("six brownouts charged %d deaths, want 0", got)
		}
	})
	t.Run("before the mark", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, rigOptions{lease: lease})
		r.agent("coder", "You code.")
		db := newCrashLog(t, r)
		r.model.script = func(context.Context, request) (agentloop.CallResult, error) { return say("done"), nil }
		log := newDyingLog(r.log)
		sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
		var resumes atomic.Int32
		r.start("live", func(c *Config) {
			c.Log = log
			c.Stepped = func(id uuid.UUID, _ core.State, ev core.Event) {
				if _, input := ev.(core.Input); !input || id != sid || resumes.Add(1) > 6 {
					return
				}
				log.brownout.Store(true)
				time.AfterFunc(brownout+300*time.Millisecond, func() { log.brownout.Store(false) })
				time.Sleep(brownout)
			}
		})
		r.send(sid, "work", "resume me")
		r.await(sid, "the turn to finish after six brownouts", turnEnded(1))
		if n := resumes.Load(); n < 7 {
			t.Fatalf("the session resumed %d times, want six brownouts and a seventh resume", n)
		}
		if got, h := db.crashes(sid), r.head(sid); got != 0 || h.QuarantineReason != "" {
			t.Fatalf("brownouts before the mark charged %d deaths (reason %q), want 0", got, h.QuarantineReason)
		}
	})
}

// A session whose resume kills the driver process is set aside after five deaths, while a healthy
// session that resumes beside it on the same drivers takes at most one charge: once both are
// suspects, a driver runs one unmarked suspect at a time, so a death charges only the session that
// was resuming. Control: letting both suspects resume at once charges the healthy one every death.
func TestPoisonDuringResumeIsStillSetAside(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	r.agent("coder", "You code.")
	db := newCrashLog(t, r)
	finish := new(atomic.Bool)
	called := make(chan string, 64)
	blockingModel(r, finish, called)
	poison := r.session(sessionlog.SessionSpec{Agent: "coder"})
	healthy := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(poison, "poison", "kill the driver")
	r.send(healthy, "work", "a long model call")
	setAside := func() bool { return r.head(poison).QuarantineReason != "" }
	for i := 0; !setAside(); i++ {
		if i == 7 {
			t.Fatalf("the poison was not set aside after %d drivers: %d deaths", i, db.crashes(poison))
		}
		log := newDyingLog(r.log)
		_, stop := r.start(fmt.Sprintf("driver-%d", i), func(c *Config) {
			c.Log = log
			c.Stepped = func(id uuid.UUID, _ core.State, ev core.Event) {
				if _, input := ev.(core.Input); !input {
					return
				}
				switch id {
				case poison:
					log.dead.Store(true)
				case healthy:
					time.Sleep(300 * time.Millisecond)
				}
			}
		})
		testwait.Eventually(t, fmt.Sprintf("driver %d to die or the poison to be set aside", i), func() bool {
			return log.dead.Load() || setAside()
		})
		stop()
		if got := db.crashes(healthy); got > 1 {
			t.Fatalf("after driver %d the healthy session holds %d deaths, want at most 1", i, got)
		}
	}
	if h := r.head(poison); !strings.Contains(h.QuarantineReason, "five leases ended uncleanly") {
		t.Fatalf("the poison was set aside for %q", h.QuarantineReason)
	}
	finish.Store(true)
	r.start("healthy-driver", nil)
	r.await(healthy, "the healthy session to finish its turn", turnEnded(1))
}

// A session whose compaction kills the driver process is set aside, although each lease marked it
// resumed when its first request was built: compaction takes the mark back before it rebuilds
// from the stored window, and the cut attempt it follows is no driver decision. Turn 1 leaves a
// window to compact; after it, a resume takes the window's definition from its checkpoint, so only
// a compaction reads the definition file. Control: a compaction that keeps the mark is never
// charged after the first death, and the session is never set aside.
func TestAPoisonedCompactionIsStillSetAside(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [shake]\n---\nYou code.\n")
	db := newCrashLog(t, r)
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "first" {
			return say("answered first"), nil
		}
		return agentloop.CallResult{Fault: agentloop.FaultLength, FinishRaw: "model_context_window_exceeded"}, nil
	}
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "first", "first")
	_, stopFirst := r.start("driver-first", nil)
	r.awaitRelease(sid)
	r.await(sid, "turn 1 to end", turnEnded(1))
	stopFirst()
	r.send(sid, "work", "too large for every model")
	setAside := func() bool { return r.head(sid).QuarantineReason != "" }
	for i := 0; !setAside(); i++ {
		if i == 9 {
			t.Fatalf("the poisoned compaction was not set aside after %d drivers: %d deaths", i, db.crashes(sid))
		}
		log := newDyingLog(r.log)
		_, stop := r.start(fmt.Sprintf("driver-%d", i), func(c *Config) {
			c.Log = log
			agents := c.Agents
			c.Agents = func(name string) ([]byte, string, error) {
				log.dead.Store(true)
				return agents(name)
			}
		})
		testwait.Eventually(t, fmt.Sprintf("driver %d to die in compaction or the session to be set aside", i), func() bool {
			return log.dead.Load() || setAside()
		})
		stop()
	}
	if h := r.head(sid); !strings.Contains(h.QuarantineReason, "five leases ended uncleanly") || db.crashes(sid) != 5 {
		t.Fatalf("set aside for %q with %d deaths", h.QuarantineReason, db.crashes(sid))
	}
}

// A healthy session's mark rides in its next renewal, so a death between the mark and that renewal
// charges a lease that committed nothing once (the turn here started on an earlier lease, which
// died once marked). A session with a death charged is a suspect, whose mark is stored before its
// model call starts: five more deaths in model calls charge nothing, and the last driver finishes
// the turn. Control: a suspect whose mark also waits for the next renewal is charged each death
// and set aside.
func TestTheMarkGapChargesAHealthySessionOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	r.agent("coder", "You code.")
	db := newCrashLog(t, r)
	finish := new(atomic.Bool)
	var current atomic.Pointer[atomic.Bool]
	called := make(chan string, 16)
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if finish.Load() {
			return say("done"), nil
		}
		if dead := current.Load(); dead != nil {
			dead.Store(true)
		}
		called <- req.lastUser()
		<-ctx.Done()
		return agentloop.CallResult{}, ctx.Err()
	}
	sid := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(sid, "work", "a long model call")
	start := newDyingLog(r.log)
	_, stop := r.start("driver-start", func(c *Config) { c.Log = start })
	testwait.Receive(t, "the model call that started the turn", called)
	db.awaitMarked(sid)
	start.dead.Store(true)
	stop()
	gap := newDyingLog(r.log)
	gap.killOnMark = true
	_, stop = r.start("driver-gap", func(c *Config) { c.Log = gap })
	testwait.Receive(t, "the gap driver's model call", called)
	testwait.Eventually(t, "the renewal that stores the mark to find the process gone", gap.dead.Load)
	stop()
	for i := range 5 {
		log := newDyingLog(r.log)
		current.Store(log.dead)
		_, stop := r.start(fmt.Sprintf("driver-%d", i), func(c *Config) { c.Log = log })
		testwait.Receive(t, fmt.Sprintf("driver %d's model call", i), called)
		if got := db.crashes(sid); got != 1 {
			t.Fatalf("driver %d took the session with %d deaths charged, want the gap's one", i, got)
		}
		stop()
	}
	finish.Store(true)
	r.start("driver-last", nil)
	r.await(sid, "the last driver to finish the turn", turnEnded(1))
	if h := r.head(sid); h.QuarantineReason != "" {
		t.Fatalf("a healthy session was set aside: %q", h.QuarantineReason)
	}
}

// A suspect that reaches a driver while a fresh session there is still unmarked is refused by the
// log (AcquireLease, not alone) and waits, holding no lease, until the fresh session's mark is
// stored; only then does it start, and the death it causes charges the fresh session nothing.
// Deaths are read once the next driver holds the fresh session, before a clean release clears
// them. Control: a driver that takes every session as if alone runs the suspect beside the
// unmarked fresh session, and the fresh session is charged the death.
func TestASuspectWaitsForAnUnmarkedSessionToMark(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	r.agent("coder", "You code.")
	db := newCrashLog(t, r)
	ctx := testwait.Context(t)
	called := make(chan string, 16)
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		if req.lastUser() == "first" {
			return say("answered first"), nil
		}
		called <- req.lastUser()
		<-ctx.Done()
		return agentloop.CallResult{}, ctx.Err()
	}
	fresh := r.session(sessionlog.SessionSpec{Agent: "coder"})
	suspect := r.session(sessionlog.SessionSpec{Agent: "coder"})
	r.send(fresh, "first", "first")
	_, stopFirst := r.start("driver-first", nil)
	r.awaitRelease(fresh)
	r.await(fresh, "turn 1 to end", turnEnded(1))
	stopFirst()
	dead, err := r.log.Acquire(ctx, suspect, "a driver that died")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `update sessions set lease_expires_at = clock_timestamp() where id = $1 and lease_epoch = $2`, suspect, dead); err != nil {
		t.Fatal(err)
	}
	log := newDyingLog(r.log)
	sleeping := make(chan struct{})
	var slept atomic.Bool
	markedFirst := new(atomic.Bool)
	_, stop := r.start("driver", func(c *Config) {
		c.Log = log
		c.Stepped = func(id uuid.UUID, _ core.State, ev core.Event) {
			if _, input := ev.(core.Input); !input {
				return
			}
			switch {
			case id == fresh && slept.CompareAndSwap(false, true):
				close(sleeping)
				time.Sleep(1500 * time.Millisecond)
			case id == suspect:
				var marked bool
				err := db.pool.QueryRow(context.Background(), `select lease_resumed and lease_owner is not null from sessions where id = $1`, fresh).Scan(&marked)
				markedFirst.Store(err == nil && marked)
				log.dead.Store(true)
			}
		}
	})
	r.send(fresh, "work", "a fresh session")
	testwait.Receive(t, "the fresh session's resume", sleeping)
	r.send(suspect, "poison", "kill the driver")
	testwait.Eventually(t, "the suspect to kill the driver", log.dead.Load)
	stop()
	r.start("driver-after", nil)
	testwait.Eventually(t, "the next driver to hold the fresh session", func() bool {
		var held bool
		err := db.pool.QueryRow(ctx, `select lease_owner = 'driver-after' and lease_expires_at > clock_timestamp() from sessions where id = $1`, fresh).Scan(&held)
		return err == nil && held
	})
	if got := db.crashes(fresh); got != 0 || !markedFirst.Load() {
		t.Fatalf("the fresh session holds %d deaths (want 0); its mark was stored before the suspect started: %v (want true)",
			got, markedFirst.Load())
	}
}

// A compaction takes the mark back, and its summary request marks the lease again once it is
// built: a healthy session in a long summary call is on a driver process that dies six times, and
// no death counts. The seventh driver finishes the compaction and the turn. Control: a summary
// request that does not mark leaves each death charged, and the count rises.
func TestSixProcessDeathsDuringASummaryDoNotCount(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{lease: time.Second})
	const prompt = "You code."
	r.agents["coder"] = []byte("---\nname: coder\nmodel: [fake/m1]\ncompaction: [soft]\n---\n" + prompt + "\n")
	db := newCrashLog(t, r)
	finish := new(atomic.Bool)
	summarizing := make(chan struct{}, 16)
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		switch {
		case req.system != prompt && finish.Load():
			return say("SUMMARY"), nil
		case req.system != prompt:
			summarizing <- struct{}{}
			<-ctx.Done()
			return agentloop.CallResult{}, ctx.Err()
		case len(req.results()) == 0:
			return calls(toolCall{"c", "bash", `{"command":"printf ok"}`}), nil
		}
		return say("done"), nil
	}
	sid := r.session(sessionlog.SessionSpec{Agent: "coder", Tools: []string{"bash"}, Workspace: r.ws})
	r.send(sid, "go", "go")
	compactAlways := func(c *Config) { c.CompactAt = 1 }
	for i := range 6 {
		log := newDyingLog(r.log)
		_, stop := r.start(fmt.Sprintf("driver-%d", i), func(c *Config) {
			compactAlways(c)
			c.Log = log
		})
		testwait.Receive(t, fmt.Sprintf("driver %d's summary call", i), summarizing)
		if got := db.crashes(sid); got != 0 {
			t.Fatalf("driver %d took the session with %d deaths charged, want 0", i, got)
		}
		testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
			var marked bool
			err := db.pool.QueryRow(testwait.Context(t), `select lease_resumed and lease_owner is not null from sessions where id = $1`, sid).Scan(&marked)
			return err == nil && marked
		})
		log.dead.Store(true)
		stop()
	}
	finish.Store(true)
	r.start("driver-6", compactAlways)
	r.await(sid, "the seventh driver's soft checkpoint", func(ev event.Event) bool {
		return ev.Kind == event.KindCheckpoint && decode[event.Checkpoint](t, ev).Method == event.MethodSoft
	})
	r.await(sid, "the turn to finish after the compaction", turnEnded(1))
	if got, h := db.crashes(sid), r.head(sid); got != 0 || h.QuarantineReason != "" {
		t.Fatalf("six deaths in a summary charged %d (reason %q), want 0", got, h.QuarantineReason)
	}
}
