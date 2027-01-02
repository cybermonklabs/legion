package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Scratch test of INFRA-8609, not for merge: what a fresh retry leaves when the write that clears the session meets a newer
// holder of the role, or when the answer of that write is lost.

const fjtLeftLine = "supervise: a retry in a new session leaves the claim's recorded session behind before the workflow's start reaches the claim"

// fjtClearStore stands between the machines and PostgreSQL. Armed, it meets the first write that clears worker 1's session.
type fjtClearStore struct {
	supervise.Store
	worker claim.Token

	mu    sync.Mutex
	meet  func(ctx context.Context, write func() (bool, error)) (bool, error)
	met   int
	after int // writes without a session that came later
}

func (s *fjtClearStore) arm(meet func(ctx context.Context, write func() (bool, error)) (bool, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.meet = meet
}

func (s *fjtClearStore) counts() (met, after int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.met, s.after
}

func (s *fjtClearStore) through(ctx context.Context, c supervise.Claim, write func() (bool, error)) (bool, error) {
	if c.Token != s.worker || c.Session != "" {
		return write()
	}
	s.mu.Lock()
	meet := s.meet
	s.meet = nil
	if meet != nil {
		s.met++
	} else {
		s.after++
	}
	s.mu.Unlock()
	if meet == nil {
		return write()
	}
	return meet(ctx, write)
}

func (s *fjtClearStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	return s.through(ctx, c, func() (bool, error) { return s.Store.PutClaim(ctx, c) })
}

func (s *fjtClearStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	return s.through(ctx, c, func() (bool, error) { return s.Store.PutClaimAndDelivery(ctx, c, d) })
}

func fjtLostAnswer() error {
	return &pgconn.PgError{Code: "08006", Message: "fjt: the connection ended before the answer", Severity: "FATAL"}
}

// TestFJTClear: another claim holds the session that worker 1 records, and the role service names a third session as the
// holder of worker 1's role, at epoch 5. So the daemon may clear the session, if no newer holder is known when it writes.
func TestFJTClear(t *testing.T) {
	for _, meets := range []string{"newer", "lost", "unwritten", "lost-newer", "unwritten-newer", "lost-R"} {
		for _, kind := range []string{"GB", "GH", "KB", "KH"} {
			if kind == "GH" && meets != "newer" {
				continue // a queued worker whose issue holds its slot goes another way: RequestFreshSession, which starts it at once
			}
			for _, door := range []string{fjtRF, fjtCF} {
				name := meets + "." + kind + "." + door
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					playFJTClear(t, name, meets, kind, door)
				})
			}
		}
	}
}

