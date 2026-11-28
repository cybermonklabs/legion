package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// steppedClock is a replay's simulated clock as its pass, its engine and its store all read it
// (replay's simClock): each call answers a moment one microsecond after the one before, so the
// moment a write is stamped with says how many calls came before it, and a pass that left out a
// call would stamp each later write a microsecond early.
type steppedClock struct {
	at    time.Time
	calls int
}

func (c *steppedClock) now() time.Time {
	c.calls++
	c.at = c.at.Add(time.Microsecond)
	return c.at
}

// viewFirst is a replay's look at the line right before the admission pass, in the fact's own
// transaction (replay's firstStartsHandler): a View of the project, which writes nothing.
type viewFirst struct{ admission *Admission }

func (h viewFirst) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	_, err := h.admission.View(ctx, tx)
	return intake.Result{}, err
}

// rankWrite writes an issue's rank in the fact's transaction, as a replay writes the rank of a
// root its View moved, between that View and the pass (replay's reviewFirstStarts).
type rankWrite struct{ key, rank string }

func (w rankWrite) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	_, err := tx.Exec(ctx, `update issues set rank = $2 where key = $1`, w.key, w.rank)
	return intake.Result{}, err
}

// viewedPass is a controller tick's pass after a View, as a replay runs it: the reads a View can
// stand for (passReads, countingStore), the clock's calls, and every slot, record and outbox row
// the project holds after it (passRows).
type viewedPass struct {
	live, mirror, clock int
	rows                []string
}

// passAfterView seeds a project of its own (seed), takes a View of it and applies a controller
// tick after it, on an admission of one slot built as a replay builds one: its store, its engine
// and its pass on one simulated clock (steppedClock), its store counting the reads a View can stand
// for. inFact takes the View in the tick's own transaction, ahead of the handlers of between and
// the pass, as a replay takes it. Otherwise the View is taken in a transaction of its own just
// before the tick, where no read of the pass can be the View's: the two runs take the clock at the
// same calls in the same order, and differ only in where the View stands.
func passAfterView(t *testing.T, seed func(*pgxpool.Pool), inFact bool, between ...intake.Handler) viewedPass {
	t.Helper()
	ctx := context.Background()
	pool := migratedPool(t)
	seed(pool)
	clock := &steppedClock{at: fixedNow}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStoreWithClock(clock.now), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGate("").Steps(), Clock: clock.now}, log)
	mirror := &countingStore{Store: record.NewStoreWithClock(clock.now)}
	reads := &passReads{Store: mirror}
	admission := New(reads, engine, 1, testProject, log)
	admission.now = clock.now
	handlers := append(slices.Clone(between), intake.Handler(admission))
	if inFact {
		handlers = append([]intake.Handler{viewFirst{admission: admission}}, handlers...)
	} else {
		inTx(t, pool, func(tx pgx.Tx) {
			if _, err := admission.View(ctx, tx); err != nil {
				t.Fatalf("take a View of the project: %v", err)
			}
		})
	}
	if _, err := intake.ApplyFact(ctx, pool, "controller", "tick", intake.ControllerTick{}, handlers...); err != nil {
		t.Fatalf("apply the tick: %v", err)
	}
	return viewedPass{live: reads.live, mirror: mirror.mirrorReads, clock: clock.calls, rows: passRows(t, pool)}
}

