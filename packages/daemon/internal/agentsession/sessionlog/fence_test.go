package sessionlog

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func renewOne(ctx context.Context, l *PG, sid uuid.UUID, epoch int64) error {
	fenced, err := l.Renew(ctx, Held{Session: sid, Epoch: epoch})
	if err == nil && len(fenced) != 0 {
		err = ErrFenced
	}
	return err
}

// A fenced write that starts with its lease live, then waits on a lock-only holder of its
// session's row while the lease runs out, commits nothing once it gets the row, and the new
// driver's takeover takes the next epoch: no event, chunk or row change of the old epoch lands.
// Postgres checks a locking query's predicate again after a wait only when the holder changed
// the row; a FOR SHARE holder, the lock Create takes on a child's parent, changes nothing, so
// the fence must be judged on the row the lock returns, by the clock after the wait. Each fenced
// write runs twice, with the takeover queued behind the waiting write and with the takeover
// committed in the holder's transaction, and every case waits out its lease at the same time.
func TestAWriteThatWaitedOnARowLockPastItsLeaseIsFenced(t *testing.T) {
	t.Parallel()
	const lease = 2 * time.Second
	ctx := testwait.Context(t)
	cfg := openLog(t, lease).pool.Config()
	cfg.MaxConns = 40
	raw, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	l := &PG{pool: pg.Wrap(raw), lease: lease}
	t.Cleanup(l.Close)

	turnStarted := mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1})
	reply := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, Model: "m"})
	planned := mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "c", Placement: event.PlacementExecutor})
	writes := []struct {
		name  string
		plan  bool
		write func(ctx context.Context, sid uuid.UUID, epoch int64) error
	}{
		{name: "append", write: func(ctx context.Context, sid uuid.UUID, epoch int64) error {
			_, err := l.Write(ctx, sid, epoch, turnStarted)
			return err
		}},
		{name: "step append", write: func(ctx context.Context, sid uuid.UUID, epoch int64) error {
			_, err := l.Write(ctx, sid, epoch, reply)
			return err
		}},
		{name: "chunks", plan: true, write: func(ctx context.Context, sid uuid.UUID, epoch int64) error {
			return l.WriteChunks(ctx, sid, epoch, "c", 0, [][]byte{[]byte("late")})
		}},
		{name: "renew", write: func(ctx context.Context, sid uuid.UUID, epoch int64) error {
			return renewOne(ctx, l, sid, epoch)
		}},
		{name: "release", write: func(ctx context.Context, sid uuid.UUID, epoch int64) error {
			return l.Release(ctx, sid, epoch)
		}},
		{name: "agent definition", write: func(ctx context.Context, sid uuid.UUID, epoch int64) error {
			return l.RecordAgentDefinition(ctx, sid, epoch, "late", "sha256:late")
		}},
	}
	type taken struct {
		epoch int64
		err   error
	}
	type rowCase struct {
		name             string
		write            func(ctx context.Context, sid uuid.UUID, epoch int64) error
		inHolder         bool
		sid              uuid.UUID
		old, before      int64
		holder, writer   int32
		release          chan struct{}
		unblock          func()
		holderDone, done chan error
		takeover         chan taken
	}
	var cases []*rowCase
	defer func() {
		for _, c := range cases {
			c.unblock()
		}
	}()
	for _, w := range writes {
		for _, inHolder := range []bool{false, true} {
			c := &rowCase{name: w.name + ", takeover queued behind the write", write: w.write, inHolder: inHolder,
				release: make(chan struct{}), holderDone: make(chan error, 1), done: make(chan error, 1), takeover: make(chan taken, 1)}
			if inHolder {
				c.name = w.name + ", takeover inside the lock holder"
			}
			c.unblock = sync.OnceFunc(func() { close(c.release) })
			c.sid = newSession(t, l)
			c.old = acquire(t, l, c.sid, "old-driver")
			if w.plan {
				mustWrite(t, l, c.sid, c.old, planned)
			}
			c.before = actorHead(t, l, c.sid).HeadSeq
			cases = append(cases, c)
		}
	}

	for _, c := range cases {
		if err := renewOne(ctx, l, c.sid, c.old); err != nil {
			t.Fatal(err)
		}
		held := make(chan int32, 1)
		go func() {
			c.holderDone <- l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
				var pid int32
				if err := tx.QueryRow(ctx, pg.Write(`select pg_backend_pid() from sessions where id = $1 for share`, c.sid)).Scan(&pid); err != nil {
					return err
				}
				held <- pid
				select {
				case <-c.release:
				case <-ctx.Done():
					return ctx.Err()
				}
				if c.inHolder {
					epoch, err := l.Acquire(ctx, c.sid, "new-driver")
					c.takeover <- taken{epoch, err}
				}
				return nil
			})
		}()
		select {
		case c.holder = <-held:
		case err := <-c.holderDone:
			t.Fatalf("%s: the holder ended before holding the row: %v", c.name, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		go func() { c.done <- c.write(ctx, c.sid, c.old) }()
		testwait.Eventually(t, c.name+": the old driver's write to wait on the row's holder", func() bool {
			select {
			case err := <-c.done:
				t.Fatalf("%s: the write answered before the holder let go of the row: %v", c.name, err)
			default:
			}
			waiting, live := rowWaiters(t, l, c.sid, c.holder)
			if len(waiting) == 0 {
				return false
			}
			if len(waiting) > 1 || !live {
				t.Fatalf("%s: backends %v wait on the holder, lease live %v; want only the write, waiting under a live lease", c.name, waiting, live)
			}
			c.writer = waiting[0]
			return true
		})
	}
	for _, c := range cases {
		waitPastExpiry(t, l, c.sid)
	}
	for _, c := range cases {
		if c.inHolder {
			continue
		}
		go func() {
			epoch, err := l.Acquire(ctx, c.sid, "new-driver")
			c.takeover <- taken{epoch, err}
		}()
		testwait.Eventually(t, c.name+": the takeover to queue behind the waiting write", func() bool {
			select {
			case got := <-c.takeover:
				t.Fatalf("%s: the takeover answered before the holder let go of the row: %+v", c.name, got)
			default:
			}
			waiting, _ := rowWaiters(t, l, c.sid, c.holder, c.writer)
			return len(waiting) == 2
		})
	}
	for _, c := range cases {
		c.unblock()
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := testwait.Receive(t, "the holder to commit", c.holderDone); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the old driver's write to answer", c.done); !errors.Is(err, ErrFenced) {
				t.Errorf("the old driver's write, which waited on the row past its lease, answered %v; want ErrFenced", err)
			}
			if got := testwait.Receive(t, "the takeover to answer", c.takeover); got.err != nil || got.epoch != c.old+1 {
				t.Errorf("takeover: epoch %d, %v; want epoch %d", got.epoch, got.err, c.old+1)
			}
			head := actorHead(t, l, c.sid)
			if head.Epoch != c.old+1 || head.LeaseOwner != "new-driver" || head.HeadSeq != c.before || head.DefinitionOrigin != "" {
				t.Errorf("head after the takeover: epoch %d, owner %q, seq %d, definition origin %q; want epoch %d, new-driver, seq %d, no origin",
					head.Epoch, head.LeaseOwner, head.HeadSeq, head.DefinitionOrigin, c.old+1, c.before)
			}
			late, err := l.Range(ctx, c.sid, c.before+1, math.MaxInt64)
			if err != nil {
				t.Fatal(err)
			}
			for _, ev := range late {
				t.Errorf("the log holds %s at seq %d with epoch %d after the takeover", ev.Kind, ev.Seq, ev.Epoch)
			}
			if out, err := l.Chunks(ctx, c.sid, "c", 0, 1); err != nil || len(out) != 0 {
				t.Errorf("the log holds chunk bytes %q, %v of the old epoch", out, err)
			}
		})
	}
}