func playFJTClear(t *testing.T, name, meets, kind, door string) {
	var epoch atomic.Uint64
	var asked atomic.Int64
	epoch.Store(5)
	var clears *fjtClearStore
	failed := fjtKinds[kind].failed
	r := newFJTRig(t, fjtKinds[kind], "clear."+name, func(r *fjtRig) {
		w := r.workers[0]
		if failed {
			w.LaunchFailureTimes = []time.Time{r.clock.Now().UTC()}
			if _, err := r.st.PutClaim(r.ctx, w); err != nil {
				t.Fatalf("UNKNOWN: record a failed launch of worker 1: %v", err)
			}
		}
		holder := r.token(r.issue(3), claim.RoleImplementer)
		holders, err := r.st.HoldSessions(r.ctx, r.project, holder, supervise.RecordedHolds(w.Session, w.SessionFile))
		if err != nil || len(holders) == 0 || holders[0] != holder {
			t.Fatalf("UNKNOWN: hold the session for another claim: %v, %v", holders, err)
		}
		tell := r.o.supervising
		r.o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			ask := sup.deps.RoleHolder
			sup.deps.RoleHolder = func(ctx context.Context, role string) (notify.Holder, error) {
				if role != string(w.Token) {
					return ask(ctx, role)
				}
				asked.Add(1)
				return notify.Holder{Session: "ses-fjt-other", State: notify.StateLive, Epoch: epoch.Load(), Side: notify.RoleService}, nil
			}
			clears = &fjtClearStore{Store: sup.deps.Store, worker: w.Token}
			sup.deps.Store = clears
			tell(sup, apply)
		}
	})
	w := r.workers[0]
	if !failed {
		r.do(fjtS)
		r.model.apply(fjtS)
		r.trail = append(r.trail, fjtS)
	}
	r.settle()
	stored := func() supervise.Claim {
		t.Helper()
		row, found, err := r.st.ReadClaim(r.ctx, w.Token)
		if err != nil || !found {
			t.Fatalf("UNKNOWN: read the row of worker 1: found %t, %v", found, err)
		}
		return row
	}
	highest := func() uint64 {
		t.Helper()
		seen, err := r.st.HighestRoleEpoch(r.ctx, string(w.Token))
		if err != nil {
			t.Fatalf("UNKNOWN: read the epoch of the role: %v", err)
		}
		return seen
	}
	newer := func(ctx context.Context) {
		if err := store.KeepRoleEpoch(ctx, r.pool, string(w.Token), 6); err != nil {
			t.Errorf("UNKNOWN: keep the newer epoch: %v", err)
		}
	}
	leftLines := func() int {
		n := 0
		for line := range strings.Lines(r.logs.String()) {
			if strings.Contains(line, fjtLeftLine) && strings.Contains(line, w.Session) {
				n++
			}
		}
		return n
	}
	starts := func() int { return len(r.startRows(w.Issue, claim.RoleImplementer)) }
	stands := func() bool { wait := r.waitOf(0); return wait != nil && wait.EndedAt == nil }
	tries := func(c supervise.Claim) int { return len(c.LaunchFailureTimes) }
	// kept says what differs from the claim as it stood before the retry, in memory and in the row.
	before, rowBefore, startsBefore, stoodBefore := r.claim(w.Token), stored(), starts(), stands()
	if before.Session != w.Session || rowBefore.Session != w.Session || r.launches() != 0 || highest() != 0 || failed && tries(before) != 1 {
		t.Fatalf("UNKNOWN: before the retry worker 1 records %q (row %q), launched %d times, epoch %d, %d failed launches", before.Session,
			rowBefore.Session, r.launches(), highest(), tries(before))
	}
	differs := func() string {
		for place, pair := range map[string][2]supervise.Claim{"memory": {before, r.claim(w.Token)}, "the row": {rowBefore, stored()}} {
			was, is := pair[0], pair[1]
			if is.Session != was.Session || is.SessionFile != was.SessionFile || is.State != was.State || is.StopHolds() != was.StopHolds() ||
				is.Abandoned != was.Abandoned || is.Failure != was.Failure || tries(is) != tries(was) {
				return fmt.Sprintf("%s: %s on %q (%q), stop %t, abandoned %+v, failure %q, %d failed launches; before %s on %q, stop %t, %d failed launches", place,
					is.State, is.Session, is.SessionFile, is.StopHolds(), is.Abandoned, is.Failure, tries(is), was.State, was.Session, was.StopHolds(), tries(was))
			}
		}
		return ""
	}
	// A failed worker whose issue holds its slot has its start row waiting, which the retry sets free as it ends the hour of the
	// failed launches: it may start as soon as the claim has left its session.
	starting := kind == "KH" && meets != "newer" && meets != "unwritten-newer"
	nothingStarts := func(when string) {
		t.Helper()
		if starting {
			return
		}
		r.settle()
		r.tick()
		r.settle()
		if stored().Session == "" {
			stoodBefore = stands() // the row tells of a session left behind, which ends the wait that it declared
		}
		if r.launches() != 0 || starts() != startsBefore || stands() != stoodBefore {
			r.red("clear-start", "%s: %d launches, %d starts (before %d), the wait stands: %t (before %t)", when, r.launches(), starts(), startsBefore, stands(), stoodBefore)
		}
	}
	// nudge gives the machine an event that decides nothing, before which it makes the write it owes.
	nudge := func() {
		err := r.machine(w.Token).Handle(r.ctx, supervise.Timer{Claim: w.Token, Kind: supervise.TimerWindowEnd})
		t.Logf("FJT: clear %s: the nudge answered %v", name, err)
		r.settled(w.Token)
	}

	landed := !strings.HasPrefix(meets, "unwritten")
	clears.arm(func(ctx context.Context, write func() (bool, error)) (bool, error) {
		if meets == "newer" {
			newer(context.WithoutCancel(ctx))
			return write()
		}
		if landed {
			if _, err := write(); err != nil {
				t.Errorf("UNKNOWN: the write whose answer is to be lost failed: %v", err)
			}
		}
		return false, fjtLostAnswer()
	})
	r.trail = append(r.trail, door+"("+meets+")")
	status, note, body := r.retry(door)
	met, _ := clears.counts()
	memory, row := r.claim(w.Token), stored()
	t.Logf("FJT: clear %s: %s answered %d, %d lookups, %d writes met, epoch %d; memory %s on %q, row %s on %q: %q %.900s", name, door, status, asked.Load(), met,
		highest(), memory.State, memory.Session, row.State, row.Session, note, body)
	if asked.Load() == 0 || met != 1 {
		t.Fatalf("UNKNOWN: %d lookups of the role and %d clears met: the probe saw nothing", asked.Load(), met)
	}
	if status < 400 {
		r.red("clear-answer", "the %s whose clear did not go well answered %d: %.300s", door, status, body)
	}

	left := true // the claim is to end without its session
	switch meets {
	case "newer":
		left = false
		if d := differs(); d != "" {
			r.red("clear-kept", "a newer holder took the role before the write, and the claim changed: %s", d)
		}
		nothingStarts("after the refused clear")
		// The answer still names the earlier holder.
		status, _, body = r.retry(door)
		if d := differs(); status < 400 || d != "" {
			r.red("clear-kept", "the second %s on the earlier answer answered %d and left %q: %.300s", door, status, d, body)
		}
		nothingStarts("after the second refused clear")
	case "lost", "unwritten", "lost-R":
		if (row.Session == "") != landed {
			t.Fatalf("UNKNOWN: the row records %q after the lost answer, landed %t", row.Session, landed)
		}
		nothingStarts("after the lost answer")
		for range 3 {
			r.clock.advance(5 * time.Second)
			r.settle()
		}
		t.Logf("FJT: clear %s: OBSERVED without another event the memory records %q after 15 s, %d lines", name, r.claim(w.Token).Session, leftLines())
		nudge()
	case "lost-newer", "unwritten-newer":
		newer(r.ctx)
		nudge()
		left = landed
		nothingStarts("after the newer holder came before the repair")
	}
	memory, row = r.claim(w.Token), stored()
	t.Logf("FJT: clear %s: after the repair memory %s on %q abandoned %q, row %s on %q abandoned %q, %d lines, epoch %d", name, memory.State, memory.Session, memory.Abandoned.Session,
		row.State, row.Session, row.Abandoned.Session, leftLines(), highest())
	if memory.Session != row.Session || memory.SessionFile != row.SessionFile || memory.Abandoned.Session != row.Abandoned.Session || tries(memory) != tries(row) {
		r.red("clear-differs", "memory records %q (%q, abandoned %q, %d failed launches), the row %q (%q, abandoned %q, %d failed launches)", memory.Session, memory.SessionFile,
			memory.Abandoned.Session, tries(memory), row.Session, row.SessionFile, row.Abandoned.Session, tries(row))
	}
	if left {
		lines := leftLines()
		if memory.Session != "" || memory.SessionFile != "" || memory.Abandoned.Session != w.Session || lines > 1 || lines == 0 && meets != "lost-newer" {
			r.red("clear-left", "the claim records %q (%q), abandoned %q, and %d lines tell of it; want it to end without its session, once", memory.Session, memory.SessionFile,
				memory.Abandoned.Session, lines)
		}
		if !starting && (memory.State != before.State || memory.StopHolds() != before.StopHolds()) {
			r.red("clear-left", "the claim is %s, stop %t; before %s, stop %t", memory.State, memory.StopHolds(), before.State, before.StopHolds())
		}
	} else if d := differs(); d != "" {
		r.red("clear-kept", "the newer holder came first, and the claim changed: %s", d)
	}

	// The next retry works. Where the session is already left behind, its answer does not tell of it again.
	epoch.Store(7)
	lines := leftLines()
	if left {
		r.model.fresh, r.model.forgot = true, true
	}
	next := door
	if meets == "lost-R" {
		next = fjtR
	}
	if starting {
		r.model.queued, r.model.retried = true, true
		r.judge(true)
		r.rests("")
		if r.launches() != 1 {
			r.red("clear-start", "the failed worker was launched %d times, want once", r.launches())
		}
	} else {
		r.step(next)
	}
	r.closing()
	want := lines
	if !left {
		want++
	}
	if now := leftLines(); now != want {
		r.red("clear-once", "%d lines tell of the session left behind, want %d", now, want)
	}
	if !slices.Contains([]string{"lost-newer"}, meets) && leftLines() != 1 {
		r.red("clear-once", "%d lines tell of the session left behind, want 1", leftLines())
	}
	t.Logf("FJT: GREEN clear %s, %d launches", name, r.launches())
}