// passRows is every slot, issue record and outbox row of the project, in one fixed order, with each
// moment the run's clock or the seed stamped (fixedNow and the hour after it) given in full. A
// moment a seed took from Postgres's own clock is left out, since two runs seed at two moments.
func passRows(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		select format('slot %s %s %s', issue, index, admitted_at) from slots
		union all
		select format('issue %s %s %s %s %s', key, phase, status, rank,
			case when moved_at between $1 and $2 then moved_at end) from issues
		union all
		select format('outbox %s %s %s %s %s', id, kind, issue,
			case when created_at between $1 and $2 then created_at end,
			case when next_at between $1 and $2 then next_at end) from outbox
		order by 1`, fixedNow, fixedNow.Add(time.Hour))
	if err != nil {
		t.Fatalf("read the slots, records and outbox rows: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the slots, records and outbox rows: %v", err)
	}
	return got
}

// holdsIn says whether rows (passRows) hold a slot of key.
func holdsIn(rows []string, key string) bool {
	return slices.ContainsFunc(rows, func(row string) bool { return strings.HasPrefix(row, "slot "+key+" ") })
}

// sameRun fails where the pass after a View in its own transaction (together) took the clock a
// number of times other than the pass after a View of its own (apart), or left another slot,
// record or outbox row, or one stamped at another moment.
func sameRun(t *testing.T, together, apart viewedPass) {
	t.Helper()
	if together.clock != apart.clock {
		t.Fatalf("the View and the pass in one transaction took the clock %d times, want %d: as many as with the View in its own, each call where the pass's own read and judgement made it",
			together.clock, apart.clock)
	}
	if !slices.Equal(together.rows, apart.rows) {
		t.Fatalf("after the View and the pass in one transaction the project holds\n%s\nwant, as with the View in its own,\n%s",
			strings.Join(together.rows, "\n"), strings.Join(apart.rows, "\n"))
	}
}

// A replay takes a View of the project in each fact's transaction right before the fact's
// admission pass (replay's reviewFirstStarts). Where nothing between them writes a row a judgement
// reads, the pass takes the View's read for its own (readPass): it reads the project's live records
// once fewer than where the View stood in a transaction of its own, and its first judgement reads
// no mirror row the View's judgement read (judgeLine). It still takes the clock at each call its
// own read and judgement made, so it stamps each write at the same moment, and it decides alike:
// the root waiting in the line takes the free slot.
func TestAPassTakesTheViewOfItsTransactionForItsFirstRead(t *testing.T) {
	seed := func(pool *pgxpool.Pool) {
		seedWaiting(t, pool, "LEGION-ROOT", "A")
		seedMirror(t, pool, "LEGION-ROOT", "todo")
	}
	apart := passAfterView(t, seed, false)
	together := passAfterView(t, seed, true)

	if together.live != apart.live-1 {
		t.Fatalf("the View and the pass in one transaction read the live records %d times, want %d: once fewer than with the View in its own (%d), the pass's first read being the View's",
			together.live, apart.live-1, apart.live)
	}
	if together.mirror != apart.mirror-1 {
		t.Fatalf("the View and the pass in one transaction read the mirror %d times, want %d: once fewer than with the View in its own (%d), the pass's first judgement reading the View's rows",
			together.mirror, apart.mirror-1, apart.mirror)
	}
	if !holdsIn(together.rows, "LEGION-ROOT") {
		t.Fatalf("after the pass the project holds\n%s\nwant LEGION-ROOT holding the free slot", strings.Join(together.rows, "\n"))
	}
	sameRun(t, together, apart)
}

// A write between the View and the pass to a table a judgement reads leaves the pass no read of
// the View's to take: the replay's own write of a root's rank is one (reviewFirstStarts). The pass
// reads the project as where the View stood in a transaction of its own, and orders its line by the
// rank written, so the root the write moved to the head of the line takes the one free slot.
func TestAPassReadsTheProjectAgainAfterAJudgedWriteSinceTheView(t *testing.T) {
	seed := func(pool *pgxpool.Pool) {
		seedWaiting(t, pool, "LEGION-ONE", "A")
		seedMirror(t, pool, "LEGION-ONE", "todo")
		seedWaiting(t, pool, "LEGION-TWO", "B")
		seedMirror(t, pool, "LEGION-TWO", "todo")
	}
	moved := rankWrite{key: "LEGION-ONE", rank: "C"}
	apart := passAfterView(t, seed, false, moved)
	together := passAfterView(t, seed, true, moved)

	if together.live != apart.live || together.mirror != apart.mirror {
		t.Fatalf("after a write of a rank between the View and the pass, the two read the live records %d times and the mirror %d times, want %d and %d: as with the View in its own transaction",
			together.live, together.mirror, apart.live, apart.mirror)
	}
	if !holdsIn(together.rows, "LEGION-TWO") {
		t.Fatalf("after the pass the project holds\n%s\nwant LEGION-TWO holding the free slot: the rank written moved LEGION-ONE behind it", strings.Join(together.rows, "\n"))
	}
	sameRun(t, together, apart)
}

// The one input of a read that moves with the clock and not with a write is the starts the project
// owes, which leave out a start whose lease has not lapsed (record.Store.OwedStarts). A lease that
// lapses between the View and the pass puts its start in the pass's line: the pass asks for the
// starts at its own moment, where its own read would have asked, finds the start, and reads the
// facts again over the View's records with it, taking the clock no second time (viewRead). So it
// reads the live records once fewer than where the View stood in a transaction of its own, and it
// gives the free slot to the issue whose start the lease held, at the same moment.
func TestAPassAfterAViewReadsAStartWhoseLeaseLapsedBetween(t *testing.T) {
	const atWork = "LEGION-300"
	seed := func(pool *pgxpool.Pool) {
		slotlessRoot(t, pool, atWork, phase.Implementing, "in_progress", "D")
		oweMemberStart(t, pool, atWork, atWork, phase.Implementing)
		// The lease lapses at the clock's second call: after the View's read of the starts, the
		// clock's first call, and before the pass's, which comes after the View's three.
		inTx(t, pool, func(tx pgx.Tx) {
			tag, err := tx.Exec(context.Background(), `update outbox set lease_token = 'lane', lease_until = $2
				where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, atWork, fixedNow.Add(2*time.Microsecond))
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("lease the start of %s: %d rows, %v", atWork, tag.RowsAffected(), err)
			}
		})
	}
	apart := passAfterView(t, seed, false)
	together := passAfterView(t, seed, true)

	if together.live != apart.live-1 {
		t.Fatalf("the View and the pass in one transaction read the live records %d times, want %d: once fewer than with the View in its own (%d), the lapsed lease asking for the facts alone again",
			together.live, apart.live-1, apart.live)
	}
	if together.mirror != apart.mirror {
		t.Fatalf("the View and the pass in one transaction read the mirror %d times, want %d: the facts read again are no View's, so the pass's judgement reads its own rows",
			together.mirror, apart.mirror)
	}
	if !holdsIn(together.rows, atWork) {
		t.Fatalf("after the pass the project holds\n%s\nwant %s holding the free slot: its start's lease lapsed before the pass", strings.Join(together.rows, "\n"), atWork)
	}
	sameRun(t, together, apart)
}