func rowWaiters(t *testing.T, l *PG, sid uuid.UUID, pids ...int32) ([]int32, bool) {
	t.Helper()
	var (
		waiting []int32
		live    bool
	)
	err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Observe(`select
			coalesce((select array_agg(pid order by pid) from pg_stat_activity
				where datname = current_database() and pg_blocking_pids(pid) && $1::int[]), '{}'),
			coalesce((select lease_expires_at > clock_timestamp() from sessions where id = $2), false)`,
			pids, sid)).Scan(&waiting, &live)
	})
	if err != nil {
		t.Fatal(err)
	}
	return waiting, live
}

// A sweep reads the sessions it yields a page at a time and still yields every one: five sessions
// with a waiting wake input and no lease, read two at a time. Control: a sweep that stops after its
// first page yields two of them.
func TestASweepYieldsEverySessionAPageAtATime(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	l.sweepPage = 2
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	want := map[uuid.UUID]bool{}
	for range 5 {
		sid := newSession(t, l)
		mustAppend(t, l, sid, input(t, uuid.NewString(), true, "hi"), AppendOpts{})
		want[sid] = true
	}
	woken, err := l.Wake(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]bool{}
	for len(got) < len(want) {
		select {
		case n := <-woken:
			if want[n.Session] {
				got[n.Session] = true
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("the sweep yielded %d of the %d sessions with work", len(got), len(want))
		}
	}
}

// TurnAt names the turn that ran when a seq committed by one indexed read: none before the first
// turn_started, the started turn until its turn_ended, and none after it. Head reads the row alone.
// Control: a TurnAt that answers the head's open turn names turn 1 for the input after its end.
func TestTurnAtNamesTheTurnRunningAtASeq(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	before, _ := mustAppend(t, l, sid, input(t, "d1", false, "before"), AppendOpts{})
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1, InputSeqs: []int64{}}))
	during, _ := mustAppend(t, l, sid, input(t, "d2", false, "during"), AppendOpts{})
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver,
		event.TurnEnded{Turn: 1, Code: event.CodeDone, InputSeqs: []int64{}}))
	after, _ := mustAppend(t, l, sid, input(t, "d3", false, "after"), AppendOpts{})
	for _, tc := range []struct {
		seq  int64
		want int
	}{{before, 0}, {during, 1}, {after, 0}} {
		if got, err := l.TurnAt(ctx, sid, tc.seq); err != nil || got != tc.want {
			t.Errorf("TurnAt(seq %d) = %d, %v; want %d", tc.seq, got, err, tc.want)
		}
	}
	if h, err := l.Head(ctx, sid); err != nil || h.HeadSeq != after || h.OpenTurn != 0 {
		t.Errorf("Head = seq %d, open turn %d, %v; want seq %d and no open turn", h.HeadSeq, h.OpenTurn, err, after)
	}
}

func TestPodDeletedNeedsAPod(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	incarnation := uuid.New()
	reg := Registration{
		Executor: Executor{ID: "host-fence", URL: "http://host", Token: "token", Incarnation: incarnation},
		HostRef:  "host:machine:boot", Evidence: "reaper", RecordDirID: uuid.New(),
	}
	if _, err := l.RegisterExecutor(ctx, reg); err != nil {
		t.Fatal(err)
	}
	_, _, err := l.FenceExecutor(ctx, Fence{
		ExecutorID: reg.ID, Incarnation: incarnation, HostRef: reg.HostRef,
		Method: "pod_deleted", Proof: `{"route":"termination_message"}`,
	})
	if err == nil {
		t.Fatal("a host incarnation was fenced as a deleted pod")
	}
	var count int
	err = l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select count(*) from executor_fences where incarnation = $1`, incarnation)).Scan(&count)
	})
	if err != nil || count != 0 {
		t.Fatalf("a refused pod fence recorded %d rows: %v", count, err)
	}
}

func TestExecutorEvidenceNeedsCurrentCredential(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "evidence-auth")
	old := uuid.MustParse(start.ExecutorIncarnation)
	epoch := acquire(t, l, sid, "driver")
	start.CallID, start.Generation, start.CgroupID = "old-call", 1, 42
	mustWrite(t, l, sid, epoch,
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: start.CallID, Name: "bash", Placement: event.PlacementExecutor}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start))
	current := testRegistration(Executor{ID: start.ExecutorID, URL: "http://executor", Token: "new-token"})
	if _, err := l.RegisterExecutor(ctx, current); err != nil {
		t.Fatal(err)
	}
	valid := ExecutorCredential{ExecutorID: start.ExecutorID, Incarnation: current.Incarnation, Token: current.Token}
	lost := mustEvent(t, event.KindProcessesLost, event.AuthorExecutor, event.ProcessesLost{
		Incarnation: event.Incarnation{ExecutorID: start.ExecutorID, Incarnation: old}, Generation: 1, Reason: "restarted",
	})
	for _, tc := range []struct {
		name       string
		credential ExecutorCredential
	}{
		{"wrong ID", ExecutorCredential{ExecutorID: "another", Incarnation: current.Incarnation, Token: current.Token}},
		{"wrong bearer", ExecutorCredential{ExecutorID: start.ExecutorID, Incarnation: current.Incarnation, Token: "wrong"}},
		{"replaced reporter", ExecutorCredential{ExecutorID: start.ExecutorID, Incarnation: old, Token: "test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := l.AppendEvidence(ctx, sid, tc.credential, lost); !errors.Is(err, ErrFenced) {
				t.Fatalf("evidence with %s: %v, want ErrFenced", tc.name, err)
			}
		})
	}
	other := testRegistration(Executor{ID: "another", URL: "http://other", Token: "other"})
	if _, err := l.RegisterExecutor(ctx, other); err != nil {
		t.Fatal(err)
	}
	wrongInc := mustEvent(t, event.KindProcessesLost, event.AuthorExecutor, event.ProcessesLost{
		Incarnation: event.Incarnation{ExecutorID: start.ExecutorID, Incarnation: other.Incarnation}, Generation: 1,
	})
	if _, err := l.AppendEvidence(ctx, sid, valid, wrongInc); !errors.Is(err, ErrFenced) {
		t.Fatalf("evidence about another executor's incarnation: %v, want ErrFenced", err)
	}
	for _, ev := range []event.Event{
		lost,
		mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{Incarnation: event.Incarnation{ExecutorID: start.ExecutorID, Incarnation: old}, Generation: 1}),
		mustEvent(t, event.KindCgroupRetired, event.AuthorExecutor, event.CgroupRetired{Incarnation: event.Incarnation{ExecutorID: start.ExecutorID, Incarnation: old}, CgroupID: 42}),
	} {
		if _, err := l.AppendResult(ctx, sid, ev); !errors.Is(err, ErrWriter) {
			t.Fatalf("%s through generic AppendResult: %v, want ErrWriter", ev.Kind, err)
		}
	}
	if _, err := l.AppendEvidence(ctx, sid, valid, lost); err != nil {
		t.Fatalf("current reporter could not mark its prior incarnation lost: %v", err)
	}
	ended := mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: event.Incarnation{ExecutorID: start.ExecutorID, Incarnation: old}, Generation: 1, Cutoff: 2,
	})
	if _, err := l.AppendEvidence(ctx, sid, valid, ended); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("a loss was accepted as exit evidence: %v, want ErrStaleReport", err)
	}
	head, err := l.Head(ctx, sid)
	if err != nil || !head.AwaitingEvidence {
		t.Fatalf("loss of the earlier incarnation must still await evidence: %+v, %v", head, err)
	}
}

func TestNamespaceAcknowledgementNeedsCredentialAndNotifiesOnce(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "namespace-ack")
	old := uuid.MustParse(start.ExecutorIncarnation)
	epoch := acquire(t, l, sid, "driver")
	start.CallID, start.Generation, start.CgroupID, start.Namespace = "namespace", 1, 42, true
	mustWrite(t, l, sid, epoch,
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: start.CallID, Name: "bash", Placement: event.PlacementExecutor}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start),
		mustEvent(t, event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: 1, Code: event.CodeCancelled, Killed: []string{start.CallID}}))
	stop := ExecutorStop{Session: sid, Call: start.CallID, Epoch: epoch, Namespace: true}
	current := testRegistration(Executor{ID: start.ExecutorID, URL: "http://executor", Token: "replacement-token"})
	if _, err := l.RegisterExecutor(ctx, current); err != nil {
		t.Fatal(err)
	}
	reporter := ExecutorCredential{ExecutorID: start.ExecutorID, Incarnation: current.Incarnation, Token: current.Token}
	for _, bad := range []ExecutorCredential{
		{ExecutorID: start.ExecutorID, Incarnation: old, Token: "test"},
		{ExecutorID: start.ExecutorID, Incarnation: current.Incarnation, Token: "wrong"},
		{ExecutorID: "other", Incarnation: current.Incarnation, Token: current.Token},
	} {
		if err := l.FinishExecutorStop(ctx, bad, stop); !errors.Is(err, ErrFenced) {
			t.Fatalf("invalid reporter acknowledged a namespace obligation: %v", err)
		}
	}
	owed, err := l.ExecutorStops(ctx, start.ExecutorID, current.Incarnation)
	if err != nil || len(owed) != 1 || !owed[0].Namespace {
		t.Fatalf("namespace obligation before acknowledgement: %v, %v", owed, err)
	}
	notices, err := l.Follow(ctx, "namespace-ack")
	if err != nil {
		t.Fatal(err)
	}
	if err := l.FinishExecutorStop(ctx, reporter, stop); err != nil {
		t.Fatal(err)
	}
	notice := testwait.Receive(t, "namespace acknowledgement", notices)
	if notice.Session != sid || notice.Seq != 0 || !notice.StateChanged {
		t.Fatalf("namespace acknowledgement notice: %+v", notice)
	}
	if err := l.FinishExecutorStop(ctx, reporter, stop); err != nil {
		t.Fatalf("acknowledgement retry: %v", err)
	}
	barrier, _ := mustAppend(t, l, sid, input(t, "after-ack", false, "barrier"), AppendOpts{})
	notice = testwait.Receive(t, "post-ack barrier", notices)
	if notice.Session != sid || notice.Seq != barrier || notice.StateChanged {
		t.Fatalf("duplicate acknowledgement emitted a notice: %+v", notice)
	}
}
