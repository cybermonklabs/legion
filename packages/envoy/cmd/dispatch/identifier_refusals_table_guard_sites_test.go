//go:build e2e

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testnatsstream"
)

// identifierGuardWindow is the table guard (identifierTableGuard) of one request whose case
// compares storage through reads of its own, not through captureEffectSnapshot: before the
// request, the fingerprint of every table of the stack's schema public but the tables the case
// compares.
type identifierGuardWindow struct {
	pool     *pgxpool.Pool
	compared map[string]struct{}
	before   identifierEffectSnapshot
}

// beginTableGuard opens the guard's window just before a request, after the case's own seeding:
// compared names the tables the case reads and compares for that request, and every other table
// must stay as it is until endTableGuard.
func beginTableGuard(t testing.TB, pool *pgxpool.Pool, compared ...string) *identifierGuardWindow {
	t.Helper()
	w := &identifierGuardWindow{pool: pool, compared: map[string]struct{}{}}
	for _, table := range compared {
		w.compared[table] = struct{}{}
	}
	w.before = w.fingerprint(t)
	return w
}

// endTableGuard closes the window just after the request and fails t naming each table outside
// the compared set that the request, or any background work, changed in between, each document
// compaction that wrote in between (identifierCompactionLandings), and each pass of a sweep no
// window may start inside (identifierWindowSweeps) that started in between
// (identifierSweepsStartedIn).
func (w *identifierGuardWindow) endTableGuard(t testing.TB, label string) {
	t.Helper()
	after := w.fingerprint(t)
	for _, finding := range identifierTableGuard(w.before, after) {
		t.Errorf("%s: %s", label, finding)
	}
	window := identifierTimeWindow{Start: w.before.At, End: time.Now()}
	for _, sweep := range identifierSweepsStartedIn(identifierSweepPassesOn(w.pool.Config().ConnString()), window) {
		t.Errorf("%s: %s", label, sweep)
	}
}

func (w *identifierGuardWindow) fingerprint(t testing.TB) identifierEffectSnapshot {
	t.Helper()
	identifierInventoryPhase(t, "snapshot")
	at := time.Now()
	unlisted, err := readUnlistedTableFingerprints(context.Background(), w.pool, w.compared)
	if err != nil {
		t.Fatalf("table guard: %v", err)
	}
	partitionBounds, err := readIdentifierPartitionBounds(context.Background(), w.pool)
	if err != nil {
		t.Fatalf("table guard: %v", err)
	}
	docRows, err := readIdentifierDocRows(context.Background(), w.pool)
	if err != nil {
		t.Fatalf("table guard: %v", err)
	}
	partitions, err := readProjectPartitions(context.Background(), w.pool)
	if err != nil {
		t.Fatalf("table guard: %v", err)
	}
	return identifierEffectSnapshot{Tables: map[string]string{}, Unlisted: unlisted, PartitionBounds: partitionBounds, DocRows: docRows, Partitions: partitions, At: at}
}

// identifierDeclaredTables is the set the core snapshots for a built request: the default tables
// and the request's own (identifierBuiltRequest.ExtraTables).
func identifierDeclaredTables(req identifierBuiltRequest) []string {
	return append(slices.Clone(defaultSnapshotTables), req.ExtraTables...)
}

// identifierR4Window is one R4 request's window: a row snapshot of every table of the stack's schema
// public before the request, and what the stack's fronts had recorded by then. Its end is the
// request's delta, every row inserted, updated or deleted between the window's two snapshots in any
// table and every call the stack's fronts logged between their two readings (r4WindowFronts), which
// the case compares on the request's observed answer (identifierObservedAnswer.RequestEffects) under
// its W-to-B and B-to-H comparisons, with the effect bindings every request delta takes
// (compareIdentifierRequestEffects).
// No table is left out, and no whole table is compared across stacks: only the rows the window
// changed. The tables whose rows a stack writes for its own process alone, its renewals, its
// event_horizon and its worker cursors, which no row of another stack can match, are judged there
// on that side and leave the delta once they pass (identifierJudgeR4Window), for which the window
// keeps the images of event_horizon and the cursor tables and the count of credentials presented
// to its database as it opened.
type identifierR4Window struct {
	pool        *pgxpool.Pool
	label       string
	before      identifierEffectSnapshot
	images      map[string]*identifierTableImage
	presentedAt int
	linesAt     []int
	// caseTables are the tables the window's case compares beside the window
	// (identifierDeclaredTables), whose token tables the window's own-request judgment leaves to
	// that comparison but for a token's use (identifierJudgeR4Window); nil where the window alone is
	// compared.
	caseTables []string
	// stack is the stack whose fronts the window reads (r4WindowStackOf), nil where none is; fronts
	// is what they had recorded as the window opened, readyReports the listener_ready reports the
	// stack's listener had logged by then, readyRead when its settle last read the next report's
	// due time (zero where it read none), and appStarted when the process then serving the stack
	// started with a GitHub App (githubWindowStart).
	stack        *identifierRoleStack
	fronts       identifierEffectSnapshot
	readyReports int
	readyRead    time.Time
	appStarted   time.Time
	// serving is the stack serving the window's database (identifierStackOfPool), nil where none
	// serves it; hold is the hold of the suggestion outcome sweep the window took, nil where it
	// opened inside another window's hold, and readyAt, where a serving stack readied the window
	// rather than it opening inside another window, when it took the hold, from which its span
	// counts beside bound (identifierWindowSpan).
	serving *identifierRoleStack
	hold    *identifierSweepHold
	readyAt time.Time
	bound   time.Duration
	// termTotals is what identifierReadTermTotals read as the window opened, after its before
	// snapshot, from which its end reads the term-statistics refreshes its related checks owe.
	termTotals map[string]bool
}

// beginR4Window is beginR4WindowWithin for a window of identifierWindowSpanBound.
func beginR4Window(t *testing.T, pool *pgxpool.Pool, label string) *identifierR4Window {
	t.Helper()
	return openR4Window(t, pool, label, true, identifierWindowSpanBound)
}

// beginR4WindowWithin opens a request's window, bounded at bound, on the database at pool just
// before the request, after the case's own seeding, and once every worker that passes each event
// in turn has passed every event committed before it (r4AwaitCursors). The window takes the hold
// of the suggestion outcome sweep on the database (identifierTakeSweepHold) and releases it right
// after its closing snapshot (end); it fails before its request where no hold is taken. Where a
// stack serves the database, the window opens as a probe's does (identifierWindowReadiness,
// settling with r4AwaitDuePasses), and a window opened inside another window open on the database
// only settles, under that window's hold. Where the window reads a stack's fronts, its settle also
// waits, as the core's settle does, for a listener_ready report due within its lead
// (r4ListenerReadyLead, r4AwaitListenerReady): the window's bound plus identifierReadyLeadMargin,
// or the stack's previous window's time from that reading to its count plus the margin where that
// is longer, none where the window opens inside another, and the window then waits until no
// Dispatch process holds a broker answer (identifierBrokerCacheWait), introspection included,
// since the window cannot see whether its request presents a broker token: each side's request
// then asks the broker itself. Right before each opening snapshot the window reads once more what
// its settle waited for outside another window, the agent wakes the stack's listener owes, and each
// fact a case waited for before its windows on the database (r4RequireOpeningFacts), and fails the
// case naming what is pending.
func beginR4WindowWithin(t *testing.T, pool *pgxpool.Pool, label string, bound time.Duration) *identifierR4Window {
	t.Helper()
	return openR4Window(t, pool, label, true, bound)
}

// beginR4WindowOnAPIHost is beginR4Window for a window on the API host's database, which waits
// for no cursor worker (r4CursorWorkers). The module's only callers of textversions.Run and
// legionfacts.Run are cmd/dispatch's startup_http.go:87 and startup_late_background.go:32, at W
// 6cece6d2, startup_http.go:216 and startup_late_background.go:46 at B d00d0711 and H, and the API host is a main of its own over routes.New
// (testdata/identifier-refusals/apihost/main.go.txt), so the cursors a cmd/dispatch build seeded
// its database with never move under it. No output its cases compare depends on either worker:
// they compare the claim routes' answers, whose nil-Envoy 503 comes from api/issue_claim.go
// fetchHolderLiveness (:202 at W, :107 at B, :108 at H), a file that names no table either worker
// writes, their access lines, the issues, events and request_keys rows the case reads, and the
// window's rows, which must be none (runR4APIHostPass).
func beginR4WindowOnAPIHost(t *testing.T, pool *pgxpool.Pool, label string) *identifierR4Window {
	t.Helper()
	return openR4Window(t, pool, label, false, identifierWindowSpanBound)
}

// openR4Window is beginR4WindowWithin, waiting for the cursor workers where awaitCursors holds.
func openR4Window(t *testing.T, pool *pgxpool.Pool, label string, awaitCursors bool, bound time.Duration) *identifierR4Window {
	t.Helper()
	w := &identifierR4Window{pool: pool, label: label, stack: r4WindowStackOf(pool), serving: identifierStackOfPool(pool), bound: bound}
	database := pool.Config().ConnString()
	var owes *identifierRoleStack
	if s := w.serving; s != nil {
		database = s.DatabaseURL
		nested := s.windowOpenOnDatabase()
		if !nested {
			owes = s
		}
		readiness := s.windowReadiness(t, func(t *testing.T, label string) {
			lead := identifierSettleReadyLead(nested, bound)
			passes, err := identifierSettleUntilSignInStands(lead, func() {
				r4AwaitDuePasses(t, s, label, lead)
				if w.stack != nil {
					w.readyRead = r4AwaitListenerReady(t, w.stack, label, r4ListenerReadyLead(t, w.stack, label, nested, bound))
				}
			}, func() (time.Duration, bool, error) {
				if lead <= 0 || s.Creds.PersonCookie == nil {
					return 0, false, nil
				}
				left, err := s.signInConfirmationLapse(context.Background())
				return left, true, err
			})
			if err != nil {
				t.Fatalf("%s R4 window %s: %v", s.Role, label, err)
			}
			if passes > 1 {
				t.Logf("sign-in-resettle: role=%s case=%s label=%q passes=%d", s.Role, t.Name(), label, passes)
			}
		})
		readiness.nested = nested
		hold, readyAt, err := readiness.ready(label)
		if err != nil {
			t.Fatalf("%s R4 window %s: %v", s.Role, label, err)
		}
		w.hold, w.readyAt = hold, readyAt
	} else {
		hold, err := identifierTakeSweepHold(t, database, label)
		if err != nil {
			t.Fatalf("R4 window %s: %v", label, err)
		}
		w.hold = hold
	}
	if err := identifierHeldWindowRefusal(label, identifierSweepHeld(database)); err != nil {
		t.Fatalf("R4 window: %v", err)
	}
	if w.stack != nil {
		if front := w.stack.Probes.BrokerFront; front != nil {
			if err := front.awaitAnswerCaches(true); err != nil {
				t.Fatalf("R4 window %s: %v", label, err)
			}
		}
	}
	r4RequireOpeningFacts(t, label, pool, owes, bound)
	w.openBefore(t)
	if awaitCursors && r4AwaitCursors(t, pool, label, w.before) {
		r4RequireOpeningFacts(t, label, pool, owes, bound)
		w.openBefore(t)
	}
	images, err := identifierWindowImages(pool.Config().ConnString(), w.before)
	if err != nil {
		t.Fatalf("%s R4 window images: %v", label, err)
	}
	w.images = images
	w.presentedAt, w.linesAt = identifierAccessMarkOf(pool.Config().ConnString())
	if w.stack != nil {
		w.readyReports, w.appStarted = w.stack.listenerReadyReports(), w.stack.githubWindowStart
		ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
		defer cancel()
		w.fronts = w.readFronts(t, ctx)
	}
	return w
}

// identifierSettleUntilSignInStands runs settle, the settle that readies a window, and then reads
// how long until the sign-in confirmation of the stack's person lapses (lapse, ok false where no
// person signed in by cookie or the settle has no lead), settling again while it lapses within
// lead: a wait settle makes after its own reading of the confirmation, for a compaction or a
// listener_ready report, can bring the lapse inside the window's bound by the time the window
// opens (r4RequireOpeningFacts). The next settle waits for that lapse and refreshes it
// (signInConfirmationBusy), and a refreshed confirmation stands for an hour, so the second pass
// ends it; a third that still finds it lapsing within lead fails, naming the lapse. It answers how
// many passes it ran.
func identifierSettleUntilSignInStands(lead time.Duration, settle func(), lapse func() (time.Duration, bool, error)) (int, error) {
	const passes = 3
	for pass := 1; ; pass++ {
		settle()
		left, ok, err := lapse()
		if err != nil {
			return pass, err
		}
		if !ok || !identifierSignInConfirmationOwed(left, lead) {
			return pass, nil
		}
		if pass == passes {
			return pass, fmt.Errorf("the person's sign-in confirmation still lapses in %s, within the settle's lead %s, after %d settles", left.Round(time.Millisecond), lead, passes)
		}
	}
}

// r4AwaitDuePasses first gives every project of s's database its meaning vector partition, as the
// core's settle does (settlePartitions), which the index build loop's next pass would otherwise
// attach inside the window, and then waits, before a window opens on s, for the background passes
// the core's settle waits out (quiesceResult, identifier_refusals_e2e_test.go), so that none an
// earlier write started lands inside the window: the search coverage fold moving every delta row
// (search_coverage_deltas empty, as quiesceResult's hasCoverageDeltas check), the search index
// draining its queue (identifierSearchIndexBusy, its hasSearchItemsQueue check), each live
// document's settlement whose timer may still be armed (doc_settlements_pending marked within 5 s
// of an artifact not deleted, and no statement on that table running, its hasSettlements check),
// the check states settler settling each mark due (identifierCheckStatesOwedBusy, its
// hasCheckStatesOwed check), the kept backlink counts' worker leaving no mark, no pending row and
// no ask without a count (identifierKeptCountsOwed, its hasKeptCounts check), the keyword spec
// vector pass marking each replaced issue version
// (identifierSpecVectorsBusy, its hasSpecMarks wait), each delivery attempt something running
// ends (identifierDeliveryOwedSQL) but those the case holds (identifierPendingDeliveriesBusy), and,
// outside another window, each agent wake the stack's
// listener owes for earlier work (r4OwedWakesPending), which it stores after the 9 s it holds a copy
// left to a live session's consumer, long after the step that sent it, and the refresh of the
// sign-in confirmation of the person the stack signed in as where it lapses within lead
// (signInConfirmationBusy). The suggestion outcome sweep is held apart (openR4Window). Before
// those passes, outside another window, it waits within identifierTermStatsBound for the refresh
// each earlier related check the serving process recorded started (awaitEarlierTermStats), since a
// seed or an earlier case may have started one, and defers each whose record does not show it.
// Inside another window the wait would hold that window open for checks that are not its own, and
// the window's own closing settle waits for the refreshes its checks started. A pass that
// does not come within r4WindowSettleBound fails the case, named. It then waits for each document
// compaction the stack's serving process will make within
// lead (identifierAwaitCompactions over compactionReading), under the compaction's own bounds rather
// than r4WindowSettleBound, since a run of compactions lasts as long as the run. A compaction writes
// only doc_updates and doc_compaction_owed, which carry no trigger, so it starts none of those
// passes again. A lead of 0, a window's inside another, waits for none of the wakes or compactions.
func r4AwaitDuePasses(t *testing.T, s *identifierRoleStack, label string, lead time.Duration) {
	t.Helper()
	partitions, err := s.settlePartitions(context.Background())
	s.logPartitionSettle(t, label, partitions)
	if err != nil {
		t.Fatalf("%s R4 window: %v", label, err)
	}
	held := map[uint64]r4AgentCopy{}
	if lead > 0 {
		if err := s.awaitEarlierTermStats(t.Name(), t.Logf, label); err != nil {
			t.Fatalf("%s R4 window: %v", label, err)
		}
	}
	r4PreparedPoll(t, label+" background passes due before the R4 window", r4WindowSettleBound, func() (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
		defer cancel()
		exists := func(table string) bool {
			var ok bool
			if err := s.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, "public."+table).Scan(&ok); err != nil {
				t.Fatalf("%s R4 window: find table %s: %v", label, table, err)
			}
			return ok
		}
		count := func(query string) int {
			var n int
			if err := s.Pool.QueryRow(ctx, query).Scan(&n); err != nil {
				t.Fatalf("%s R4 window: read a background pass's backlog: %v", label, err)
			}
			return n
		}
		var busy []string
		if exists("search_coverage_deltas") {
			if n := count(`select count(*) from search_coverage_deltas`); n > 0 {
				busy = append(busy, fmt.Sprintf("search coverage deltas the fold has not moved: %d", n))
			}
		}
		if exists("search_items_queue") {
			if reason, owed := identifierSearchIndexBusy(count(`select count(*) from search_items_queue`)); owed {
				busy = append(busy, reason)
			}
		}
		if exists("doc_settlements_pending") {
			live := `select count(*) from doc_settlements_pending where marked_at > now() - interval '5 seconds'`
			if exists("artifact_deletions") {
				live = `select count(*) from doc_settlements_pending p where p.marked_at > now() - interval '5 seconds'
					and not exists (select from artifact_deletions d where d.artifact_id = p.artifact_id and d.deleted_at is not null)`
			}
			if n := count(live); n > 0 {
				busy = append(busy, fmt.Sprintf("doc_settlements_pending live documents: %d", n))
			}
			if n := count(`select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
				and state <> 'idle' and query ilike '%doc_settlements_pending%'`); n > 0 {
				busy = append(busy, fmt.Sprintf("doc_settlements_pending active queries: %d", n))
			}
		}
		var dueMarks int
		hasCheckStatesOwed := exists("check_states_owed")
		if hasCheckStatesOwed {
			dueMarks = count(`select count(*) from check_states_owed where due_at <= now()`)
		}
		if reason, owed := identifierCheckStatesOwedBusy(hasCheckStatesOwed, dueMarks); owed {
			busy = append(busy, reason)
		}
		if exists("backlink_marks") {
			var marks, pending, uncounted int
			if err := s.Pool.QueryRow(ctx, identifierKeptCountsOwedQuery).Scan(&marks, &pending, &uncounted); err != nil {
				t.Fatalf("%s R4 window: read the kept backlink counts' work owed: %v", label, err)
			}
			if owed, reason := identifierKeptCountsOwed(true, marks, pending, uncounted); len(owed) > 0 {
				busy = append(busy, reason)
			}
		}
		if exists("search_text_versions_spec") {
			left, err := identifierSpecVectorLeftOf(s.Input)
			if err != nil {
				t.Fatalf("%s R4 window: %v", label, err)
			}
			if reason, owed := identifierSpecVectorsBusy(count(identifierSpecVectorsOwedQuery(left))); owed {
				busy = append(busy, reason)
			}
		}
		pending := 0
		for _, table := range []string{"comment_deliveries", "message_deliveries"} {
			if exists(table) {
				pending += count(identifierOwedDeliveriesQuery(table, exists("delivery_intents")))
			}
		}
		if reason, owed := identifierPendingDeliveriesBusy(r4HeldOf(s.Pool), pending); owed {
			busy = append(busy, reason)
		}
		if lead > 0 {
			owed, copies, err := r4OwedWakesPending(ctx, s)
			if err != nil {
				t.Fatalf("%s R4 window: %v", label, err)
			}
			if owed != "" {
				busy = append(busy, owed)
			}
			for _, c := range copies {
				held[c.seq] = c
			}
			reason, _, err := s.signInConfirmationBusy(ctx, lead)
			if err != nil {
				t.Fatalf("%s R4 window: %v", label, err)
			}
			if reason != "" {
				busy = append(busy, reason)
			}
		}
		return strings.Join(busy, "; "), len(busy) == 0
	})
	if lead <= 0 {
		return
	}
	r4LogOwedWakes(t, s, label, held)
	serving, err := s.servingSince()
	if err != nil {
		t.Fatalf("%s R4 window: %v", label, err)
	}
	waited, err := identifierAwaitCompactions(lead, identifierRealDrainClock(t), func() (map[string]identifierCompactionDoc, error) {
		return s.compactionReading(context.Background(), serving, lead)
	})
	if err != nil {
		t.Fatalf("%s R4 window: %v", label, err)
	}
	if waited > 0 {
		t.Logf("r4-compaction-wait: role=%s case=%s label=%q lead=%s waited=%s", s.Role, t.Name(), label, lead, waited.Round(time.Millisecond))
	}
}

// r4OnePass drives exactly one pass of a leased loop whose lease its stack holds as it holds every
// idle duty's (holdIdleDuties), through the loop's own ticks: drive gives the lease back on the
// stack's lease connection, the loop's next tick takes it and runs the pass, and inPass, which the
// case calls from a stand-in that pass reads, queues the stack's take of the lease again before the
// stand-in answers, so the lease comes back to the stack as that pass gives it up and every later
// tick is skipped. A tick takes the lease with pg_try_advisory_lock and skips its pass while another
// session holds it (duty/exclusive.go:55 and :336 at W 6cece6d2, :54 and :335 at B d00d0711 and H),
// and a waiting pg_advisory_lock is granted as the holder gives the lock up, ahead of any later try.
type r4OnePass struct {
	stack *identifierRoleStack
	lease string
	armed chan struct{}
	once  sync.Once
	done  chan struct{}
	err   error
}

func newR4OnePass(s *identifierRoleStack, lease string) *r4OnePass {
	return &r4OnePass{stack: s, lease: lease, armed: make(chan struct{}), done: make(chan struct{})}
}

// inPass, called on a stand-in's goroutine inside the pass, takes the lease again once drive has
// given it back, on the stack's lease connection, whose take waits behind the pass's own hold, and
// returns once Postgres holds that take waiting on the lock or it was granted.
func (p *r4OnePass) inPass() {
	select {
	case <-p.armed:
	default:
		return
	}
	p.once.Do(func() {
		conn := p.stack.dutyLeaseConn
		go func() {
			defer close(p.done)
			// duty.Exclusive's two lock keys, as holdIdleDuties takes them.
			_, p.err = conn.Exec(context.Background(), `SELECT pg_advisory_lock($1, hashtext($2))`, int32(0x4C4F4F50), p.lease)
		}()
		ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
		defer cancel()
		// drive waits for this take under the same bound and fails the case where it does not
		// come, so a give-up here leaves that failure to it.
		_ = testwait.InHelper("r4OnePass.inPass", "the stack's take of the "+p.lease+" lease to wait on the pass's hold or be granted", func() bool {
			if ctx.Err() != nil {
				return true
			}
			var waiting bool
			err := p.stack.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1 and `+lockwaittest.WaitingOn("advisory")+`)`, int64(conn.PgConn().PID())).Scan(&waiting)
			select {
			case <-p.done:
				return true
			default:
			}
			return err == nil && waiting
		})
	})
}

// drive gives the stack's hold of the lease back and returns once a pass has reached the stand-in
// and the stack holds the lease again, failing the case where that does not happen within
// r4WindowSettleBound.
func (p *r4OnePass) drive(t *testing.T, label string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
	defer cancel()
	close(p.armed)
	var released bool
	if err := p.stack.dutyLeaseConn.QueryRow(ctx, `SELECT pg_advisory_unlock($1, hashtext($2))`, int32(0x4C4F4F50), p.lease).Scan(&released); err != nil || !released {
		t.Fatalf("%s: give the %s lease back: released=%t err=%v", label, p.lease, released, err)
	}
	select {
	case <-p.done:
		if p.err != nil {
			t.Fatalf("%s: take the %s lease again after its pass: %v", label, p.lease, p.err)
		}
	case <-ctx.Done():
		t.Fatalf("%s: no %s pass reached the stand-in and gave the lease back within %s", label, p.lease, r4WindowSettleBound)
	}
}

// r4AwaitCursors waits until each cursor worker that runs on the stack (snap, the window's first
// snapshot, holds its cursor) has passed every event committed by then (r4CursorsOwed); it answers
// whether it waited. Before a window opens, it keeps a pass an earlier write woke out of the
// window; after a request capture's request, it lets the capture's closing snapshot find each
// cursor at or past every event the window wrote, as the table guard requires
// (identifierCursorViolations). A worker that does not pass them within r4WindowSettleBound fails
// the case, named.
func r4AwaitCursors(t *testing.T, pool *pgxpool.Pool, label string, snap identifierEffectSnapshot) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
	defer cancel()
	var newest int64
	if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from public.events`).Scan(&newest); err != nil {
		t.Fatalf("%s: read the newest event: %v", label, err)
	}
	owed := r4CursorsOwed(snap, newest)
	if len(owed) == 0 {
		return false
	}
	r4PreparedPoll(t, label+": the cursor workers passing every event committed by then", r4WindowSettleBound, func() (string, bool) {
		var behind []string
		for _, cursor := range owed {
			ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
			var passed bool
			err := pool.QueryRow(ctx, "select "+cursor.passed("$1::bigint"), newest).Scan(&passed)
			cancel()
			if err != nil {
				t.Fatalf("%s: read where the %s cursor stands: %v", label, cursor.worker, err)
			}
			if !passed {
				behind = append(behind, cursor.worker)
			}
		}
		return strings.Join(behind, ", "), len(behind) == 0
	})
	return true
}

// r4CursorsOwed is each cursor worker that runs on the stack, by snap, whose cursor there stands
// before newest, the newest event: each one r4AwaitCursors waits for.
func r4CursorsOwed(snap identifierEffectSnapshot, newest int64) []r4CursorWorker {
	var owed []r4CursorWorker
	for _, cursor := range r4CursorWorkers {
		if position, runs := cursor.at(snap); runs && position < newest {
			owed = append(owed, cursor)
		}
	}
	return owed
}

// r4WindowSettleBound is how long a window's end waits for the request's own rows to settle, and
// how long each of the window's statements may run. The coverage counts loop folds its delta rows
// every 10 s (embedqueue.RunCounts).
const r4WindowSettleBound = r4PreparedWait

// end closes the window once every row the window wrote that a worker carries on has reached the
// state it settles in (r4SettleRules), save the effects the stack holds on purpose as the window
// ends (r4HoldEffects), whose held state is what is compared. It answers the window's delta: each
// table that holds a row the window inserted, updated or deleted, and no other, so a table one
// side's schema lacks is no difference unless a row of it changed, a partitioned table's rows under
// its root's name (captureSchemaRows), less each table whose rows its side alone answers for and
// whose judgment passed (identifierJudgeR4Window), a judgment that fails failing the case; and each
// partition the window created, dropped or moved, by its name (identifierPartitionChangesTable),
// which holds no row of its own. It also waits for each term-statistics refresh a related check the
// window wrote started on a project without totals as the window opened, while a poll finds it
// still owed (settleWaits); a check whose reason does not show whether it started one fails the
// case at once, named. A row that does not settle within r4WindowSettleBound of the end's start
// fails the case, named by its table, a digest of its key and its worker, a bound a poll that finds
// a refresh owed moves to identifierTermStatsBound; so does a new row still to settle once the bound
// has passed, so a stream of new rows each settled by its first reading cannot hold the window open
// (settleEnd). Where its checks started a refresh, the end logs on an "r4-term-stats-wait:" line
// the projects and the time from its start to its first poll that found no refresh owed, a poll
// that also waited for every other row. A refresh of a project of an earlier related check deferred
// on the database that wrote inside the window fails the case naming that check, as the window
// releases its hold (identifierDeferredTermsMark). Every row a
// window's comparison or single-build oracle (identifierOwnWriteProblems) reads passes through
// here. Where the window reads a stack's fronts, the delta also carries what they logged
// (endFronts) and the stack's build (identifierRequestEffectDelta.BuildCommit). The window releases
// the hold it took right after its closing snapshot, and logs its span (logWindowSpan). A document
// compaction that wrote in the window (identifierCompactionLandings) fails the case, named, and so
// does a pass of a sweep no window may start inside (identifierWindowSweeps) that started in it
// from its readying (identifierSweepsStartedIn): the held lease keeps the compaction sweep's out
// (identifierIdleDuties), and the day's interval the maintenance sweep's (identifierQuietBackground).
func (w *identifierR4Window) end(t *testing.T) *identifierRequestEffectDelta {
	t.Helper()
	after, delta, refreshes, refreshHeld := w.settleEnd(t, time.Now(), r4WindowSettleBound, t.Fatalf)
	role := ""
	if w.serving != nil {
		role = w.serving.Role
	}
	if len(refreshes) > 0 {
		t.Logf("r4-term-stats-wait: role=%s case=%s label=%q projects=%v held=%s", role, t.Name(), w.label, refreshes, refreshHeld.Round(time.Millisecond))
	}
	identifierReleaseSweepHold(t, w.hold)
	database := w.pool.Config().ConnString()
	processes := w.processLogs(t, after)
	closed := time.Now()
	if !w.readyAt.IsZero() {
		w.serving.logWindowSpan(t, identifierWindowSpan{label: w.label, span: after.At.Sub(w.readyAt), bound: w.bound})
	}
	read := func() identifierAccessSpan {
		return identifierAccessSpanOf(identifierDatabaseKey(database), w.presentedAt, -1, w.linesAt)
	}
	violations, drop, changes, signIns := identifierJudgeR4Window(database, w.before, after, w.images, processes, read, closed, w.caseTables)
	_, launched := identifierWindowProcesses(processes, identifierTimeWindow{Start: w.before.At, End: closed})
	delta.SignInRefreshes, delta.Launched = signIns, len(launched)
	if w.serving != nil {
		delta.DispatchPIDs = w.serving.dispatchPIDs()
	}
	for _, violation := range violations {
		t.Errorf("%s R4 window: %s", w.label, violation)
	}
	for _, landing := range identifierCompactionLandings(w.before.DocRows, after.DocRows) {
		t.Errorf("%s R4 window: a document compaction landed in the window: %s", w.label, landing.Line)
	}
	opened := w.before.At
	if !w.readyAt.IsZero() {
		opened = w.readyAt
	}
	for _, sweep := range identifierSweepsStartedIn(identifierSweepPassesOn(database), identifierTimeWindow{Start: opened, End: closed}) {
		t.Errorf("%s R4 window: %s", w.label, sweep)
	}
	for _, table := range drop {
		delete(delta.Tables, table)
	}
	keyed := func(snap identifierEffectSnapshot, table string) map[string]map[string]any {
		return identifierRowsByColumn(identifierSnapshotRowsOf(snap, table), identifierImageKeyColumn[table])
	}
	own := identifierOwnRowsOf(keyed(w.before, "server_processes"), keyed(after, "server_processes"), keyed(w.before, "duty_holds"), w.before.At)
	identifierDropRelayRenewals(delta, keyed(w.before, "duty_holds"), keyed(after, "duty_holds"), own, identifierTimeWindow{Start: w.before.At, End: closed})
	if len(changes) > 0 {
		delta.Tables[identifierProcessChangesTable] = identifierProcessChangeRows(changes)
	}
	if w.stack != nil {
		w.endFronts(t, delta)
		delta.BuildCommit, delta.BuiltCommit = w.stack.Health.Commit, w.stack.Input.DispatchCommit
	}
	delta.SourceTimes = r4WindowSourceTimes(delta, after)
	return delta
}

// settleEnd polls w's end, which began at began, until it owes nothing (settleWaits), and answers
// the snapshot it closes on, the window's delta, the projects whose refresh the window's related
// checks started, and the time from began to the first poll that found none of those still owed. A
// related check the window wrote whose record leaves it unclear fails the case through fail, named,
// and settleEnd then answers that poll's snapshot and delta. A row still to settle once bound has
// passed from began fails the case, named, a deadline a poll that finds a refresh owed moves to
// identifierTermStatsBound from began.
func (w *identifierR4Window) settleEnd(t *testing.T, began time.Time, bound time.Duration, fail func(string, ...any)) (identifierEffectSnapshot, *identifierRequestEffectDelta, []string, time.Duration) {
	t.Helper()
	deadline := began.Add(bound)
	var refreshHeld time.Duration
	owing := false
	for {
		after := w.snapshot(t)
		delta, err := r4WindowDelta(w.before, after)
		if err != nil {
			t.Fatalf("%s R4 window delta: %v", w.label, err)
		}
		waits, refreshes, owed, err := w.settleWaits(t, delta, after, began, &deadline)
		if err != nil {
			fail("%s R4 window: %v", w.label, err)
			return after, delta, nil, 0
		}
		if owing && !owed {
			refreshHeld = time.Since(began)
		}
		owing = owed
		if len(waits) == 0 {
			return after, delta, refreshes, refreshHeld
		}
		if !time.Now().Before(deadline) {
			names := make([]string, 0, len(waits))
			for _, wait := range waits {
				names = append(names, wait.name)
			}
			t.Fatalf("%s R4 window: rows still to settle %s after the window's end began: %s", w.label, deadline.Sub(began), strings.Join(names, ", "))
		}
		r4PreparedPoll(t, w.label+" R4 window's own rows settling", time.Until(deadline), func() (string, bool) {
			var unsettled []string
			for _, wait := range waits {
				if !wait.settled(t, w.pool) {
					unsettled = append(unsettled, wait.name)
				}
			}
			return strings.Join(unsettled, ", "), len(unsettled) == 0
		})
	}
}

// r4WindowDelta is the delta of a window's two snapshots (captureSchemaRows): each table a row of
// which the window inserted, updated or deleted, and no other, and each partition the window
// created, dropped or moved (identifierPartitionChangeTables).
func r4WindowDelta(before, after identifierEffectSnapshot) (*identifierRequestEffectDelta, error) {
	delta, err := identifierRequestEffectsDelta(before, after)
	if err != nil {
		return nil, err
	}
	for table, rows := range delta.Tables {
		if len(rows) == 0 {
			delete(delta.Tables, table)
		}
	}
	maps.Copy(delta.Tables, identifierPartitionChangeTables(identifierPartitionChanges(before, after)))
	return delta, nil
}

// r4WindowSourceTimes is, by source (identifierRequestEffectDelta.SourceTimes), the time each
// search item the window wrote copies into written_at (store/search_items.go searchItemSources) as
// after, the window's last snapshot, holds it: an issue's created_at, the created_at of a
// document's search row, and a message's edited_at or, never edited, its created_at; and the
// created_at of the message each message delivery row the window wrote names, which the attempt's
// delivery frame carries (api/message_delivery.go finishPendingMessageDelivery). An issue is named
// by its key, a document by its issue or project and its slug, and a message by its id.
func r4WindowSourceTimes(delta *identifierRequestEffectDelta, after identifierEffectSnapshot) map[string]time.Time {
	column := func(table string, key map[string]any, name string) json.RawMessage {
		encoded, err := json.Marshal(key)
		if err != nil {
			return nil
		}
		return after.Rows[table].Rows[string(encoded)][name]
	}
	text := func(raw json.RawMessage) string {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	out := map[string]time.Time{}
	keep := func(source string, raw json.RawMessage) {
		if at, err := time.Parse(time.RFC3339Nano, text(raw)); err == nil {
			out[source] = at
		}
	}
	for _, row := range delta.Tables["search_items"] {
		item, _ := row.Columns["after"].(map[string]any)
		id, _ := item["id"].(string)
		switch item["kind"] {
		case "issue":
			keep("issues.created_at[key="+id+"]", column("issues", map[string]any{"key": id}, "created_at"))
		case "document":
			artifact := map[string]any{"id": id}
			owner := "project=" + text(column("artifacts", artifact, "project_key"))
			if issue := text(column("artifacts", artifact, "issue_key")); issue != "" {
				owner = "issue=" + issue
			}
			keep("document_search.created_at["+owner+",slug="+text(column("artifacts", artifact, "slug"))+"]", column("document_search", map[string]any{"artifact_id": id}, "created_at"))
		case "message":
			message := map[string]any{"id": id}
			copied := "created_at"
			if text(column("messages", message, "edited_at")) != "" {
				copied = "edited_at"
			}
			keep("messages."+copied+"[id="+id+"]", column("messages", message, copied))
		}
	}
	for _, row := range delta.Tables["message_deliveries"] {
		attempt, _ := row.Columns["after"].(map[string]any)
		if id, _ := attempt["message_id"].(string); id != "" {
			keep("messages.created_at[id="+id+"]", column("messages", map[string]any{"id": id}, "created_at"))
		}
	}
	return out
}

// r4ProcessLogBound is how long a window's end waits for the processes its stack stopped or
// launched to log each registry row and hold they wrote, which each logs right after the write.
const r4ProcessLogBound = 10 * time.Second

// processLogs answers each process the stack launched on the window's database, named from its
// own log (identifierLaunchedProcesses), once their logs name every registry row and hold a
// process started or ended in the window (identifierProcessLogsOwed); at r4ProcessLogBound it
// answers them as they stand, and the window's judgment names what stayed unexplained.
func (w *identifierR4Window) processLogs(t *testing.T, after identifierEffectSnapshot) []identifierStackProcess {
	t.Helper()
	database := w.pool.Config().ConnString()
	rows := func(snap identifierEffectSnapshot) map[string]map[string]map[string]any {
		out := map[string]map[string]map[string]any{}
		for _, table := range []string{"server_processes", "duty_holds"} {
			out[table] = identifierRowsByColumn(identifierSnapshotRowsOf(snap, table), identifierImageKeyColumn[table])
		}
		return out
	}
	before, now := rows(w.before), rows(after)
	deadline := time.Now().Add(r4ProcessLogBound)
	var processes []identifierStackProcess
	testwait.Until(t, w.label+": the logs of the processes the stack launched to name each registry row and hold they wrote, or "+r4ProcessLogBound.String()+" to pass", func() ([]string, bool) {
		processes = identifierLaunchedProcesses(database)
		owed := identifierProcessLogsOwed(before, now, processes, identifierTimeWindow{Start: w.before.At, End: time.Now()})
		return owed, len(owed) == 0 || !time.Now().Before(deadline)
	})
	return processes
}

func (w *identifierR4Window) snapshot(t *testing.T) identifierEffectSnapshot {
	t.Helper()
	identifierInventoryPhase(t, "snapshot")
	ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
	defer cancel()
	snap, err := captureSchemaRows(ctx, w.pool)
	if err != nil {
		t.Fatalf("%s R4 window snapshot: %v", w.label, err)
	}
	return snap
}

// endFronts puts on delta what the stack's fronts logged inside the window, read once the wakes the
// request owes the listener have settled (settleListenerWakes), as the core's capture reads them. A
// listener_ready report the listener logged inside the window, which it publishes on its own
// schedule and no request causes, leaves the delta's effects unexamined, as it leaves the core's;
// a window that reaches the next App rate reading of a process serving its stack fails the case, as
// a role stack's request that reaches it does (sendBuiltWitnessed).
func (w *identifierR4Window) endFronts(t *testing.T, delta *identifierRequestEffectDelta) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
	defer cancel()
	if err := w.stack.settleListenerWakes(ctx); err != nil {
		t.Fatalf("%s R4 window: %v", w.label, err)
	}
	effects := &identifierEffectConfig{TokenKeys: r4WindowTokenKeys(t, w.stack.Rig), S3Secret: idRefS3Secret, ConcurrentCalls: []identifierConcurrentCalls{identifierStartReadingApart}}
	if err := r4WindowFronts(delta, w.fronts, w.readFronts(t, ctx), w.stack.effectEndpoints(), effects); err != nil {
		t.Fatalf("%s R4 window calls: %v", w.label, err)
	}
	if err := identifierListenerReadyInWindow(w.stack.Role, w.readyReports, w.stack.listenerReadyReports()); err != nil {
		delta.Failure = identifierFailedEffects("listener-ready-in-window", err).Failure
	}
	if !w.readyRead.IsZero() {
		r4RecordReadyExposure(t, w.stack, w.label, time.Since(w.readyRead))
	}
	if r4WindowReachesRateReading(w.appStarted, w.stack.githubWindowStart, time.Now()) {
		t.Errorf("%s R4 window: a process of its stack ran %s with a GitHub App by its end, past the App's next rate reading", w.label, githubrate.Interval)
	}
}

// r4WindowReachesRateReading is whether a window reaches the App's next rate reading, which takes no
// lease and no setting stops (runRateReading), githubrate.Interval after a process's start. opened
// is when the process serving the stack as the window opened started with a GitHub App
// (githubWindowStart), current when the one serving it at end did, later where a restart inside
// the window stopped the first just before it, and end when the window ends. A zero start is a
// process with no App.
func r4WindowReachesRateReading(opened, current, end time.Time) bool {
	due := func(started, by time.Time) bool {
		return !started.IsZero() && !by.Before(started.Add(githubrate.Interval))
	}
	return due(opened, current) || due(current, end)
}

// readFronts reads what the stack's fronts have recorded as the core's capture reads them
// (readEffectFronts with its calls): their counters, their call logs, each call whole as the first
// reading of it converted it (r4KeepWindowLogs), and the notification stream, whose messages the
// snapshot reads on ctx. It reads no table: the window's rows are its own snapshots'.
func (w *identifierR4Window) readFronts(t *testing.T, ctx context.Context) identifierEffectSnapshot {
	t.Helper()
	identifierInventoryPhase(t, "snapshot")
	snap := identifierEffectSnapshot{Probes: map[string]int64{}}
	if err := readEffectFronts(identifierAgentRelayCaseContext(ctx, t), &snap, w.stack.Probes, true); err != nil {
		t.Fatalf("%s R4 window calls: %v", w.label, err)
	}
	snap.Calls = r4KeepWindowLogs(w.stack.Probes, snap.Calls)
	snap.At = time.Now()
	return snap
}

// r4WindowFronts puts on delta, a window's changed rows, what a stack's fronts recorded between two
// readings of them, before and after (readFronts): each counter's delta, each call log the stack
// has a front for and the notification stream's new messages, each mint its GitHub front logged an
// answer to by after's reading (identifierRequestEffectDelta.Minted), the host each front answers on
// (endpoints), how the stack signs what it sends (effects), and the window's end at after's
// reading. A log the stack has no front for stays out of Calls, so a comparison names it not
// collected rather than reading it as an observed empty log.
func r4WindowFronts(delta *identifierRequestEffectDelta, before, after identifierEffectSnapshot, endpoints map[string]string, effects *identifierEffectConfig) error {
	fronts, err := identifierRequestEffectsDelta(before, after)
	if err != nil {
		return err
	}
	delta.Probes, delta.Calls, delta.StreamHead, delta.Minted = fronts.Probes, fronts.Calls, fronts.StreamHead, fronts.Minted
	delta.Endpoints, delta.EffectConfig = endpoints, effects
	delta.Window.End = after.At
	return nil
}

// r4WindowRoute names on delta, the window of one request of method and path whose stack's fronts
// it read, the calls that request makes at once (identifierRouteConcurrentCalls), which its
// comparison then compares as the core's comparison of the same request does, beside the start
// reading of a process the window launched (identifierStartReadingApart). It answers delta.
func r4WindowRoute(delta *identifierRequestEffectDelta, method, path string) *identifierRequestEffectDelta {
	if delta.EffectConfig != nil {
		delta.EffectConfig.ConcurrentCalls = append(identifierRouteConcurrentCalls(method, path), identifierStartReadingApart)
	}
	return delta
}

// r4WindowStacks is, by the pool a window opens on, the stack whose fronts the window reads
// (registerR4WindowStack). A database no stack is registered on gets windows of its rows alone, as
// the API host's, which has no front, does.
var (
	r4WindowStacksMu sync.Mutex
	r4WindowStacks   = map[*pgxpool.Pool]*identifierRoleStack{}
)

// registerR4WindowStack makes s, whose Pool and Probes are set, the stack of every window opened on
// s.Pool until t ends.
func registerR4WindowStack(t testing.TB, s *identifierRoleStack) {
	pool, probes := s.Pool, s.Probes
	r4WindowStacksMu.Lock()
	r4WindowStacks[pool] = s
	r4WindowStacksMu.Unlock()
	t.Cleanup(func() {
		r4WindowStacksMu.Lock()
		if r4WindowStacks[pool] == s {
			delete(r4WindowStacks, pool)
		}
		r4WindowStacksMu.Unlock()
		r4WindowLogsMu.Lock()
		defer r4WindowLogsMu.Unlock()
		for key := range r4WindowLogs {
			if key.front == any(probes) || key.front == any(probes.ListenerProxy) || key.front == any(probes.BlobProxy) || key.front == any(probes.BrokerFront) {
				delete(r4WindowLogs, key)
			}
		}
	})
}

// r4WindowStackOf is the stack registered on pool while the run compares effects
// (idRefEffectCapture), since a front keeps a call's request only then; nil otherwise.
func r4WindowStackOf(pool *pgxpool.Pool) *identifierRoleStack {
	if !idRefEffectCapture.Load() {
		return nil
	}
	r4WindowStacksMu.Lock()
	defer r4WindowStacksMu.Unlock()
	return r4WindowStacks[pool]
}

// r4WindowLogs keeps, by front and log, each call as the first reading of it converted it: that
// reading (captureIdentifierProbeCalls) lets the call's captured request go, so without the kept
// copy a window opened inside another, whose opening reads the front, would leave the outer
// window's calls before it without their requests.
var (
	r4WindowLogsMu sync.Mutex
	r4WindowLogs   = map[r4WindowLogKey][]map[string]any{}
)

// r4WindowLogKey names one call log of one front: the proxy or broker front that logs it, or the
// probes that hold any other log.
type r4WindowLogKey struct {
	front any
	log   string
}

func r4WindowLogKeyOf(probes *identifierExternalProbes, log string) r4WindowLogKey {
	switch {
	case log == "listener" && probes.ListenerProxy != nil:
		return r4WindowLogKey{probes.ListenerProxy, log}
	case log == "blob" && probes.BlobProxy != nil:
		return r4WindowLogKey{probes.BlobProxy, log}
	case (log == "broker" || log == "broker-introspection") && probes.BrokerFront != nil:
		return r4WindowLogKey{probes.BrokerFront, log}
	}
	return r4WindowLogKey{probes, log}
}

// r4KeepWindowLogs answers calls, a reading of probes' logs, with each call an earlier reading
// converted as that reading converted it.
func r4KeepWindowLogs(probes *identifierExternalProbes, calls map[string][]map[string]any) map[string][]map[string]any {
	r4WindowLogsMu.Lock()
	defer r4WindowLogsMu.Unlock()
	out := make(map[string][]map[string]any, len(calls))
	for name, log := range calls {
		key := r4WindowLogKeyOf(probes, name)
		kept := r4WindowLogs[key]
		if len(kept) > len(log) {
			out[name] = log
			continue
		}
		kept = append(kept, log[len(kept):]...)
		r4WindowLogs[key] = kept
		out[name] = slices.Clone(kept)
	}
	return out
}

// r4AwaitListenerReady waits, before a window opens on s, for the listener_ready report s's
// listener owes within lead (identifierListenerReadyOwed, idRefListenerReadyInterval after the last
// it logged), so the report, which the listener publishes on its own schedule, lands before the
// window rather than inside it. The report's line is what it waits for, and one not logged 15 s
// past its due time fails the case, named. A lead of 0, a settle's inside an open window, waits for
// none. A listener that has logged no report, or none whose time reads, gives no due time; a report
// inside the window then leaves the window's effects unexamined (endFronts). It answers when it
// last read the next report's due time, from which the window's count of reports measures how
// long the window lay open to one (r4RecordReadyExposure), and the zero time where it read none.
func r4AwaitListenerReady(t *testing.T, s *identifierRoleStack, label string, lead time.Duration) time.Time {
	t.Helper()
	if !s.runsListener() {
		return time.Time{}
	}
	return r4AwaitListenerReport(t, label, lead, s.Listener.Output.String)
}

// r4AwaitListenerReport is r4AwaitListenerReady over the listener log that read reads whole.
func r4AwaitListenerReport(t *testing.T, label string, lead time.Duration, read func() string) time.Time {
	t.Helper()
	if lead <= 0 {
		return time.Time{}
	}
	count, at := latestListenerReadyLog(read())
	readAt := time.Now()
	if count == 0 {
		return readAt
	}
	due, owed := identifierListenerReadyOwed(at, readAt, lead)
	if !owed {
		return readAt
	}
	r4PreparedPoll(t, label+" listener_ready report due before the R4 window", max(due, 0)+15*time.Second, func() (string, bool) {
		logged, _ := latestListenerReadyLog(read())
		return fmt.Sprintf("listener_ready reports=%d", logged), logged > count
	})
	return time.Now()
}

// identifierMeasuredReadyLead is the lead of the settle that readies a window bounded at bound,
// outside another window (nested), on a stack whose previous window lay open to its listener's
// reports for measured, zero for a stack with no window yet: bound plus identifierReadyLeadMargin
// (identifierSettleReadyLead), or measured plus that margin where that is longer. An R4 window
// counts the reports logged inside it only at its end, after its closing snapshot (endFronts),
// which takes longer the more rows its database holds, so a report due past its bound can still
// land inside it. A settle inside another window has no lead.
func identifierMeasuredReadyLead(nested bool, bound, measured time.Duration) time.Duration {
	lead := identifierSettleReadyLead(nested, bound)
	if lead > 0 && measured+identifierReadyLeadMargin > lead {
		return measured + identifierReadyLeadMargin
	}
	return lead
}

// r4ListenerReadyLead is the lead with which the settle that readies s's R4 window labelled label,
// bounded at bound, waits out s's next listener_ready report (identifierMeasuredReadyLead over s's
// own previous window, r4RecordReadyExposure). It logs the lead on a line prefixed
// "listener-ready-lead:", beside bound plus the margin, the measured time and the window it was
// measured on, empty where s has had none.
func r4ListenerReadyLead(t testing.TB, s *identifierRoleStack, label string, nested bool, bound time.Duration) time.Duration {
	s.listenerReadyMu.Lock()
	measured, source := s.readyExposure, s.readyExposureWindow
	s.listenerReadyMu.Unlock()
	lead := identifierMeasuredReadyLead(nested, bound, measured)
	t.Logf("listener-ready-lead: role=%s case=%s label=%q lead=%s bound_margin=%s measured=%s source=%q",
		s.Role, t.Name(), label, lead.Round(time.Millisecond), identifierSettleReadyLead(nested, bound), measured.Round(time.Millisecond), source)
	return lead
}

// r4RecordReadyExposure keeps took, how long s's R4 window labelled label lay open to its
// listener's reports, from its settle's last reading of the next one's due time to its count of
// them, as the time s's next window's lead reads (r4ListenerReadyLead), and logs it on a line
// prefixed "listener-ready-exposure:".
func r4RecordReadyExposure(t testing.TB, s *identifierRoleStack, label string, took time.Duration) {
	s.listenerReadyMu.Lock()
	s.readyExposure, s.readyExposureWindow = took, label
	s.listenerReadyMu.Unlock()
	t.Logf("listener-ready-exposure: role=%s case=%s label=%q took=%s", s.Role, t.Name(), label, took.Round(time.Millisecond))
}

// r4OwedWakesPending is each agent wake s's listener owes for work done before now, and each
// decision it owes that may store one: every send since the stack started that the listener itself
// answered (r4ListenerAnsweredSends) and that owes its target's agent wake (identifierSendOwesWake)
// with no acknowledged publish of it, counted by target as awaitOwedWakes counts them
// (identifierWakesUnacked), and each message the listener's durable has yet to decide
// (r4ListenerCopiesPending), which names the wakes of the copies Dispatch's outbox stored on a
// session's agent subject under dispatch-<event id>, which no send names. A stack whose probes
// leave the durable unset for quiesce is read for the durable its running listener command names.
// It is empty once nothing is owed, and answers the agent copies whose wakes it names.
func r4OwedWakesPending(ctx context.Context, s *identifierRoleStack) (string, []r4AgentCopy, error) {
	var pending []string
	var held []r4AgentCopy
	if s.runsListener() && s.Probes != nil && s.Probes.NATSJetStream != nil {
		durable := s.Probes.ListenerDurable
		if durable == "" {
			if s.Listener.Process == nil || s.Listener.Cmd == nil {
				return "", nil, fmt.Errorf("%s runs a listener with no command to name its durable", s.Role)
			}
			var err error
			if durable, err = r4ListenerDurableFor(s.Listener.Cmd.Env); err != nil {
				return "", nil, fmt.Errorf("%s: %w", s.Role, err)
			}
		}
		copies, owed, err := r4ListenerCopiesPending(ctx, s.Probes.NATSJetStream, durable)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", s.Role, err)
		}
		if copies != "" {
			pending = append(pending, copies)
		}
		held = owed
	}
	if s.wakesObserved() {
		sends, _ := s.Probes.ListenerProxy.Sends(0)
		sends = r4ListenerAnsweredSends(s.Probes.ListenerProxy, sends)
		wakes, _ := s.Probes.ListenerNATS.WakePublishes(0)
		owed := map[string]int{}
		for _, send := range sends {
			if send.Target == "" {
				continue
			}
			owes, err := identifierSendOwesWake(send.Status, send.Answer)
			if err != nil {
				return "", nil, fmt.Errorf("%s: %w", s.Role, err)
			}
			if owes {
				owed[send.Target]++
			}
		}
		for _, target := range slices.Sorted(maps.Keys(owed)) {
			missing := identifierWakesUnacked(map[string]int{target: owed[target]}, wakes)
			if missing == 0 {
				continue
			}
			shown := target
			if r4PreparedHoldsLoneCR(target) {
				shown = r4PreparedShape(target)
			}
			pending = append(pending, fmt.Sprintf("the listener's sends to session %s owe %d agent wakes (legion.wake.agent.<session>.<send dedupe key>), %d with no acknowledged publish", shown, owed[target], missing))
		}
	}
	return strings.Join(pending, "; "), held, nil
}

// r4InPlaceSends is, by the proxy in front of a stack's listener (identifierListenerProxy), each
// send a case's intercept answered in the listener's place (r4AnswersInPlace). That proxy records
// every send whose answer comes back through it, but such a send never reaches the listener, and a
// listener reports a session's agent wake only from its own send route, off its own answer
// (reportAgentWake, cmd/listener/api.go:1188 at W 6cece6d2, :724 at B d00d0711, :725 at H), so
// no build owes a wake for it.
var (
	r4InPlaceSendsMu sync.Mutex
	r4InPlaceSends   = map[*identifierListenerProxy][]identifierListenerSend{}
)

// r4AnswersInPlace is intercept, an intercept of the fault proxy between s's Dispatch and its
// listener, keeping each send it answers itself in r4InPlaceSends until t ends. A send is kept
// before its answer leaves, so a reading of the proxy's sends that holds the answer finds it kept.
// The answer leaves as intercept wrote it.
func r4AnswersInPlace(t testing.TB, s *identifierRoleStack, intercept func(http.ResponseWriter, *http.Request) bool) func(http.ResponseWriter, *http.Request) bool {
	proxy := s.Probes.ListenerProxy
	t.Cleanup(func() {
		r4InPlaceSendsMu.Lock()
		defer r4InPlaceSendsMu.Unlock()
		delete(r4InPlaceSends, proxy)
	})
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			return intercept(w, r)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		answer := httptest.NewRecorder()
		if !intercept(answer, r) {
			return false
		}
		var in struct {
			TargetSession string `json:"target_session"`
		}
		_ = json.Unmarshal(body, &in)
		r4InPlaceSendsMu.Lock()
		r4InPlaceSends[proxy] = append(r4InPlaceSends[proxy], identifierListenerSend{Target: in.TargetSession, Status: answer.Code, Answer: answer.Body.Bytes()})
		r4InPlaceSendsMu.Unlock()
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
		return true
	}
}

// r4ListenerAnsweredSends is sends, a reading of proxy's sends, without each one a case's intercept
// answered in the listener's place (r4InPlaceSends), one kept send taking out one read send of the
// same target, status and answer. The kept sends are read after sends, and each is kept before the
// proxy records it, so every send of the reading that an intercept answered is taken out.
func r4ListenerAnsweredSends(proxy *identifierListenerProxy, sends []identifierListenerSend) []identifierListenerSend {
	r4InPlaceSendsMu.Lock()
	inPlace := slices.Clone(r4InPlaceSends[proxy])
	r4InPlaceSendsMu.Unlock()
	answered := make([]identifierListenerSend, 0, len(sends))
	for _, send := range sends {
		i := slices.IndexFunc(inPlace, func(kept identifierListenerSend) bool {
			return kept.Target == send.Target && kept.Status == send.Status && bytes.Equal(kept.Answer, send.Answer)
		})
		if i < 0 {
			answered = append(answered, send)
			continue
		}
		inPlace = slices.Delete(inPlace, i, i+1)
	}
	return answered
}

// TestR4OwedWakesLeaveOutSendsAnsweredInPlace holds the agent wakes a stack's listener owes
// (r4OwedWakesPending) to the sends that listener answered, behind a fault proxy whose intercept
// answers a session's first send itself, as listener-reason's resumed attempt does: that in-place
// no-live-session 404 owes no wake, while the listener's own no-live-session 404 to the session's
// next send owes one, so a wait for it fails at its bound naming the session and counting that one
// wake alone, and the reading is empty once the stream acknowledges the wake.
func TestR4OwedWakesLeaveOutSendsAnsweredInPlace(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TargetSession string `json:"target_session"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": contracts.NoLiveSession + " " + in.TargetSession, "state": "gone"})
	}))
	t.Cleanup(listener.Close)
	fault := r4NativeNewFaultProxy(t, listener.URL)
	wakes := newIdentifierNATSProxy(t, natsURL)
	s := &identifierRoleStack{Role: "R4INPLACE", Listener: &nativeListenerProcess{}, Probes: &identifierExternalProbes{
		ListenerProxy: startIdentifierListenerProxy(t, fault.URL()),
		ListenerNATS:  wakes,
	}}
	const session = "r4-in-place-session"
	var sends atomic.Int64
	fault.SetIntercept(r4AnswersInPlace(t, s, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" || sends.Add(1) > 1 {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": contracts.NoLiveSession + " RESUMAA\rRESUMBB"})
		return true
	}))
	client := &http.Client{Timeout: 10 * time.Second}
	send := func() {
		t.Helper()
		resp, err := client.Post(s.Probes.ListenerProxy.URL()+"/v1/messages/send", "application/json", strings.NewReader(`{"target_session":"`+session+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusNotFound {
			t.Fatalf("send through the proxies: status=%d err=%v", resp.StatusCode, err)
		}
	}
	owed := func() string {
		t.Helper()
		pending, _, err := r4OwedWakesPending(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		return pending
	}
	send()
	if pending := owed(); pending != "" {
		t.Fatalf("the send the intercept answered in the listener's place reads %q, want no wake owed", pending)
	}
	send()
	const bound = 500 * time.Millisecond
	var pending string
	if identifierAwait(bound, func() bool { pending = owed(); return pending == "" }) {
		t.Fatal("the wake the listener's own answer owes was waited out with no wake published")
	}
	want := "the listener's sends to session " + session + " owe 1 agent wakes (legion.wake.agent.<session>.<send dedupe key>), 1 with no acknowledged publish"
	if pending != want {
		t.Fatalf("waited %s; the reading is %q, want %q", bound, pending, want)
	}
	t.Logf("must-fail control, the listener's own no-live-session answer with no wake published: waited %s; last reading: %s", bound, pending)
	nc, err := natsgo.Connect(wakes.URL())
	if err != nil {
		t.Fatalf("connect through the NATS proxy: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	report, err := json.Marshal(map[string]string{"kind": identifierAgentWakeKind, "session": session})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]string{"payload": string(report)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(bus.LegionWakeTopic, envelope, natsgo.MsgId("legion.wake.agent."+session+".r4-in-place")); err != nil {
		t.Fatalf("store the wake: %v", err)
	}
	if !identifierAwait(10*time.Second, func() bool { pending = owed(); return pending == "" }) {
		t.Fatalf("with the wake acknowledged the reading is %q, want nothing owed", pending)
	}
}

// r4ListenerConsumerHold is the file of the listener build that holds a copy left to a session's
// own consumer for consumerCopyHold and then reports the session's wake where the consumer did not
// take it, which W's build has none of.
const r4ListenerConsumerHold = "packages/envoy/cmd/listener/consumer_hold.go"

// r4OwedWakeLogged is each stack and case whose listener build holds no copies that the owed-wake
// line has said so for, so each says it once.
var r4OwedWakeLogged sync.Map

// r4ListenerNoHoldBuilds is, by source directory and tree id, whether a verified build has no
// consumer copy hold; a tree id names immutable source.
var r4ListenerNoHoldBuilds sync.Map

// r4LogOwedWakes logs, for list v3's held-copy wake entry, each agent wake the settle before a
// window on s saw owed (held, by stream sequence) and then waited for: its key and the seconds
// from the copy's store to the wake's, both on the stream's clock, or that the copy was decided
// with no wake. Where s's listener build has no consumer copy hold (r4ListenerConsumerHold, read
// from the build's verified source), it says once per case that nothing held is owed there.
func r4LogOwedWakes(t *testing.T, s *identifierRoleStack, label string, held map[uint64]r4AgentCopy) {
	t.Helper()
	if r4ListenerHoldsNoCopies(s) {
		if _, logged := r4OwedWakeLogged.LoadOrStore(s.Role+"\x00"+t.Name(), true); !logged {
			t.Logf("owed-wake: role=%s case=%s listener holds no copies (its build has no %s), so no held-copy wake is owed", s.Role, t.Name(), r4ListenerConsumerHold)
		}
		return
	}
	if len(held) == 0 || s.Probes == nil || s.Probes.NATSJetStream == nil {
		return
	}
	keys := map[string]bool{}
	from := uint64(0)
	for seq, c := range held {
		if c.key != "" {
			keys[c.key] = true
		}
		if from == 0 || seq < from {
			from = seq
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
	defer cancel()
	stored, err := r4StoredWakes(ctx, s.Probes.NATSJetStream, from, keys)
	if err != nil {
		t.Fatalf("%s R4 window: read the owed wakes it waited for: %v", label, err)
	}
	for _, seq := range slices.Sorted(maps.Keys(held)) {
		c := held[seq]
		after := "none (decided with no wake)"
		if at, ok := stored[c.key]; ok && c.key != "" {
			after = fmt.Sprintf("%.1fs", at.Sub(c.at).Seconds())
		}
		t.Logf("owed-wake: role=%s case=%s label=%q key=%s after=%s", s.Role, t.Name(), label, c.shown, after)
	}
}

// r4ListenerHoldsNoCopies is whether s's build, read from its verified source tree, has no
// consumer copy hold (r4ListenerConsumerHold); false where its source cannot be read.
func r4ListenerHoldsNoCopies(s *identifierRoleStack) bool {
	tree := s.Input.SourceTree
	if tree.Dir == "" {
		return false
	}
	key := tree.Dir + "\x00" + tree.TreeID
	if noHold, ok := r4ListenerNoHoldBuilds.Load(key); ok {
		return noHold.(bool)
	}
	if tree.verify() != nil {
		return false
	}
	_, err := tree.readFile(r4ListenerConsumerHold)
	noHold := errors.Is(err, fs.ErrNotExist)
	actual, _ := r4ListenerNoHoldBuilds.LoadOrStore(key, noHold)
	return actual.(bool)
}

// identifierDurableBusy reports whether a settle waits on the listener's durable, which holds
// pending messages undelivered and ackPending unacknowledged, of which held are copies the listener
// holds for their sessions' own consumers (r4ListenerCopiesPending). A settle inside a window passes
// held as their count and waits for every other message alone: a held copy's decision, and the wake
// it stores, comes consumerCopyHold after the copy (cmd/listener/consumer_hold.go), so a wait for it
// could only bring that wake into the window, and the capture waits for it after its closing
// snapshot instead (identifierWakeGap). Every other settle passes 0.
func identifierDurableBusy(pending, ackPending uint64, held int) bool {
	return pending+ackPending > uint64(max(held, 0))
}

// identifierWakeGap is what a stack stored between the end of a compared span and the end of its
// wait for the wakes the span's held copies owe: a capture's gap after its closing snapshot, or the
// slice a broadcast case leaves out of its probe span. It holds the stream messages the gap stored,
// the keys of the wakes the wait named, the wake key of each agent copy the span sent
// (identifierCopyWakeKeys), which a wake of the gap may name, and the probes, compared rows and
// calls the gap moved, where it read them.
type identifierWakeGap struct {
	published []*natsgo.RawStreamMsg
	named     []string
	copies    map[string]bool
	probes    map[string]int64
	rows      map[string][]r4TableRow
	calls     map[string][]map[string]any
}

// identifierWakeGapProblems names each thing a gap holds beyond the wakes of its span's held copies:
// a stored message that is no wake on the shared wake subject of a copy the span sent, a second wake
// of one copy, a wake the wait named that the gap did not store, a probe other than the stream head
// that moved, a stream head that moved by other than the gap's messages, a compared row the gap
// wrote, and a call of the gap that is no publish of one of its wakes.
func identifierWakeGapProblems(g identifierWakeGap) []string {
	var out []string
	stored := map[string]int{}
	for _, msg := range g.published {
		id := msg.Header.Get(natsgo.MsgIdHdr)
		switch {
		case msg.Subject != bus.LegionWakeTopic || !g.copies[id]:
			out = append(out, fmt.Sprintf("the gap stored sequence %d on %s, which is no wake of a copy its span sent", msg.Sequence, msg.Subject))
		case stored[id] > 0:
			out = append(out, fmt.Sprintf("the gap stored the wake %s twice", identifierRedactedKey(id)))
		}
		stored[id]++
	}
	for _, key := range g.named {
		if stored[key] == 0 {
			out = append(out, fmt.Sprintf("the owed wake %s did not come in the gap", identifierRedactedKey(key)))
		}
	}
	for _, probe := range slices.Sorted(maps.Keys(g.probes)) {
		want := int64(0)
		if probe == "nats_stream_head" {
			want = int64(len(g.published))
		}
		if g.probes[probe] != want {
			out = append(out, fmt.Sprintf("probe %s moved by %d in the gap, want %d", probe, g.probes[probe], want))
		}
	}
	for _, table := range slices.Sorted(maps.Keys(g.rows)) {
		if n := len(g.rows[table]); n > 0 {
			out = append(out, fmt.Sprintf("table %s: the gap wrote %d rows", table, n))
		}
	}
	for _, log := range slices.Sorted(maps.Keys(g.calls)) {
		for i, call := range g.calls[log] {
			msgID, _ := wtobFxHeader(call, "Nats-Msg-Id")
			if log != "nats" || len(msgID) != 1 || stored[msgID[0]] == 0 {
				out = append(out, fmt.Sprintf("effect:%s-calls[%d]: the gap made a call that is no publish of one of its wakes", log, i))
			}
		}
	}
	return out
}

// identifierStreamMessages is each message the notification stream holds after sequence from, up
// to sequence to.
func identifierStreamMessages(ctx context.Context, js natsgo.JetStreamContext, from, to uint64) ([]*natsgo.RawStreamMsg, error) {
	var out []*natsgo.RawStreamMsg
	for seq := from + 1; seq <= to; seq++ {
		msg, err := js.GetMsg(bus.Stream, seq, natsgo.Context(ctx))
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read stream message %d: %w", seq, err)
		}
		out = append(out, msg)
	}
	return out, nil
}

// identifierCopyWakeKeys is the wake key of each agent copy among msgs: the key under which a
// listener that held the copy for its session's own consumer stores the session's wake,
// legion.wake.agent.<session>.<the copy's dedupe key> (agentWakeID, cmd/listener/wake.go).
func identifierCopyWakeKeys(msgs []*natsgo.RawStreamMsg) map[string]bool {
	out := map[string]bool{}
	for _, msg := range msgs {
		rest, agent := strings.CutPrefix(msg.Subject, contracts.AgentTopicPrefix)
		var item contracts.Envelope
		if agent && json.Unmarshal(msg.Data, &item) == nil && item.DedupeKey != "" {
			out["legion.wake.agent."+rest[strings.LastIndex(rest, ".")+1:]+"."+item.DedupeKey] = true
		}
	}
	return out
}

// identifierHeldWakeCalls is msgs as a delta's call log holds them: each message's subject, headers
// and data, in the order the stream stored them. A gap's position on the stream is no value of the
// request, so no sequence is kept.
func identifierHeldWakeCalls(msgs []*natsgo.RawStreamMsg) []map[string]any {
	out := make([]map[string]any, 0, len(msgs))
	for _, msg := range msgs {
		out = append(out, map[string]any{"subject": msg.Subject, "headers": identifierEffectHeaders(msg.Header), "data": identifierEffectPayload(msg.Data)})
	}
	return out
}

// awaitHeldWakes waits, for at most bound, until s's listener owes no wake (r4OwedWakesPending),
// and answers, by stream sequence, the held copies whose wakes its first reading named.
func (s *identifierRoleStack) awaitHeldWakes(ctx context.Context, bound time.Duration) (map[uint64]r4AgentCopy, error) {
	held := map[uint64]r4AgentCopy{}
	first := true
	var pending string
	if !identifierAwait(bound, func() bool {
		reading, copies, err := r4OwedWakesPending(ctx, s)
		if err != nil {
			pending = err.Error()
			return false
		}
		if first {
			for _, c := range copies {
				held[c.seq] = c
			}
			first = false
		}
		pending = reading
		return reading == ""
	}) {
		return nil, fmt.Errorf("%s: the wakes its listener owes for the copies it holds did not come within %s: %s", s.Role, bound, pending)
	}
	return held, nil
}

// identifierHeldWakeKeys is the wake key of each held copy, those that carry one.
func identifierHeldWakeKeys(held map[uint64]r4AgentCopy) []string {
	var out []string
	for _, seq := range slices.Sorted(maps.Keys(held)) {
		if key := held[seq].key; key != "" {
			out = append(out, key)
		}
	}
	return out
}

// r4AwaitHeldWakeSlice waits, between two spans of a case on s whose probes are compared, for the
// wakes s's listener owes for copies it holds (awaitHeldWakes), under the suggestion outcome sweep's
// hold, so no such wake lands in either span, and holds the slice to them
// (identifierWakeGapProblems), the stack's own renewals to their own rule (r4SliceRows), failing t
// naming whatever else it holds. spanHead is the stream head at the span's start, after which the
// copies a wake may name were sent. It answers the probes the slice moved, which the span's counts
// leave out.
func r4AwaitHeldWakeSlice(t *testing.T, s *identifierRoleStack, label string, spanHead int64) map[string]int64 {
	t.Helper()
	if s.Probes == nil || s.Probes.NATSJetStream == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*r4WindowSettleBound)
	defer cancel()
	hold, err := identifierTakeSweepHold(t, s.DatabaseURL, label)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	defer identifierReleaseSweepHold(t, hold)
	probes := captureR4Probes(t, s.Probes)
	rows, err := captureSchemaRows(ctx, s.Pool)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	held, err := s.awaitHeldWakes(ctx, r4WindowSettleBound)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	r4LogOwedWakes(t, s, label, held)
	afterProbes := captureR4Probes(t, s.Probes)
	afterRows, err := captureSchemaRows(ctx, s.Pool)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	closed := time.Now()
	delta, err := r4WindowDelta(rows, afterRows)
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	js := s.Probes.NATSJetStream
	published, err := identifierStreamMessages(ctx, js, uint64(max(probes["nats_stream_head"], 0)), uint64(max(afterProbes["nats_stream_head"], 0)))
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	sent, err := identifierStreamMessages(ctx, js, uint64(max(spanHead, 0)), uint64(max(probes["nats_stream_head"], 0)))
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	rowsJudged, renewals := r4SliceRows(rows, afterRows, closed, delta.Tables, identifierLaunchedProcesses(s.Pool.Config().ConnString()))
	gap := identifierWakeGap{published: published, named: identifierHeldWakeKeys(held), copies: identifierCopyWakeKeys(sent),
		probes: r4ProbeDelta(probes, afterProbes), rows: rowsJudged}
	for _, problem := range append(identifierWakeGapProblems(gap), renewals...) {
		t.Errorf("%s: held-copy wake slice: %s", label, problem)
	}
	return gap.probes
}

// r4SliceRows is the rows a slice between the snapshots before and after wrote that its gap is held
// to, and each write to the tables of the stack's own renewals (identifierOwnRowTables) that is no
// renewal of its own. Its processes renew their duty holds, record their leased passes and stamp
// their registry rows on schedules of their own, in a slice as in any span, so those tables leave
// the rows and are judged as a window judges them (identifierOwnRowChanges, under the processes
// the stack launched): only a renewal of the stack's own holds, passes and registry rows passes,
// and any other insert, delete, column change or holder is named. The slice ends at closed, once
// the after snapshot is read, as an R4 window ends: a renewal that snapshot shows may have stamped
// its now() after the snapshot began (after.At).
func r4SliceRows(before, after identifierEffectSnapshot, closed time.Time, tables map[string][]r4TableRow, processes []identifierStackProcess) (map[string][]r4TableRow, []string) {
	keyed := func(snap identifierEffectSnapshot, table string) map[string]map[string]any {
		return identifierRowsByColumn(identifierSnapshotRowsOf(snap, table), identifierImageKeyColumn[table])
	}
	window := identifierTimeWindow{Start: before.At, End: closed}
	own := identifierOwnRowsOf(keyed(before, "server_processes"), keyed(after, "server_processes"), keyed(before, "duty_holds"), before.At)
	identifierStackOwn(&own, processes, keyed(after, "server_processes"), window)
	var violations []string
	for _, table := range slices.Sorted(maps.Keys(identifierOwnRowTables)) {
		violations = append(violations, identifierOwnRowChanges(table, keyed(before, table), keyed(after, table), own, window)...)
	}
	out := map[string][]r4TableRow{}
	for table, rows := range tables {
		if !identifierOwnRowTables[table] {
			out[table] = rows
		}
	}
	return out, violations
}

// r4SpanProbes is the probes a span moved from before to after, less each slice left out of it.
func r4SpanProbes(before, after map[string]int64, left ...map[string]int64) map[string]int64 {
	out := r4ProbeDelta(before, after)
	for _, slice := range left {
		for probe, moved := range slice {
			out[probe] -= moved
		}
	}
	return out
}

// r4OpeningFact is background work a case waited for before the windows on one database
// (r4RequireAtWindows).
type r4OpeningFact struct {
	what    string
	pending func(ctx context.Context) (string, error)
}

// r4OpeningFacts is, by the pool a window opens on, each fact a case waited for before its windows
// there (r4RequireAtWindows).
var (
	r4OpeningFactsMu sync.Mutex
	r4OpeningFacts   = map[*pgxpool.Pool][]*r4OpeningFact{}
)

// r4RequireAtWindows holds every window opened on pool, from now until release or t's end, to
// pending, read right before its opening snapshot: a window that opens while what names stays
// owed fails, named, rather than catching that work inside it.
func r4RequireAtWindows(t testing.TB, pool *pgxpool.Pool, what string, pending func(ctx context.Context) (string, error)) (release func()) {
	fact := &r4OpeningFact{what: what, pending: pending}
	r4OpeningFactsMu.Lock()
	r4OpeningFacts[pool] = append(r4OpeningFacts[pool], fact)
	r4OpeningFactsMu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			r4OpeningFactsMu.Lock()
			defer r4OpeningFactsMu.Unlock()
			r4OpeningFacts[pool] = slices.DeleteFunc(r4OpeningFacts[pool], func(each *r4OpeningFact) bool { return each == fact })
			if len(r4OpeningFacts[pool]) == 0 {
				delete(r4OpeningFacts, pool)
			}
		})
	}
	t.Cleanup(release)
	return release
}

// r4RequireOpeningFacts reads once more, right before a window's opening snapshot, what the window
// waited for: the agent wakes owed on owes, the stack its settle readied outside another window
// (r4OwedWakesPending), whether the sign-in confirmation of the person owes signed in as lapses
// within the window's bound (identifierSignInLapseInWindow), and each fact a case waited for before
// its windows on pool (r4RequireAtWindows). Work still owed fails t, named.
func r4RequireOpeningFacts(t *testing.T, label string, pool *pgxpool.Pool, owes *identifierRoleStack, bound time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
	defer cancel()
	if owes != nil {
		pending, _, err := r4OwedWakesPending(ctx, owes)
		if err != nil {
			t.Fatalf("%s R4 window: %v", label, err)
		}
		if pending != "" {
			t.Fatalf("%s R4 window opens while agent wakes are owed: %s", label, pending)
		}
		if owes.Creds.PersonCookie != nil {
			lapse, err := owes.signInConfirmationLapse(ctx)
			if err != nil {
				t.Fatalf("%s R4 window: %v", label, err)
			}
			if err := identifierSignInLapseInWindow(owes.Role, lapse, bound); err != nil {
				t.Fatalf("%s R4 window opens while %v", label, err)
			}
		}
	}
	r4OpeningFactsMu.Lock()
	facts := slices.Clone(r4OpeningFacts[pool])
	r4OpeningFactsMu.Unlock()
	for _, fact := range facts {
		pending, err := fact.pending(ctx)
		if err != nil {
			t.Fatalf("%s R4 window: read %s: %v", label, fact.what, err)
		}
		if pending != "" {
			t.Fatalf("%s R4 window opens before %s: %s", label, fact.what, pending)
		}
	}
}

// r4WindowKeys are, by rig, the keys that verify what a stack of the rig signs, as the core's
// comparisons take them (identifierRefusalsHarness.signingKeys): the GitHub App's key, which signs
// each App JWT under the App's client ID, and the sign-in issuer's key set, which signs the listener
// account token.
var (
	r4WindowKeysMu sync.Mutex
	r4WindowKeys   = map[*identifierSharedRig]map[string]*rsa.PublicKey{}
)

// r4WindowTokenKeys is rig's keys (r4WindowKeys). Where the issuer's key set cannot be read, the
// tokens it signs stay unverified, so a comparison records each that differs.
func r4WindowTokenKeys(t *testing.T, rig *identifierSharedRig) map[string]*rsa.PublicKey {
	t.Helper()
	r4WindowKeysMu.Lock()
	defer r4WindowKeysMu.Unlock()
	if keys, ok := r4WindowKeys[rig]; ok {
		return keys
	}
	keys := map[string]*rsa.PublicKey{}
	if rig.githubKey != nil {
		keys[identifierTokenKeyName(idRefGitHubAppClientID, "")] = &rig.githubKey.PublicKey
	}
	if err := readIssuerKeys(rig.issuerURL, keys); err != nil {
		t.Logf("R4 window: signed credentials stay unverified: %v", err)
		return keys
	}
	r4WindowKeys[rig] = keys
	return keys
}

// r4Held names the asynchronous request effects a case holds on purpose on a stack, which a
// window's end then does not wait for.
type r4Held uint8

const (
	// r4HeldPublication: the outbox does not publish (no NATS for the process).
	r4HeldPublication r4Held = 1 << iota
	// r4HeldDeliveries: the listener's answers are shaped, cut or absent, so attempts stay as the
	// case left them.
	r4HeldDeliveries
)

var (
	r4HoldsMu sync.Mutex
	r4Holds   = map[*pgxpool.Pool]map[r4Held]int{}
)

// r4HoldEffects records that the case holds held on the stack whose database is at pool, until
// release.
func r4HoldEffects(pool *pgxpool.Pool, held r4Held) (release func()) {
	r4HoldsMu.Lock()
	defer r4HoldsMu.Unlock()
	if r4Holds[pool] == nil {
		r4Holds[pool] = map[r4Held]int{}
	}
	r4Holds[pool][held]++
	var once sync.Once
	return func() {
		once.Do(func() {
			r4HoldsMu.Lock()
			defer r4HoldsMu.Unlock()
			r4Holds[pool][held]--
		})
	}
}

func r4HeldOf(pool *pgxpool.Pool) r4Held {
	r4HoldsMu.Lock()
	defer r4HoldsMu.Unlock()
	var held r4Held
	for kind, count := range r4Holds[pool] {
		if count > 0 {
			held |= kind
		}
	}
	return held
}

// r4SettleRule is how a row a worker carries on settles: unsettled reads the row as the window
// left it, beside the rest of the window's last snapshot (after), and settled is the SQL condition,
// on that row as it stands, of its settled state; a row the worker deletes as it settles it (gone)
// settles once it is gone. A rule of the keyword spec vector pass (specLeft) takes both from the
// left predicate of the build serving the window's database (r4SpecVectorOwes,
// r4SpecVectorSettledSQL). worker names the worker in a wait's name.
type r4SettleRule struct {
	worker    string
	held      r4Held
	unsettled func(row map[string]any, after identifierEffectSnapshot) bool
	settled   string
	gone      bool
	specLeft  bool
}

// r4SettleRules are the request effects a worker carries on after the request answers, by the
// table of the row that starts it: the outbox's publication of an event, each cursor worker
// passing the event (r4CursorWorkers), a delivery attempt's end, the search queue's indexing, the
// coverage counts' fold, a document's settlement while its timer may be armed
// (r4SettlementArmed), the check states settler's settle of a mark due (r4CheckStateMarkDue), the
// keyword spec vector pass's mark of each issue version a keyword row replaced
// (r4SpecVectorOwes), and the kept backlink counts' worker deleting each mark and pending row as it
// counts, and counting each ask a window added (r4AskUncounted). The window's end reads the
// term-statistics refresh a related check started by the shared rule (identifierTermStatsOwed).
// A pending event is not in flight, but one backing off to a later attempt is: it retries and can
// land in a later window, and the poll of a window's end is that window's only exit. The core's
// settle leaves a backed-off event out, so that a case that makes one does not hang the settle
// (quiesceResult).
var r4SettleRules = map[string][]r4SettleRule{
	"events": {
		{worker: "outbox", held: r4HeldPublication, settled: "published_at is not null or (payload->>'pending') is not distinct from 'true'",
			unsettled: func(row map[string]any, _ identifierEffectSnapshot) bool {
				published, has := row["published_at"]
				payload, _ := row["payload"].(map[string]any)
				return has && published == nil && payload["pending"] != true
			}},
		{worker: r4KeywordFillCursor.worker, unsettled: r4KeywordFillCursor.owes, settled: r4KeywordFillCursor.passed("events.id")},
		{worker: r4LegionFactsCursor.worker, unsettled: r4LegionFactsCursor.owes, settled: r4LegionFactsCursor.passed("events.id")},
	},
	"message_deliveries":     {{worker: "delivery", held: r4HeldDeliveries, settled: "state <> 'pending'", unsettled: r4DeliveryPending}},
	"comment_deliveries":     {{worker: "delivery", held: r4HeldDeliveries, settled: "state <> 'pending'", unsettled: r4DeliveryPending}},
	"search_items_queue":     {{worker: "search index", gone: true}},
	"search_coverage_deltas": {{worker: "coverage counts", gone: true}},
	"search_text_versions":   {{worker: "keyword spec vector pass", specLeft: true}},
	"doc_settlements_pending": {{worker: "document settlement", unsettled: r4SettlementArmed,
		settled: fmt.Sprintf("marked_at <= now() - interval '%d seconds'", int(r4SettlementArmedFor/time.Second))}},
	"check_states_owed": {{worker: "check states settler", unsettled: r4CheckStateMarkDue, settled: "due_at > now()"}},
	"backlink_marks":    {{worker: "kept backlink counts", gone: true}},
	"backlink_pending":  {{worker: "kept backlink counts", gone: true}},
	"asks": {{worker: "kept backlink counts", unsettled: r4AskUncounted,
		settled: "exists (select from public.backlink_counts c where c.target_kind = 'ask' and c.target_id = asks.id::text)"}},
}

// r4AskUncounted is whether an ask's row, on a database whose window read backlink_counts (B's and
// H's; W has none), has no count there yet: the kept backlink counts' worker counts each ask after
// the commit that marked it (refs/kept_counts_worker.go at B).
func r4AskUncounted(row map[string]any, after identifierEffectSnapshot) bool {
	counts, kept := after.Rows["backlink_counts"]
	id, ok := identifierLeafText(row["id"])
	if !kept || !ok {
		return false
	}
	for _, count := range counts.Rows {
		var kind, target string
		if json.Unmarshal(count["target_kind"], &kind) == nil && json.Unmarshal(count["target_id"], &target) == nil && kind == "ask" && target == id {
			return false
		}
	}
	return true
}

func r4DeliveryPending(row map[string]any, _ identifierEffectSnapshot) bool {
	return row["state"] == "pending"
}

// identifierDeliveryOwedSQL holds for a pending delivery attempt, a comment_deliveries or
// message_deliveries row, that something running ends. On W that is one a sender holds, its claim
// written within the claim lease (comment_create.go:1164 and message_delivery.go:774 at W 6cece6d2
// open their attempts claimed, and a mention sender writes its claim again while the send waits on
// its lane), or one a write opened with no claim within the lease, which its worker has yet to claim
// (messages.go:681 and broadcasts.go:564 at W); any other pending attempt, free of a claim past the
// lease, is W's delivery sweep's alone (owedMessageAttempt, delivery_sweep.go:118 at W). B d00d0711
// and H open every attempt claimed (messages.go:477-479, broadcasts.go:361-362,
// message_delivery.go:526-528 and delivery_intents.go:65-66 at B; :478-480, :365-366, :527-529 and
// :65-66 at H), and their relay writes the attempt's claim again each time it takes the attempt's
// intent (intentClaimMirrorSQL, relay_intent.go:447-463); their delivery sweep settles only the
// owed attempts nothing can send any more (settleOwedDeliveries, delivery_sweep.go:46-60). The
// maintenance sweep runs the delivery sweep once a day on a comparing stack
// (identifierQuietBackground): no window owes it, and a window that sweep's pass starts inside
// fails by name (identifierSweepsStartedIn). The lease is read as each build reads it,
// model.DeliveryClaimLapseInterval, the same expression at W (model.go:3220), B and H (:3532): the
// setting dispatch.delivery_claim_lapse where a session carries it, which no connection of the
// harness or of a stack's process does, else DeliveryClaimLapse, a minute at each (:3208 at W,
// :3520 at B and H).
var identifierDeliveryOwedSQL = `state = 'pending' and (claimed_at > now() - ` + model.DeliveryClaimLapseInterval +
	` or (claimed_at is null and created_at > now() - ` + model.DeliveryClaimLapseInterval + `))`

// identifierOwedDeliveriesQuery counts the attempts of table, comment_deliveries or
// message_deliveries, that something running ends (identifierDeliveryOwedSQL), less, on a database
// with delivery_intents (intents), each whose intent waits for a later try
// (identifierIntentWaitsSQL).
func identifierOwedDeliveriesQuery(table string, intents bool) string {
	query := `select count(*) from ` + pgx.Identifier{"public", table}.Sanitize() + ` d where ` + identifierDeliveryOwedSQL
	if intents {
		query += ` and not ` + identifierIntentWaitsSQL(table, "d")
	}
	return query
}

// identifierIntentWaitsSQL holds for the attempt of table, comment_deliveries or
// message_deliveries, that ref names whose delivery intent is pending with its next try after now.
// B's relay dates that try when a try fails (recordIntentRetry, api/relay_intent.go:420-434 at B
// d00d0711) and renews the attempt's claim while the intent waits (intentClaimMirrorSQL, :447-463),
// so nothing ends the attempt before that time and no settle may wait for it; the renewals a later
// window catches are judged there (identifierRelayRenewals).
func identifierIntentWaitsSQL(table, ref string) string {
	match := map[string]string{
		"comment_deliveries": `i.post_kind = 'comment' and i.post_id = %[1]s.comment_id and i.target = %[1]s.target and i.attempt = %[1]s.attempt`,
		"message_deliveries": `i.post_kind in ('message', 'broadcast') and i.post_id = %[1]s.message_id and i.attempt = %[1]s.attempt`,
	}[table]
	return `exists (select from public.delivery_intents i where ` + fmt.Sprintf(match, ref) + ` and i.state = 'pending' and i.next_attempt_at > now())`
}

// r4NativeAttemptIdleSQL is the expression, over a message attempt named d, that holds where no
// send of it is under way: the attempt unclaimed, as a build that waits for a role holder leaves
// it, or, where pool's database has delivery_intents, claimed by B's relay while its intent waits
// for a later try (identifierIntentWaitsSQL).
func r4NativeAttemptIdleSQL(t *testing.T, pool r4FactReader) string {
	t.Helper()
	var intents bool
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass('public.delivery_intents') IS NOT NULL`).Scan(&intents); err != nil {
		t.Fatalf("read whether the database has delivery_intents: %v", err)
	}
	if !intents {
		return "d.claimed_at IS NULL"
	}
	return "(d.claimed_at IS NULL OR " + identifierIntentWaitsSQL("message_deliveries", "d") + ")"
}

// TestIdentifierWaitingIntentStatementsReadTheHeadsSchema runs, on a database of the head's schema,
// each statement that leaves out an attempt whose intent waits (identifierIntentWaitsSQL): the
// quiesce's count of owed attempts, a settle wait's read of one attempt and the R4 claim waits'
// read, each against an attempt row whose intent waits, one whose intent's try is due, and none.
// The quiesce counts only the attempt whose try is due, the settle reads only the waiting one as
// settled, and the claim waits read only the waiting one as idle.
func TestIdentifierWaitingIntentStatementsReadTheHeadsSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	const waiting, due = "0195d1a0-3242-7000-8000-00000000a901", "0195d1a0-3242-7000-8000-00000000a902"
	seed(`insert into messages (id, target, body, author) values ($1, 'session:s1', 'b', '{"kind":"system","id":"t"}'), ($2, 'session:s1', 'b', '{"kind":"system","id":"t"}')`, waiting, due)
	seed(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at) values ($1, 1, 'aside', 's1', 'pending', now()), ($2, 1, 'aside', 's1', 'pending', now())`, waiting, due)
	seed(`insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, next_attempt_at)
		values ('message', $1, 'session:s1', 1, 's1', 'direct', 'aside', 'k1', now() + interval '1 hour'),
		       ('message', $2, 'session:s1', 1, 's1', 'direct', 'aside', 'k2', now() - interval '1 second')`, waiting, due)
	var owed int
	if err := database.Pool.QueryRow(ctx, identifierOwedDeliveriesQuery("message_deliveries", true)).Scan(&owed); err != nil || owed != 1 {
		t.Errorf("the quiesce must count the attempt whose try is due and not the waiting one: %d, %v", owed, err)
	}
	for id, want := range map[string]bool{waiting: true, due: false} {
		var settled, idle bool
		if err := database.Pool.QueryRow(ctx, `select coalesce((select (state <> 'pending') or `+identifierIntentWaitsSQL("message_deliveries", "message_deliveries")+
			` from public.message_deliveries where message_id::text = $1 and attempt::text = '1'), true)`, id).Scan(&settled); err != nil || settled != want {
			t.Errorf("attempt %s: settled=%v, %v; want %v", id, settled, err, want)
		}
		if err := database.Pool.QueryRow(ctx, `SELECT `+r4NativeAttemptIdleSQL(t, database.Pool)+` FROM message_deliveries d WHERE d.message_id = $1 AND d.attempt = 1`, id).Scan(&idle); err != nil || idle != want {
			t.Errorf("attempt %s: idle=%v, %v; want %v", id, idle, err, want)
		}
	}
}

// identifierPendingDeliveriesBusy is the busy reason of a database that holds delivery attempts
// something running ends (identifierOwedDeliveriesQuery), where the case does not hold them on
// purpose (r4HeldDeliveries): an earlier write's attempt whose end, and the comment watermark it
// moves (comment_side_table_watermark, 20261213074229_comment_list_marks.up.sql:106-125 at B
// ccd91893), would land in the next window.
func identifierPendingDeliveriesBusy(held r4Held, pending int) (string, bool) {
	if held&r4HeldDeliveries != 0 || pending == 0 {
		return "", false
	}
	return fmt.Sprintf("delivery attempts something running still ends: %d", pending), true
}

// r4RelatedChecksOf is each related_checks row of delta as the window left it: its project, its
// reason, "" for none, and whether it recorded the terms a pick answered.
func r4RelatedChecksOf(delta *identifierRequestEffectDelta) []identifierRelatedCheck {
	var checks []identifierRelatedCheck
	for _, row := range delta.Tables["related_checks"] {
		image, _ := row.Columns["after"].(map[string]any)
		if image == nil {
			continue
		}
		project, _ := identifierLeafText(image["project_key"])
		reason, _ := image["reason"].(string)
		terms, _ := image["terms"].([]any)
		checks = append(checks, identifierRelatedCheck{project: project, reason: reason, picked: len(terms) > 0})
	}
	return checks
}

// termStatsWait is the wait of w's end for the term-statistics refreshes of owed, each from w's
// opening (identifierTermStatsWaiting), read against the log of the stack serving w's database.
func (w *identifierR4Window) termStatsWait(owed []string) r4SettleWait {
	checks := identifierChecksSince(owed, w.before.At)
	return r4SettleWait{name: "term-statistics refreshes of projects " + strings.Join(owed, ", ") + " (related checks)", read: func(ctx context.Context) (bool, error) {
		var failed string
		if w.serving != nil {
			failed, _ = w.serving.servingLines(identifierTermStatsFailedLine)
		}
		_, waiting, err := identifierTermStatsWaiting(ctx, w.pool, failed, checks)
		return len(waiting) == 0, err
	}}
}

// openBefore reads w's before snapshot and then, as openCapture does for a request's window, the
// projects holding term statistics (openTermStats), from which its end reads the refreshes its
// related checks owe.
func (w *identifierR4Window) openBefore(t *testing.T) {
	t.Helper()
	w.before = w.snapshot(t)
	if err := w.openTermStats(context.Background()); err != nil {
		t.Fatalf("%s R4 window: %v", w.label, err)
	}
}

// openTermStats reads the projects holding term statistics (identifierReadTermTotals) into w.
func (w *identifierR4Window) openTermStats(ctx context.Context) error {
	totals, err := identifierReadTermTotals(ctx, w.pool)
	w.termTotals = totals
	return err
}

// settleWaits answers what w's end, which began at began, waits for on a poll that read delta from
// after: each row a worker has yet to carry on (r4UnsettledRows), and, while one is still owed, the
// wait for the term-statistics refreshes the window's related checks started (identifierTermStatsOwed
// over termTotals, none where the database keeps no term statistics; termStatsWait). A refresh is
// owed while after, which the window closes on once nothing is owed, holds no totals row of its
// project and the serving process has logged no failure of it since the window opened
// (identifierChecksWaiting), so the window never closes before the rows the refresh commits. It
// answers too the projects those checks started a refresh of and whether one is still owed, and
// moves deadline to began plus identifierTermStatsBound on a poll that finds one owed where that is
// later, as quiesceResult moves a closing settle's. The poll that reads none still owed settles
// those projects' deferred checks on the window's database (identifierDeferredSet.settle); a poll
// that finds one owed settles none. A check whose reason does not show whether it started a
// refresh is an error naming it.
func (w *identifierR4Window) settleWaits(t *testing.T, delta *identifierRequestEffectDelta, after identifierEffectSnapshot, began time.Time, deadline *time.Time) ([]r4SettleWait, []string, bool, error) {
	t.Helper()
	var specLeft func() (identifierSpecVectorLeft, error)
	if w.serving != nil {
		specLeft = func() (identifierSpecVectorLeft, error) { return identifierSpecVectorLeftOf(w.serving.Input) }
	}
	waits, err := r4UnsettledRows(delta, after, r4HeldOf(w.pool), specLeft)
	if err != nil {
		return nil, nil, false, err
	}
	if w.termTotals == nil {
		return waits, nil, false, nil
	}
	refreshes, err := identifierTermStatsOwed(w.termTotals, r4RelatedChecksOf(delta))
	if err != nil || len(refreshes) == 0 {
		return waits, nil, false, err
	}
	held := map[string]bool{}
	for _, row := range identifierSnapshotRowsOf(after, "search_term_totals") {
		if project, ok := identifierLeafText(row["project_key"]); ok {
			held[project] = true
		}
	}
	var failed string
	if w.serving != nil {
		failed, _ = w.serving.servingLines(identifierTermStatsFailedLine)
	}
	if len(identifierChecksWaiting(held, failed, identifierChecksSince(refreshes, w.before.At))) == 0 {
		set, err := identifierDeferredOn(w.pool.Config().ConnString())
		if err != nil {
			return waits, refreshes, false, err
		}
		set.settle(refreshes)
		return waits, refreshes, false, nil
	}
	if refreshDeadline := began.Add(identifierTermStatsBound); refreshDeadline.After(*deadline) {
		*deadline = refreshDeadline
	}
	return append(waits, w.termStatsWait(refreshes)), refreshes, true, nil
}

// r4SettlementArmedFor is how young a document's pending-settlement row is while a settle timer may
// still be armed for it, the bound the core's settle gives that row (quiesceResult): the timer
// fires after the settle delay (docs.DefaultSettle, 2 s) and its settlement deletes the row
// (docs' clearSettlementPending). A row no timer is armed for, the one a rebuild names its actor
// on (docs.recordLatestEditSource), stays past it, and the settlement-resumption lease the harness
// holds keeps any timer from waking for it inside the window.
const r4SettlementArmedFor = 5 * time.Second

// r4SettlementArmed is whether a pending-settlement row as the window left it is younger than
// r4SettlementArmedFor at after's time; a marked_at that is no time is waited for.
func r4SettlementArmed(row map[string]any, after identifierEffectSnapshot) bool {
	text, _ := identifierLeafText(row["marked_at"])
	marked, err := time.Parse(time.RFC3339Nano, text)
	return err != nil || after.At.Sub(marked) < r4SettlementArmedFor
}

// r4CheckStateMarkDue is whether a check state mark as the window left it was due at after's time:
// the check states settler deletes a mark due in the transaction that publishes its issue's states
// (identifierCheckStatesOwedBusy), so the window waits until it is gone. A mark due later, which a
// settle leaves to read a CI record again, is no worker's yet; a due_at that is no time is waited
// for.
func r4CheckStateMarkDue(row map[string]any, after identifierEffectSnapshot) bool {
	text, _ := identifierLeafText(row["due_at"])
	due, err := time.Parse(time.RFC3339Nano, text)
	return err != nil || !due.After(after.At)
}

// r4SpecVectorSettledSQL is the settled condition of a keyword row (r4SpecVectorOwes): no version
// of the row's issue is one the keyword spec vector pass of left's build owes a mark
// (identifierSpecVectorOwedSQL), and a row of another kind is settled. The wait reads it from the
// table unaliased (r4UnsettledRows), so search_text_versions inside the subquery, whose own read of
// the table is aliased k, names the waited row. It is never null, so the wait's coalesce reads no
// row settled that the pass still owes.
func r4SpecVectorSettledSQL(left identifierSpecVectorLeft) string {
	return `search_text_versions.kind <> 'issue' or not exists (select from search_text_versions k
	where k.id = search_text_versions.id and ` + identifierSpecVectorOwedSQL(left) + `)`
}

// r4SpecVectorOwes is whether, as after holds the keyword table, its marks and the spec versions,
// the keyword spec vector pass of left's build owes a mark to a version of the issue whose keyword
// row this is (identifierSpecVectorOwedSQL), as r4SpecVectorSettledSQL reads the tables as they
// stand. The row a window's write adds is its issue's newest version, and the version the pass owes
// is the one that row replaced, which the window's delta holds only where the pass narrows it, in
// the statement that writes its mark (textversions' sweepNarrowQuery); so the rule reads the issue's
// versions, not the row alone. A mark that lands after a window's closing snapshot falls outside
// every window. A spec version the build's pass leaves for a later sweep is owed nothing
// (identifierSpecVectorLeft.holds).
func r4SpecVectorOwes(row map[string]any, after identifierEffectSnapshot, left identifierSpecVectorLeft) bool {
	if kind, _ := identifierLeafText(row["kind"]); kind != "issue" {
		return false
	}
	issue, ok := identifierLeafText(row["id"])
	if !ok {
		return false
	}
	type version struct {
		seq              int64
		artifact, number string
		named            bool
	}
	var versions []version
	for _, k := range after.Rows["search_text_versions"].Rows {
		if kind, _ := r4SnapshotLeaf(k, "kind"); kind != "issue" {
			continue
		}
		if id, _ := r4SnapshotLeaf(k, "id"); id != issue {
			continue
		}
		text, _ := r4SnapshotLeaf(k, "event_seq")
		seq, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			continue
		}
		artifact, hasArtifact := r4SnapshotLeaf(k, "spec_artifact_id")
		number, hasNumber := r4SnapshotLeaf(k, "spec_version")
		versions = append(versions, version{seq: seq, artifact: artifact, number: number, named: hasArtifact && hasNumber})
	}
	marked := func(v version) bool {
		for _, mark := range after.Rows["search_text_versions_spec"].Rows {
			id, _ := r4SnapshotLeaf(mark, "id")
			seq, _ := r4SnapshotLeaf(mark, "event_seq")
			if id == issue && seq == strconv.FormatInt(v.seq, 10) {
				return true
			}
		}
		return false
	}
	leftFor := func(v version) bool {
		if !v.named {
			return false
		}
		for _, spec := range after.Rows["artifact_versions"].Rows {
			artifact, _ := r4SnapshotLeaf(spec, "artifact_id")
			number, _ := r4SnapshotLeaf(spec, "number")
			if artifact == v.artifact && number == v.number && left.holds(spec, after) {
				return true
			}
		}
		return false
	}
	for _, v := range versions {
		replaced := slices.ContainsFunc(versions, func(later version) bool { return later.seq > v.seq })
		if replaced && !marked(v) && !leftFor(v) {
			return true
		}
	}
	return false
}

// holds is whether spec, a snapshot's artifact_versions row, is a version l's build leaves for a
// later sweep: one with no vector that holds markdown or, where the build counts a form row's text
// form (Forms), whose artifact_version_forms row in after records one. It reads the same columns
// l.SQL reads.
func (l identifierSpecVectorLeft) holds(spec map[string]json.RawMessage, after identifierEffectSnapshot) bool {
	if !r4SnapshotNull(spec, "search") {
		return false
	}
	if !r4SnapshotNull(spec, "markdown") {
		return true
	}
	id, ok := r4SnapshotLeaf(spec, "id")
	if !l.Forms || !ok {
		return false
	}
	for _, form := range after.Rows["artifact_version_forms"].Rows {
		if version, _ := r4SnapshotLeaf(form, "version_id"); version == id && !r4SnapshotNull(form, "text_form") {
			return true
		}
	}
	return false
}

// r4SnapshotLeaf is the text of a scalar column of a snapshot row as identifierLeafText writes it,
// and false for a null, an absent column or a value that is no scalar.
func r4SnapshotLeaf(row map[string]json.RawMessage, column string) (string, bool) {
	raw, ok := row[column]
	if !ok {
		return "", false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return "", false
	}
	return identifierLeafText(value)
}

// r4SnapshotNull is whether a snapshot row holds null, or nothing, in column, read without decoding
// the value.
func r4SnapshotNull(row map[string]json.RawMessage, column string) bool {
	raw := bytes.TrimSpace(row[column])
	return len(raw) == 0 || string(raw) == "null"
}

// r4CursorWorker is a worker woken by each event's commit whose cursor, the row of table whose
// keyColumn is key, passes every event up to the log's safe horizon in turn, its position column
// naming the last event it passed.
type r4CursorWorker struct {
	worker, table, keyColumn, key, position string
}

// The keyword fill (textversions.Run, started at cmd/dispatch/startup_http.go:87 at W 6cece6d2, :216
// at B d00d0711 and H) is woken by each event's commit (its Config.Events) and moves the one row of
// search_text_versions_fill over every event up to the safe horizon (textversions/fill.go:362
// advanceCursorQuery, written at :556; the row is made at :658 and :700; at W, and :375, :560, :711
// and :753 at B and H). The Legion facts loop (legionfacts.Run, started at
// cmd/dispatch/startup_late_background.go:32 at W, :46 at B and H) is woken by the same commits
// (legionfacts/consumer.go:291 at W, :335 at B and H) and moves issue_facts_cursor's events row over
// every event up to the safe horizon (legionfacts/feeds.go readEventPage :271 at W, :280 at B and H;
// advanceCursors :948 at W, :982 at B and H).
var (
	r4KeywordFillCursor = r4CursorWorker{worker: "keyword fill", table: "search_text_versions_fill", keyColumn: "id", key: "1", position: "event_id"}
	r4LegionFactsCursor = r4CursorWorker{worker: "Legion facts", table: "issue_facts_cursor", keyColumn: "name", key: "events", position: "position"}
	r4CursorWorkers     = []r4CursorWorker{r4KeywordFillCursor, r4LegionFactsCursor}
)

// at is where the cursor stands in snap, and whether snap holds the cursor at all: a stack whose
// snapshot holds none runs no such worker. A snapshot that does not compare the cursor's table, as
// a request capture's, holds its row in the table guard's image (identifierSnapshotImage), keyed
// as the worker keys it. A position that is no number stands at -1, before every event, for the
// settled condition to read.
func (c r4CursorWorker) at(snap identifierEffectSnapshot) (int64, bool) {
	rows := identifierSnapshotRowsOf(snap, c.table)
	if _, compared := snap.Rows[c.table]; !compared {
		if image, err := identifierSnapshotImage(snap, c.table); err == nil {
			rows = image.Rows
		}
	}
	for _, row := range rows {
		if name, _ := identifierLeafText(row[c.keyColumn]); name != c.key {
			continue
		}
		text, _ := identifierLeafText(row[c.position])
		position, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return -1, true
		}
		return position, true
	}
	return 0, false
}

// owes is whether an event row stands past the cursor as after holds it: the worker has yet to
// pass it.
func (c r4CursorWorker) owes(row map[string]any, after identifierEffectSnapshot) bool {
	text, ok := identifierLeafText(row["id"])
	event, err := strconv.ParseInt(text, 10, 64)
	if !ok || err != nil {
		return false
	}
	position, runs := c.at(after)
	return runs && position < event
}

// passed is the SQL condition that the cursor stands at or past the event id the expression event
// names.
func (c r4CursorWorker) passed(event string) string {
	return fmt.Sprintf("exists (select from %s c where c.%s::text = '%s' and c.%s >= %s)",
		pgx.Identifier{"public", c.table}.Sanitize(), pgx.Identifier{c.keyColumn}.Sanitize(), c.key, pgx.Identifier{c.position}.Sanitize(), event)
}

// r4SettleWait is one thing a window's end waits for: a row, named by its table, a digest of its key
// and the worker that settles it, whose state query reads, or work read reads where read is not
// nil, such as a term-statistics refresh, which also ends on a log line (termStatsWait).
type r4SettleWait struct {
	name   string
	query  string
	values []any
	read   func(ctx context.Context) (bool, error)
}

func (wait r4SettleWait) settled(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
	defer cancel()
	var settled bool
	var err error
	if wait.read != nil {
		settled, err = wait.read(ctx)
	} else {
		err = pool.QueryRow(ctx, wait.query, wait.values...).Scan(&settled)
	}
	if err != nil {
		t.Fatalf("read whether %s settled: %v", wait.name, err)
	}
	return settled
}

// r4UnsettledRows is each row of delta, as after holds it, that a worker has yet to carry on, of
// an effect the stack does not hold. specLeft answers the keyword spec vector pass's left predicate
// of the build serving the window's database, which a spec vector rule reads (r4SettleRule.specLeft);
// a row such a rule must read where specLeft is nil, or answers an error, fails naming it.
func r4UnsettledRows(delta *identifierRequestEffectDelta, after identifierEffectSnapshot, held r4Held, specLeft func() (identifierSpecVectorLeft, error)) ([]r4SettleWait, error) {
	var waits []r4SettleWait
	for _, table := range slices.Sorted(maps.Keys(delta.Tables)) {
		pk := after.Rows[table].PrimaryKey
		if len(pk) == 0 {
			continue
		}
		for _, rule := range r4SettleRules[table] {
			if held&rule.held != 0 {
				continue
			}
			unsettled, settled := rule.unsettled, rule.settled
			if rule.specLeft {
				if specLeft == nil {
					return nil, fmt.Errorf("%s changed rows the %s may owe a mark, and no build serving the window's database names its predicate", table, rule.worker)
				}
				left, err := specLeft()
				if err != nil {
					return nil, fmt.Errorf("%s changed rows the %s may owe a mark: %w", table, rule.worker, err)
				}
				unsettled = func(row map[string]any, after identifierEffectSnapshot) bool {
					return r4SpecVectorOwes(row, after, left)
				}
				settled = r4SpecVectorSettledSQL(left)
			}
			if _, intents := after.Rows["delivery_intents"]; intents && rule.worker == "delivery" {
				settled = "(" + settled + ") or " + identifierIntentWaitsSQL(table, table)
			}
			for _, row := range delta.Tables[table] {
				image, _ := row.Columns["after"].(map[string]any)
				if image == nil || (!rule.gone && !unsettled(image, after)) {
					continue
				}
				var where []string
				var values []any
				for _, column := range pk {
					text, ok := identifierLeafText(image[column])
					if !ok {
						continue
					}
					values = append(values, text)
					where = append(where, fmt.Sprintf("%s::text = $%d", pgx.Identifier{column}.Sanitize(), len(values)))
				}
				from := pgx.Identifier{"public", table}.Sanitize() + " where " + strings.Join(where, " and ")
				query := "select not exists (select 1 from " + from + ")"
				if !rule.gone {
					query = "select coalesce((select " + settled + " from " + from + "), true)"
				}
				waits = append(waits, r4SettleWait{name: fmt.Sprintf("%s row #%s (%s)", table, sha256HexString(row.Key)[:12], rule.worker), query: query, values: values})
			}
		}
	}
	return waits, nil
}

// r4UnsettledRowsOf is r4UnsettledRows of a delta no spec vector rule reads, failing t on its error.
func r4UnsettledRowsOf(t testing.TB, delta *identifierRequestEffectDelta, after identifierEffectSnapshot, held r4Held) []r4SettleWait {
	t.Helper()
	waits, err := r4UnsettledRows(delta, after, held, nil)
	if err != nil {
		t.Fatal(err)
	}
	return waits
}

// r4ObserveWindow puts a window's delta on the observed answer name of obs, which the case's
// comparison then compares with the other side's, with the build of the stack the window read it
// on. A request whose case keeps no answer of its own gets an answer named window:<name> that
// holds the delta alone.
func r4ObserveWindow(obs *r4Observation, name string, delta *identifierRequestEffectDelta) {
	if obs.Answers == nil {
		obs.Answers = map[string]identifierObservedAnswer{}
	}
	answer, ok := obs.Answers[name]
	if !ok {
		name = "window:" + name
		answer = identifierObservedAnswer{Window: delta.Window}
	}
	answer.RequestEffects = delta
	if delta != nil && delta.BuildCommit != "" {
		answer.BuildCommit, answer.BuiltCommit = delta.BuildCommit, delta.BuiltCommit
	}
	obs.Answers[name] = answer
}

// captureSchemaRows is a row snapshot of every table of pool's schema public in two statements: the
// catalog's list of the tables with their primary keys (identifierGuardedTable), and one statement
// that reads every row of them with its xmin beside it (identifierSnapshotTable.XMin), each
// artifact_versions row also with its render stamp witness, as captureEffectTables reads it
// (identifierEffectSnapshot.RenderStamps), and each token row with the expiry its mint's default
// gives it (identifierEffectSnapshot.TokenLifetimeEnds). A partitioned table's rows are read through it, every
// partition's under the root's name and key. A third statement then reads the rows a document
// compaction writes with their xmin (readIdentifierDocRows), by which a window names one
// (identifierCompactionLandings), a fourth each decision keep's document and block
// (identifierReadDecisionBlocks), and then the partitions with their roots and bounds
// (readIdentifierPartitionBounds) and each project's meaning vector partition
// (readProjectPartitions), by which a window names each partition it created, dropped or moved
// (identifierPartitionChanges).
func captureSchemaRows(ctx context.Context, pool *pgxpool.Pool) (identifierEffectSnapshot, error) {
	snap := identifierEffectSnapshot{
		Tables: map[string]string{},
		Counts: map[string]int{},
		Probes: map[string]int64{},
		Rows:   map[string]identifierSnapshotTable{},
		At:     time.Now(),
	}
	xactStart, err := identifierReadXact(ctx, pool)
	if err != nil {
		return identifierEffectSnapshot{}, err
	}
	snap.XactStart = xactStart
	listed, err := pool.Query(ctx, `
		SELECT c.relname, coalesce((
			SELECT array_agg(a.attname::text ORDER BY array_position(i.indkey, a.attnum))
			FROM pg_index i JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
			WHERE i.indrelid = c.oid AND i.indisprimary), '{}'),
			c.relname = 'artifact_versions' AND EXISTS (
				SELECT 1 FROM pg_attribute a
				WHERE a.attrelid = c.oid AND a.attname = 'head_version' AND a.attnum > 0 AND NOT a.attisdropped),
			c.relname IN ('agent_tokens', 'agent_read_tokens') AND EXISTS (
				SELECT 1 FROM pg_attribute a
				WHERE a.attrelid = c.oid AND a.attname = 'expires_at' AND a.attnum > 0 AND NOT a.attisdropped)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND `+identifierGuardedTable+` ORDER BY c.relname`)
	if err != nil {
		return identifierEffectSnapshot{}, fmt.Errorf("list the tables of schema public: %w", err)
	}
	type table struct {
		name     string
		pk       []string
		stamped  bool
		lifetime bool
	}
	tables, err := pgx.CollectRows(listed, func(row pgx.CollectableRow) (table, error) {
		var tbl table
		err := row.Scan(&tbl.name, &tbl.pk, &tbl.stamped, &tbl.lifetime)
		return tbl, err
	})
	if err != nil {
		return identifierEffectSnapshot{}, fmt.Errorf("list the tables of schema public: %w", err)
	}
	if len(tables) == 0 {
		return snap, nil
	}
	var query strings.Builder
	for i, tbl := range tables {
		snap.Rows[tbl.name] = identifierSnapshotTable{PrimaryKey: tbl.pk, Rows: map[string]map[string]json.RawMessage{}, XMin: map[string]string{}}
		if i > 0 {
			query.WriteString("\nUNION ALL ")
		}
		stamp := "NULL::text"
		switch {
		case tbl.stamped:
			stamp = `(SELECT u.xmin::text FROM public.doc_updates u WHERE u.artifact_id = r.artifact_id AND u.version = r.head_version)`
		case tbl.lifetime:
			stamp = identifierTokenLifetimeEnd
		}
		fmt.Fprintf(&query, `SELECT %d, row_to_json(r)::text, %s, r.xmin::text FROM %s r`, i, stamp, pgx.Identifier{"public", tbl.name}.Sanitize())
	}
	rows, err := pool.Query(ctx, query.String())
	if err != nil {
		return identifierEffectSnapshot{}, fmt.Errorf("read the rows of schema public: %w", err)
	}
	defer rows.Close()
	batches, err := identifierDecodeSchemaRows(rows, func(at int, line string) (string, map[string]json.RawMessage, error) {
		tbl := tables[at]
		var cols map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &cols); err != nil {
			return "", nil, fmt.Errorf("decode a row of %s: %w", tbl.name, err)
		}
		key, err := identifierSnapshotRowKey(tbl.pk, cols)
		if err != nil {
			return "", nil, fmt.Errorf("key a row of %s: %w", tbl.name, err)
		}
		return key, cols, nil
	})
	if err != nil {
		return identifierEffectSnapshot{}, err
	}
	for _, batch := range batches {
		for _, row := range batch {
			tbl := tables[row.at]
			snap.Rows[tbl.name].Rows[row.key] = row.cols
			snap.Rows[tbl.name].XMin[row.key] = row.xmin
			snap.Counts[tbl.name]++
			switch {
			case row.stamp != nil && tbl.lifetime:
				if snap.TokenLifetimeEnds == nil {
					snap.TokenLifetimeEnds = map[string]string{}
				}
				snap.TokenLifetimeEnds[row.key] = *row.stamp
			case row.stamp != nil:
				if snap.RenderStamps == nil {
					snap.RenderStamps = map[string]string{}
				}
				snap.RenderStamps[row.key] = *row.stamp
			}
		}
	}
	// The keyword fill's one cursor row (id 1) is among the rows read: its token is the one each
	// search_text_versions_spec row of its passes carries (identifierEffectSnapshot.FillToken).
	for _, row := range snap.Rows["search_text_versions_fill"].Rows {
		if string(row["id"]) != "1" {
			continue
		}
		if err := json.Unmarshal(row["token"], &snap.FillToken); err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("decode the keyword fill's cursor token: %w", err)
		}
	}
	if snap.DocRows, err = readIdentifierDocRows(ctx, pool); err != nil {
		return identifierEffectSnapshot{}, err
	}
	if snap.DecisionBlocks, err = identifierReadDecisionBlocks(ctx, pool, snap); err != nil {
		return identifierEffectSnapshot{}, err
	}
	if snap.PartitionBounds, err = readIdentifierPartitionBounds(ctx, pool); err != nil {
		return identifierEffectSnapshot{}, err
	}
	if snap.Partitions, err = readProjectPartitions(ctx, pool); err != nil {
		return identifierEffectSnapshot{}, err
	}
	if snap.XactEnd, err = identifierReadXact(ctx, pool); err != nil {
		return identifierEffectSnapshot{}, err
	}
	return snap, nil
}

// identifierSchemaRow is one row of a whole-schema snapshot's statement (captureSchemaRows): the
// index of its table there, its xmin and render stamp witness, and its columns under its key.
type identifierSchemaRow struct {
	at    int
	line  string
	xmin  string
	stamp *string
	key   string
	cols  map[string]json.RawMessage
}

// identifierSchemaDecodeBatch is how many rows a decoder of identifierDecodeSchemaRows takes at once.
const identifierSchemaDecodeBatch = 1024

// identifierDecodeSchemaRows reads every row of rows, a whole-schema snapshot's statement, and keys
// each with decode, which answers the row's key and columns from its table's index and its JSON.
// Decoding a row costs several times reading it, so one decoder per CPU keys the rows, a batch at
// a time, while the statement still sends them. It answers the batches in the order the statement
// sent them, or else the error that order meets first.
func identifierDecodeSchemaRows(rows pgx.Rows, decode func(at int, line string) (string, map[string]json.RawMessage, error)) ([][]identifierSchemaRow, error) {
	type batch struct {
		rows []identifierSchemaRow
		err  error
	}
	workers := runtime.GOMAXPROCS(0)
	jobs := make(chan *batch, workers)
	var decoders sync.WaitGroup
	for range workers {
		decoders.Add(1)
		go func() {
			defer decoders.Done()
			for b := range jobs {
				for i := range b.rows {
					row := &b.rows[i]
					var err error
					if row.key, row.cols, err = decode(row.at, row.line); err != nil {
						b.err = err
						break
					}
					row.line = ""
				}
			}
		}()
	}
	var read []*batch
	scanned := func() error {
		defer close(jobs)
		next := &batch{}
		for rows.Next() {
			var row identifierSchemaRow
			if err := rows.Scan(&row.at, &row.line, &row.stamp, &row.xmin); err != nil {
				return fmt.Errorf("scan a row of schema public: %w", err)
			}
			if next.rows = append(next.rows, row); len(next.rows) == identifierSchemaDecodeBatch {
				read = append(read, next)
				jobs <- next
				next = &batch{}
			}
		}
		if len(next.rows) > 0 {
			read = append(read, next)
			jobs <- next
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the rows of schema public: %w", err)
		}
		return nil
	}()
	decoders.Wait()
	out := make([][]identifierSchemaRow, 0, len(read))
	for _, b := range read {
		if b.err != nil {
			return nil, b.err
		}
		out = append(out, b.rows)
	}
	if scanned != nil {
		return nil, scanned
	}
	return out, nil
}

// identifierRouteWordRe is a path segment that names a route, not a resource: `v1`, `issues`,
// `status-change`.
var identifierRouteWordRe = regexp.MustCompile(`^(v[0-9]+|[a-z]+(-[a-z]+)*)$`)

// identifierColumnDefaultRe is a column default that is a constant: a quoted literal with its cast,
// a number or a boolean. A default that calls a function (now(), nextval, gen_random_uuid) is no
// constant: its value is a time the clock rule judges or an id the answer must name.
var identifierColumnDefaultRe = regexp.MustCompile(`^(?:'((?:[^']|'')*)'::[a-z][a-z0-9 _"]*(?:\[\])?|(-?[0-9]+(?:\.[0-9]+)?)|(true|false))$`)

// readColumnDefaults answers, by table and column of schema public, the text of each constant
// column default, as identifierLeafText writes the value it gives.
func readColumnDefaults(ctx context.Context, pool *pgxpool.Pool) (map[string]map[string]string, error) {
	rows, err := pool.Query(ctx, `SELECT table_name::text, column_name::text, column_default FROM information_schema.columns
		WHERE table_schema = 'public' AND column_default IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("read the column defaults of schema public: %w", err)
	}
	defaults := map[string]map[string]string{}
	for rows.Next() {
		var table, column, def string
		if err := rows.Scan(&table, &column, &def); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a column default: %w", err)
		}
		match := identifierColumnDefaultRe.FindStringSubmatch(def)
		if match == nil {
			continue
		}
		if defaults[table] == nil {
			defaults[table] = map[string]string{}
		}
		defaults[table][column] = strings.ReplaceAll(match[1], "''", "'") + match[2] + match[3]
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the column defaults of schema public: %w", err)
	}
	return defaults, nil
}

// identifierDefaulted answers a column's constant default where a row's stored value of it can be
// the schema's and not the handler's: the default as the stack's own schema holds it
// (readColumnDefaults), of a column the stack's build never writes in its own source, src
// (identifierBuildWrites).
func identifierDefaulted(t *testing.T, pool *pgxpool.Pool, src identifierSourceTree) func(table, column string) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), r4WindowSettleBound)
	defer cancel()
	defaults, err := readColumnDefaults(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	return func(table, column string) (string, bool) {
		def, ok := defaults[table][column]
		if !ok || identifierBuildWrites(t, src, table)[column] {
			return "", false
		}
		return def, true
	}
}

// identifierSourceTree is the source one role's build was built from, as the wrapper resolved it
// (scripts/e2e/dispatch-identifier-refusals.sh, resolve_tree): Dir holds the files of the role's
// commit and nothing else, and TreeID is the git tree id of that commit. Every read of it first
// computes Dir's own git tree id from its files (identifierGitTreeID) and refuses a directory whose
// id differs, so no reader of one build reads another build's source.
type identifierSourceTree struct {
	Dir    string
	TreeID string
}

// requireSourceTree is the source tree the wrapper names under env (the directory) and env_ID (the
// git tree id of owner's commit); a missing or malformed one fails before any case runs.
func requireSourceTree(t *testing.T, env, owner string) identifierSourceTree {
	t.Helper()
	id := strings.TrimSpace(os.Getenv(env + "_ID"))
	if !idRefFullCommitRe.MatchString(id) {
		t.Fatalf("%s_ID=%q must be the full 40-char lowercase hex git tree id of %s's commit", env, id, owner)
	}
	raw := strings.TrimSpace(os.Getenv(env))
	if raw == "" {
		t.Fatalf("%s is required and must name the directory of %s's source", env, owner)
	}
	dir, err := filepath.Abs(raw)
	if err != nil {
		t.Fatalf("%s: %v", env, err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("%s=%s is not a directory (%v)", env, dir, err)
	}
	return identifierSourceTree{Dir: dir, TreeID: id}
}

type identifierSourceTreeCheck struct {
	once sync.Once
	err  error
}

var identifierSourceTreeChecks sync.Map

// verify answers nil once Dir's git tree id is TreeID, computed once for each directory and id.
func (s identifierSourceTree) verify() error {
	v, _ := identifierSourceTreeChecks.LoadOrStore(s.Dir+"\x00"+s.TreeID, &identifierSourceTreeCheck{})
	check := v.(*identifierSourceTreeCheck)
	check.once.Do(func() {
		id, err := identifierGitTreeID(s.Dir)
		switch {
		case err != nil:
			check.err = fmt.Errorf("read the git tree of %s: %w", s.Dir, err)
		case id != s.TreeID:
			check.err = fmt.Errorf("%s holds git tree %s, not %s, the tree of the build it stands for", s.Dir, id, s.TreeID)
		}
	})
	return check.err
}

// readFile is the file at path, slash-separated from the repository's root, of the verified tree.
func (s identifierSourceTree) readFile(path string) ([]byte, error) {
	if err := s.verify(); err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(s.Dir, filepath.FromSlash(path)))
}

// identifierGitTreeID is the git tree id of dir as git writes it for a commit of every file there
// (git add -A -f, then git write-tree), with no git repository of its own: each regular file a blob
// of mode 100644, or 100755 where its owner may execute it, each symbolic link a blob of its
// target (120000), each directory that holds any of them a tree (40000), entries in git's order
// (a directory's name sorts as though it ended in a slash), and no entry named .git.
func identifierGitTreeID(dir string) (string, error) {
	id, _, err := identifierGitTree(dir)
	return hex.EncodeToString(id), err
}

func identifierGitTree(dir string) (id []byte, empty bool, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, err
	}
	type treeEntry struct {
		name, sortName, mode string
		id                   []byte
	}
	var list []treeEntry
	for _, entry := range entries {
		name := entry.Name()
		if name == ".git" {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, false, err
		}
		e := treeEntry{name: name, sortName: name}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return nil, false, err
			}
			e.mode, e.id = "120000", identifierGitObjectID("blob", []byte(target))
		case info.IsDir():
			sub, empty, err := identifierGitTree(path)
			if err != nil {
				return nil, false, err
			}
			if empty {
				continue
			}
			e.mode, e.sortName, e.id = "40000", name+"/", sub
		case info.Mode().IsRegular():
			if e.id, err = identifierGitBlobID(path, info.Size()); err != nil {
				return nil, false, err
			}
			e.mode = "100644"
			if info.Mode()&0o100 != 0 {
				e.mode = "100755"
			}
		default:
			return nil, false, fmt.Errorf("%s is neither a file, a link nor a directory (%s)", path, info.Mode())
		}
		list = append(list, e)
	}
	slices.SortFunc(list, func(a, b treeEntry) int { return strings.Compare(a.sortName, b.sortName) })
	var body bytes.Buffer
	for _, e := range list {
		fmt.Fprintf(&body, "%s %s\x00", e.mode, e.name)
		body.Write(e.id)
	}
	return identifierGitObjectID("tree", body.Bytes()), len(list) == 0, nil
}

func identifierGitObjectID(kind string, content []byte) []byte {
	h := sha1.New()
	fmt.Fprintf(h, "%s %d\x00", kind, len(content))
	h.Write(content)
	return h.Sum(nil)
}

func identifierGitBlobID(path string, size int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", size)
	if n, err := io.Copy(h, f); err != nil || n != size {
		return nil, fmt.Errorf("read %s: %d of %d bytes: %v", path, n, size, err)
	}
	return h.Sum(nil), nil
}

var identifierBuildWritesSeen sync.Map

// identifierBuildWriteDirs are the directories whose Go and SQL files the write scan reads.
var identifierBuildWriteDirs = []string{"packages/envoy/internal/dispatch", "packages/envoy/cmd/dispatch"}

// identifierBuildWrites is each column of table that the build's own source, src, writes
// (identifierBuildWritesIn); a tree it cannot read, or one that is not its build's, fails t.
func identifierBuildWrites(t *testing.T, src identifierSourceTree, table string) map[string]bool {
	t.Helper()
	key := src.Dir + "\x00" + src.TreeID + "\x00" + table
	if seen, ok := identifierBuildWritesSeen.Load(key); ok {
		return seen.(map[string]bool)
	}
	written, err := identifierBuildWritesIn(src, table)
	if err != nil {
		t.Fatalf("read the columns of %s its build writes: %v", table, err)
	}
	identifierBuildWritesSeen.Store(key, written)
	return written
}

// identifierBuildWritesIn is each column of table that the source tree src writes: one an INSERT
// into table names in its column list, or an UPDATE of table, or an INSERT's ON CONFLICT DO UPDATE,
// sets, in any Go or SQL file of identifierBuildWriteDirs but tests (a _test.go file, or a file
// under a testdata directory, which the go tool builds into nothing), migrations' trigger functions
// among them. Each statement is read from the line that names its keyword and table to 40 lines
// past the last such line within reach (identifierMatchContexts); one whose table name and keyword
// stand on different lines, or a column list built at run time, is not read.
func identifierBuildWritesIn(src identifierSourceTree, table string) (map[string]bool, error) {
	if err := src.verify(); err != nil {
		return nil, err
	}
	lineRe := regexp.MustCompile(`(?i)(insert\s+into|update)\s+(public\.)?"?` + regexp.QuoteMeta(table) + `"?([^a-z0-9_]|$)`)
	var chunks []string
	for _, dir := range identifierBuildWriteDirs {
		err := filepath.WalkDir(filepath.Join(src.Dir, filepath.FromSlash(dir)), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := entry.Name()
			switch {
			case entry.IsDir() && name == "testdata":
				return filepath.SkipDir
			case !entry.Type().IsRegular() || strings.HasSuffix(name, "_test.go") || !(strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".sql")):
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			chunks = append(chunks, identifierMatchContexts(strings.Split(string(data), "\n"), lineRe, 40)...)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read %s of %s: %w", dir, src.Dir, err)
		}
	}
	name := `(?:public\.)?"?` + regexp.QuoteMeta(table) + `"?`
	insertRe := regexp.MustCompile(`(?is)insert\s+into\s+` + name + `\s*\(([^)]*)\)`)
	setRe := regexp.MustCompile(`(?is)(?:update\s+` + name + `(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)?|do\s+update)\s+set\s+(.*?)(?:\bwhere\b|\breturning\b|\bfrom\b|` + "`" + `|;|$)`)
	setColumnRe := regexp.MustCompile(`(?is)(?:^|,)\s*(?:\(([^)]*)\)|"?([a-z_][a-z0-9_]*)"?)\s*=`)
	written := map[string]bool{}
	for _, chunk := range chunks {
		for _, match := range insertRe.FindAllStringSubmatch(chunk, -1) {
			for _, column := range strings.Split(match[1], ",") {
				written[strings.ToLower(strings.Trim(strings.TrimSpace(column), `"`))] = true
			}
		}
		for _, match := range setRe.FindAllStringSubmatch(chunk, -1) {
			for _, set := range setColumnRe.FindAllStringSubmatch(match[1], -1) {
				for _, column := range strings.Split(set[1]+","+set[2], ",") {
					if column = strings.ToLower(strings.Trim(strings.TrimSpace(column), `"`)); column != "" {
						written[column] = true
					}
				}
			}
		}
	}
	return written, nil
}

// identifierMatchContexts is each run of lines from a line re matches to after lines past it, as
// grep -A prints them: a match within or just past a run's lines extends that run.
func identifierMatchContexts(lines []string, re *regexp.Regexp, after int) []string {
	var chunks []string
	start, end := -1, -1
	for i, line := range lines {
		if !re.MatchString(line) {
			continue
		}
		if start < 0 || i > end+1 {
			if start >= 0 {
				chunks = append(chunks, strings.Join(lines[start:end+1], "\n"))
			}
			start = i
		}
		end = min(i+after, len(lines)-1)
	}
	if start >= 0 {
		chunks = append(chunks, strings.Join(lines[start:end+1], "\n"))
	}
	return chunks
}

// identifierKeyedLayerTables are the tables the keyed layer writes as it stores an answer under a
// request's Idempotency-Key.
var identifierKeyedLayerTables = []string{"request_keys", "request_key_steps", "message_send_request_keys"}

// identifierMayChange is the one decision of which tables one request's window may change, for a
// window judged on its own (identifierOwnRowProblems, identifierOwnWriteProblems): an accepted
// request the tables the core declares for it (identifierDeclaredTables); a refused one nothing,
// save the keyed layer's record of its own Idempotency-Key where storesRefusal, the existing rule
// that a form refused before this release has its 4xx stored. A newly refused lone-CR form stores
// nothing: its no-row requirement takes in request_keys and its recovery rows.
func identifierMayChange(req identifierBuiltRequest, ans httpAnswer, storesRefusal bool) []string {
	switch {
	case ans.status >= 200 && ans.status <= 299:
		return identifierDeclaredTables(req)
	case storesRefusal && req.IdempotencyKey != "":
		return slices.Clone(identifierKeyedLayerTables)
	}
	return nil
}

// identifierRequestFacts is what one request and its answer name, which a window judged on its own
// reads its rows against: identifiers, each resource segment of the request's path, each value of
// one of its route's parameters and what B derives from them (identifierRouteIdentifiers), each
// value it sent in one of its route's identifier slots (slots), each session B's act records for
// it (sessions), its Idempotency-Key and each answer value that names a resource
// (identifierNamesResource); input, each value of the request's body, query, path and headers and
// each identity its credential carries; sent, each value of its own path, query and body alone;
// logins, each identity its credential carries; answered, each value of the answer's status, body
// and headers; and slots, each value the request sent in one of its route's identifier slots
// (identifierSlotValues). pathID is what the request sent in its route's {id} parameter, which a
// node route reads as the node's `dispatch://` address (identifierNodeOfPath). credential and
// bearer are the request's credential and the bearer token its own headers carry, and actors and
// projects each act B records for the request where its credential is a personal token and the
// project of each issue or ask it named, which a window's images give (identifierActedAs).
type identifierRequestFacts struct {
	identifiers, input, sent, logins, answered, slots map[string]bool
	pathID                                            string
	sessions                                          []string
	credential                                        identifierCredentialKind
	bearer                                            string
	actors                                            []map[string]any
	projects                                          map[string]bool
}

func identifierRequestFactsOf(req identifierBuiltRequest, credential []string, ans httpAnswer) (identifierRequestFacts, error) {
	facts := identifierRequestFacts{identifiers: map[string]bool{}, input: map[string]bool{}, sent: map[string]bool{}, logins: map[string]bool{}, answered: map[string]bool{}, slots: identifierSlotValues(req, actorRowLoadInventory()),
		credential: req.Credential}
	facts.bearer, _ = strings.CutPrefix(req.Headers.Get("Authorization"), "Bearer ")
	facts.sessions = identifierActSessions(req, actorRowLoadInventory(), r4CredentialSession(req.Credential), identifierRecordsAct(req))
	target, err := url.Parse(req.Path)
	if err != nil {
		return facts, fmt.Errorf("parse the request's path: %w", err)
	}
	for _, segment := range strings.Split(target.EscapedPath(), "/") {
		if unescaped, err := url.PathUnescape(segment); err == nil && unescaped != "" {
			facts.input[unescaped], facts.sent[unescaped] = true, true
			if !identifierRouteWordRe.MatchString(unescaped) {
				facts.identifiers[unescaped] = true
			}
		}
	}
	facts.pathID = identifierRouteParams(req, actorRowLoadInventory())["id"]
	for value := range identifierRouteIdentifiers(req, actorRowLoadInventory()) {
		facts.identifiers[value] = true
	}
	for value := range facts.slots {
		facts.identifiers[value] = true
	}
	for _, session := range facts.sessions {
		facts.identifiers[session] = true
	}
	for _, value := range credential {
		facts.input[value], facts.logins[value] = true, true
	}
	for _, values := range target.Query() {
		for _, value := range values {
			facts.input[value], facts.sent[value] = true, true
		}
	}
	for _, values := range req.Headers {
		for _, value := range values {
			facts.input[value] = true
		}
	}
	if req.IdempotencyKey != "" {
		facts.input[req.IdempotencyKey], facts.identifiers[req.IdempotencyKey] = true, true
	}
	if body, err := decodeStrictJSON([]byte(req.Body)); err == nil {
		identifierLeaves("", body, func(_, leaf string) { facts.input[leaf], facts.sent[leaf] = true, true })
	}
	for _, value := range identifierMultipartValues(req, "") {
		facts.input[value], facts.sent[value] = true, true
	}
	facts.answered[strconv.Itoa(ans.status)] = true
	for _, values := range ans.header {
		for _, value := range values {
			facts.answered[value] = true
		}
	}
	if body, err := decodeStrictJSON(ans.body); err == nil {
		identifierLeaves("", body, func(member, leaf string) {
			facts.answered[leaf] = true
			if identifierNamesResource(member, leaf) {
				facts.identifiers[leaf] = true
			}
		})
	}
	return facts, nil
}

// identifierRouteOf is req's route among entries: the entries whose method is req's and whose
// pattern its path matches with the most literal segments, with the path's unescaped segments and
// its parsed URL. ok is false for a path that does not parse.
func identifierRouteOf(req identifierBuiltRequest, entries map[string]identifierInventoryEntry) (route []identifierInventoryEntry, segments []string, target *url.URL, ok bool) {
	target, err := url.Parse(req.Path)
	if err != nil {
		return nil, nil, nil, false
	}
	for _, segment := range strings.Split(target.EscapedPath(), "/") {
		unescaped, err := url.PathUnescape(segment)
		if err != nil {
			return nil, nil, nil, false
		}
		segments = append(segments, unescaped)
	}
	best := -1
	for _, entry := range entries {
		literal, matched := identifierPatternMatch(entry.Pattern, segments)
		if !strings.EqualFold(entry.Method, req.Method) || !matched || literal < best {
			continue
		}
		if literal > best {
			best, route = literal, nil
		}
		route = append(route, entry)
	}
	return route, segments, target, true
}

// identifierRouteIdentifiers is each value req's path holds in one of its route's parameters,
// whatever it looks like, since the route's pattern, not the value's shape, makes it a name the
// request looks up; and what B derives from those values as the store keys of the resources they
// name. A {key} and a {slug} together name the document whose ref key ArtifactRefKey forms as
// `<key>/<slug>`, for an issue's or a project's (graphstore/objects.go:119-124 at B d00d0711). A
// value `<kind>/<id>` names the node of that kind whose store id is id, as decodeNodeAddress reads
// a node route's {id} (api/node_address.go:88-92 at B).
func identifierRouteIdentifiers(req identifierBuiltRequest, entries map[string]identifierInventoryEntry) map[string]bool {
	values := map[string]bool{}
	params := identifierRouteParams(req, entries)
	for _, value := range params {
		values[value] = true
		if _, id, named := strings.Cut(value, "/"); named && id != "" {
			values[id] = true
		}
	}
	if key, slug := params["key"], params["slug"]; key != "" && slug != "" {
		values[key+"/"+slug] = true
	}
	return values
}

// identifierRouteParams is, by parameter name, the unescaped value req's path holds in each
// parameter of its route's pattern (identifierRouteOf); nil where req has no route among entries.
func identifierRouteParams(req identifierBuiltRequest, entries map[string]identifierInventoryEntry) map[string]string {
	route, segments, _, ok := identifierRouteOf(req, entries)
	if !ok || len(route) == 0 {
		return nil
	}
	params := map[string]string{}
	for i, part := range strings.Split(route[0].Pattern, "/") {
		if name, isParam := strings.CutPrefix(part, "{"); isParam && strings.HasSuffix(name, "}") {
			params[strings.TrimSuffix(name, "}")] = segments[i]
		}
	}
	return params
}

// identifierSlotValues is each value req sends in one of its route's identifier slots: the fields
// entries name for its route (identifierRouteOf). A field is a JSON body member path (actor.id,
// items[].actor.id, labels[]), a query parameter (?session), a path parameter (path:session_id) or
// a multipart field (form:actor).
func identifierSlotValues(req identifierBuiltRequest, entries map[string]identifierInventoryEntry) map[string]bool {
	values := map[string]bool{}
	route, segments, target, ok := identifierRouteOf(req, entries)
	if !ok {
		return values
	}
	var body any
	decoded := false
	for _, entry := range route {
		switch field := entry.Field; {
		case strings.HasPrefix(field, "?"):
			for _, value := range target.Query()[field[1:]] {
				values[value] = true
			}
		case strings.HasPrefix(field, "path:"):
			for i, part := range strings.Split(entry.Pattern, "/") {
				if part == "{"+field[len("path:"):]+"}" {
					values[segments[i]] = true
				}
			}
		case strings.HasPrefix(field, "form:"):
			for _, value := range identifierMultipartValues(req, field[len("form:"):]) {
				values[value] = true
			}
		default:
			if !decoded {
				body, _ = decodeStrictJSON([]byte(req.Body))
				decoded = true
			}
			identifierJSONFieldValues(body, strings.Split(field, "."), func(value string) { values[value] = true })
		}
	}
	return values
}

// identifierActSessions is each session B's act records for req where it records one (acts,
// identifierRecordsAct), as B derives it from what req sent in a session slot of its route: the
// ?session parameter's first value trimmed, or, where that is empty or absent, own, the session
// req's credential proves itself (actingPerson, api/server.go:3148-3165 at B d00d0711), and for a
// body actor of kind session at an actor.id slot, its id trimmed, or that session again where the
// trim is empty (actSessionFromBody, :3225-3245 at B). A route with no session slot gets none.
func identifierActSessions(req identifierBuiltRequest, entries map[string]identifierInventoryEntry, own string, acts bool) []string {
	route, _, target, ok := identifierRouteOf(req, entries)
	if !acts || !ok {
		return nil
	}
	base := own
	if values := target.Query()["session"]; len(values) > 0 && strings.TrimSpace(values[0]) != "" {
		base = strings.TrimSpace(values[0])
	}
	var sessions []string
	add := func(session string) {
		if session != "" && !slices.Contains(sessions, session) {
			sessions = append(sessions, session)
		}
	}
	var body any
	for _, entry := range route {
		switch field := entry.Field; {
		case field == "?session":
			add(base)
		case field == "actor.id" || strings.HasSuffix(field, ".actor.id"):
			if body == nil {
				body, _ = decodeStrictJSON([]byte(req.Body))
			}
			identifierJSONFieldNodes(body, strings.Split(strings.TrimSuffix(field, ".id"), "."), func(node any) {
				actor, _ := node.(map[string]any)
				if id, _ := actor["id"].(string); actor["kind"] == "session" {
					add(cmp.Or(strings.TrimSpace(id), base))
				}
			})
		}
	}
	return sessions
}

// identifierRecordsAct reports whether B records an act for req's credential: one carrying a token
// or proving a session does, a person's browser cookie does not (actingPerson,
// api/server.go:3148 at B d00d0711), and a request sent with no credential of the stack's does
// where its own headers carry one.
func identifierRecordsAct(req identifierBuiltRequest) bool {
	switch req.Credential {
	case credPersonCookie:
		return false
	case credUnauthenticated:
		return req.Headers.Get("Authorization") != ""
	}
	return true
}

// identifierPatternMatch reports whether segments, a path's unescaped segments, match pattern's,
// a {name} segment matching any one that is not empty, and how many of pattern's segments are
// literal.
func identifierPatternMatch(pattern string, segments []string) (literal int, ok bool) {
	parts := strings.Split(pattern, "/")
	if len(parts) != len(segments) {
		return 0, false
	}
	for i, part := range parts {
		switch {
		case strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}"):
			if segments[i] == "" {
				return 0, false
			}
		case part != segments[i]:
			return 0, false
		default:
			literal++
		}
	}
	return literal, true
}

// identifierJSONFieldValues calls found with each string node holds at the member path steps, a
// step ending in [] stepping into each element of that member's array.
func identifierJSONFieldValues(node any, steps []string, found func(string)) {
	identifierJSONFieldNodes(node, steps, func(leaf any) {
		if text, ok := leaf.(string); ok {
			found(text)
		}
	})
}

// identifierJSONFieldNodes calls found with each node node holds at the member path steps, as
// identifierJSONFieldValues walks them.
func identifierJSONFieldNodes(node any, steps []string, found func(any)) {
	if len(steps) == 0 {
		found(node)
		return
	}
	object, ok := node.(map[string]any)
	if !ok {
		return
	}
	name, each := strings.CutSuffix(steps[0], "[]")
	if !each {
		identifierJSONFieldNodes(object[name], steps[1:], found)
		return
	}
	items, _ := object[name].([]any)
	for _, item := range items {
		identifierJSONFieldNodes(item, steps[1:], found)
	}
}

// identifierMultipartValues is the value of each part of req's multipart body named name, or of
// every part where name is empty.
func identifierMultipartValues(req identifierBuiltRequest, name string) []string {
	_, params, err := mime.ParseMediaType(req.Headers.Get("Content-Type"))
	if err != nil || params["boundary"] == "" {
		return nil
	}
	reader := multipart.NewReader(strings.NewReader(req.Body), params["boundary"])
	var values []string
	for {
		part, err := reader.NextPart()
		if err != nil {
			return values
		}
		if name == "" || part.FormName() == name {
			if value, err := io.ReadAll(part); err == nil {
				values = append(values, string(value))
			}
		}
	}
}

// identifierJudgeOwnRows applies the table rule and the own-row rule to the rows of delta: a table
// outside may changes no row, and each changed row is the request's own
// (identifierRequestOwnRows); a row that is not holds no identifier of the request or its answer
// and is named by no own row: an extra row, or a row on another resource. A partitioned table's rows
// are its root's, as may names it (captureSchemaRows), and a partition the window created, dropped
// or moved (identifierPartitionChangesTable) fails by its name whatever may holds. It calls each,
// where given, with every changed row of a table in may. What the request's own credential wrote,
// whatever its answer (identifierOwnRequestTables: the proof it spent, its sign-in's refresh, and
// a token row whose only change is its last use), is held to that credential at the window's end
// (identifierJudgeR4Window) and not judged again here; any other change of a token row is judged
// here as any row is.
func identifierJudgeOwnRows(facts identifierRequestFacts, ans httpAnswer, delta *identifierRequestEffectDelta, may []string, each func(table, rowName string, before, after map[string]any)) []string {
	var problems []string
	allowed := map[string]bool{}
	for _, table := range may {
		allowed[table] = true
	}
	var rows []identifierChangedRow
	for _, table := range slices.Sorted(maps.Keys(delta.Tables)) {
		changed := delta.Tables[table]
		switch {
		case slices.Contains(identifierTokenTables, table):
			if changed = slices.DeleteFunc(slices.Clone(changed), identifierTokenUseOnly); len(changed) == 0 {
				continue
			}
		case identifierOwnRequestTables[table]:
			continue
		case strings.HasPrefix(table, identifierPartitionChangesTable):
			schema := func(image any) any {
				if columns, ok := image.(map[string]any); ok {
					return columns["schema"]
				}
				return "absent"
			}
			for _, row := range changed {
				problems = append(problems, fmt.Sprintf("partition %s: %v in the window, %v before and %v after, a change of the schema no request may make (status %d)",
					row.Key, row.Columns["operation"], schema(row.Columns["before"]), schema(row.Columns["after"]), ans.status))
			}
			continue
		}
		if !allowed[table] {
			problems = append(problems, fmt.Sprintf("table %s: %d rows changed outside the tables this request may change (status %d)", table, len(changed), ans.status))
			continue
		}
		for _, row := range changed {
			before, _ := row.Columns["before"].(map[string]any)
			after, _ := row.Columns["after"].(map[string]any)
			rows = append(rows, identifierChangedRow{
				table: table, key: row.Key, before: before, after: after,
				name: fmt.Sprintf("table %s row #%s (%v)", table, sha256HexString(row.Key)[:12], row.Columns["operation"]),
			})
		}
	}
	identifierActedAs(&facts, delta)
	own := identifierRequestOwnRows(facts, rows, delta)
	for i := range rows {
		switch {
		case own[i]:
		case rows[i].table == identifierDeliveryChangesTable:
			problems = append(problems, rows[i].name+": is no change row the delivery triggers log, one inserted for each change of the request's own session-group or settings rows past the window's first seq")
		case rows[i].table == identifierCoverageCountsTable:
			problems = append(problems, rows[i].name+": is no class counter whose items alone moved by exactly the request's own inserts less its deletes of the class's table, or for an issue class by its own search_coverage_issues rows' class moves")
		case rows[i].table == identifierGraphTuplesTable:
			problems = append(problems, rows[i].name+": is a graph tuple whose from node, or a to node the window created, is no own node and has no identifier of the request or its answer for its id, and whose from node is no own decision keep's block that an own event reached")
		case len(identifierOwnerColumns[rows[i].table]) > 0:
			problems = append(problems, rows[i].name+": its owner column holds no identifier of the request or its answer and no value an own row holds")
		default:
			problems = append(problems, rows[i].name+": holds no identifier of the request or its answer, and no own row names its primary key (an extra row, or a row on another resource)")
		}
		if each != nil {
			each(rows[i].table, rows[i].name, rows[i].before, rows[i].after)
		}
	}
	return append(problems, identifierDecisionKeepProblems(rows, own, delta)...)
}

// identifierChangedRow is one row of a window's delta: its table, its key as the window wrote it,
// its images before and after the window, and its name in a problem.
type identifierChangedRow struct {
	table, key, name string
	before, after    map[string]any
}

// identifierRequestOwnRows marks each of rows, the changed rows of one window, that is the request's
// own: a row that holds, at any depth, an identifier of the request or its answer, or whose every
// primary-key column holds one, a value of the request's own path, query or body, or a login its
// credential holds (identifierKeyOfRequest); then, to a fixed point, a row each column of whose
// primary key holds a value one own row holds as a resource name (identifierJoinValues), but for
// its table's qualifier columns (identifierQualifierColumns), or the key its build forms from such
// a value (identifierKeyHeld), a row of a table with no key or a serial one whose owner column
// holds such a value or an identifier (identifierOwnerColumns), a search_term_queue row of an own
// comment, ask or message (identifierOwnQueueItem), a text_trees row that stores the
// tree of a text an own row holds (identifierOwnTextTree), and a meaning vector owner repair queued
// for an own row's post (identifierOwnOwnerRepair). A graph node is also own where the request's
// route names it by its `dispatch://` address in its {id} parameter (identifierNodeOfPath). A graph
// tuple is judged by its nodes alone, and a from node may be an own decision keep's block that an
// own event reached (identifierOwnGraphTuple, identifierOwnDecisionBlocks). A row joins from the
// own row that names it and never the other way, so a row that only names an own row stays apart,
// and only this window's rows take part. A class counter and a delivery_changes row name no row, so
// each is judged last and on its own table (identifierCoverageCountsOwn,
// identifierDeliveryChangesOwn).
func identifierRequestOwnRows(facts identifierRequestFacts, rows []identifierChangedRow, delta *identifierRequestEffectDelta) []bool {
	own := make([]bool, len(rows))
	var named []map[string]bool
	texts := map[string]bool{}
	take := func(i int) {
		own[i] = true
		named = append(named, identifierJoinValues(rows[i], facts.slots))
		for _, image := range []map[string]any{rows[i].before, rows[i].after} {
			identifierLeaves("", image, func(_, leaf string) { texts[leaf] = true })
		}
	}
	apart := func(table string) bool {
		_, owned := identifierOwnerColumns[table]
		return owned || table == identifierDeliveryChangesTable || table == identifierCoverageCountsTable || table == identifierGraphTuplesTable
	}
	for i, row := range rows {
		if apart(row.table) {
			continue
		}
		holds := false
		for _, image := range []map[string]any{row.before, row.after} {
			identifierLeaves("", image, func(_, leaf string) { holds = holds || facts.identifiers[leaf] })
		}
		if holds || identifierKeyOfRequest(row, facts) || identifierActedEvent(row, facts) || identifierNodeOfPath(row, facts.pathID) {
			take(i)
		}
	}
	for joined := true; joined; {
		joined = false
		for i, row := range rows {
			if own[i] || row.table == identifierDeliveryChangesTable || row.table == identifierCoverageCountsTable {
				continue
			}
			var joins bool
			if _, owned := identifierOwnerColumns[row.table]; owned {
				joins = identifierOwnerHeld(row, named, facts.identifiers) || identifierOwnQueueItem(row, rows, own)
			} else if row.table == identifierGraphTuplesTable {
				joins = identifierOwnGraphTuple(row, rows, own, facts.identifiers, identifierOwnDecisionBlocks(rows, own, facts, delta))
			} else if identifierOwnTextTree(row, texts) || identifierOwnOwnerRepair(row, named) {
				joins = true
			} else {
				key, ok := identifierPrimaryKeyValues(row)
				joins = ok && slices.ContainsFunc(named, func(held map[string]bool) bool { return identifierKeyHeld(row.table, key, held) })
			}
			if joins {
				take(i)
				joined = true
			}
		}
	}
	identifierCoverageCountsOwn(rows, own)
	identifierDeliveryChangesOwn(rows, own, delta.DeliveryChangesSeqBefore)
	return own
}

// identifierKeyOfRequest reports whether each column of row's primary key holds an identifier of
// the request or its answer, a value of the request's own path, query or body (sent), or a login
// its credential holds (logins): a row the request keyed by what it named and who sent it, as
// user_issue_state's (login, issue_key) for the issue a me-marks item names
// (internal/dispatch/api/state.go:199-207 at B d00d0711).
func identifierKeyOfRequest(row identifierChangedRow, facts identifierRequestFacts) bool {
	key, ok := identifierPrimaryKeyValues(row)
	return ok && !slices.ContainsFunc(key, func(part identifierKeyPart) bool {
		return !facts.identifiers[part.value] && !facts.sent[part.value] && !facts.logins[part.value]
	})
}

// identifierActedEvent reports whether row is an events row the window added whose actor is,
// field for field, an act B records for the request (facts.actors) and whose project is the project
// of an issue or ask the request named (facts.projects): the event of a write a personal token made
// with no session to record, as a me-marks write's user_state.updated (api/v2_me.go:1127-1148 at B
// ccd91893), which names neither the request's issue nor any value it sent.
func identifierActedEvent(row identifierChangedRow, facts identifierRequestFacts) bool {
	if row.table != "events" || row.before != nil || row.after == nil {
		return false
	}
	project, _ := row.after["project_key"].(string)
	return facts.projects[project] && slices.ContainsFunc(facts.actors, func(actor map[string]any) bool { return jsonEqualExact(actor, row.after["actor"]) })
}

// identifierActedAs gives facts the project of each issue or ask the request named, as the
// window's images hold it (identifierRequestEffectDelta.Projects), and, where its credential is a
// personal token whose row those images hold (identifierPresentedToken), the act B records for it
// with each session it records, or with none (identifierPersonalAct).
func identifierActedAs(facts *identifierRequestFacts, delta *identifierRequestEffectDelta) {
	facts.projects = map[string]bool{}
	for _, named := range []map[string]bool{facts.identifiers, facts.sent} {
		for value := range named {
			if project := delta.Projects[value]; project != "" {
				facts.projects[project] = true
			}
		}
	}
	token, ok := identifierPresentedToken(*facts, delta.Tokens)
	if !ok {
		return
	}
	sessions := facts.sessions
	if len(sessions) == 0 {
		sessions = []string{""}
	}
	for _, session := range sessions {
		facts.actors = append(facts.actors, identifierPersonalAct(token, session))
	}
}

// identifierPresentedToken is the personal token row of tokens the request presented: the one whose
// hash is that of the bearer token its own headers carry, else the token of idRefPersonEmail the
// stack minted at its start for its personal credential, under the name its scope gives
// (signInAndMintTokens): idref-person, idref-read and idref-settings.
func identifierPresentedToken(facts identifierRequestFacts, tokens []identifierWindowToken) (identifierWindowToken, bool) {
	sum := sha256.Sum256([]byte(facts.bearer))
	name := map[identifierCredentialKind]string{credPersonalPerson: "idref-person", credPersonalRead: "idref-read", credPersonalSettings: "idref-settings"}[facts.credential]
	i := slices.IndexFunc(tokens, func(token identifierWindowToken) bool {
		if facts.bearer != "" {
			return token.Hash == `\x`+hex.EncodeToString(sum[:])
		}
		return name != "" && token.Owner == idRefPersonEmail && token.Name == name
	})
	if i < 0 {
		return identifierWindowToken{}, false
	}
	return tokens[i], true
}

// identifierPersonalAct is, field for field, the actor B records for a request a personal token's
// credential sent: the person the token's row names, proven, acting with the token's id, name and
// scopes, a read-only token's without read and none for a credential holding legion-status
// (personalTokenActor, api/agent_tokens.go:571-579,619-621, actScopes, api/server.go:2485-2490, and
// actingPerson, :3138-3173, at B d00d0711), and session where B records one, which a personal
// token never proves itself.
func identifierPersonalAct(token identifierWindowToken, session string) map[string]any {
	scopes := token.Scopes
	if token.ReadOnly {
		scopes = slices.DeleteFunc(slices.Clone(scopes), func(scope string) bool { return scope == model.ScopeRead })
	}
	act := map[string]any{}
	if len(scopes) > 0 && !slices.Contains(scopes, model.ScopeLegionStatus) {
		held := make([]any, len(scopes))
		for i, scope := range scopes {
			held[i] = scope
		}
		act["scopes"] = held
	}
	for member, value := range map[string]string{"session": session, "token_id": token.ID, "token_name": token.Name} {
		if value != "" {
			act[member] = value
		}
	}
	return map[string]any{"kind": "user", "id": model.CanonicalLogin(token.Owner), "proven": true, "act": act}
}

// identifierQualifierColumns are the primary-key columns, by table, that qualify the resource
// another key column names rather than naming one: graph_nodes.kind beside the node's id
// (20261109013400_graph_store.up.sql:37-47 at B d00d0711), refs_grammar_owed.kind, artifact or
// scope, beside the document's id (20261103205037_refs_grammar_owed.up.sql:33-37), the version
// number of document_indexed_versions (0121_block_graph.up.sql:85-88) and of doc_updates
// (0001_init.up.sql:31-33) beside the artifact's id, and search_term_stats.lexeme beside the
// project's key (0139_related_checks.up.sql:97-102). A key joins on its other columns, of which one
// at least must be held (identifierKeyHeld).
var identifierQualifierColumns = map[string][]string{
	"graph_nodes":               {"kind"},
	"refs_grammar_owed":         {"kind"},
	"document_indexed_versions": {"version"},
	"doc_updates":               {"version"},
	"search_term_stats":         {"lexeme"},
}

// identifierOwnerColumns are the columns, by table, that name the owner of a row of a table with no
// primary key or a serial one, which no own row can name by its key: question_document_revisions'
// and question_version_revisions' document (20261203165018_question_map_revisions.up.sql:151-181
// at B d00d0711), comment_watermarks' issue or document (20261106020619_comment_watermarks.up.sql:25-30)
// and search_term_queue's document or issue (20261101182508_search_term_queue.up.sql:36-60). Such a
// row joins only through these columns (identifierOwnerHeld).
var identifierOwnerColumns = map[string][]string{
	"question_document_revisions": {"artifact_id"},
	"question_version_revisions":  {"artifact_id"},
	"comment_watermarks":          {"issue_key", "artifact_id"},
	"search_term_queue":           {"artifact_id", "issue_key"},
}

// identifierOwnerHeld reports whether one of row's owner columns (identifierOwnerColumns) holds, in
// either image, an identifier of the request or its answer or a value one own row holds as a
// resource name (named).
func identifierOwnerHeld(row identifierChangedRow, named []map[string]bool, identifiers map[string]bool) bool {
	for _, column := range identifierOwnerColumns[row.table] {
		for _, image := range []map[string]any{row.before, row.after} {
			value, ok := identifierLeafText(image[column])
			if !ok || value == "" {
				continue
			}
			if identifiers[value] || slices.ContainsFunc(named, func(held map[string]bool) bool { return held[value] }) {
				return true
			}
		}
	}
	return false
}

// identifierQueueItemTables names, by its kind, the table of the item a search_term_queue row of a
// comment, an ask or a message queues, which is its own id there (item_id): the table's comment,
// 20261101182508_search_term_queue.up.sql:50-52 at B d00d0711, and the item tables' triggers,
// 20261101182522_search_term_queue_triggers.up.sql:83-139.
var identifierQueueItemTables = map[string]string{"comment": "comments", "ask": "asks", "message": "messages"}

// identifierOwnQueueItem reports whether row, a search_term_queue row, queues an own row's item:
// its kind names the item's table (identifierQueueItemTables) and its item_id is the id of an own
// row of that table. A broadcast's message has no issue, so its queue row's owner columns hold
// nothing (identifierOwnerHeld).
func identifierOwnQueueItem(row identifierChangedRow, rows []identifierChangedRow, own []bool) bool {
	if row.table != "search_term_queue" {
		return false
	}
	image := row.after
	if image == nil {
		image = row.before
	}
	kind, _ := identifierLeafText(image["kind"])
	item, _ := identifierLeafText(image["item_id"])
	table := identifierQueueItemTables[kind]
	if table == "" || item == "" {
		return false
	}
	for j, other := range rows {
		if !own[j] || other.table != table {
			continue
		}
		if key, ok := identifierPrimaryKeyValues(other); ok && len(key) == 1 && key[0].column == "id" && key[0].value == item {
			return true
		}
	}
	return false
}

const identifierGraphTuplesTable = "graph_tuples"

// identifierOwnGraphTuple reports whether row, a graph_tuples row, is the request's own: its from
// node (from_kind, from_id) is an own graph_nodes row of rows or has an identifier of the request
// or its answer for its id, or is a block whose address is one of blocks
// (identifierOwnDecisionBlocks) and the tuple's source_event is an own events row of rows; and its
// to node (to_kind, to_id), where a graph_nodes row of rows created it in the window, is own too,
// so an edge to a new node of another owner fails. A tuple's key is its serial seq, which no own
// row holds (20261109013400_graph_store.up.sql:52-61 at B d00d0711).
func identifierOwnGraphTuple(row identifierChangedRow, rows []identifierChangedRow, own []bool, identifiers, blocks map[string]bool) bool {
	image := row.after
	if image == nil {
		image = row.before
	}
	field := func(image map[string]any, column string) string {
		value, _ := identifierLeafText(image[column])
		return value
	}
	imageOf := func(other identifierChangedRow) map[string]any {
		if other.after == nil {
			return other.before
		}
		return other.after
	}
	isNode := func(other identifierChangedRow, kind, id string) bool {
		node := imageOf(other)
		return other.table == "graph_nodes" && field(node, "kind") == kind && field(node, "id") == id
	}
	ownNode := func(kind, id string) bool {
		if id != "" && identifiers[id] {
			return true
		}
		for j, other := range rows {
			if own[j] && isNode(other, kind, id) {
				return true
			}
		}
		return false
	}
	ownEvent := func(id string) bool {
		for j, other := range rows {
			if own[j] && other.table == "events" && id != "" && field(imageOf(other), "id") == id {
				return true
			}
		}
		return false
	}
	fromKind, fromID := field(image, "from_kind"), field(image, "from_id")
	fromOwn := ownNode(fromKind, fromID) || fromKind == refs.BlockNodeKind && blocks[fromID] && ownEvent(field(image, "source_event"))
	toKind, toID := field(image, "to_kind"), field(image, "to_id")
	created := slices.ContainsFunc(rows, func(other identifierChangedRow) bool { return other.before == nil && isNode(other, toKind, toID) })
	return fromOwn && (!created || ownNode(toKind, toID))
}

// identifierOwnDecisionBlocks is the block address of each own decision keep of rows, as B forms a
// keep's block node from its document's ref key and its block id (refs.BlockAddress,
// block_nodes.go:27 at W 6cece6d2, B d00d0711 and H; its keep tuples, api/decisions.go:300-322 at B):
// a keep of a document the request named, by its id or its issue's key, at a block id the request
// sent, where the read beside the window's snapshots (identifierRequestEffectDelta.DecisionBlocks)
// found that document holding the block. A window that changed artifacts or document_blocks gives
// none, and its own keeps are named (identifierDecisionKeepProblems).
func identifierOwnDecisionBlocks(rows []identifierChangedRow, own []bool, facts identifierRequestFacts, delta *identifierRequestEffectDelta) map[string]bool {
	if identifierDocumentsMoved(delta) {
		return nil
	}
	blocks := map[string]bool{}
	for i, row := range rows {
		artifact, block, ok := identifierDecisionKeepOf(row)
		if !own[i] || !ok {
			continue
		}
		read, found := delta.DecisionBlocks[artifact+"/"+block]
		named := facts.sent[artifact] || read.IssueKey != "" && facts.sent[read.IssueKey]
		if found && read.Held && named && facts.sent[block] {
			blocks[refs.BlockAddress(read.RefKey, block)] = true
		}
	}
	return blocks
}

// identifierDecisionKeepProblems names each own decision keep of rows whose block address the
// window cannot give as the request found it: every one, where the window changed a row of
// artifacts or document_blocks, which the table guard then does not hold unchanged; else one whose
// document no snapshot read (identifierReadDecisionBlocks).
func identifierDecisionKeepProblems(rows []identifierChangedRow, own []bool, delta *identifierRequestEffectDelta) []string {
	var problems []string
	moved := identifierDocumentsMoved(delta)
	for i, row := range rows {
		artifact, block, ok := identifierDecisionKeepOf(row)
		if !own[i] || !ok {
			continue
		}
		if _, read := delta.DecisionBlocks[artifact+"/"+block]; moved {
			problems = append(problems, row.name+": is an own decision keep in a window that changed artifacts or document_blocks, so its block's address is not read as the request found it")
		} else if !read {
			problems = append(problems, row.name+": is an own decision keep whose document and block no snapshot read beside the window")
		}
	}
	return problems
}

// identifierDecisionKeepOf is row's artifact_id and block_id, where row is a decision_keeps row.
func identifierDecisionKeepOf(row identifierChangedRow) (artifact, block string, ok bool) {
	if row.table != "decision_keeps" {
		return "", "", false
	}
	image := row.after
	if image == nil {
		image = row.before
	}
	artifact, _ = identifierLeafText(image["artifact_id"])
	block, _ = identifierLeafText(image["block_id"])
	return artifact, block, true
}

// identifierDocumentsMoved reports whether delta changed a row of artifacts or document_blocks.
func identifierDocumentsMoved(delta *identifierRequestEffectDelta) bool {
	return len(delta.Tables["artifacts"]) > 0 || len(delta.Tables["document_blocks"]) > 0
}

// identifierNodeOfPath reports whether row is the graph node a node route names by its
// `dispatch://` address in its {id} parameter, pathID: the node settle and state routes read that
// address and find the node row, keyed by its kind and bare id (node_state.go:329-347 at B
// ccd91893), so the row is the request's own where the store reference of its kind and id
// (refs.StoreRef, reasoning_nodes.go:345 at W 6cece6d2, :368 at B and H) equals pathID.
func identifierNodeOfPath(row identifierChangedRow, pathID string) bool {
	if row.table != "graph_nodes" || pathID == "" {
		return false
	}
	image := row.after
	if image == nil {
		image = row.before
	}
	kind, _ := identifierLeafText(image["kind"])
	id, _ := identifierLeafText(image["id"])
	return kind != "" && id != "" && refs.StoreRef(kind, id) == pathID
}

const identifierCoverageCountsTable = "search_coverage_counts"

// identifierCountedKinds is each class of search_coverage_counts that search_coverage_count_rows
// keeps for a table no search index holds, by the table whose statements' rows it counts, plus one
// for each row inserted and minus one for each deleted, with an empty model and matched and dead
// false (20261124011834_search_coverage_counts.up.sql:352-363, triggers :461-509 at B d00d0711).
var identifierCountedKinds = map[string]string{
	"document_version": "artifact_versions",
	"component":        "components",
	"result":           "check_results",
	"handoff":          "handoffs",
}

// identifierCoverageIssuesTable is the table whose rows hold each issue's coverage class, which
// search_coverage_issue_classes moves the issue class counters by: for each row it changes, minus
// one for its old class and plus one for its new, each only where that image has text
// (20261124011834_search_coverage_counts.up.sql:274-295, trigger :512, at B d00d0711 and H).
const identifierCoverageIssuesTable = "search_coverage_issues"

// identifierCoverageCountsOwn marks each search_coverage_counts row whose change is exactly the
// request's own: a class whose items alone moved, and by exactly what the request's own rows move
// it by. A class of identifierCountedKinds moves by the own rows of its table the window added less
// those it deleted; a class of the issue kind by the class moves of the own search_coverage_issues
// rows (identifierIssueClassMove). The opening settle waits until no delta row is left and the
// closing one until the window's own are gone (r4AwaitDuePasses, r4SettleRules), so a fold inside
// the window folds only its own; a recount, which replaces a class's count by the rows committed
// (embedqueue/counts.go recountStatement at B), moves a true count by the same.
func identifierCoverageCountsOwn(rows []identifierChangedRow, own []bool) {
	items := func(image map[string]any) (int64, bool) {
		if image == nil {
			return 0, true
		}
		n, err := strconv.ParseInt(fmt.Sprint(image["items"]), 10, 64)
		return n, err == nil
	}
	for i, row := range rows {
		if row.table != identifierCoverageCountsTable || row.after == nil {
			continue
		}
		if row.before != nil && slices.ContainsFunc(sortedMapKeys(row.before, row.after), func(column string) bool {
			return column != "items" && !jsonEqualExact(row.before[column], row.after[column])
		}) {
			continue
		}
		var want int64
		kind, _ := row.after["kind"].(string)
		if table, counted := identifierCountedKinds[kind]; counted {
			if row.after["model"] != "" || row.after["matched"] != false || row.after["dead"] != false {
				continue
			}
			for j, other := range rows {
				switch {
				case !own[j] || other.table != table:
				case other.before == nil && other.after != nil:
					want++
				case other.before != nil && other.after == nil:
					want--
				}
			}
		} else if kind == "issue" {
			want = identifierIssueClassMove(row.after, rows, own)
		} else {
			continue
		}
		was, okWas := items(row.before)
		now, okNow := items(row.after)
		if okWas && okNow && want != 0 && now-was == want {
			own[i] = true
		}
	}
}

// identifierIssueClassMove is how far the own search_coverage_issues rows of rows move the issue
// class of counter, a search_coverage_counts image: minus one for each such row's old image and plus
// one for its new image that has text and stands in counter's (model, matched, dead), as
// search_coverage_issue_classes writes its deltas (identifierCoverageIssuesTable).
func identifierIssueClassMove(counter map[string]any, rows []identifierChangedRow, own []bool) int64 {
	inClass := func(image map[string]any) bool {
		return image != nil && image["has_text"] == true && jsonEqualExact(image["model"], counter["model"]) &&
			jsonEqualExact(image["matched"], counter["matched"]) && jsonEqualExact(image["dead"], counter["dead"])
	}
	var move int64
	for j, other := range rows {
		if !own[j] || other.table != identifierCoverageIssuesTable {
			continue
		}
		if inClass(other.before) {
			move--
		}
		if inClass(other.after) {
			move++
		}
	}
	return move
}

// identifierJoinValues is each value a row holds in either image that names a resource
// (identifierNamesResource), and so can be another row's primary key. A number under a sequence
// member counts a log's events, so it joins no row. A string holding whitespace is free text and
// joins none either, unless it is byte for byte a value the request sent in one of its identifier
// slots (slots), line ending included: a session a body named with its form's CR or LF, which the
// rows naming that session keep as sent.
func identifierJoinValues(row identifierChangedRow, slots map[string]bool) map[string]bool {
	held := map[string]bool{}
	for _, image := range []map[string]any{row.before, row.after} {
		identifierLeaves("", image, func(member, leaf string) {
			if !identifierNamesResource(member, leaf) || (strings.ContainsFunc(leaf, unicode.IsSpace) && !slots[leaf]) {
				return
			}
			if _, err := strconv.ParseInt(leaf, 10, 64); err == nil && (member == "seq" || strings.HasSuffix(member, "_seq")) {
				return
			}
			held[leaf] = true
		})
	}
	return held
}

// identifierKeyPart is one column of a row's primary key and the value the row's image holds there.
type identifierKeyPart struct{ column, value string }

// identifierPrimaryKeyValues is each column of row's primary key with its value, as the row's own
// image holds it. The window wrote the key as column=value for each column of the primary key the
// stack's own catalog gives the table (captureSchemaRows, identifierRequestEffectsDelta), so the
// columns are the ones whose parts, joined by commas in some order, give exactly the key; a key no
// columns of the image give is a table with no primary key, whose row joins nothing.
func identifierPrimaryKeyValues(row identifierChangedRow) ([]identifierKeyPart, bool) {
	image := row.after
	if image == nil {
		image = row.before
	}
	if row.key == "" || image == nil {
		return nil, false
	}
	var match func(rest string, used map[string]bool) ([]identifierKeyPart, bool)
	match = func(rest string, used map[string]bool) ([]identifierKeyPart, bool) {
		for _, column := range slices.Sorted(maps.Keys(image)) {
			value, ok := identifierLeafText(image[column])
			if used[column] || !ok {
				continue
			}
			part := fmt.Sprintf("%s=%v", column, image[column])
			if rest == part {
				return []identifierKeyPart{{column, value}}, true
			}
			if strings.HasPrefix(rest, part+",") {
				used[column] = true
				if tail, ok := match(rest[len(part)+1:], used); ok {
					return append([]identifierKeyPart{{column, value}}, tail...), true
				}
				delete(used, column)
			}
		}
		return nil, false
	}
	return match(row.key, map[string]bool{})
}

// identifierEmbeddingWindowKinds is each kind refs.writeWindows writes into
// embedding_window_states.kind, with the item kind whose id that build forms its owner_key from, or
// "" for a document's, whose owner_key is its artifact id. At W 6cece6d2, B d00d0711 and H the
// insert writes $1 (refs/blocks.go:1351 at W, :1404 at B and H): DocumentWindowKind (:1141, written
// with the artifact id at :1201 at W, :1247 at B and H), or ItemKind.WindowKind
// (refs/item_blocks.go:114-119, written at :332, and at :1352 at W, :1581 at B and H) with
// ItemKind.WindowOwnerKey's `<kind>/<uuid>` (:135-137).
var identifierEmbeddingWindowKinds = map[string]string{
	"document_block": "",
	"comment_block":  "comment",
	"message_block":  "message",
	"ask_part":       "ask",
}

// identifierKeyHeld reports whether key, a row of table's primary key, is one held, the values of
// one own row, names: each column's value held, but for the table's qualifier columns
// (identifierQualifierColumns), and at least one column held; or, for an embedding_window_states
// row whose kind is one its build's insert writes (identifierEmbeddingWindowKinds), an owner_key
// held or formed as that build forms it from that kind and a held id (identifierWindowOwnerHeld).
func identifierKeyHeld(table string, key []identifierKeyPart, held map[string]bool) bool {
	if table == "embedding_window_states" && len(key) == 2 {
		values := map[string]string{key[0].column: key[0].value, key[1].column: key[1].value}
		if _, written := identifierEmbeddingWindowKinds[values["kind"]]; written {
			return identifierWindowOwnerHeld(values["kind"], values["owner_key"], held)
		}
	}
	resources := 0
	for _, part := range key {
		if slices.Contains(identifierQualifierColumns[table], part.column) {
			continue
		}
		if !held[part.value] {
			return false
		}
		resources++
	}
	return resources > 0
}

// identifierWindowOwnerHeld reports whether held, the values of one own row, names owner, an item's
// owner under kind as refs' windows and the meaning vector triggers both write it: a document's
// artifact id held, or the `<kind>/<uuid>` formed from kind's item and a held id
// (identifierEmbeddingWindowKinds).
func identifierWindowOwnerHeld(kind, owner string, held map[string]bool) bool {
	item, written := identifierEmbeddingWindowKinds[kind]
	if !written {
		return false
	}
	id, formed := strings.CutPrefix(owner, item+"/")
	return held[owner] || (item != "" && formed && held[id])
}

// identifierOwnOwnerRepair reports whether row is a meaning_vectors_owner_repairs row the request
// added for a post an own row holds: meaning_vectors_owner_changed inserts one in the post's own
// transaction as a delete takes the post out of its project, under the post's window kind and the
// owner the window names, `comment/<uuid>` or `message/<uuid>` (meaning_vectors_owner_changed,
// migration 20261215213326:69-103 at B d00d0711 and H). Its key is an identity of its own, which no
// own row holds.
func identifierOwnOwnerRepair(row identifierChangedRow, named []map[string]bool) bool {
	if row.table != "meaning_vectors_owner_repairs" || row.before != nil || row.after == nil {
		return false
	}
	kind, _ := row.after["kind"].(string)
	owner, _ := row.after["owner_id"].(string)
	return slices.ContainsFunc(named, func(held map[string]bool) bool { return identifierWindowOwnerHeld(kind, owner, held) })
}

// identifierOwnTextTree reports whether row is a text_trees row the request added for a text an own
// row holds (texts): its key is the text's address as that build computes it, the sum pmdoc.TextSum,
// the mode, and pmdoc.DisplayTreeVersion, and its tree is pmdoc.DisplayTreeToStore of the text in
// that mode (texttrees/texttrees.go:149-153, and the insert storeTreesQuery at :226-231, run at :217,
// at B ccd91893 and H; :158-162 and :210-215 at W 6cece6d2). B's and H's pmdoc differ only in a move
// of the lone-CR helpers and both stand at DisplayTreeVersion 10 (pmdoc/display_tree_version.go:30),
// so this package's reading is theirs; W's version 8 is not, and no row of it is own here.
func identifierOwnTextTree(row identifierChangedRow, texts map[string]bool) bool {
	if row.table != "text_trees" || row.before != nil || row.after == nil {
		return false
	}
	sumText, _ := row.after["sum"].(string)
	treeText, _ := row.after["tree"].(string)
	sum, sumOK := identifierByteaHex(sumText)
	tree, treeOK := identifierByteaHex(treeText)
	mode, modeErr := strconv.Atoi(fmt.Sprint(row.after["mode"]))
	version, versionErr := strconv.Atoi(fmt.Sprint(row.after["version"]))
	if !sumOK || !treeOK || modeErr != nil || versionErr != nil || version != pmdoc.DisplayTreeVersion {
		return false
	}
	for text := range texts {
		if address := pmdoc.TextSum(text); bytes.Equal(address[:], sum) && bytes.Equal(pmdoc.DisplayTreeToStore(text, pmdoc.DisplayMode(mode)), tree) {
			return true
		}
	}
	return false
}

const identifierDeliveryChangesTable = "delivery_changes"

// identifierDeliveryChangesOwn marks the delivery_changes rows the request's own rows logged. The
// table holds no id of the row a change names (0100_delivery_changes.up.sql:19-28, the same at W
// 6cece6d2, B d00d0711 and H), so its rows are judged on their own table, kind by kind: an insert
// of the one row delivery_change_log writes, of its kind and every other column null (0100:31-37),
// with a seq past seqBefore, the highest the snapshot before the window held, for each own change
// its trigger logs (identifierDeliveryChangeKinds). Where a kind's inserts are not exactly one for
// each such change, none of that kind is own.
func identifierDeliveryChangesOwn(rows []identifierChangedRow, own []bool, seqBefore int64) {
	for kind, loggedChange := range identifierDeliveryChangeKinds {
		changes := 0
		for i, row := range rows {
			if own[i] && loggedChange(row) {
				changes++
			}
		}
		var logged []int
		for i, row := range rows {
			if row.table == identifierDeliveryChangesTable && identifierDeliveryChangeRow(row, kind, seqBefore) {
				logged = append(logged, i)
			}
		}
		if len(logged) != changes {
			continue
		}
		for _, i := range logged {
			own[i] = true
		}
	}
}

// identifierDeliveryChangeKinds reports, by the kind delivery_change_log writes, whether a row's
// change is one its trigger logs: session_group for every insert and delete of a
// delivery_session_groups row (its trigger, 0104:3-4) or a delivery_session_group_members row
// (0105:4-5; a group's delete deletes its members by cascade, 0093:27), and an update that moves a
// column other than updated_at (0100_delivery_changes.up.sql:88-92); settings for every insert and
// delete of the delivery_settings row, and an update that moves a column other than its freshness
// columns (0156_delivery_settings_notify.up.sql:15-22, its trigger 0106:4-5).
var identifierDeliveryChangeKinds = map[string]func(identifierChangedRow) bool{
	"session_group": func(row identifierChangedRow) bool {
		return (row.table == "delivery_session_groups" || row.table == "delivery_session_group_members") && identifierChangeMoves(row, "updated_at")
	},
	"settings": func(row identifierChangedRow) bool {
		return row.table == "delivery_settings" && identifierChangeMoves(row, "last_event_at", "last_reconcile_at", "last_error", "updated_at")
	},
}

// identifierChangeMoves reports whether row was inserted or deleted, or moved a column other than
// ignored.
func identifierChangeMoves(row identifierChangedRow, ignored ...string) bool {
	if row.before == nil || row.after == nil {
		return true
	}
	for _, column := range sortedMapKeys(row.before, row.after) {
		if !slices.Contains(ignored, column) && !jsonEqualExact(row.before[column], row.after[column]) {
			return true
		}
	}
	return false
}

// identifierDeliveryChangeRow reports whether row is an insert of the change row of kind
// delivery_change_log writes, with a seq past seqBefore.
func identifierDeliveryChangeRow(row identifierChangedRow, kind string, seqBefore int64) bool {
	if row.before != nil || row.after == nil || row.after["kind"] != kind {
		return false
	}
	for _, column := range []string{"run_kind", "repo", "ref", "t_old", "t_new"} {
		if row.after[column] != nil {
			return false
		}
	}
	seq, err := strconv.ParseInt(fmt.Sprint(row.after["seq"]), 10, 64)
	return err == nil && seq > seqBefore
}

// identifierOwnRowProblems is main-control's judgment of the rows one request changed in its
// window (delta), a whole-schema window of B no other build's window is compared with: rows change
// only in may, the tables its caller lets this request change (identifierMayChange), so a refused
// form changes nothing beyond the keyed layer's stored refusal and a change in any other table,
// one no snapshot of the case names among them, fails; and each changed row is the request's own
// (identifierJudgeOwnRows), the identities its credential carries (r4CredentialIdentities) among
// what it names. The values a changed row holds are not judged here: refusal-build sends
// every form main-control runs to B and compares B's rows with W's column by column under the
// comparator's bindings (identifierRefusalBuildComparesWToB), which a one-sided rule could only
// repeat without them.
func identifierOwnRowProblems(req identifierBuiltRequest, ans httpAnswer, delta *identifierRequestEffectDelta, may []string) []string {
	facts, err := identifierRequestFactsOf(req, r4CredentialIdentities(req.Credential), ans)
	if err != nil {
		return []string{err.Error()}
	}
	return identifierJudgeOwnRows(facts, ans, delta, may, nil)
}

// identifierOwnWriteProblems judges an H-only request's window (r4RequireOwnWrites), which no other
// build's window is compared with: the table and own-row rules (identifierJudgeOwnRows), and each
// value the request wrote, every column of an added row and each changed column of an updated
// one, at any depth of a JSON column, is a value of the request's input or of its answer
// (identifierRequestFacts), the request's or the answer's exact bytes, a time or UTC day inside
// the window (the clock rule), or, in a row the request added, exactly the column's constant
// default where defaulted answers one (identifierDefaulted): a column the build itself writes, even
// with a constant, is the handler's and not the default. A problem names its table and column and
// the row by a digest of its key, never a value.
func identifierOwnWriteProblems(req identifierBuiltRequest, credential []string, ans httpAnswer, delta *identifierRequestEffectDelta, may []string, defaulted func(table, column string) (string, bool)) []string {
	facts, err := identifierRequestFactsOf(req, credential, ans)
	if err != nil {
		return []string{err.Error()}
	}
	exactBytes := func(b []byte) bool {
		return bytes.Equal(b, ans.body) || bytes.Equal(b, []byte(req.Body))
	}
	explained := func(def string, hasDef bool, leaf any) bool {
		if raw, ok := leaf.(identifierRawJSONBytes); ok {
			// A stored answer's bytes: equal to the answer's, or JSON whose every value the
			// payload's decoded sibling (identifierEffectPayload) has judged one by one.
			return exactBytes(raw) || json.Valid(raw)
		}
		text, ok := identifierLeafText(leaf)
		if !ok {
			return false
		}
		if facts.input[text] || facts.answered[text] || (hasDef && text == def) {
			return true
		}
		s, isString := leaf.(string)
		if !isString {
			return false
		}
		if s == req.Body || s == string(ans.body) {
			return true
		}
		if b, ok := identifierByteaHex(s); ok {
			return exactBytes(b)
		}
		if identifierUTCDay(s) {
			return s >= delta.Window.Start.UTC().Format(time.DateOnly) && s <= delta.Window.End.UTC().Format(time.DateOnly)
		}
		at, err := time.Parse(time.RFC3339Nano, s)
		return err == nil && delta.Window.contains(at)
	}
	var valueProblems []string
	problems := identifierJudgeOwnRows(facts, ans, delta, may, func(table, rowName string, before, after map[string]any) {
		for _, column := range slices.Sorted(maps.Keys(after)) {
			if before != nil && jsonEqualExact(before[column], after[column]) {
				continue
			}
			var def string
			hasDef := false
			if before == nil && defaulted != nil {
				def, hasDef = defaulted(table, column)
			}
			identifierWrittenValues(column, after[column], func(path string, leaf any) {
				if !explained(def, hasDef && path == column, leaf) {
					valueProblems = append(valueProblems, fmt.Sprintf("%s column %s: a value (%T) the request did not set", rowName, path, leaf))
				}
			})
		}
	})
	return append(problems, valueProblems...)
}

// identifierNamesResource reports whether an answer's value names a resource the request may have
// written: a string that is neither a route word nor a time, or a number under a member that holds
// an id or a sequence.
func identifierNamesResource(member, leaf string) bool {
	if _, err := strconv.ParseInt(leaf, 10, 64); err == nil {
		return member == "id" || member == "seq" || strings.HasSuffix(member, "_id") || strings.HasSuffix(member, "_seq")
	}
	if leaf == "true" || leaf == "false" || identifierRouteWordRe.MatchString(leaf) || identifierUTCDay(leaf) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, leaf)
	return err != nil
}

// identifierUTCDay reports whether s is a date as Postgres writes a date column: YYYY-MM-DD.
func identifierUTCDay(s string) bool {
	day, err := time.Parse(time.DateOnly, s)
	return err == nil && day.Format(time.DateOnly) == s
}

// identifierLeaves calls leaf with the text of each scalar of v at any depth (a string, a number as
// JSON writes it, a boolean) and the name of the member that holds it, or of the nearest member
// above an array.
func identifierLeaves(member string, v any, leaf func(member, text string)) {
	switch node := v.(type) {
	case map[string]any:
		for key, child := range node {
			identifierLeaves(key, child, leaf)
		}
	case []any:
		for _, child := range node {
			identifierLeaves(member, child, leaf)
		}
	default:
		if text, ok := identifierLeafText(node); ok {
			leaf(member, text)
		}
	}
}

func identifierLeafText(v any) (string, bool) {
	switch value := v.(type) {
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	case bool:
		return strconv.FormatBool(value), true
	}
	return "", false
}

// identifierWrittenValues calls written with each value a column was given, at its path below the
// column: the column's own scalar, or each scalar and byte string inside it. A null is no value
// written.
func identifierWrittenValues(path string, v any, written func(path string, leaf any)) {
	switch node := v.(type) {
	case nil:
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(node)) {
			identifierWrittenValues(path+"."+key, node[key], written)
		}
	case []any:
		for i, child := range node {
			identifierWrittenValues(fmt.Sprintf("%s[%d]", path, i), child, written)
		}
	default:
		written(path, node)
	}
}

// TestIdentifierOwnWriteDefaultsHoldOnlyUnwrittenColumns holds the H-only oracle
// (identifierOwnWriteProblems) to its rule for a column's default, under which a stored value is
// the schema's and not the handler's only where the handler never sets that column: a row the
// request added may hold, in a column the build never writes, exactly that column's constant
// default; the same constant in a column the build writes is the handler's and fails, a different
// constant in the defaulted column fails, and an updated row takes no default.
func TestIdentifierOwnWriteDefaultsHoldOnlyUnwrittenColumns(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues/IDRF-9/comments", Body: `{"body":"hi"}`}
	ans := httpAnswer{status: http.StatusCreated, header: http.Header{}, body: []byte(`{"id":"c-1"}`)}
	defaulted := func(table, column string) (string, bool) {
		if table == "comments" && column == "state" {
			return "open", true
		}
		return "", false
	}
	judge := func(columns map[string]any) []string {
		delta := &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"comments": {{Key: "id=c-1", Columns: columns}}},
			Window: identifierTimeWindow{Start: at, End: at.Add(time.Second)},
		}
		return identifierOwnWriteProblems(req, nil, ans, delta, []string{"comments"}, defaulted)
	}
	added := func(state, pinned any) map[string]any {
		return map[string]any{"operation": "added", "after": map[string]any{"id": "c-1", "body": "hi", "state": state, "pinned": pinned}}
	}
	if problems := judge(added("open", nil)); len(problems) != 0 {
		t.Fatalf("the default of an unwritten column in an added row must hold: %v", problems)
	}
	if problems := judge(added("closed", nil)); len(problems) != 1 || !strings.Contains(problems[0], "column state") {
		t.Fatalf("a constant other than the default in the defaulted column must fail: %v", problems)
	}
	if problems := judge(added("open", false)); len(problems) != 1 || !strings.Contains(problems[0], "column pinned") {
		t.Fatalf("the default's constant in a column the build writes must fail: %v", problems)
	}
	changed := map[string]any{"operation": "changed",
		"before": map[string]any{"id": "c-1", "body": "hi", "state": "draft"},
		"after":  map[string]any{"id": "c-1", "body": "hi", "state": "open"}}
	if problems := judge(changed); len(problems) != 1 || !strings.Contains(problems[0], "column state") {
		t.Fatalf("an updated row takes no default: %v", problems)
	}
}

// TestIdentifierMainControlJudgesTablesAndOwnRowsAlone holds main-control's oracle
// (identifierOwnRowProblems) to its four rules and to no rule of the values a row holds: a row whose
// server-derived columns hold values the request never sent passes, where the H-only oracle
// (identifierOwnWriteProblems) fails it; and it fails a change in a table outside the request's
// set, a row with no identifier of the request, a refused form that wrote a row, and a change in a
// table no snapshot of the case names. A revoke of the token the request names passes beside the
// presented token's use, which the window's own-request rule holds and this oracle leaves out; the
// same revoke by a refused form fails, its use still left out.
func TestIdentifierMainControlJudgesTablesAndOwnRowsAlone(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues/IDRF-9/comments", Body: `{"body":"hi"}`,
		IdempotencyKey: "k-1", ExtraTables: []string{"comments"}}
	accepted := httpAnswer{status: http.StatusCreated, header: http.Header{}, body: []byte(`{"id":"c-1"}`)}
	refused := httpAnswer{status: http.StatusBadRequest, header: http.Header{}, body: []byte(`{"code":"BAD_INPUT","error":"no"}`)}
	window := func(tables map[string][]r4TableRow) *identifierRequestEffectDelta {
		return &identifierRequestEffectDelta{Tables: tables, Window: identifierTimeWindow{Start: at, End: at.Add(time.Second)}}
	}
	added := func(after map[string]any) []r4TableRow {
		return []r4TableRow{{Key: fmt.Sprint(after["id"]), Columns: map[string]any{"operation": "added", "after": after}}}
	}
	derived := window(map[string][]r4TableRow{
		"comments":    added(map[string]any{"id": "c-1", "body": "hi", "kind": "server-derived", "seq": json.Number("41")}),
		"events":      added(map[string]any{"id": json.Number("7"), "type": "comment.created", "payload": map[string]any{"comment_id": "c-1", "changed": []any{"body"}}}),
		"graph_nodes": added(map[string]any{"id": "c-1", "kind": "comment"}),
	})
	may := identifierMayChange(req, accepted, false)
	if problems := identifierOwnRowProblems(req, accepted, derived, may); len(problems) != 0 {
		t.Fatalf("rows of the request's own whose columns hold server-derived values must pass: %v", problems)
	}
	if problems := identifierOwnWriteProblems(req, nil, accepted, derived, may, nil); len(problems) == 0 {
		t.Fatal("the H-only oracle must still judge each value the request wrote")
	}

	for _, c := range []struct {
		name  string
		ans   httpAnswer
		may   []string
		delta *identifierRequestEffectDelta
		want  string
	}{
		{"a table outside the request's set", refused, identifierMayChange(req, refused, true),
			window(map[string][]r4TableRow{"comments": added(map[string]any{"id": "c-1", "body": "hi"})}), "table comments"},
		{"a row with no identifier of the request", accepted, may,
			window(map[string][]r4TableRow{"comments": added(map[string]any{"id": "c-2", "body": "other"})}), "holds no identifier"},
		{"a refused form that wrote a row", refused, identifierMayChange(req, refused, false),
			window(map[string][]r4TableRow{"request_keys": added(map[string]any{"id": "k-1", "status": json.Number("400")})}), "table request_keys"},
		{"a change in a table no snapshot names", accepted, may,
			window(map[string][]r4TableRow{"artifact_versions": added(map[string]any{"id": "c-1"})}), "table artifact_versions"},
	} {
		problems := identifierOwnRowProblems(req, c.ans, c.delta, c.may)
		if len(problems) != 1 || !strings.Contains(problems[0], c.want) {
			t.Errorf("%s must fail main-control, naming %q: %v", c.name, c.want, problems)
		}
	}
	stored := window(map[string][]r4TableRow{"request_keys": added(map[string]any{"id": "k-1", "status": json.Number("400")})})
	if problems := identifierOwnRowProblems(req, refused, stored, identifierMayChange(req, refused, true)); len(problems) != 0 {
		t.Fatalf("a refusal the keyed layer stores under the request's own key must pass where the existing rule stores it: %v", problems)
	}
	revoke := identifierBuiltRequest{Method: http.MethodDelete, Path: "/api/v1/me/agent-tokens/tok-1", ExtraTables: []string{"agent_tokens"}}
	revoked := httpAnswer{status: http.StatusNoContent, header: http.Header{}}
	changed := func(id, column string) r4TableRow {
		return r4TableRow{Key: "id=" + id, Columns: map[string]any{"operation": "changed",
			"before": map[string]any{"id": id, column: nil}, "after": map[string]any{"id": id, column: at.Format(time.RFC3339Nano)}}}
	}
	tokens := window(map[string][]r4TableRow{"agent_tokens": {changed("tok-own", "last_used_at"), changed("tok-1", "revoked_at")}})
	if problems := identifierOwnRowProblems(revoke, revoked, tokens, identifierMayChange(revoke, revoked, false)); len(problems) != 0 {
		t.Fatalf("a revoke of the token the request names, beside the presented token's use, must pass: %v", problems)
	}
	if problems := identifierOwnRowProblems(revoke, refused, tokens, identifierMayChange(revoke, refused, false)); len(problems) != 1 || !strings.Contains(problems[0], "table agent_tokens: 1 rows") {
		t.Fatalf("a refused form's revoke must fail main-control, its token's use left out: %v", problems)
	}
}

// TestIdentifierOwnRowsJoinTheRowsTheyName holds the own-row rule's join to its bounds: a delete of
// an artifact owns its event, and through the event the issue row its last_seq moves and the
// issue_sessions row its session actor adds, each primary key held whole by the event; and it owns
// no changed row of another artifact of the issue, no row of another issue, no row reached only
// through a row that is not its own, no issue_sessions row of a session other than the event's
// actor, no row that only names an own row, and no row whose key the event holds only as a count.
func TestIdentifierOwnRowsJoinTheRowsTheyName(t *testing.T) {
	t.Parallel()
	req := identifierBuiltRequest{Method: http.MethodDelete, Path: "/api/v1/artifacts/a-1", ExtraTables: []string{"artifacts", "artifact_deletions", "issue_sessions", "comments"}}
	ans := httpAnswer{status: http.StatusNoContent, header: http.Header{}}
	may := identifierMayChange(req, ans, false)
	row := func(key string, before, after map[string]any) r4TableRow {
		operation := "changed"
		if before == nil {
			operation = "added"
		}
		return r4TableRow{Key: key, Columns: map[string]any{"operation": operation, "before": before, "after": after}}
	}
	issue := func(key string, seq int) map[string]any {
		return map[string]any{"key": key, "project_key": "IDRF", "last_seq": json.Number(strconv.Itoa(seq))}
	}
	own := map[string][]r4TableRow{
		"events": {row("id=7", nil, map[string]any{"id": json.Number("7"), "type": "artifact.removed", "issue_key": "IDRF-9", "seq": json.Number("12"),
			"actor": map[string]any{"kind": "session", "id": "s-1"}, "payload": map[string]any{"artifact_id": "a-1", "note": "IDRF 5"}})},
		"artifact_deletions": {row("artifact_id=a-1", nil, map[string]any{"artifact_id": "a-1", "delete_count": json.Number("1")})},
		"issues":             {row("key=IDRF-9", issue("IDRF-9", 3), issue("IDRF-9", 4))},
		"issue_sessions": {row("issue_key=IDRF-9,session_id=s-1", nil,
			map[string]any{"issue_key": "IDRF-9", "session_id": "s-1", "first_seen_at": "2026-12-14T12:00:00Z"})},
	}
	judge := func(extra map[string][]r4TableRow) []string {
		tables := map[string][]r4TableRow{}
		for table, rows := range own {
			tables[table] = slices.Clone(rows)
		}
		for table, rows := range extra {
			tables[table] = append(tables[table], rows...)
		}
		return identifierOwnRowProblems(req, ans, &identifierRequestEffectDelta{Tables: tables}, may)
	}
	if problems := judge(nil); len(problems) != 0 {
		t.Fatalf("the issue row and the issue_sessions row the request's own event names must join it: %v", problems)
	}

	named := func(table, key string) string {
		return fmt.Sprintf("table %s row #%s ", table, sha256HexString(key)[:12])
	}
	for _, c := range []struct {
		name  string
		extra map[string][]r4TableRow
		fails []string
	}{
		{"a changed row of another artifact of the same issue",
			map[string][]r4TableRow{"artifacts": {row("id=a-2", map[string]any{"id": "a-2", "issue_key": "IDRF-9", "title": "old"}, map[string]any{"id": "a-2", "issue_key": "IDRF-9", "title": "new"})}},
			[]string{named("artifacts", "id=a-2")}},
		{"another issue's row",
			map[string][]r4TableRow{"issues": {row("key=IDRF-8", issue("IDRF-8", 1), issue("IDRF-8", 2))}},
			[]string{named("issues", "key=IDRF-8")}},
		{"a row reached only through a row that is not own",
			map[string][]r4TableRow{
				"artifacts": {row("id=a-2", map[string]any{"id": "a-2", "issue_key": "IDRF-7", "title": "old"}, map[string]any{"id": "a-2", "issue_key": "IDRF-7", "title": "new"})},
				"issues":    {row("key=IDRF-7", issue("IDRF-7", 1), issue("IDRF-7", 2))},
			},
			[]string{named("artifacts", "id=a-2"), named("issues", "key=IDRF-7")}},
		{"an issue_sessions row whose session is not the event's actor",
			map[string][]r4TableRow{"issue_sessions": {row("issue_key=IDRF-9,session_id=s-2", nil, map[string]any{"issue_key": "IDRF-9", "session_id": "s-2", "first_seen_at": "2026-12-14T12:00:00Z"})}},
			[]string{named("issue_sessions", "issue_key=IDRF-9,session_id=s-2")}},
		{"a row that only names an own row",
			map[string][]r4TableRow{"comments": {row("id=c-9", nil, map[string]any{"id": "c-9", "issue_key": "IDRF-9", "artifact_id": "a-3"})}},
			[]string{named("comments", "id=c-9")}},
		{"a row whose key the event holds only as a count",
			map[string][]r4TableRow{"events": {row("id=12", nil, map[string]any{"id": json.Number("12"), "type": "issue.updated", "issue_key": "IDRF-8"})}},
			[]string{named("events", "id=12")}},
		{"a row whose key the event holds only as free text",
			map[string][]r4TableRow{"issues": {row("key=IDRF 5", issue("IDRF 5", 1), issue("IDRF 5", 2))}},
			[]string{named("issues", "key=IDRF 5")}},
	} {
		problems := judge(c.extra)
		if len(problems) != len(c.fails) {
			t.Errorf("%s: want %d problems naming %q, got %v", c.name, len(c.fails), c.fails, problems)
			continue
		}
		for _, want := range c.fails {
			if !slices.ContainsFunc(problems, func(problem string) bool {
				return strings.HasPrefix(problem, want) && strings.Contains(problem, "holds no identifier")
			}) {
				t.Errorf("%s: no problem names %q: %v", c.name, want, problems)
			}
		}
	}
}

// TestIdentifierOwnRowsJoinAsTheirWritersFormThem holds the own-row rule's joins that read a value
// as its writer wrote it: a key holding a session the request's body sent with its form's line
// ending, but not one it never sent; an embedding_window_states key of a kind its build writes, its
// owner the artifact an own row holds or the `<kind>/<uuid>` its build forms from an own row's id,
// but not another kind's, nor one formed from another item kind or another id; a
// meaning_vectors_owner_repairs row the request added under its own post's window kind and owner,
// but not another post's, nor one under another item's kind or a kind no trigger queues, nor a
// repair the window updated; a text_trees row of a text an own row holds, but not of another text,
// nor a tree that is not the text's, nor one of another parser version; the tree of the reason each
// review route records, which each route declares (identifierRouteWriteTables), but not a tree of
// another text, nor one the route's compared set leaves out; and the delivery change rows logged
// for the request's own session-group rows, but not an update, a delete, an extra row or a seq at
// or below the window's first.
func TestIdentifierOwnRowsJoinAsTheirWritersFormThem(t *testing.T) {
	t.Parallel()
	row := func(key string, before, after map[string]any) r4TableRow {
		operation := "changed"
		switch {
		case before == nil:
			operation = "added"
		case after == nil:
			operation = "deleted"
		}
		return r4TableRow{Key: key, Columns: map[string]any{"operation": operation, "before": before, "after": after}}
	}
	ans := httpAnswer{status: http.StatusOK, header: http.Header{}}
	judge := func(req identifierBuiltRequest, seqBefore int64, tables map[string][]r4TableRow) []string {
		return identifierOwnRowProblems(req, ans, &identifierRequestEffectDelta{Tables: tables, DeliveryChangesSeqBefore: seqBefore}, identifierMayChange(req, ans, false))
	}
	named := func(table, key string) string {
		return fmt.Sprintf("table %s row #%s ", table, sha256HexString(key)[:12])
	}
	failsOnly := func(t *testing.T, name string, problems []string, want ...string) {
		t.Helper()
		if len(problems) != len(want) {
			t.Errorf("%s: want %d problems naming %q, got %v", name, len(want), want, problems)
			return
		}
		for _, prefix := range want {
			if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, prefix) }) {
				t.Errorf("%s: no problem names %q: %v", name, prefix, problems)
			}
		}
	}

	t.Run("a-session-the-body-sent-with-its-line-ending", func(t *testing.T) {
		sessions := func(sent, held string) []string {
			body, err := json.Marshal(map[string]any{"actor": map[string]string{"kind": "session", "id": sent}})
			if err != nil {
				t.Fatal(err)
			}
			req := identifierBuiltRequest{Method: http.MethodDelete, Path: "/api/v1/artifacts/a-1", Body: string(body), ExtraTables: []string{"issue_sessions"}}
			key := "issue_key=IDRF-9,session_id=" + held
			return judge(req, 0, map[string][]r4TableRow{
				"events": {row("id=7", nil, map[string]any{"id": json.Number("7"), "type": "artifact.removed", "issue_key": "IDRF-9",
					"actor": map[string]any{"kind": "session", "id": held}, "payload": map[string]any{"artifact_id": "a-1"}})},
				"issue_sessions": {row(key, nil, map[string]any{"issue_key": "IDRF-9", "session_id": held, "first_seen_at": "2026-12-14T12:00:00Z"})},
			})
		}
		for _, sent := range []string{"s-1\n", "s-1\r\n", "\rs-1", "s-\r1", "s-1\r"} {
			if problems := sessions(sent, sent); len(problems) != 0 {
				t.Errorf("%q: the issue_sessions row of the session the body sent must join the event naming it: %v", sent, problems)
			}
		}
		failsOnly(t, "a session holding whitespace the request did not send", sessions("s-1\n", "s-2\n"), named("issue_sessions", "issue_key=IDRF-9,session_id=s-2\n"))
	})

	t.Run("a-window-state-keyed-by-the-kind-its-build-writes", func(t *testing.T) {
		const comment, other, artifact = "0195d1a0-3242-7000-8000-0000000000a1", "0195d1a0-3242-7000-8000-0000000000a2", "0195d1a0-3242-7000-8000-0000000000a3"
		req := identifierBuiltRequest{Method: http.MethodDelete, Path: "/api/v1/comments/" + comment, ExtraTables: []string{"comments", "embedding_window_states"}}
		window := func(kind, owner string) []string {
			key := "kind=" + kind + ",owner_key=" + owner
			return judge(req, 0, map[string][]r4TableRow{
				"comments":                {row("id="+comment, map[string]any{"id": comment, "artifact_id": artifact, "body": "hi"}, map[string]any{"id": comment, "artifact_id": artifact, "body": ""})},
				"embedding_window_states": {row(key, nil, map[string]any{"kind": kind, "owner_key": owner, "block_state": "", "written_at": "2026-12-14T12:00:00Z"})},
			})
		}
		for _, c := range []struct{ kind, owner string }{{"comment_block", "comment/" + comment}, {"document_block", artifact}} {
			if problems := window(c.kind, c.owner); len(problems) != 0 {
				t.Errorf("%s %s: a window state its build keys by its kind and an own row's id must join: %v", c.kind, c.owner, problems)
			}
		}
		for _, c := range []struct{ name, kind, owner string }{
			{"another kind", "issue_block", "comment/" + comment},
			{"a kind whose item is another", "message_block", "comment/" + comment},
			{"another id", "comment_block", "comment/" + other},
		} {
			failsOnly(t, c.name, window(c.kind, c.owner), named("embedding_window_states", "kind="+c.kind+",owner_key="+c.owner))
		}
	})

	t.Run("an-owner-repair-queued-for-an-own-post", func(t *testing.T) {
		const message, other = "0195d1a0-3242-7000-8000-0000000000c1", "0195d1a0-3242-7000-8000-0000000000c2"
		req := identifierBuiltRequest{Method: http.MethodDelete, Path: "/api/v1/messages/" + message, ExtraTables: []string{"messages", "meaning_vectors_owner_repairs"}}
		repair := map[string]any{"id": json.Number("3"), "kind": "message_block", "owner_id": "message/" + message, "queued_at": "2026-12-14T12:00:00Z", "seen_at": nil}
		with := func(column string, value any) map[string]any {
			out := maps.Clone(repair)
			out[column] = value
			return out
		}
		repairs := func(changed r4TableRow) []string {
			return judge(req, 0, map[string][]r4TableRow{
				"messages": {row("id="+message, map[string]any{"id": message, "body": "hi", "deleted_at": nil},
					map[string]any{"id": message, "body": "", "deleted_at": "2026-12-14T12:00:00Z"})},
				"meaning_vectors_owner_repairs": {changed},
			})
		}
		if problems := repairs(row("id=3", nil, repair)); len(problems) != 0 {
			t.Errorf("the repair the delete queued for its own message must join it: %v", problems)
		}
		for _, c := range []struct {
			name    string
			changed r4TableRow
		}{
			{"another post's repair", row("id=3", nil, with("owner_id", "message/"+other))},
			{"a repair under a kind whose item is another", row("id=3", nil, with("kind", "comment_block"))},
			{"a repair under a kind no trigger queues", row("id=3", nil, with("kind", "issue_block"))},
			{"a repair the window updated", row("id=3", repair, with("seen_at", "2026-12-14T12:00:01Z"))},
		} {
			failsOnly(t, c.name, repairs(c.changed), named("meaning_vectors_owner_repairs", "id=3"))
		}
	})

	t.Run("a-text-tree-of-an-own-text", func(t *testing.T) {
		const comment, text = "0195d1a0-3242-7000-8000-0000000000b1", "A reply that *matters*.\n"
		req := identifierBuiltRequest{Method: http.MethodPatch, Path: "/api/v1/comments/" + comment, ExtraTables: []string{"comments", "text_trees"}}
		bytea := func(b []byte) string { return `\x` + hex.EncodeToString(b) }
		trees := func(of, treeOf string, version int) []string {
			sum := pmdoc.TextSum(of)
			key := fmt.Sprintf("sum=%s,mode=%d,version=%d", bytea(sum[:]), pmdoc.DisplayBody, version)
			return judge(req, 0, map[string][]r4TableRow{
				"comments": {row("id="+comment, map[string]any{"id": comment, "body": "before"}, map[string]any{"id": comment, "body": text})},
				"text_trees": {row(key, nil, map[string]any{"sum": bytea(sum[:]), "mode": json.Number(strconv.Itoa(int(pmdoc.DisplayBody))),
					"version": json.Number(strconv.Itoa(version)), "tree": bytea(pmdoc.DisplayTreeToStore(treeOf, pmdoc.DisplayBody)), "created_at": "2026-12-14T12:00:00Z"})},
			})
		}
		if problems := trees(text, text, pmdoc.DisplayTreeVersion); len(problems) != 0 {
			t.Fatalf("the stored tree of the text the request wrote must join its row: %v", problems)
		}
		for _, c := range []struct {
			name, of, treeOf string
			version          int
		}{
			{"a tree of a text no own row holds", "Another text.\n", "Another text.\n", pmdoc.DisplayTreeVersion},
			{"a tree that is not the text's", text, "Another text.\n", pmdoc.DisplayTreeVersion},
			{"a tree of another parser version", text, text, pmdoc.DisplayTreeVersion - 1},
		} {
			problems := trees(c.of, c.treeOf, c.version)
			if len(problems) != 1 || !strings.HasPrefix(problems[0], "table text_trees row #") {
				t.Errorf("%s must fail main-control at its text_trees row: %v", c.name, problems)
			}
		}
	})

	t.Run("the-reason-tree-of-each-review-route", func(t *testing.T) {
		const artifact, review, reason = "0195d1a0-3242-7000-8000-0000000000e1", "0195d1a0-3242-7000-8000-0000000000e2", "A revision is needed."
		bytea := func(b []byte) string { return `\x` + hex.EncodeToString(b) }
		for _, route := range []struct{ pattern, path string }{
			{"/api/v1/artifacts/{id}/reviews", "/api/v1/artifacts/" + artifact + "/reviews"},
			{"/api/v1/artifacts/{id}/versions/{number}/reviews", "/api/v1/artifacts/" + artifact + "/versions/1/reviews"},
			{"/api/v2/artifacts/{id}/reviews", "/api/v2/artifacts/" + artifact + "/reviews"},
		} {
			declared := identifierBuiltRequest{Method: http.MethodPost, Path: route.path,
				ExtraTables: identifierWithTables(identifierRouteWrites(http.MethodPost, route.pattern), []string{"artifact_reviews"})}
			undeclared := declared
			undeclared.ExtraTables = slices.DeleteFunc(slices.Clone(declared.ExtraTables), func(table string) bool { return table == "text_trees" })
			trees := func(req identifierBuiltRequest, of string) []string {
				sum := pmdoc.TextSum(of)
				key := fmt.Sprintf("sum=%s,mode=%d,version=%d", bytea(sum[:]), pmdoc.DisplayLatest, pmdoc.DisplayTreeVersion)
				return judge(req, 0, map[string][]r4TableRow{
					"artifact_reviews": {row("id="+review, nil, map[string]any{"id": review, "artifact_id": artifact, "state": "changes_requested", "reason": reason})},
					"text_trees": {row(key, nil, map[string]any{"sum": bytea(sum[:]), "mode": json.Number(strconv.Itoa(int(pmdoc.DisplayLatest))),
						"version": json.Number(strconv.Itoa(pmdoc.DisplayTreeVersion)), "tree": bytea(pmdoc.DisplayTreeToStore(of, pmdoc.DisplayLatest)), "created_at": "2026-12-14T12:00:00Z"})},
				})
			}
			if problems := trees(declared, reason); len(problems) != 0 {
				t.Errorf("POST %s: the tree of the reason the review recorded must join the review: %v", route.pattern, problems)
			}
			if problems := trees(declared, "Another reason."); len(problems) != 1 || !strings.HasPrefix(problems[0], "table text_trees row #") {
				t.Errorf("POST %s: a tree of a text no own row holds must fail at its text_trees row: %v", route.pattern, problems)
			}
			if problems := trees(undeclared, reason); len(problems) != 1 ||
				!strings.HasPrefix(problems[0], "table text_trees: 1 rows changed outside the tables this request may change") {
				t.Errorf("POST %s: the reason's tree where the compared set leaves out text_trees must fail naming the table: %v", route.pattern, problems)
			}
		}
	})

	t.Run("delivery-changes-of-the-request's-own-session-group-rows", func(t *testing.T) {
		const group = "0195d1a0-3242-7000-8000-0000000000d1"
		req := identifierBuiltRequest{Method: http.MethodDelete, Path: "/api/v1/delivery/session-groups/" + group,
			ExtraTables: []string{"delivery_session_groups", "delivery_session_group_members", "delivery_changes"}}
		change := func(seq int) map[string]any {
			return map[string]any{"seq": json.Number(strconv.Itoa(seq)), "at": "2026-12-14T12:00:00Z", "kind": "session_group",
				"run_kind": nil, "repo": nil, "ref": nil, "t_old": nil, "t_new": nil}
		}
		changes := func(seqBefore int64, logged ...r4TableRow) []string {
			return judge(req, seqBefore, map[string][]r4TableRow{
				"delivery_session_groups":        {row("id="+group, map[string]any{"id": group, "name": "reviewers"}, nil)},
				"delivery_session_group_members": {row("session_id=s-1", map[string]any{"session_id": "s-1", "group_id": group}, nil)},
				"delivery_changes":               logged,
			})
		}
		if problems := changes(40, row("seq=41", nil, change(41)), row("seq=42", nil, change(42))); len(problems) != 0 {
			t.Fatalf("one change row for the group's delete and one for its member's cascade must pass: %v", problems)
		}
		for _, c := range []struct {
			name   string
			logged []r4TableRow
			fails  []string
		}{
			{"an update", []r4TableRow{row("seq=41", change(41), change(41)), row("seq=42", nil, change(42))}, []string{"seq=41", "seq=42"}},
			{"a delete", []r4TableRow{row("seq=40", change(40), nil), row("seq=41", nil, change(41)), row("seq=42", nil, change(42))}, []string{"seq=40"}},
			{"an extra row", []r4TableRow{row("seq=41", nil, change(41)), row("seq=42", nil, change(42)), row("seq=43", nil, change(43))}, []string{"seq=41", "seq=42", "seq=43"}},
			{"a seq at the window's first", []r4TableRow{row("seq=40", nil, change(40)), row("seq=42", nil, change(42))}, []string{"seq=40", "seq=42"}},
		} {
			var want []string
			for _, key := range c.fails {
				want = append(want, named("delivery_changes", key))
			}
			failsOnly(t, c.name, changes(40, c.logged...), want...)
		}
	})
}

// TestIdentifierMainControlRulesJoinTheRequestsOwnRows holds the own-row rule's joins for rows no own
// row names by its key, each beside the same row of another owner, which still fails: a graph tuple
// from an own node or one the path names, to an existing node or a new own one, but not from
// another owner's node nor to a new node of another owner (a); the document node of the route's
// key and slug and the node of the path's `<kind>/<id>`, but not another document's or another
// lens's (b); a key of an own resource with its kind, version or lexeme beside it, but not another
// resource's with the same qualifier (c); a revision, watermark or queue row whose owner column
// names an own resource, but not another one's, nor one naming the request in another column (d);
// a document_version counter moved by the request's one own version, but not by two, nor with no
// own version, nor with another column moved, and the settings change row of the request's own
// settings change, but not two, nor one for a freshness-only update (e); an event holding the
// request's own session slot and the project it names, but not another session's event (f); a
// user_issue_state row keyed by the credential's login and the issue the body sent, but not another
// login's or an issue the request never sent (g); an event holding the session B's act records,
// trimmed from ?session or else the credential's own, but not another session's (h); and an event
// of the act with no session a personal token's request records, in the project of the issue it
// named, but not in another project nor with another token's id (i).
func TestIdentifierMainControlRulesJoinTheRequestsOwnRows(t *testing.T) {
	t.Parallel()
	row := func(key string, before, after map[string]any) r4TableRow {
		operation := "changed"
		switch {
		case before == nil:
			operation = "added"
		case after == nil:
			operation = "deleted"
		}
		return r4TableRow{Key: key, Columns: map[string]any{"operation": operation, "before": before, "after": after}}
	}
	judge := func(req identifierBuiltRequest, ans httpAnswer, tables map[string][]r4TableRow) []string {
		return identifierOwnRowProblems(req, ans, &identifierRequestEffectDelta{Tables: tables}, identifierMayChange(req, ans, false))
	}
	named := func(table, key string) string {
		return fmt.Sprintf("table %s row #%s ", table, sha256HexString(key)[:12])
	}
	failsOnly := func(t *testing.T, name string, problems []string, want ...string) {
		t.Helper()
		if len(problems) != len(want) {
			t.Errorf("%s: want %d problems naming %q, got %v", name, len(want), want, problems)
			return
		}
		for _, prefix := range want {
			if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, prefix) }) {
				t.Errorf("%s: no problem names %q: %v", name, prefix, problems)
			}
		}
	}
	body := func(t *testing.T, v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	answer := func(t *testing.T, v any) httpAnswer {
		return httpAnswer{status: http.StatusOK, header: http.Header{}, body: []byte(body(t, v))}
	}
	node := func(kind, id, state string) map[string]any {
		return map[string]any{"kind": kind, "id": id, "state": state, "project_key": "IDRFP", "attributes": map[string]any{}}
	}
	tuple := func(seq int, fromKind, fromID, kind, toKind, toID string) map[string]any {
		return map[string]any{"seq": json.Number(strconv.Itoa(seq)), "from_kind": fromKind, "from_id": fromID, "kind": kind,
			"to_kind": toKind, "to_id": toID, "who": map[string]any{"kind": "session", "id": "0195d1a0-3242-7000-8000-00000000ffff"}}
	}

	const lens, otherLens, risk = "0195d1a0-3242-7000-8000-0000000000e1", "0195d1a0-3242-7000-8000-0000000000e2", "0195d1a0-3242-7000-8000-0000000000e3"
	premortem := func(t *testing.T) (identifierBuiltRequest, httpAnswer) {
		req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues/IDRF-1/artifacts/graph-premortem-md/premortem-convert",
			Body: body(t, map[string]any{"actor": map[string]string{"kind": "session", "id": "sess-a"}}), ExtraTables: []string{"graph_nodes", "graph_tuples"}}
		return req, answer(t, map[string]any{"lens_id": lens})
	}

	t.Run("a-graph-tuple-from-an-own-node", func(t *testing.T) {
		req, ans := premortem(t)
		tuples := func(extra ...r4TableRow) []string {
			return judge(req, ans, map[string][]r4TableRow{
				"graph_nodes": {row("kind=lens,id="+lens, nil, node("lens", lens, "live"))},
				"graph_tuples": append([]r4TableRow{
					row("seq=1", nil, tuple(1, "lens", lens, "state", "value", "live")),
					row("seq=2", nil, tuple(2, "artifact", "IDRF-1/graph-premortem-md", "moved_to", "lens", lens)),
					row("seq=3", nil, tuple(3, "session", "sess-a", "state", "value", "live")),
					row("seq=4", nil, tuple(4, "lens", lens, "project", "value", "IDRFP")),
				}, extra...),
			})
		}
		if problems := tuples(); len(problems) != 0 {
			t.Fatalf("tuples from the request's own lens, its document and its session must pass: %v", problems)
		}
		failsOnly(t, "a tuple from another owner's node", tuples(row("seq=5", nil, tuple(5, "lens", otherLens, "state", "value", "live"))), named("graph_tuples", "seq=5"))
		other := judge(req, ans, map[string][]r4TableRow{
			"graph_nodes":  {row("kind=lens,id="+lens, nil, node("lens", lens, "live")), row("kind=risk,id="+risk, nil, node("risk", risk, "live"))},
			"graph_tuples": {row("seq=6", nil, tuple(6, "lens", lens, "part_of", "risk", risk))},
		})
		failsOnly(t, "a tuple from an own node to a new node of another owner", other, named("graph_nodes", "kind=risk,id="+risk), named("graph_tuples", "seq=6"))
	})

	t.Run("nodes-the-route-names", func(t *testing.T) {
		req, ans := premortem(t)
		documents := func(id string) []string {
			key := "kind=artifact,id=" + id
			return judge(req, ans, map[string][]r4TableRow{"graph_nodes": {row(key, node("artifact", id, "live"), node("artifact", id, "gone"))}})
		}
		if problems := documents("IDRF-1/graph-premortem-md"); len(problems) != 0 {
			t.Errorf("the node of the document the route's key and slug name must pass: %v", problems)
		}
		failsOnly(t, "another document's node", documents("IDRF-1/other-md"), named("graph_nodes", "kind=artifact,id=IDRF-1/other-md"))
		settle := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues/IDRF-1/nodes/lens%2F" + lens + "/settle",
			Body: body(t, map[string]any{"actor": map[string]string{"kind": "session", "id": "sess-a"}}), ExtraTables: []string{"graph_nodes"}}
		lenses := func(id string) []string {
			key := "kind=lens,id=" + id
			return judge(settle, httpAnswer{status: http.StatusOK, header: http.Header{}}, map[string][]r4TableRow{"graph_nodes": {row(key, node("lens", id, "proposed"), node("lens", id, "settled"))}})
		}
		if problems := lenses(lens); len(problems) != 0 {
			t.Errorf("the node of the path's lens/<id> must pass: %v", problems)
		}
		failsOnly(t, "another lens's node", lenses(otherLens), named("graph_nodes", "kind=lens,id="+otherLens))
	})

	const doc, otherDoc = "0195d1a0-3242-7000-8000-0000000000f1", "0195d1a0-3242-7000-8000-0000000000f2"
	edits := func(t *testing.T, tables map[string][]r4TableRow) []string {
		req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues/IDRF-1/artifacts/doc-md/edits",
			Body: body(t, map[string]any{"actor": map[string]string{"kind": "session", "id": "sess-a"}}),
			ExtraTables: []string{"artifacts", "artifact_versions", "refs_grammar_owed", "document_indexed_versions", "doc_updates", "search_term_stats",
				"question_document_revisions", "search_term_queue", "comment_watermarks", "search_coverage_counts"}}
		tables["artifacts"] = []r4TableRow{row("id="+doc, map[string]any{"id": doc, "issue_key": "IDRF-1", "project_key": "IDRFP", "slug": "doc-md", "head": json.Number("1")},
			map[string]any{"id": doc, "issue_key": "IDRF-1", "project_key": "IDRFP", "slug": "doc-md", "head": json.Number("2")})}
		return judge(req, httpAnswer{status: http.StatusOK, header: http.Header{}}, tables)
	}

	t.Run("qualifier-columns-beside-an-own-resource", func(t *testing.T) {
		qualified := func(artifact, project string) map[string][]r4TableRow {
			return map[string][]r4TableRow{
				"refs_grammar_owed": {row("kind=scope,id="+artifact, map[string]any{"kind": "scope", "id": artifact, "enqueued_at": "2026-12-15T01:00:00Z"},
					map[string]any{"kind": "scope", "id": artifact, "enqueued_at": "2026-12-15T01:00:01Z"})},
				"document_indexed_versions": {row("artifact_id="+artifact+",version=2", nil, map[string]any{"artifact_id": artifact, "version": json.Number("2")})},
				"search_term_stats":         {row("project_key="+project+",lexeme=alpha", nil, map[string]any{"project_key": project, "lexeme": "alpha", "ndoc": json.Number("1")})},
			}
		}
		if problems := edits(t, qualified(doc, "IDRFP")); len(problems) != 0 {
			t.Errorf("rows keyed by the request's own document or project and a qualifier must pass: %v", problems)
		}
		failsOnly(t, "the same rows of another document and project", edits(t, qualified(otherDoc, "IDRFQ")),
			named("refs_grammar_owed", "kind=scope,id="+otherDoc), named("document_indexed_versions", "artifact_id="+otherDoc+",version=2"),
			named("search_term_stats", "project_key=IDRFQ,lexeme=alpha"))
	})

	t.Run("owner-columns-of-keyless-and-serial-rows", func(t *testing.T) {
		owned := func(artifact, issue string) map[string][]r4TableRow {
			return map[string][]r4TableRow{
				"question_document_revisions": {
					row("qdr-old", map[string]any{"artifact_id": artifact, "weight": json.Number("1"), "xid": "7771"}, nil),
					row("qdr-new", nil, map[string]any{"artifact_id": artifact, "weight": json.Number("2"), "xid": "7831"}),
				},
				"comment_watermarks": {row("cw-new", nil, map[string]any{"issue_key": issue, "artifact_id": nil, "seq": json.Number("18")})},
				"search_term_queue":  {row("id=39", nil, map[string]any{"id": json.Number("39"), "artifact_id": artifact, "issue_key": nil, "item_id": nil, "kind": "document"})},
			}
		}
		if problems := edits(t, owned(doc, "IDRF-1")); len(problems) != 0 {
			t.Errorf("rows whose owner column names the request's own document or issue must pass: %v", problems)
		}
		failsOnly(t, "the same rows of another document and issue", edits(t, owned(otherDoc, "IDRF-2")),
			named("question_document_revisions", "qdr-old"), named("question_document_revisions", "qdr-new"), named("comment_watermarks", "cw-new"), named("search_term_queue", "id=39"))
		elsewhere := edits(t, map[string][]r4TableRow{"search_term_queue": {row("id=40", nil, map[string]any{"id": json.Number("40"), "artifact_id": otherDoc, "issue_key": nil, "item_id": "IDRF-1", "kind": "document"})}})
		failsOnly(t, "a queue row naming the request's issue outside its owner columns", elsewhere, named("search_term_queue", "id=40"))
	})

	t.Run("a-queue-row-of-an-own-item", func(t *testing.T) {
		const message, otherMessage = "0195d1a0-3242-7000-8000-0000000000d1", "0195d1a0-3242-7000-8000-0000000000d2"
		req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/broadcasts",
			Body: body(t, map[string]any{"body": "hello", "session_ids": []string{"sess-a"}}), ExtraTables: []string{"messages", "search_term_queue"}}
		ans := answer(t, map[string]any{"messages": []map[string]any{{"id": message}}})
		queued := func(kind, item string) []string {
			return judge(req, ans, map[string][]r4TableRow{
				"messages":          {row("id="+message, nil, map[string]any{"id": message, "issue_key": nil, "body": "hello"})},
				"search_term_queue": {row("id=71", nil, map[string]any{"id": json.Number("71"), "artifact_id": nil, "issue_key": nil, "item_id": item, "kind": kind})},
			})
		}
		if problems := queued("message", message); len(problems) != 0 {
			t.Errorf("the queue row of the request's own message must pass: %v", problems)
		}
		failsOnly(t, "the queue row of a message the request did not write", queued("message", otherMessage), named("search_term_queue", "id=71"))
		failsOnly(t, "a comment's queue row naming the request's message", queued("comment", message), named("search_term_queue", "id=71"))
	})

	t.Run("a-tuple-from-an-own-keeps-block", func(t *testing.T) {
		const keptDoc = "0195d1a0-3242-7000-8000-0000000000c1"
		req := identifierBuiltRequest{Method: http.MethodPut, Path: "/api/v2/issues/IDRF-1/decisions/dec-1/state",
			Body: body(t, map[string]any{"state": "kept"}), ExtraTables: []string{"decision_keeps", "graph_tuples", "document_blocks"}}
		ans := answer(t, map[string]any{"state": "kept"})
		read := identifierDecisionBlock{RefKey: "IDRF-1/decisions-md", IssueKey: "IDRF-1", Held: true}
		keepKey := "artifact_id=" + keptDoc + ",block_id=dec-1"
		keep := row(keepKey, nil, map[string]any{"artifact_id": keptDoc, "block_id": "dec-1", "kept_by": "ada@example.test", "changed_version": json.Number("3")})
		event := row("id=6", nil, map[string]any{"id": json.Number("6"), "issue_key": "IDRF-1", "type": "decision.kept", "payload": map[string]any{"artifact_id": keptDoc, "block_id": "dec-1"}})
		kept := func(from string, sourceEvent int, reads map[string]identifierDecisionBlock, extra map[string][]r4TableRow) []string {
			keptBy := tuple(920, refs.BlockNodeKind, from, "kept_by", "person", "ada@example.test")
			keptBy["source_event"] = json.Number(strconv.Itoa(sourceEvent))
			tables := map[string][]r4TableRow{"decision_keeps": {keep}, "events": {event}, "graph_tuples": {row("seq=920", nil, keptBy)}}
			maps.Copy(tables, extra)
			return identifierOwnRowProblems(req, ans, &identifierRequestEffectDelta{Tables: tables, DecisionBlocks: reads}, identifierMayChange(req, ans, false))
		}
		reads := map[string]identifierDecisionBlock{keptDoc + "/dec-1": read}
		if problems := kept("IDRF-1/decisions-md#dec-1", 6, reads, nil); len(problems) != 0 {
			t.Fatalf("a tuple from the request's own keep's block, written by its own event, must pass: %v", problems)
		}
		otherIssue := identifierDecisionBlock{RefKey: "IDRF-2/decisions-md", IssueKey: "IDRF-2", Held: true}
		failsOnly(t, "a keep of another issue's document", kept("IDRF-2/decisions-md#dec-1", 6, map[string]identifierDecisionBlock{keptDoc + "/dec-1": otherIssue}, nil), named("graph_tuples", "seq=920"))
		failsOnly(t, "a tuple from another block id", kept("IDRF-1/decisions-md#dec-2", 6, reads, nil), named("graph_tuples", "seq=920"))
		failsOnly(t, "a tuple from another slug", kept("IDRF-1/other-md#dec-1", 6, reads, nil), named("graph_tuples", "seq=920"))
		failsOnly(t, "a tuple whose source event is no own event", kept("IDRF-1/decisions-md#dec-1", 7, reads, nil), named("graph_tuples", "seq=920"))
		notHeld := identifierDecisionBlock{RefKey: read.RefKey, IssueKey: read.IssueKey}
		failsOnly(t, "a keep at a block its document does not hold", kept("IDRF-1/decisions-md#dec-1", 6, map[string]identifierDecisionBlock{keptDoc + "/dec-1": notHeld}, nil), named("graph_tuples", "seq=920"))
		failsOnly(t, "an own keep no snapshot read", kept("IDRF-1/decisions-md#dec-1", 6, map[string]identifierDecisionBlock{}, nil),
			named("graph_tuples", "seq=920"), named("decision_keeps", keepKey)+"(added): is an own decision keep whose document and block no snapshot read")
		block := row("artifact_id="+keptDoc+",block_id=dec-1", map[string]any{"artifact_id": keptDoc, "block_id": "dec-1", "type": "decision", "changed_version": json.Number("2")},
			map[string]any{"artifact_id": keptDoc, "block_id": "dec-1", "type": "decision", "changed_version": json.Number("3")})
		failsOnly(t, "an own keep in a window that changed document_blocks", kept("IDRF-1/decisions-md#dec-1", 6, reads, map[string][]r4TableRow{"document_blocks": {block}}),
			named("graph_tuples", "seq=920"), named("decision_keeps", keepKey)+"(added): is an own decision keep in a window that changed artifacts or document_blocks")
	})

	t.Run("a-node-the-path-names-by-its-address", func(t *testing.T) {
		req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues/IDRF-1/nodes/" + url.PathEscape(refs.StoreRef("lens", lens)) + "/settle",
			Body: body(t, map[string]any{"actor": map[string]string{"kind": "session", "id": "sess-a"}}), ExtraTables: []string{"graph_nodes", "graph_tuples"}}
		ans := answer(t, map[string]any{"previous": "proposed"})
		settled := func(kind, id, tupleFrom string) []string {
			return judge(req, ans, map[string][]r4TableRow{
				"graph_nodes":  {row("kind="+kind+",id="+id, node(kind, id, "proposed"), node(kind, id, "settled"))},
				"graph_tuples": {row("seq=7", nil, tuple(7, "lens", tupleFrom, "state", "value", "settled"))},
			})
		}
		if problems := settled("lens", lens, lens); len(problems) != 0 {
			t.Fatalf("the node the path names and a tuple from it must pass: %v", problems)
		}
		failsOnly(t, "another node given the request's address", settled("lens", otherLens, otherLens), named("graph_nodes", "kind=lens,id="+otherLens), named("graph_tuples", "seq=7"))
		failsOnly(t, "a node of another kind with the same id", settled("risk", lens, lens), named("graph_nodes", "kind=risk,id="+lens), named("graph_tuples", "seq=7"))
		failsOnly(t, "a tuple from a node the address does not name", settled("lens", lens, otherLens), named("graph_tuples", "seq=7"))
	})

	t.Run("class-counters-and-settings-change-rows", func(t *testing.T) {
		version := func(id string, session string) r4TableRow {
			return row("id="+id, nil, map[string]any{"id": id, "artifact_id": doc, "number": json.Number("2"), "created_by": map[string]any{"kind": "session", "id": session}})
		}
		counter := func(from, to int, model string) r4TableRow {
			image := func(items int) map[string]any {
				return map[string]any{"kind": "document_version", "model": model, "matched": false, "dead": false, "items": json.Number(strconv.Itoa(items))}
			}
			return row("kind=document_version,model=,matched=false,dead=false", image(from), image(to))
		}
		const counterKey = "kind=document_version,model=,matched=false,dead=false"
		const v1, v2 = "0195d1a0-3242-7000-8000-0000000000a7", "0195d1a0-3242-7000-8000-0000000000a8"
		if problems := edits(t, map[string][]r4TableRow{"artifact_versions": {version(v1, "sess-a")}, "search_coverage_counts": {counter(3, 4, "")}}); len(problems) != 0 {
			t.Errorf("the counter moved by the request's one own version must pass: %v", problems)
		}
		failsOnly(t, "a counter moved by two for one own version", edits(t, map[string][]r4TableRow{"artifact_versions": {version(v1, "sess-a")}, "search_coverage_counts": {counter(3, 5, "")}}),
			named("search_coverage_counts", counterKey))
		failsOnly(t, "a counter moved with no own version", edits(t, map[string][]r4TableRow{"artifact_versions": {version(v2, "sess-other")}, "search_coverage_counts": {counter(3, 4, "")}}),
			named("artifact_versions", "id="+v2), named("search_coverage_counts", counterKey))
		moved := counter(3, 4, "")
		moved.Columns["after"].(map[string]any)["dead"] = true
		failsOnly(t, "a counter whose other column moved", edits(t, map[string][]r4TableRow{"artifact_versions": {version(v1, "sess-a")}, "search_coverage_counts": {moved}}),
			named("search_coverage_counts", counterKey))

		create := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues",
			Body:        body(t, map[string]any{"project_key": "IDRF", "title": "Coverage", "actor": map[string]string{"kind": "session", "id": "sess-a"}}),
			ExtraTables: []string{"issues", "search_coverage_issues", "search_coverage_counts"}}
		const issueCounterKey = "kind=issue,model=,matched=false,dead=false"
		created := func(coverageKey string, from, to int) []string {
			issueClass := func(items int) map[string]any {
				return map[string]any{"kind": "issue", "model": "", "matched": false, "dead": false, "items": json.Number(strconv.Itoa(items))}
			}
			return judge(create, answer(t, map[string]any{"key": "IDRF-9"}), map[string][]r4TableRow{
				"issues":                 {row("key=IDRF-9", nil, map[string]any{"key": "IDRF-9", "project_key": "IDRF", "title": "Coverage"})},
				"search_coverage_issues": {row("key="+coverageKey, nil, map[string]any{"key": coverageKey, "has_text": true, "matched": false, "model": "", "dead": false})},
				"search_coverage_counts": {row(issueCounterKey, issueClass(from), issueClass(to))},
			})
		}
		if problems := created("IDRF-9", 2, 3); len(problems) != 0 {
			t.Errorf("the issue class moved by the request's one own issue must pass: %v", problems)
		}
		failsOnly(t, "an issue class moved by a coverage row of another issue", created("IDRF-8", 2, 3),
			named("search_coverage_issues", "key=IDRF-8"), named("search_coverage_counts", issueCounterKey))
		failsOnly(t, "an issue class moved by two for one own issue", created("IDRF-9", 2, 4), named("search_coverage_counts", issueCounterKey))

		settings := identifierBuiltRequest{Method: http.MethodPut, Path: "/api/v1/settings/delivery",
			Body: body(t, map[string]any{"actor": map[string]string{"kind": "session", "id": "sess-a"}}), ExtraTables: []string{"delivery_settings", "delivery_changes"}}
		change := func(seq int) r4TableRow {
			return row("seq="+strconv.Itoa(seq), nil, map[string]any{"seq": json.Number(strconv.Itoa(seq)), "at": "2026-12-15T01:00:00Z", "kind": "settings",
				"run_kind": nil, "repo": nil, "ref": nil, "t_old": nil, "t_new": nil})
		}
		singleton := func(updatedBy, updatedAt string) map[string]any {
			return map[string]any{"singleton": true, "updated_by": updatedBy, "updated_at": updatedAt}
		}
		put := func(after map[string]any, logged ...r4TableRow) []string {
			return judge(settings, httpAnswer{status: http.StatusOK, header: http.Header{}}, map[string][]r4TableRow{
				"delivery_settings": {row("singleton=true", singleton("sess-a", "2026-12-15T00:59:00Z"), after)},
				"delivery_changes":  logged,
			})
		}
		if problems := put(singleton("sess-b", "2026-12-15T01:00:00Z"), change(1)); len(problems) != 0 {
			t.Errorf("one settings change row for the request's own settings change must pass: %v", problems)
		}
		failsOnly(t, "two change rows for one change", put(singleton("sess-b", "2026-12-15T01:00:00Z"), change(1), change(2)), named("delivery_changes", "seq=1"), named("delivery_changes", "seq=2"))
		failsOnly(t, "a change row for a freshness-only update", put(singleton("sess-a", "2026-12-15T01:00:00Z"), change(1)), named("delivery_changes", "seq=1"))
	})

	t.Run("an-event-of-the-request's-session-and-its-project", func(t *testing.T) {
		req := identifierBuiltRequest{Method: http.MethodPatch, Path: "/api/v2/me/marks", Credential: credPersonalPerson,
			Body:        body(t, map[string]any{"items": []any{map[string]any{"kind": "issue", "id": "IDRF7-1", "pinned": true, "actor": map[string]string{"kind": "session", "id": "sess-m"}}}}),
			ExtraTables: []string{"events", "projects", "user_issue_state"}}
		marks := func(session, project string) []string {
			return judge(req, httpAnswer{status: http.StatusOK, header: http.Header{}}, map[string][]r4TableRow{
				"events": {row("id=100", nil, map[string]any{"id": json.Number("100"), "project_key": project, "type": "user_state.updated",
					"actor": map[string]any{"kind": "user", "id": idRefPersonEmail, "act": map[string]any{"session": session}}, "payload": map[string]any{"changed": []any{"pinned"}}})},
				"projects": {row("key="+project, map[string]any{"key": project, "last_seq": json.Number("1")}, map[string]any{"key": project, "last_seq": json.Number("2")})},
			})
		}
		if problems := marks("sess-m", "IDRF7"); len(problems) != 0 {
			t.Errorf("the event of the request's own session and the project it names must pass: %v", problems)
		}
		failsOnly(t, "another session's event", marks("sess-other", "IDRF8"), named("events", "id=100"), named("projects", "key=IDRF8"))

		// B's act records the session it trims from ?session, or, where the trim is empty, the
		// session the credential proves, and a personal token's act records none of its own.
		acted := func(sent string, credential identifierCredentialKind) identifierBuiltRequest {
			return identifierBuiltRequest{Method: http.MethodPatch, Path: "/api/v2/me/marks?session=" + url.QueryEscape(sent), Credential: credential,
				Body:        body(t, map[string]any{"items": []any{map[string]any{"kind": "issue", "id": "IDRF7-1", "pinned": true}}}),
				ExtraTables: []string{"events", "projects", "user_issue_state"}}
		}
		event := func(actor map[string]any, project string) map[string][]r4TableRow {
			return map[string][]r4TableRow{
				"events": {row("id=101", nil, map[string]any{"id": json.Number("101"), "project_key": project, "type": "user_state.updated",
					"actor": actor, "payload": map[string]any{"changed": []any{"pinned"}, "login": idRefPersonEmail}})},
				"projects": {row("key="+project, map[string]any{"key": project, "last_seq": json.Number("1")}, map[string]any{"key": project, "last_seq": json.Number("2")})},
			}
		}
		sessionActor := func(session string) map[string]any {
			return map[string]any{"kind": "user", "id": idRefPersonEmail, "proven": true, "act": map[string]any{"scopes": []any{"person"}, "session": session}}
		}
		token := identifierWindowToken{ID: "0195d1a0-3242-7000-8000-0000000000t1", Owner: idRefPersonEmail, Name: "idref-person", Scopes: []string{"person"}}
		tokenActor := func(id string) map[string]any {
			return map[string]any{"kind": "user", "id": idRefPersonEmail, "proven": true, "act": map[string]any{"scopes": []any{"person"}, "token_id": id, "token_name": "idref-person"}}
		}
		judgeIn := func(req identifierBuiltRequest, tables map[string][]r4TableRow) []string {
			ans := httpAnswer{status: http.StatusOK, header: http.Header{}}
			delta := &identifierRequestEffectDelta{Tables: tables, Tokens: []identifierWindowToken{token}, Projects: map[string]string{"IDRF7-1": "IDRF7"}}
			return identifierOwnRowProblems(req, ans, delta, identifierMayChange(req, ans, false))
		}
		for name, tc := range map[string]struct {
			req    identifierBuiltRequest
			tables map[string][]r4TableRow
		}{
			"a-broker-token's-own-session-sent-with-a-line-feed":         {acted(idRefBrokerSession+"\n", credBrokerPerson), event(sessionActor(idRefBrokerSession), "IDRF7")},
			"a-broker-token's-session-sent-as-a-lone-carriage-return":    {acted("\r", credBrokerPerson), event(sessionActor(idRefBrokerSession), "IDRF7")},
			"a-personal-token's-session-after-a-leading-carriage-return": {acted("\rsess-m", credPersonalPerson), event(sessionActor("sess-m"), "IDRF7")},
			"a-personal-token's-act-with-no-session":                     {acted("\r", credPersonalPerson), event(tokenActor(token.ID), "IDRF7")},
		} {
			if problems := judgeIn(tc.req, tc.tables); len(problems) != 0 {
				t.Errorf("%s: the event of the act B records must pass: %v", name, problems)
			}
		}
		failsOnly(t, "an event of another session than the one B's act records", judgeIn(acted(idRefBrokerSession+"\n", credBrokerPerson), event(sessionActor("0195d1a0-3242-7000-8000-00000000ffff"), "IDRF7")),
			named("events", "id=101"), named("projects", "key=IDRF7"))
		failsOnly(t, "the act with no session in another project", judgeIn(acted("\r", credPersonalPerson), event(tokenActor(token.ID), "IDRF8")),
			named("events", "id=101"), named("projects", "key=IDRF8"))
		failsOnly(t, "the act with no session and another token's id", judgeIn(acted("\r", credPersonalPerson), event(tokenActor("0195d1a0-3242-7000-8000-0000000000t2"), "IDRF7")),
			named("events", "id=101"), named("projects", "key=IDRF7"))

		states := func(login, issue string) []string {
			key := "login=" + login + ",issue_key=" + issue
			return judge(req, httpAnswer{status: http.StatusOK, header: http.Header{}}, map[string][]r4TableRow{
				"user_issue_state": {row(key, nil, map[string]any{"login": login, "issue_key": issue, "pinned": true, "seq": json.Number("0")})},
			})
		}
		if problems := states(idRefPersonEmail, "IDRF7-1"); len(problems) != 0 {
			t.Errorf("the state row of the credential's login and the issue the body sent must pass: %v", problems)
		}
		failsOnly(t, "another login's state row", states("grace@example.test", "IDRF7-1"), named("user_issue_state", "login=grace@example.test,issue_key=IDRF7-1"))
		failsOnly(t, "a state row of an issue the request never sent", states(idRefPersonEmail, "IDRF7-2"), named("user_issue_state", "login="+idRefPersonEmail+",issue_key=IDRF7-2"))
	})
}

// TestIdentifierR4WindowSettlesWaitForBackgroundWriters holds an R4 window's opening settle to
// naming delivery attempts something running ends, unless the case holds them.
func TestIdentifierR4WindowSettlesWaitForBackgroundWriters(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		held    r4Held
		pending int
		owed    bool
	}{
		{"pending attempts", 0, 2, true},
		{"no pending attempt", 0, 0, false},
		{"pending attempts the case holds", r4HeldDeliveries, 2, false},
	} {
		if reason, owed := identifierPendingDeliveriesBusy(c.held, c.pending); owed != c.owed || (owed && !strings.Contains(reason, "2")) {
			t.Errorf("%s: busy=%q owed=%t, want owed=%t naming the count", c.name, reason, owed, c.owed)
		}
	}
}

// TestIdentifierR4WindowEndWaitsForTheRefreshesItsChecksStarted holds an R4 window's opening
// (openBefore) and the polls of its end (settleWaits, settleEnd) to the shared related-check rule
// on a real database. The opening reads the before snapshot and the projects holding totals. A
// check the window wrote that started the refresh of a project without totals holds the end, at
// identifierTermStatsBound from the end's start, while the snapshot the poll read holds no totals
// row of the project, even where the database already does, and until a failure line of that
// project logged since the window opened ends it; a line logged before the window does not. A poll
// that finds the refresh owed leaves the project's deferred checks on the database, and the poll
// that reads its fact settles them. A poll that finds no refresh owed keeps the deadline it was
// given. A search_failed check that recorded its pick's terms holds the end as one that started,
// and one with no terms fails by name, as do a check whose reason does not show whether it started
// a refresh. A check on a project that held totals, one not made for want of lexemes, a deleted row
// and a database without term statistics owe nothing. The end's own polls, given a bound of 1 s,
// close on the totals row of a refresh that commits past it, and fail the case through their fail
// function naming an unclear check the window wrote.
func TestIdentifierR4WindowEndWaitsForTheRefreshesItsChecksStarted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Empty(t)
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		t.Fatalf("open the window's database: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		create table related_checks (id serial primary key, project_key text not null, reason text, terms text[] not null default '{}');
		create table search_term_totals (project_key text primary key);
		insert into search_term_totals values ('IDRH')`); err != nil {
		t.Fatalf("make the totals table: %v", err)
	}
	var served string
	serving := &identifierRoleStack{Role: "B", Pool: pool, servingOutput: func(text string) (string, error) {
		var out strings.Builder
		for line := range strings.Lines(served) {
			if strings.Contains(line, text) {
				out.WriteString(line)
			}
		}
		return out.String(), nil
	}}
	failedAt := func(at time.Time, project string) string {
		return `time=` + at.UTC().Format(time.RFC3339Nano) + ` level=WARN msg="dispatch: ` + identifierTermStatsFailedLine + `" project=` + project + " error=boom\n"
	}
	w := &identifierR4Window{pool: pool, label: "control", serving: serving}
	w.openBefore(t)
	if !w.termTotals["IDRH"] || len(identifierSnapshotRowsOf(w.before, "search_term_totals")) != 1 {
		t.Fatalf("the window's opening must read its before snapshot and the projects holding totals: %v, %v", w.termTotals, w.before.Rows["search_term_totals"])
	}
	opened := w.before.At
	delta := func(images ...map[string]any) *identifierRequestEffectDelta {
		var rows []r4TableRow
		for i, image := range images {
			columns := map[string]any{"operation": "added", "after": image}
			if image == nil {
				columns = map[string]any{"operation": "deleted", "before": map[string]any{"project_key": "IDRD"}}
			}
			rows = append(rows, r4TableRow{Key: fmt.Sprintf("id=%d", i), Columns: columns})
		}
		return &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{"related_checks": rows}}
	}
	check := func(project string, reason any) map[string]any {
		return map[string]any{"project_key": project, "reason": reason}
	}
	holding := func(projects ...string) identifierEffectSnapshot {
		rows := map[string]map[string]json.RawMessage{}
		for _, project := range projects {
			rows["project_key="+project] = map[string]json.RawMessage{"project_key": json.RawMessage(strconv.Quote(project))}
		}
		return identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{"search_term_totals": {PrimaryKey: []string{"project_key"}, Rows: rows}}}
	}
	began := time.Now()
	given := began.Add(r4WindowSettleBound)
	poll := func(w *identifierR4Window, d *identifierRequestEffectDelta, after identifierEffectSnapshot) ([]r4SettleWait, []string, bool, time.Time, error) {
		deadline := given
		waits, refreshes, owed, err := w.settleWaits(t, d, after, began, &deadline)
		return waits, refreshes, owed, deadline, err
	}
	for _, c := range []struct {
		name   string
		delta  *identifierRequestEffectDelta
		window *identifierR4Window
	}{
		{"a check on a project that held totals as the window opened", delta(check("IDRH", nil)), w},
		{"a check not made for want of lexemes", delta(check("IDRB", "blank_text")), w},
		{"a deleted check", delta(nil), w},
		{"a database without term statistics", delta(check("IDRS", nil)), &identifierR4Window{pool: pool, label: "control"}},
	} {
		if waits, refreshes, owed, deadline, err := poll(c.window, c.delta, holding()); err != nil || len(refreshes) != 0 || owed || len(waits) != 0 || !deadline.Equal(given) {
			t.Errorf("%s must owe nothing and keep the deadline: refreshes=%v owed=%t waits=%d deadline=%s, %v", c.name, refreshes, owed, len(waits), deadline.Sub(began), err)
		}
	}
	set, err := identifierDeferredOn(database)
	if err != nil {
		t.Fatal(err)
	}
	set.add([]identifierRelatedCheck{{project: "IDRS", reason: "timeout"}, {project: "IDRK", reason: "cancelled"}}, "control/earlier", "earlier window")
	deferredProjects := func() []string { return identifierProjectsOf(identifierDeferredChecksOf(set)) }
	started := delta(check("IDRS", nil), check("IDRH", "keywords_only_requested"))
	waits, refreshes, owed, deadline, err := poll(w, started, holding())
	if err != nil || !slices.Equal(refreshes, []string{"IDRS"}) || !owed || len(waits) != 1 || !strings.Contains(waits[0].name, "IDRS") {
		t.Fatalf("a check that started the refresh of a project without totals must hold the end, named: refreshes=%v owed=%t waits=%d, %v", refreshes, owed, len(waits), err)
	}
	if deferred := deferredProjects(); !slices.Equal(deferred, []string{"IDRS", "IDRK"}) {
		t.Errorf("a poll that finds a project's refresh owed must leave its deferred checks: %v", deferred)
	}
	if want := began.Add(10 * time.Minute); !deadline.Equal(want) {
		t.Errorf("a poll that finds a refresh owed must hold the end SearchTermStatsInterval, 10 minutes, from its start: got %s", deadline.Sub(began))
	} else {
		t.Logf("must-fail control the end's bound while a refresh is owed: %s", deadline.Sub(began))
	}
	served = failedAt(opened.Add(-time.Second), "IDRS")
	if _, _, owed, _, err := poll(w, started, holding()); err != nil || !owed {
		t.Errorf("a failure line logged before the window opened must not end the window's wait: owed=%t, %v", owed, err)
	}
	served += failedAt(time.Now(), "IDRS")
	if waits, _, owed, deadline, err := poll(w, started, holding()); err != nil || owed || len(waits) != 0 || !deadline.Equal(given) {
		t.Errorf("a failure line of the project logged since the window opened must end the wait and keep the deadline: owed=%t waits=%d deadline=%s, %v", owed, len(waits), deadline.Sub(began), err)
	}
	if deferred := deferredProjects(); !slices.Equal(deferred, []string{"IDRK"}) {
		t.Errorf("the poll that reads a project's fact must settle its deferred checks, and no other project's: %v", deferred)
	}
	served = ""
	if _, err := pool.Exec(ctx, `insert into search_term_totals values ('IDRS')`); err != nil {
		t.Fatalf("commit the project's totals row: %v", err)
	}
	if _, _, owed, _, err := poll(w, started, holding("IDRH")); err != nil || !owed {
		t.Errorf("a refresh whose totals row the database holds but the closing snapshot does not must still hold the end: owed=%t, %v", owed, err)
	} else {
		t.Logf("must-fail control a totals row committed after the poll's snapshot: owed=%t", owed)
	}
	if waits, refreshes, owed, deadline, err := poll(w, started, holding("IDRH", "IDRS")); err != nil || !slices.Equal(refreshes, []string{"IDRS"}) || owed || len(waits) != 0 || !deadline.Equal(given) {
		t.Errorf("a refresh whose totals row the closing snapshot holds must hold the end no more and keep its deadline: refreshes=%v owed=%t waits=%d deadline=%s, %v", refreshes, owed, len(waits), deadline.Sub(began), err)
	}
	pickedRow := map[string]any{"project_key": "IDRP", "reason": "search_failed", "terms": []any{"lexeme"}}
	if _, refreshes, owed, _, err := poll(w, delta(pickedRow), holding()); err != nil || !owed || !slices.Equal(refreshes, []string{"IDRP"}) {
		t.Errorf("a search_failed check that recorded its pick's terms must hold the end as one that started: refreshes=%v owed=%t, %v", refreshes, owed, err)
	}
	unpicked := map[string]any{"project_key": "IDRQ", "reason": "search_failed", "terms": []any{}}
	for _, c := range []map[string]any{unpicked, check("IDRT", "timeout")} {
		project, reason := c["project_key"].(string), c["reason"].(string)
		if _, _, _, _, err := poll(w, delta(c), holding()); err == nil || !strings.Contains(err.Error(), "related check on project "+project+" whose record (reason "+reason+") does not show whether it started a term-statistics refresh") {
			t.Errorf("a check whose record does not show whether it started a refresh must fail by name: %v", err)
		} else {
			t.Logf("must-fail control an ambiguous check in an R4 window: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into related_checks (project_key) values ('IDRE')`); err != nil {
		t.Fatalf("write the window's check: %v", err)
	}
	time.AfterFunc(1500*time.Millisecond, func() {
		if _, err := pool.Exec(ctx, `insert into search_term_totals values ('IDRE')`); err != nil {
			t.Errorf("commit the project's totals row: %v", err)
		}
	})
	after, _, refreshes, held := w.settleEnd(t, time.Now(), time.Second, t.Fatalf)
	closedOn := false
	for _, row := range identifierSnapshotRowsOf(after, "search_term_totals") {
		if project, _ := identifierLeafText(row["project_key"]); project == "IDRE" {
			closedOn = true
		}
	}
	if !closedOn || !slices.Equal(refreshes, []string{"IDRE"}) || held < time.Second {
		t.Fatalf("the end's polls must close on the totals row of a refresh committed past their bound: refreshes=%v held=%s closed on its row=%t", refreshes, held, closedOn)
	}
	t.Logf("must-fail control the end held past its 1 s bound for a refresh owed: held=%s", held)
	if _, err := pool.Exec(ctx, `insert into related_checks (project_key, reason) values ('IDRV', 'timeout')`); err != nil {
		t.Fatalf("write the window's unclear check: %v", err)
	}
	var failed []string
	w.settleEnd(t, time.Now(), time.Second, func(format string, args ...any) { failed = append(failed, fmt.Sprintf(format, args...)) })
	if len(failed) != 1 || !strings.Contains(failed[0], "related check on project IDRV whose record (reason timeout) does not show whether it started a term-statistics refresh") {
		t.Fatalf("the end's polls must fail the case naming an unclear check the window wrote: %q", failed)
	}
	t.Logf("must-fail control an unclear check in the end's own polls: %s", failed[0])
}

// identifierDeferredChecksOf is the related checks set holds (identifierDeferredSet.list).
func identifierDeferredChecksOf(set *identifierDeferredSet) []identifierRelatedCheck {
	var checks []identifierRelatedCheck
	for _, d := range set.list() {
		checks = append(checks, d.check)
	}
	return checks
}

// identifierControlDeferredSet is the deferred set of the database at databaseURL, failing t where
// its URL does not parse.
func identifierControlDeferredSet(t *testing.T, databaseURL string) *identifierDeferredSet {
	t.Helper()
	set, err := identifierDeferredOn(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// TestIdentifierDeferredRefreshWriteInALaterWindowFailsNamingTheCheck holds the hold every window
// takes of the suggestion outcome sweep (identifierTakeSweepHold, release) to the related checks
// deferred on its database (identifierDeferredTermsMark) on a real database: a refresh of a deferred
// check's project that writes its totals row inside the window, first, again, or as a rewrite that
// moves only its xmin, fails the window as its hold is released, naming the check, and settles it;
// a write of a project no check was deferred for, of one a wait settled inside the window, and of a
// check deferred after the window opened is not named; a window in which no deferred check's
// refresh wrote releases clean.
func TestIdentifierDeferredRefreshWriteInALaterWindowFailsNamingTheCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Empty(t)
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		t.Fatalf("open the window's database: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		create table search_term_totals (project_key text primary key, refreshed_at timestamptz not null default now());
		insert into search_term_totals values ('IDRR', now() - interval '1 minute'), ('IDRX', now() - interval '1 minute')`); err != nil {
		t.Fatalf("make the totals table: %v", err)
	}
	set := identifierControlDeferredSet(t, database)
	set.add([]identifierRelatedCheck{{project: "IDRU", reason: "timeout"}, {project: "IDRR", reason: "cancelled"}, {project: "IDRO", reason: "timeout"}}, "control/earlier", "earlier window")
	window := func(label string, inside func()) error {
		hold, err := identifierTakeSweepHold(t, database, label)
		if err != nil || hold == nil {
			t.Fatalf("take the hold of the window %q: hold=%v, %v", label, hold, err)
		}
		inside()
		return identifierSweepHolds.release(hold)
	}
	err = window("later window", func() {
		set.settle([]string{"IDRO"})
		set.add([]identifierRelatedCheck{{project: "IDRA", reason: "timeout"}}, "control/later", "later window")
		if _, err := pool.Exec(ctx, `
			insert into search_term_totals (project_key) values ('IDRU'), ('IDRN'), ('IDRO'), ('IDRA');
			update search_term_totals set refreshed_at = now() where project_key = 'IDRR'`); err != nil {
			t.Fatalf("write the totals rows: %v", err)
		}
	})
	if err == nil {
		t.Fatal("a deferred check's refresh writing in a later window must fail it naming the check")
	}
	named := err.Error()
	for _, want := range []string{
		`a term-statistics refresh of project IDRU wrote its totals row inside the window "later window"`,
		"the refresh of the related check [IDRU (reason timeout)",
		`a term-statistics refresh of project IDRR wrote its totals row inside the window "later window"`,
		`deferred by case control/earlier before its window "earlier window"`,
	} {
		if !strings.Contains(named, want) {
			t.Errorf("the release must name %q: %s", want, named)
		}
	}
	for _, project := range []string{"IDRN", "IDRO", "IDRA"} {
		if strings.Contains(named, "project "+project) {
			t.Errorf("the release must not name project %s: %s", project, named)
		}
	}
	if deferred := identifierProjectsOf(identifierDeferredChecksOf(set)); !slices.Equal(deferred, []string{"IDRA"}) {
		t.Errorf("a window that named a deferred check's write must settle that check, and no other: %v", deferred)
	}
	t.Logf("must-fail control a deferred write in a later window: %s", named)
	if err := window("quiet window", func() {}); err != nil {
		t.Errorf("a window in which no deferred check's refresh wrote must release clean: %v", err)
	}
	set.add([]identifierRelatedCheck{{project: "IDRX", reason: "cancelled"}}, "control/rewrite", "rewrite window")
	err = window("rewrite window", func() {
		if _, err := pool.Exec(ctx, `update search_term_totals set refreshed_at = refreshed_at where project_key = 'IDRX'`); err != nil {
			t.Fatalf("rewrite the totals row: %v", err)
		}
	})
	if err == nil || !strings.Contains(err.Error(), `a term-statistics refresh of project IDRX wrote its totals row inside the window "rewrite window"`) {
		t.Fatalf("a write of a deferred check's totals row that leaves its refreshed_at must still be named: %v", err)
	}
}

// TestIdentifierStacksOfOneDatabaseShareTheirDeferredChecks holds the deferred checks of two stacks
// serving one database, as head and base do in mixed-build, to one set (identifierDeferredSet) on a
// real database: a check both stacks' opening waits read is deferred and logged once; a wait on
// either stack that reads a project's fact settles it for both, so neither a window nor a release
// names that project's row; a deferred check's write inside a window is named once; and only the
// last release of the shared hold of the idle duties names a deferred write, once.
func TestIdentifierStacksOfOneDatabaseShareTheirDeferredChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Empty(t)
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		t.Fatalf("open the stacks' database: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		create table related_checks (project_key text not null, created_at timestamptz not null, reason text, terms text[], total_ms integer);
		create table search_term_totals (project_key text primary key, refreshed_at timestamptz not null default now());
		insert into related_checks values
			('IDSP', now(), 'timeout', '{}', 1),
			('IDSQ', now(), 'cancelled', '{}', 1)`); err != nil {
		t.Fatalf("seed the related checks: %v", err)
	}
	registration := `time=` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: registered this server process" instance=control` + "\n"
	rig := &identifierSharedRig{}
	stack := func(role string) *identifierRoleStack {
		s := &identifierRoleStack{Role: role, Pool: pool, DatabaseURL: database, Rig: rig, servingOutput: func(text string) (string, error) {
			if strings.Contains(registration, text) {
				return registration, nil
			}
			return "", nil
		}}
		s.holdIdleDuties(t)
		return s
	}
	head, base := stack("H"), stack("B")
	var logged []string
	logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	if err := head.awaitEarlierTermStats("control-head", logf, "head"); err != nil {
		t.Fatal(err)
	}
	if err := base.awaitEarlierTermStats("control-base", logf, "base"); err != nil {
		t.Fatal(err)
	}
	set := identifierControlDeferredSet(t, database)
	if deferred := identifierProjectsOf(identifierDeferredChecksOf(set)); len(logged) != 1 || !strings.Contains(logged[0], "case=control-head") || !slices.Equal(deferred, []string{"IDSP", "IDSQ"}) {
		t.Fatalf("a check both stacks' waits read must be deferred and logged once: logged=%q deferred=%v", logged, deferred)
	}
	if _, err := pool.Exec(ctx, `insert into related_checks values ('IDSP', now(), null, '{lexeme}', 1)`); err != nil {
		t.Fatalf("seed a started check of a deferred project: %v", err)
	}
	time.AfterFunc(300*time.Millisecond, func() {
		if _, err := pool.Exec(ctx, `insert into search_term_totals (project_key) values ('IDSP')`); err != nil {
			t.Errorf("commit the project's totals row: %v", err)
		}
	})
	if err := base.awaitEarlierTermStats("control-base-later", nil, "base later"); err != nil {
		t.Fatal(err)
	}
	if deferred := identifierProjectsOf(identifierDeferredChecksOf(set)); !slices.Equal(deferred, []string{"IDSQ"}) {
		t.Fatalf("a wait on one stack that read a project's fact must settle it for every stack of the database: %v", deferred)
	}
	hold, err := identifierTakeSweepHold(t, database, "shared window")
	if err != nil || hold == nil {
		t.Fatalf("take the window's hold: hold=%v, %v", hold, err)
	}
	if _, err := pool.Exec(ctx, `insert into search_term_totals (project_key) values ('IDSQ')`); err != nil {
		t.Fatalf("write the deferred check's totals row: %v", err)
	}
	err = identifierSweepHolds.release(hold)
	if err == nil || strings.Count(err.Error(), "project IDSQ") != 1 || strings.Contains(err.Error(), "IDSP") {
		t.Fatalf("the window must name the deferred check's write once, and not the settled project: %v", err)
	}
	t.Logf("must-fail control a write two stacks deferred, in one window: %v", err)
	if _, err := pool.Exec(ctx, `insert into related_checks values ('IDSR', now(), 'timeout', '{}', 1)`); err != nil {
		t.Fatalf("seed the next deferred check: %v", err)
	}
	if err := head.awaitEarlierTermStats("control-head-later", nil, "head later"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into search_term_totals (project_key) values ('IDSR')`); err != nil {
		t.Fatalf("write the deferred check's totals row between windows: %v", err)
	}
	first, last := &famMiscFakeJudgeT{}, &famMiscFakeJudgeT{}
	base.releaseIdleDuties(first)
	head.releaseIdleDuties(last)
	if len(first.errors) != 0 || len(last.errors) != 1 || !strings.Contains(last.errors[0], "a term-statistics refresh of project IDSR wrote its totals row") {
		t.Fatalf("only the last release of the shared hold must name a deferred write, once: first=%q last=%q", first.errors, last.errors)
	}
	t.Logf("must-fail control a deferred write at the last release: %s", last.errors[0])
}

// TestIdentifierFailedOpeningWaitKeepsItsDeferredChecks holds the wait before a window
// (awaitEarlierTermStats, identifierAwaitTermStatsRefresh) to settling a project only on its fact,
// on a real database: a wait that ends in an error before it read the fact of a project it waited
// for leaves that project's deferred checks on the database, and defers the unclear checks of that
// project it read.
func TestIdentifierFailedOpeningWaitKeepsItsDeferredChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Empty(t)
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		t.Fatalf("open the stack's database: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		create table related_checks (project_key text not null, created_at timestamptz not null, reason text, terms text[], total_ms integer);
		create table search_term_totals (project_key text primary key, refreshed_at timestamptz not null default now());
		insert into related_checks values
			('IDRF', now(), null, '{lexeme}', 1),
			('IDRF', now(), 'cancelled', '{}', 1)`); err != nil {
		t.Fatalf("seed the related checks: %v", err)
	}
	registration := `time=` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: registered this server process" instance=control` + "\n"
	stack := &identifierRoleStack{Role: "B", Pool: pool, DatabaseURL: database, servingOutput: func(text string) (string, error) {
		if strings.Contains(registration, text) {
			return registration, nil
		}
		return "", nil
	}}
	set := identifierControlDeferredSet(t, database)
	set.add([]identifierRelatedCheck{{project: "IDRF", reason: "timeout"}}, "control/earlier", "earlier window")
	time.AfterFunc(300*time.Millisecond, func() {
		if _, err := pool.Exec(ctx, `alter table related_checks rename to related_checks_gone`); err != nil {
			t.Errorf("break the wait's read: %v", err)
		}
	})
	if err := stack.awaitEarlierTermStats("control-case", nil, "control"); err == nil {
		t.Fatal("a wait whose read fails must answer the error")
	}
	deferred := identifierDeferredChecksOf(set)
	if len(deferred) != 2 || deferred[0].reason != "timeout" || deferred[1].reason != "cancelled" {
		t.Fatalf("a failed wait must keep the deferred check of a project it waited for and defer that project's unclear check: %+v", deferred)
	}
	t.Logf("must-fail control a failed opening wait: deferred=%+v", deferred)
}

// TestIdentifierWindowHoldIsReleasedWhereItsMarkFails holds identifierTakeSweepHold to giving back
// a hold whose mark of the deferred checks it cannot read, on a real database without term
// statistics: it answers no hold and the error, and the database is held no more, so a later
// window takes a hold of its own.
func TestIdentifierWindowHoldIsReleasedWhereItsMarkFails(t *testing.T) {
	t.Parallel()
	database := storetest.Empty(t)
	identifierControlDeferredSet(t, database).add([]identifierRelatedCheck{{project: "IDRM", reason: "timeout"}}, "control/earlier", "earlier window")
	hold, err := identifierTakeSweepHold(t, database, "unmarked window")
	if hold != nil || err == nil || !strings.Contains(err.Error(), `read the deferred related checks' term statistics as the window "unmarked window" opened`) || identifierSweepHeld(database) {
		t.Fatalf("a hold whose mark fails must be given back: hold=%v held=%t, %v", hold, identifierSweepHeld(database), err)
	}
	t.Logf("must-fail control a mark that cannot be read: %v", err)
}

// TestIdentifierStackHoldsTheFillFromBeforeItsLaunch holds a stack's launch (launchHoldingFill) to
// the display tree fill's hold, on real databases that have served no hour, so the fill's first
// tick, which runs as a process starts, would run: on a database whose fill is held (holdFillOn) the
// launch takes the lease before its process starts, so that tick, and a second stack's, is skipped,
// and the stack passes the mixed-build start check (famMiscFillRefusal); the release of the idle
// duties of the database's last stack (releaseIdleDuties) gives the lease back, after which a tick
// runs; and a launch on a database no family holds the fill on takes no hold, so its first tick
// runs, as R4's and the recovery exercise's do.
func TestIdentifierStackHoldsTheFillFromBeforeItsLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	open := func() (string, *pgxpool.Pool) {
		database := storetest.Open(t)
		url := database.Pool.Config().ConnString()
		leases, err := pgxpool.New(ctx, url)
		if err != nil {
			t.Fatalf("open the lease pool: %v", err)
		}
		t.Cleanup(leases.Close)
		return url, leases
	}
	var logged bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	// tick stands in for a process's start: the fill's first tick, under its lease, at the moment
	// the process starts (duty.TickAtStart), whose pass sets ran.
	tick := func(leases *pgxpool.Pool, ran *bool) func() *dispatchProcess {
		return func() *dispatchProcess {
			duty.Exclusive(ctx, logger, leases, identifierFillDuty, time.Now(), time.Hour, func(context.Context) { *ran = true })
			return &dispatchProcess{}
		}
	}
	rig := &identifierSharedRig{}
	held, heldLeases := open()
	rig.holdFillOn(held)
	first := &identifierRoleStack{Role: "B", Rig: rig, DatabaseURL: held}
	var ran bool
	first.launchHoldingFill(t, tick(heldLeases, &ran))
	if ran || !first.fillHeld() {
		t.Fatalf("a launch on a database whose fill is held must take the hold before its process starts, so the fill's first tick is skipped: ran=%t held=%t log=%q", ran, first.fillHeld(), logged.String())
	}
	if err := famMiscFillRefusal(first.Role, first.fillHeld(), logged.String()); err != nil {
		t.Fatalf("a stack that held the fill from before its launch must pass the start check: %v", err)
	}
	first.holdIdleDuties(t)
	second := &identifierRoleStack{Role: "H", Rig: rig, DatabaseURL: held}
	second.launchHoldingFill(t, tick(heldLeases, &ran))
	if ran {
		t.Fatalf("a second stack's launch on the database must find the fill still held: log=%q", logged.String())
	}
	second.holdIdleDuties(t)
	second.releaseIdleDuties(t)
	first.releaseIdleDuties(t)
	testwait.Until(t, "the fill's lease given back by the release of the database's last stack", func() (string, bool) {
		tick(heldLeases, &ran)()
		return logged.String(), ran
	})
	unheld, unheldLeases := open()
	other := &identifierRoleStack{Role: "R", Rig: rig, DatabaseURL: unheld}
	ran = false
	other.launchHoldingFill(t, tick(unheldLeases, &ran))
	if !ran || other.fillHeld() {
		t.Fatalf("a launch on a database no family holds the fill on must take no hold, so its first tick runs: ran=%t held=%t log=%q", ran, other.fillHeld(), logged.String())
	}
	err := famMiscFillRefusal(other.Role, true, logged.String())
	if err == nil || !strings.Contains(err.Error(), "stack R ran a display tree fill pass on a database that holds the fill: ") || !strings.Contains(err.Error(), "lease="+identifierFillDuty) {
		t.Fatalf("the start check must name a fill pass the duty gate logged as run: %v", err)
	}
	t.Logf("must-fail control a fill pass that ran: %v", err)
}

// TestIdentifierOpeningWaitReadsEveryServingProcessesFailures holds an opening wait
// (awaitEarlierTermStats) to the failure lines of every process serving its database
// (termStatsFailures), on a real database: a refresh failure the other stack's process logged
// since the check began ends the wait for that project, and a stack on another database adds no
// line.
func TestIdentifierOpeningWaitReadsEveryServingProcessesFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Empty(t)
	pools := make([]*pgxpool.Pool, 3)
	for i := range pools {
		pool, err := pgxpool.New(ctx, database)
		if err != nil {
			t.Fatalf("open the stacks' database: %v", err)
		}
		t.Cleanup(pool.Close)
		pools[i] = pool
	}
	if _, err := pools[0].Exec(ctx, `
		create table related_checks (project_key text not null, created_at timestamptz not null, reason text, terms text[], total_ms integer);
		create table search_term_totals (project_key text primary key, refreshed_at timestamptz not null default now());
		insert into related_checks values ('IDRB', now() - interval '5 seconds', null, '{lexeme}', 1)`); err != nil {
		t.Fatalf("seed the related check: %v", err)
	}
	logging := func(log string) func(string) (string, error) {
		return func(text string) (string, error) {
			var out strings.Builder
			for line := range strings.Lines(log) {
				if strings.Contains(line, text) {
					out.WriteString(line)
				}
			}
			return out.String(), nil
		}
	}
	registration := `time=` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: registered this server process" instance=control` + "\n"
	failure := `time=` + time.Now().UTC().Format(time.RFC3339Nano) + ` level=WARN msg="dispatch: ` + identifierTermStatsFailedLine + `" project=IDRB error=boom` + "\n"
	other := `time=` + time.Now().UTC().Format(time.RFC3339Nano) + ` level=WARN msg="dispatch: ` + identifierTermStatsFailedLine + `" project=IDRO error=boom` + "\n"
	head := &identifierRoleStack{Role: "H", Pool: pools[0], DatabaseURL: database, Probes: &identifierExternalProbes{}, servingOutput: logging(registration)}
	base := &identifierRoleStack{Role: "B", Pool: pools[1], DatabaseURL: database, Probes: &identifierExternalProbes{}, servingOutput: logging(registration + failure)}
	elsewhere := &identifierRoleStack{Role: "W", Pool: pools[2], DatabaseURL: database + "_elsewhere", Probes: &identifierExternalProbes{}, servingOutput: logging(registration + other)}
	for _, s := range []*identifierRoleStack{head, base, elsewhere} {
		registerR4WindowStack(t, s)
	}
	if lines := head.termStatsFailures(); !strings.Contains(lines, "project=IDRB") || strings.Contains(lines, "project=IDRO") {
		t.Fatalf("an opening wait must read the failure lines of every process serving its database, and of no other: %q", lines)
	}
	ended := make(chan error, 2)
	go func() { ended <- head.awaitEarlierTermStats("control-case", nil, "control") }()
	bound := time.AfterFunc(10*time.Second, func() {
		ended <- errors.New("the wait still held 10 s on, past the other stack's failure line")
	})
	defer bound.Stop()
	if err := testwait.Receive(t, "the opening wait", ended); err != nil {
		t.Fatalf("a refresh failure the other stack's process logged must end the opening's wait for its project: %v", err)
	}
	t.Logf("must-fail control the opening wait ended on the other stack's failure line: %q", head.termStatsFailures())
}

// TestIdentifierDeliveryOwedSQLWaitsOnlyForAttemptsSomethingRunningEnds holds the opening settle's
// count of delivery attempts (identifierDeliveryOwedSQL) to a real database's reading of the claim
// lease: a pending attempt a sender claimed within the lease and one a write opened with no claim
// within it are counted, and a pending attempt whose claim lapsed (the stranded attempt
// delivery-title/receipt/all-producers stages for its retry), one opened with no claim past the
// lease and an attempt already sent are not.
func TestIdentifierDeliveryOwedSQLWaitsOnlyForAttemptsSomethingRunningEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the settle's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, c := range []struct {
		name                string
		state               string
		claimedAgo, madeAgo string
		owed                bool
	}{
		{"claimed within the lease", "pending", "20 seconds", "25 seconds", true},
		{"opened with no claim within the lease", "pending", "", "10 seconds", true},
		{"claim lapsed, as the staged stranded attempt", "pending", "5 minutes", "10 seconds", false},
		{"opened with no claim past the lease", "pending", "", "2 minutes", false},
		{"sent within the lease", "sent", "5 seconds", "10 seconds", false},
	} {
		claimed := "null::timestamptz"
		if c.claimedAgo != "" {
			claimed = "now() - interval '" + c.claimedAgo + "'"
		}
		var n int
		query := `select count(*) from (values ('` + c.state + `', ` + claimed + `, now() - interval '` + c.madeAgo + `')) as d(state, claimed_at, created_at) where ` + identifierDeliveryOwedSQL
		if err := conn.QueryRow(ctx, query).Scan(&n); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if owed := n == 1; owed != c.owed {
			t.Errorf("%s: counted=%t, want %t", c.name, owed, c.owed)
		}
	}
}

// TestIdentifierTermStatsOwedSinceReadsOnlyChecksTheServingProcessRecorded holds the read of
// earlier checks (identifierUnrefreshedChecks) to a real database: it reads each check recorded
// after the serving process registered on a project without totals, with its reason, whether it
// recorded terms, and when it began, its created_at less its total_ms; a check an earlier process
// recorded, whose refresh that process's stop lost, and one whose project holds its totals row are
// not read; and a read of one project reads that project's checks alone.
func TestIdentifierTermStatsOwedSinceReadsOnlyChecksTheServingProcessRecorded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the settle's database: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		create table related_checks (project_key text not null, created_at timestamptz not null, reason text, terms text[], total_ms integer);
		create table search_term_totals (project_key text primary key);
		insert into search_term_totals values ('IDRT');
		insert into related_checks values
			('IDRF', now() - interval '10 seconds', null, '{lexeme}', 1500),
			('IDRE', now() - interval '2 minutes', null, '{}', null),
			('IDRE', now() - interval '2 minutes', 'timeout', '{}', null),
			('IDRT', now() - interval '10 seconds', null, '{}', null),
			('IDRN', now() - interval '10 seconds', 'blank_text', '{}', null)`); err != nil {
		t.Fatalf("seed the related checks: %v", err)
	}
	var registered, recorded time.Time
	if err := pool.QueryRow(ctx, `select now() - interval '1 minute', (select created_at from related_checks where project_key = 'IDRF')`).Scan(&registered, &recorded); err != nil {
		t.Fatalf("read the registration moment: %v", err)
	}
	checks, err := identifierUnrefreshedChecks(ctx, pool, registered, "")
	slices.SortFunc(checks, func(a, b identifierRelatedCheck) int { return strings.Compare(a.project, b.project) })
	if err != nil || len(checks) != 2 || checks[0].project != "IDRF" || !checks[0].picked || !checks[0].began.Equal(recorded.Add(-1500*time.Millisecond)) ||
		checks[1].project != "IDRN" || checks[1].reason != "blank_text" || checks[1].picked {
		t.Fatalf("only the checks after registration on projects without totals must be read, each with its reason, its terms and its start: %+v, %v", checks, err)
	}
	if checks, err := identifierUnrefreshedChecks(ctx, pool, registered, "IDRF"); err != nil || len(checks) != 1 || checks[0].project != "IDRF" {
		t.Errorf("a read of one project must read that project's checks alone: %+v, %v", checks, err)
	}
}

// TestIdentifierAwaitTermStatsRefreshWaitsForItsProjectsTotals holds the wait for the refreshes
// related checks may have started (identifierAwaitTermStatsRefresh) to a real database. A check the
// serving process recorded holds the wait until its project's totals row commits; a refresh that
// never commits fails the wait at its bound, naming the check as the cause; a failure line of the
// project logged since the check began ends the wait, and one logged before it does not; a check of
// another project, and one an earlier process recorded, hold nothing. A check whose record does not
// show whether it started a refresh fails a write's own wait at once, by name, and an earlier
// case's is deferred: the wait neither holds for it nor fails; and an unclear check of a project the
// wait held for is deferred where the wait timed out (a failed wait defers it too,
// TestIdentifierFailedOpeningWaitKeepsItsDeferredChecks).
func TestIdentifierAwaitTermStatsRefreshWaitsForItsProjectsTotals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the seed's database: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		create table related_checks (project_key text not null, created_at timestamptz not null, reason text, terms text[], total_ms integer);
		create table search_term_totals (project_key text primary key);
		insert into related_checks values
			('IDRW', now() - interval '10 seconds', 'no_embedder', '{lexeme}', 100),
			('IDRX', now() - interval '10 seconds', null, '{lexeme}', 100),
			('IDRY', now() - interval '2 minutes', null, '{lexeme}', 100)`); err != nil {
		t.Fatalf("seed the related checks: %v", err)
	}
	var registered time.Time
	if err := pool.QueryRow(ctx, `select now() - interval '1 minute'`).Scan(&registered); err != nil {
		t.Fatalf("read the registration moment: %v", err)
	}
	failedAt := func(at time.Time, project string) string {
		return `time=` + at.UTC().Format(time.RFC3339Nano) + ` level=WARN msg="dispatch: ` + identifierTermStatsFailedLine + `" project=` + project + " error=boom\n"
	}
	for _, project := range []string{"IDRZ", "IDRY"} {
		if owed, _, _, err := identifierAwaitTermStatsRefresh(ctx, pool, nil, registered, project, true, 500*time.Millisecond); err != nil || len(owed) != 0 {
			t.Errorf("project %s owes nothing: %+v, %v", project, owed, err)
		}
	}
	_, _, _, err = identifierAwaitTermStatsRefresh(ctx, pool, nil, registered, "IDRW", true, 500*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "waited 500ms for the term-statistics refreshes of related checks") || !strings.Contains(err.Error(), "waiting for [IDRW (reason no_embedder) from ") {
		t.Fatalf("a refresh that never commits must fail the wait at its bound, naming the check: %v", err)
	}
	t.Logf("must-fail control a refresh that never commits: %v", err)
	before := func() string { return failedAt(time.Now().Add(-time.Hour), "IDRX") }
	if _, _, _, err := identifierAwaitTermStatsRefresh(ctx, pool, before, registered, "IDRX", true, 500*time.Millisecond); err == nil {
		t.Errorf("a failure line logged before the check began must not end the wait")
	} else {
		t.Logf("must-fail control a failure line logged before the check: %v", err)
	}
	since := func() string { return failedAt(time.Now(), "IDRX") }
	if _, _, _, err := identifierAwaitTermStatsRefresh(ctx, pool, since, registered, "IDRX", true, 500*time.Millisecond); err != nil {
		t.Errorf("a failure line of the project logged since the check began must end the wait: %v", err)
	}
	committed := make(chan error, 1)
	time.AfterFunc(300*time.Millisecond, func() {
		_, err := pool.Exec(ctx, `insert into search_term_totals values ('IDRW')`)
		committed <- err
	})
	owed, _, held, waited := identifierAwaitTermStatsRefresh(ctx, pool, nil, registered, "IDRW", true, 30*time.Second)
	if err := <-committed; err != nil {
		t.Fatalf("commit the project's totals row: %v", err)
	}
	if waited != nil || len(owed) != 1 || held < 250*time.Millisecond {
		t.Fatalf("a refresh that commits within the bound must hold the wait until it does and then end it: owed=%+v held=%s, %v", owed, held, waited)
	}
	if _, err := pool.Exec(ctx, `insert into related_checks values ('IDRA', now() - interval '10 seconds', 'cancelled', '{}', 100), ('IDRB', now() - interval '10 seconds', 'timeout', '{}', 100)`); err != nil {
		t.Fatalf("seed the unclear checks: %v", err)
	}
	began := time.Now()
	_, _, _, err = identifierAwaitTermStatsRefresh(ctx, pool, nil, registered, "IDRA", true, 30*time.Second)
	if err == nil || !strings.Contains(err.Error(), "related check on project IDRA whose record (reason cancelled) does not show whether it started a term-statistics refresh") || time.Since(began) > 10*time.Second {
		t.Fatalf("an own check whose reason does not show whether it started a refresh must fail its write at once, by name: %v after %s", err, time.Since(began))
	}
	t.Logf("must-fail control an own unclear check: %v", err)
	began = time.Now()
	owed, deferred, _, err := identifierAwaitTermStatsRefresh(ctx, pool, nil, registered, "IDRB", false, 30*time.Second)
	if err != nil || len(owed) != 0 || len(deferred) != 1 || deferred[0].project != "IDRB" || time.Since(began) > 10*time.Second {
		t.Fatalf("an earlier case's unclear check must be deferred, neither waited for nor failed: owed=%+v deferred=%+v after %s, %v", owed, deferred, time.Since(began), err)
	}
	if _, err := pool.Exec(ctx, `insert into related_checks values ('IDRG', now() - interval '10 seconds', null, '{lexeme}', 100), ('IDRG', now() - interval '10 seconds', 'timeout', '{}', 100)`); err != nil {
		t.Fatalf("seed a started and an unclear check of one project: %v", err)
	}
	owed, deferred, _, err = identifierAwaitTermStatsRefresh(ctx, pool, nil, registered, "IDRG", false, 500*time.Millisecond)
	if err == nil || len(owed) != 1 || len(deferred) != 1 || deferred[0].project != "IDRG" || deferred[0].reason != "timeout" {
		t.Fatalf("a wait that timed out must defer the unclear check of the project it waited for: owed=%+v deferred=%+v, %v", owed, deferred, err)
	}
	t.Logf("must-fail control a timed-out wait's unclear check: deferred=%+v", deferred)
}

// TestIdentifierWindowOpeningWaitsOutStartedChecksAndDefersUnclearOnes holds the wait before a
// window opens on a stack (awaitEarlierTermStats), run as quiesceFor's first step (quiesceSteps),
// and the release of the stack's hold of its idle duties (releaseIdleDuties) to the rule for
// earlier related checks on a real database. A check that started a refresh holds the opening until
// its project's totals row commits, logged with its bound, identifierTermStatsBound; one whose
// record does not show whether it started a refresh is deferred, logged once, whichever of the
// wait's reads first finds it, and the opening passes at once, as does every later window's while
// the hold stands, but one of a project whose refresh the wait held for is not, since that wait
// ended on the project's own row, and a later wait that holds for a deferred check's project takes
// it off the deferred checks; and the release names the refresh of a deferred check's project that
// wrote, and none of a project a wait held for, after which the database keeps no deferred check.
func TestIdentifierWindowOpeningWaitsOutStartedChecksAndDefersUnclearOnes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Empty(t)
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		t.Fatalf("open the stack's database: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		create table related_checks (project_key text not null, created_at timestamptz not null, reason text, terms text[], total_ms integer);
		create table search_term_totals (project_key text primary key, refreshed_at timestamptz not null default now());
		insert into related_checks values
			('IDRL', now(), null, '{lexeme}', 1),
			('IDRU', now(), 'timeout', '{}', 1),
			('IDRP', now(), null, '{lexeme}', 1),
			('IDRP', now(), 'timeout', '{}', 1)`); err != nil {
		t.Fatalf("seed the related checks: %v", err)
	}
	registration := `time=` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: registered this server process" instance=control` + "\n"
	stack := &identifierRoleStack{Role: "B", Pool: pool, DatabaseURL: database, Rig: &identifierSharedRig{}, servingOutput: func(text string) (string, error) {
		if strings.Contains(registration, text) {
			return registration, nil
		}
		return "", nil
	}}
	stack.holdIdleDuties(t)
	commit := func(after time.Duration, projects ...string) chan error {
		committed := make(chan error, 1)
		time.AfterFunc(after, func() {
			_, err := pool.Exec(ctx, `insert into search_term_totals (project_key) select unnest($1::text[])`, projects)
			committed <- err
		})
		return committed
	}
	committed := commit(600*time.Millisecond, "IDRL", "IDRP")
	time.AfterFunc(150*time.Millisecond, func() {
		if _, err := pool.Exec(ctx, `insert into related_checks values ('IDRJ', now(), 'cancelled', '{}', 1)`); err != nil {
			t.Errorf("record the unclear check during the wait: %v", err)
		}
	})
	began := time.Now()
	stack.quiesceSteps(t, "control", time.Second, newIdentifierPhases()).earlier()
	held := time.Since(began)
	if err := <-committed; err != nil {
		t.Fatalf("commit the projects' totals rows: %v", err)
	}
	set := identifierControlDeferredSet(t, database)
	deferredProjects := func() []string { return identifierProjectsOf(identifierDeferredChecksOf(set)) }
	if deferred := set.list(); held < 550*time.Millisecond || !slices.Equal(deferredProjects(), []string{"IDRU", "IDRJ"}) || deferred[0].label != "control" {
		t.Fatalf("quiesceFor's first step must wait out the checks that started a refresh and defer the unclear checks any of its reads found of a project no wait held for, and those alone: held=%s deferred=%+v", held, deferred)
	}
	if _, err := pool.Exec(ctx, `insert into related_checks values ('IDRM', now(), null, '{lexeme}', 1), ('IDRV', now(), 'timeout', '{}', 1)`); err != nil {
		t.Fatalf("seed the next related checks: %v", err)
	}
	committed = commit(300*time.Millisecond, "IDRM")
	var logged []string
	logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	began = time.Now()
	err = stack.awaitEarlierTermStats("control-case", logf, "control-logged")
	held = time.Since(began)
	if err := <-committed; err != nil {
		t.Fatalf("commit the project's totals row: %v", err)
	}
	if err != nil || held < 250*time.Millisecond || len(logged) != 2 ||
		!strings.Contains(logged[0], `term-stats-wait: role=B case=control-case label="control-logged" checks=[IDRM from `) || !strings.Contains(logged[0], " bound=10m0s") ||
		!strings.Contains(logged[1], `term-stats-deferred: role=B case=control-case label="control-logged" checks=[IDRV (reason timeout) from `) || strings.Contains(logged[1], "IDRU") || strings.Contains(logged[1], "IDRJ") {
		t.Fatalf("the opening must wait out a check that started a refresh and defer a new unclear one, logging both, and no check deferred already: held=%s %q, %v", held, logged, err)
	}
	t.Logf("must-fail control the opening's logged wait and deferral: %q", logged)
	logged = nil
	began = time.Now()
	if err := stack.awaitEarlierTermStats("control-later", logf, "later"); err != nil || time.Since(began) > 10*time.Second || len(logged) != 0 || len(set.list()) != 3 {
		t.Fatalf("a later window must open at once while the deferred checks stand, deferring them no second time: after %s logged=%q deferred=%+v, %v", time.Since(began), logged, set.list(), err)
	}
	if _, err := pool.Exec(ctx, `insert into related_checks values ('IDRV', now(), null, '{lexeme}', 1)`); err != nil {
		t.Fatalf("seed a started check of a deferred check's project: %v", err)
	}
	committed = commit(300*time.Millisecond, "IDRV")
	if err := stack.awaitEarlierTermStats("control-settling", nil, "settling"); err != nil {
		t.Fatalf("the wait for a deferred check's project: %v", err)
	}
	if err := <-committed; err != nil {
		t.Fatalf("commit the project's totals row: %v", err)
	}
	if !slices.Equal(deferredProjects(), []string{"IDRU", "IDRJ"}) {
		t.Fatalf("a wait that held for a deferred check's project must take it off the deferred checks: %+v", set.list())
	}
	if _, err := pool.Exec(ctx, `insert into search_term_totals (project_key) values ('IDRU')`); err != nil {
		t.Fatalf("write the deferred check's totals row: %v", err)
	}
	fake := &famMiscFakeJudgeT{}
	stack.releaseIdleDuties(fake)
	if len(fake.errors) != 1 || !strings.Contains(fake.errors[0], "a term-statistics refresh of project IDRU wrote its totals row") || !strings.Contains(fake.errors[0], "IDRU (reason timeout)") ||
		!strings.Contains(fake.errors[0], "deferred by case "+t.Name()+` before its window "control"`) || len(set.list()) != 0 {
		t.Fatalf("the release of the hold must name the deferred check's write alone and keep no deferred check: errors=%q deferred=%+v", fake.errors, set.list())
	}
	t.Logf("must-fail control a deferred write at the release: %s", fake.errors[0])
}

// TestRecoveryCopyReadsTheDeferredChecksBeforeItGivesBackTheHold holds the recovery exercise's copy
// of a database (recoveryCopyDatabase) to the release rule: the database keeps no deferred check
// past the release of the idle duties the copy makes.
func TestRecoveryCopyReadsTheDeferredChecksBeforeItGivesBackTheHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Empty(t)
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		t.Fatalf("open the database to copy: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `create table search_term_totals (project_key text primary key, refreshed_at timestamptz not null default now())`); err != nil {
		t.Fatalf("make the totals table: %v", err)
	}
	stack := &identifierRoleStack{Role: "R", Pool: pool, DatabaseURL: database, Rig: &identifierSharedRig{}}
	stack.holdIdleDuties(t, recoveryDrivenDuties...)
	set := identifierControlDeferredSet(t, database)
	set.add([]identifierRelatedCheck{{project: "IDRC", reason: "timeout", began: time.Now()}}, "control-case", "control")
	if copied := recoveryCopyDatabase(t, stack, "_deferred"); copied == "" || len(set.list()) != 0 {
		t.Fatalf("the copy must read the deferred checks as it gives back the hold: copy=%q deferred=%+v", copied, set.list())
	}
}

// identifierRefusalBuildComparesWToB reports whether refusal-build sends a form of class to B and
// compares B's answer and request effects with the ones warning-build stored for W, column by column
// under the comparator's bindings (compareWarningAnswer): in complete mode, the one mode that runs
// W, B and H, warning-build stores W's answer and effects for every form it runs, applicable or not,
// and each class's refusal-build case sends the form to B and compares B's with W's; outside collect
// mode a difference, or a W answer warning-build did not store, fails the case.
func identifierRefusalBuildComparesWToB(mode string, class identifierFormClass) bool {
	if mode != idRefModeComplete {
		return false
	}
	switch class {
	case formClassControl, formClassAnsweredBy, formClassCompat, formClassOrdinary, formClassLineEndings:
		return true
	}
	return false
}

// TestIdentifierMainControlFormsAreComparedInRefusalBuild holds main-control's oracle, which judges
// no value a changed row holds (identifierOwnRowProblems), to the comparison that does: every form
// main-control runs, each form of each registered entry builder whose entry the inventory holds, is
// one refusal-build compares with W's (identifierRefusalBuildComparesWToB). It names each form that
// is not, with the reason.
func TestIdentifierMainControlFormsAreComparedInRefusalBuild(t *testing.T) {
	t.Parallel()
	inv := loadIdentifierInventory(t)
	byID := make(map[string]identifierInventoryEntry, len(inv.Entries))
	for _, entry := range inv.Entries {
		byID[entry.ID] = entry
	}
	idRefRegistryMu.Lock()
	builders := maps.Clone(idRefEntryBuilders)
	idRefRegistryMu.Unlock()
	var forms int
	var uncompared []string
	for _, id := range slices.Sorted(maps.Keys(builders)) {
		entry, ok := byID[id]
		if !ok {
			continue
		}
		for _, form := range builders[id].Forms {
			forms++
			spec, err := classifyIdentifierForm(entry, byID, form)
			switch {
			case err != nil:
				uncompared = append(uncompared, fmt.Sprintf("%s/%s: refusal-build refuses the form's registration (%v)", id, form, err))
			case !identifierRefusalBuildComparesWToB(idRefModeComplete, spec.Class):
				uncompared = append(uncompared, fmt.Sprintf("%s/%s: refusal-build has no W-to-B comparison for class %q", id, form, spec.Class))
			}
		}
	}
	if forms == 0 {
		t.Fatal("no form of a registered entry builder is in the inventory, so the check holds of nothing")
	}
	if len(uncompared) > 0 {
		t.Errorf("%d of %d main-control forms are not compared with W's in refusal-build:\n  %s", len(uncompared), forms, strings.Join(uncompared, "\n  "))
	}
	t.Logf("%d main-control forms checked", forms)
	for _, c := range []struct {
		mode  string
		class identifierFormClass
	}{{idRefModeWarningOnly, formClassOrdinary}, {idRefModeProduction, formClassControl}, {idRefModeComplete, identifierFormClass("unclassified")}} {
		if identifierRefusalBuildComparesWToB(c.mode, c.class) {
			t.Errorf("refusal-build makes no W-to-B comparison in mode %s for class %q", c.mode, c.class)
		}
	}
}

// r4RequireOwnWrites holds an H-only request's window, which no other build's window is compared
// with, to the H-only oracle: only identifierMayChange's tables change, each changed row is the
// request's own and each value it wrote its own (identifierOwnWriteProblems), with the defaults of
// s's own build (identifierDefaulted).
func r4RequireOwnWrites(t *testing.T, label string, s *identifierRoleStack, req identifierBuiltRequest, ans httpAnswer, delta *identifierRequestEffectDelta, storesRefusal bool) {
	t.Helper()
	defaulted := identifierDefaulted(t, s.Pool, s.Input.SourceTree)
	for _, problem := range identifierOwnWriteProblems(req, r4CredentialIdentities(req.Credential), ans, delta, identifierMayChange(req, ans, storesRefusal), defaulted) {
		t.Errorf("%s: %s", label, problem)
	}
}

// TestIdentifierSourceTreesReadOnlyTheirOwnBuild holds the readers of a build's own source, the
// write scan behind the H-only oracle's defaults and the comment-list ETag derivation, to the tree
// the wrapper resolved for that build: the tree id computed from a directory's files is the one git
// writes for them, each reader reads its own build's tree, and a reader handed another build's
// tree under its own build's tree id refuses it rather than read another build's source.
func TestIdentifierSourceTreesReadOnlyTheirOwnBuild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(tree, path, content string, mode os.FileMode) {
		t.Helper()
		full := filepath.Join(root, tree, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := testexec.WriteFile(full, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	const dispatch = "packages/envoy/internal/dispatch/"
	for _, build := range []struct {
		tree, lines, insert string
		parser              int
	}{
		{tree: "w", lines: r4PreparedCommentListLinesOld, parser: 8},
		{tree: "b", lines: r4PreparedCommentListLinesRaised, parser: 9, insert: "\tinsert into widgets (id, colour)\n\tvalues ($1, $2)\n"},
	} {
		write(build.tree, dispatch+"pmdoc/display_tree_version.go", fmt.Sprintf("package pmdoc\n\nconst DisplayTreeVersion = %d\n", build.parser), 0o644)
		write(build.tree, dispatch+"api/comment_queries.go", "package api\n\nconst lines = "+strconv.Quote(build.lines)+"\n", 0o644)
		write(build.tree, dispatch+"api/list_answers.go", "package api\n\nconst closing = "+strconv.Quote(r4PreparedListETagLines)+"\n", 0o644)
		write(build.tree, dispatch+"store/widgets.go", "package store\n\nconst widgets = `\n\tupdate widgets set size = $1 where id = $2\n"+build.insert+"`\n", 0o644)
		write(build.tree, dispatch+"store/widgets_test.go", "package store\n\nconst shade = `insert into widgets (shade) values ($1)`\n", 0o644)
		write(build.tree, dispatch+"store/testdata/seed.sql", "insert into widgets (tint) values (1);\n", 0o644)
		write(build.tree, dispatch+"store/README.md", "insert into widgets (note) values (1)\n", 0o644)
		write(build.tree, "packages/envoy/cmd/dispatch/main.go", "package main\n", 0o644)
		write(build.tree, ".gitignore", "ignored.txt\n", 0o644)
		write(build.tree, "ignored.txt", "committed although a .gitignore names it\n", 0o644)
		write(build.tree, "bin/run.sh", "#!/bin/sh\n", 0o755)
		write(build.tree, "a.go", "package a\n", 0o644)
		write(build.tree, "a-b", "a dash sorts before a slash\n", 0o644)
		write(build.tree, "a/x.txt", "a directory sorts as a/\n", 0o644)
		if err := os.MkdirAll(filepath.Join(root, build.tree, "empty"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("packages", filepath.Join(root, build.tree, "link")); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(root, "home")
	gitTree := func(tree string) string {
		t.Helper()
		var id string
		for _, args := range [][]string{{"init", "-q"}, {"add", "-A", "-f"}, {"write-tree"}} {
			cmd := exec.Command("git", append([]string{"--git-dir=" + filepath.Join(root, tree+".git"), "--work-tree=" + filepath.Join(root, tree)}, args...)...)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "LC_ALL=C",
				"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1"}
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("git %s in %s: %v: %s", strings.Join(args, " "), tree, err, strings.TrimSpace(stderr.String()))
			}
			id = strings.TrimSpace(string(out))
		}
		return id
	}
	w := identifierSourceTree{Dir: filepath.Join(root, "w"), TreeID: gitTree("w")}
	b := identifierSourceTree{Dir: filepath.Join(root, "b"), TreeID: gitTree("b")}
	for _, src := range []identifierSourceTree{w, b} {
		if got, err := identifierGitTreeID(src.Dir); err != nil || got != src.TreeID {
			t.Fatalf("the tree id computed from %s's files is %s (%v), git writes %s", src.Dir, got, err, src.TreeID)
		}
	}
	if w.TreeID == b.TreeID {
		t.Fatal("the two builds' trees must differ")
	}

	bWrites, err := identifierBuildWritesIn(b, "widgets")
	if err != nil {
		t.Fatal(err)
	}
	wWrites, err := identifierBuildWritesIn(w, "widgets")
	if err != nil {
		t.Fatal(err)
	}
	if !bWrites["colour"] || !bWrites["size"] || wWrites["colour"] || !wWrites["size"] {
		t.Fatalf("the write scan must find colour in B's tree alone and size in both: B=%v W=%v", bWrites, wWrites)
	}
	for _, column := range []string{"shade", "tint", "note"} {
		if bWrites[column] {
			t.Fatalf("the write scan must not read a test, a testdata file or a non-source file (%s): %v", column, bWrites)
		}
	}

	bDerivation, err := r4PreparedCommentListDerivationIn(b)
	if err != nil {
		t.Fatal(err)
	}
	wDerivation, err := r4PreparedCommentListDerivationIn(w)
	if err != nil {
		t.Fatal(err)
	}
	if bDerivation != (r4PreparedCommentListDerivation{parser: 9, raisedBy: true}) || wDerivation != (r4PreparedCommentListDerivation{parser: 8}) {
		t.Fatalf("each derivation must be its own tree's: B=%+v W=%+v", bDerivation, wDerivation)
	}
	basis := r4PreparedCommentListBasis{watermark: 3, lastSeq: 7, createdMicros: 11, raisedBy: 5, epoch: 13, storage: "s"}
	const commit = "1111111111111111111111111111111111111111"
	if r4PreparedCommentListETag("R4AT-1", basis, commit, wDerivation) == r4PreparedCommentListETag("R4AT-1", basis, commit, bDerivation) {
		t.Fatal("a tag derived as W's tree derives it must not stand for B's")
	}

	misplaced := identifierSourceTree{Dir: w.Dir, TreeID: b.TreeID}
	if written, err := identifierBuildWritesIn(misplaced, "widgets"); err == nil {
		t.Fatalf("B's write scan pointed at W's tree must refuse it, not read %v", written)
	}
	if derivation, err := r4PreparedCommentListDerivationIn(misplaced); err == nil {
		t.Fatalf("B's ETag derivation pointed at W's tree must refuse it, not read %+v", derivation)
	}
}

// TestR4SettleWaitsForEachCursorWorkerToPassTheWindowsEvents holds a window's end to the cursor
// workers' rule: an event the window wrote is owed by each worker that runs on the stack until its
// cursor stands at or past the event, a worker with no cursor row runs on no stack and owes
// nothing, and a cursor whose position cannot be read is waited for.
func TestR4SettleWaitsForEachCursorWorkerToPassTheWindowsEvents(t *testing.T) {
	t.Parallel()
	delta := &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{"events": {{Key: "id=5", Columns: map[string]any{
		"operation": "added",
		"after":     map[string]any{"id": json.Number("5"), "published_at": "2026-12-15T00:00:00+00:00", "payload": map[string]any{}},
	}}}}}
	after := func(fill, facts string) identifierEffectSnapshot {
		snap := identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{"events": {PrimaryKey: []string{"id"}}}}
		if fill != "" {
			snap.Rows["search_text_versions_fill"] = identifierSnapshotTable{PrimaryKey: []string{"id"},
				Rows: map[string]map[string]json.RawMessage{"1": {"id": json.RawMessage(`1`), "event_id": json.RawMessage(fill)}}}
		}
		if facts != "" {
			snap.Rows["issue_facts_cursor"] = identifierSnapshotTable{PrimaryKey: []string{"name"},
				Rows: map[string]map[string]json.RawMessage{"events": {"name": json.RawMessage(`"events"`), "position": json.RawMessage(facts)}}}
		}
		return snap
	}
	names := func(snap identifierEffectSnapshot) []string {
		var out []string
		for _, wait := range r4UnsettledRowsOf(t, delta, snap, 0) {
			out = append(out, wait.name)
		}
		return out
	}
	if got := names(after("4", "5")); len(got) != 1 || !strings.HasSuffix(got[0], "(keyword fill)") {
		t.Fatalf("a fill cursor below the window's event must be waited for, and a facts cursor at it not: %v", got)
	}
	if got := names(after("5", "4")); len(got) != 1 || !strings.HasSuffix(got[0], "(Legion facts)") {
		t.Fatalf("a facts cursor below the window's event must be waited for: %v", got)
	}
	if got := names(after("6", "5")); len(got) != 0 {
		t.Fatalf("cursors at or past the window's event owe nothing: %v", got)
	}
	if got := names(after("", "")); len(got) != 0 {
		t.Fatalf("a stack with no cursor row runs no cursor worker: %v", got)
	}
	if got := names(after(`null`, "5")); len(got) != 1 || !strings.HasSuffix(got[0], "(keyword fill)") {
		t.Fatalf("a cursor whose position cannot be read must be waited for: %v", got)
	}
	for _, wait := range r4UnsettledRowsOf(t, delta, after("4", "4"), 0) {
		if !strings.Contains(wait.query, ">= events.id") || len(wait.values) != 1 || wait.values[0] != "5" {
			t.Fatalf("each wait must read the cursor against the event's own id: %s %v", wait.query, wait.values)
		}
	}
}

// TestR4CursorsOwedReadARequestCapturesGuardImages holds the cursor wait (r4CursorsOwed) to a
// request capture's snapshot, which holds both cursor tables outside its compared set, in its
// table guard images: a cursor its image holds behind the newest event is owed, one at or past it
// is not, one whose position cannot be read is owed, and an image with no cursor row, or no image
// of the table, runs no such worker. A snapshot that compares the table is read from its rows.
func TestR4CursorsOwedReadARequestCapturesGuardImages(t *testing.T) {
	t.Parallel()
	capture := func(fill, facts string) identifierEffectSnapshot {
		snap := identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{"events": {PrimaryKey: []string{"id"}}}, Unlisted: map[string]identifierTableFingerprint{}}
		if fill != "" {
			snap.Unlisted["search_text_versions_fill"] = identifierTableFingerprint{Rows: 1, Images: fill}
		}
		if facts != "" {
			snap.Unlisted["issue_facts_cursor"] = identifierTableFingerprint{Rows: 1, Images: facts}
		}
		return snap
	}
	const (
		fillAt9      = `{"rows":{"1":{"id":1,"event_id":9}}}`
		fillUnread   = `{"rows":{"1":{"id":1,"event_id":null}}}`
		factsAt10    = `{"rows":{"events":{"name":"events","position":10}}}`
		noCursorRow  = `{"rows":{}}`
		newestEvent  = 10
		earlierEvent = 9
	)
	workers := func(owed []r4CursorWorker) []string {
		var names []string
		for _, cursor := range owed {
			names = append(names, cursor.worker)
		}
		return names
	}
	if position, runs := r4KeywordFillCursor.at(capture(fillAt9, factsAt10)); position != 9 || !runs {
		t.Fatalf("the fill cursor in a capture's guard image stands at %d (runs=%t), want 9", position, runs)
	}
	if got := workers(r4CursorsOwed(capture(fillAt9, factsAt10), newestEvent)); !slices.Equal(got, []string{r4KeywordFillCursor.worker}) {
		t.Fatalf("a fill cursor at 9 must be owed against the newest event 10, and a facts cursor at 10 not: %v", got)
	}
	if got := workers(r4CursorsOwed(capture(fillAt9, factsAt10), earlierEvent)); len(got) != 0 {
		t.Fatalf("cursors at or past the newest event owe nothing: %v", got)
	}
	if got := workers(r4CursorsOwed(capture(fillUnread, factsAt10), newestEvent)); !slices.Equal(got, []string{r4KeywordFillCursor.worker}) {
		t.Fatalf("a cursor whose position cannot be read must be owed: %v", got)
	}
	if position, runs := r4KeywordFillCursor.at(capture(noCursorRow, "")); position != 0 || runs {
		t.Fatalf("an image with no cursor row gives (%d, %t), want (0, false)", position, runs)
	}
	if position, runs := r4LegionFactsCursor.at(capture("", "")); position != 0 || runs {
		t.Fatalf("a capture with no image of the table gives (%d, %t), want (0, false)", position, runs)
	}
	if got := workers(r4CursorsOwed(capture(noCursorRow, ""), newestEvent)); len(got) != 0 {
		t.Fatalf("a stack with no cursor row runs no cursor worker: %v", got)
	}
	compared := identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{"search_text_versions_fill": {PrimaryKey: []string{"id"},
		Rows: map[string]map[string]json.RawMessage{"1": {"id": json.RawMessage(`1`), "event_id": json.RawMessage(`9`)}}}}}
	if got := workers(r4CursorsOwed(compared, newestEvent)); !slices.Equal(got, []string{r4KeywordFillCursor.worker}) {
		t.Fatalf("a snapshot that compares the fill cursor's table must be read from its rows: %v", got)
	}
}

// TestR4AwaitCursorsClosesARequestCaptureOnceEachCursorPassesItsEvents holds the wait a request
// capture takes before its closing snapshot (famMiscSendSettled) to a real database whose cursor
// tables lie outside the capture's compared set: with both cursors at the newest event it waits
// for nothing, and once the window writes an event it returns only after each cursor stands at
// that event. Each cursor's table is held under a lock that the wait's read of it queues behind,
// and the test moves the cursors only as it finds a read queued there: the fill cursor first, then
// the facts cursor once the wait has read it behind, so a wait that returns before the test came
// to move the facts cursor fails.
func TestR4AwaitCursorsClosesARequestCaptureOnceEachCursorPassesItsEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Empty(t)
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		t.Fatalf("open the wait's database: %v", err)
	}
	t.Cleanup(pool.Close)
	// The wait reads on connections that send each query in one round trip, so a read that
	// queues behind a hold keeps its lock from its parse to its end, and a hold the test takes
	// after letting that read through waits for it to end.
	waits, err := pgxpool.ParseConfig(database)
	if err != nil {
		t.Fatalf("read the wait's database URL: %v", err)
	}
	waits.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	waitPool, err := pgxpool.NewWithConfig(ctx, waits)
	if err != nil {
		t.Fatalf("open the wait's connections: %v", err)
	}
	t.Cleanup(waitPool.Close)
	write := func(t *testing.T, statement string) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		`create table events (id bigint primary key)`,
		`create table search_text_versions_fill (id int primary key, event_id bigint not null)`,
		`create table issue_facts_cursor (name text primary key, position bigint not null)`,
		`insert into events select generate_series(1, 9)`,
		`insert into search_text_versions_fill values (1, 9)`,
		`insert into issue_facts_cursor values ('events', 9)`,
	} {
		write(t, statement)
	}
	before, err := captureEffectTables(ctx, pool, nil, nil)
	if err != nil {
		t.Fatalf("the capture's opening snapshot: %v", err)
	}
	for _, table := range []string{"search_text_versions_fill", "issue_facts_cursor"} {
		if _, compared := before.Rows[table]; compared {
			t.Fatalf("the capture compares %s, which a request capture holds outside its compared set", table)
		}
	}
	if r4AwaitCursors(t, waitPool, "a capture whose cursors stand at the newest event", before) {
		t.Fatal("cursors at the newest event must owe no wait")
	}
	write(t, `insert into events values (10)`)
	hold := func(table string) (pgx.Tx, error) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, "lock table "+table+" in access exclusive mode"); err != nil {
			_ = tx.Rollback(ctx)
			return nil, err
		}
		return tx, nil
	}
	fillHold, err := hold("search_text_versions_fill")
	if err != nil {
		t.Fatalf("hold the fill cursor's table: %v", err)
	}
	t.Cleanup(func() { _ = fillHold.Rollback(ctx) })
	factsHold, err := hold("issue_facts_cursor")
	if err != nil {
		t.Fatalf("hold the facts cursor's table: %v", err)
	}
	t.Cleanup(func() { _ = factsHold.Rollback(ctx) })
	name := t.Name()
	queuedBehind := func(holder pgx.Tx) error {
		pid := int32(holder.Conn().PgConn().PID())
		var readErr error
		if err := testwait.InHelper(name, fmt.Sprintf("a read queued behind backend %d's hold", pid), func() bool {
			var queued bool
			readErr = pool.QueryRow(ctx, `select exists (select from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))`, pid).Scan(&queued)
			return readErr != nil || queued
		}); err != nil {
			return err
		}
		return readErr
	}
	factsMoving := make(chan struct{})
	moved := make(chan error, 1)
	go func() {
		moved <- func() error {
			if err := queuedBehind(fillHold); err != nil {
				return fmt.Errorf("wait for the read of the fill cursor: %w", err)
			}
			if _, err := fillHold.Exec(ctx, `update search_text_versions_fill set event_id = 10`); err != nil {
				return err
			}
			if err := fillHold.Commit(ctx); err != nil {
				return err
			}
			if err := queuedBehind(factsHold); err != nil {
				return fmt.Errorf("wait for the read of the facts cursor: %w", err)
			}
			if err := factsHold.Rollback(ctx); err != nil {
				return err
			}
			// The lock is granted once the read just let through has ended, which read the facts
			// cursor behind.
			again, err := hold("issue_facts_cursor")
			if err != nil {
				return fmt.Errorf("hold the facts cursor's table again: %w", err)
			}
			defer func() { _ = again.Rollback(ctx) }()
			if err := queuedBehind(again); err != nil {
				return fmt.Errorf("wait for the next read of the facts cursor: %w", err)
			}
			close(factsMoving)
			if _, err := again.Exec(ctx, `update issue_facts_cursor set position = 10 where name = 'events'`); err != nil {
				return err
			}
			return again.Commit(ctx)
		}()
	}()
	if !r4AwaitCursors(t, waitPool, "a capture whose window wrote event 10", before) {
		t.Fatal("cursors behind the window's event must be waited for")
	}
	select {
	case <-factsMoving:
	default:
		t.Fatal("the wait returned before the facts cursor moved")
	}
	if err := <-moved; err != nil {
		t.Fatalf("move the cursors: %v", err)
	}
	var fill, facts int64
	if err := pool.QueryRow(ctx, `select (select event_id from search_text_versions_fill), (select position from issue_facts_cursor where name = 'events')`).Scan(&fill, &facts); err != nil {
		t.Fatalf("read the cursors: %v", err)
	}
	if fill < 10 || facts < 10 {
		t.Fatalf("the wait returned with the fill cursor at %d and the facts cursor at %d, before the window's event 10", fill, facts)
	}
}

// TestR4SettleWaitsForAnArmedDocumentSettlement holds a window's end to the document settlement's
// rule: a pending-settlement row the window wrote that is younger than r4SettlementArmedFor is
// waited for until it is gone or that old, and an older row (a rebuild's, which no timer settles),
// a row the settlement already deleted and no row owe nothing.
func TestR4SettleWaitsForAnArmedDocumentSettlement(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	after := identifierEffectSnapshot{At: at, Rows: map[string]identifierSnapshotTable{"doc_settlements_pending": {PrimaryKey: []string{"artifact_id"}}}}
	row := func(operation string, image map[string]any) *identifierRequestEffectDelta {
		columns := map[string]any{"operation": operation}
		if image != nil {
			columns["after"] = image
		}
		return &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{"doc_settlements_pending": {{Key: "artifact_id=d1", Columns: columns}}}}
	}
	pending := func(age time.Duration) map[string]any {
		return map[string]any{"artifact_id": "0195d1a0-3242-7000-8000-0000000000d1", "marked_at": at.Add(-age).Format(time.RFC3339Nano)}
	}
	waits := r4UnsettledRowsOf(t, row("added", pending(time.Second)), after, 0)
	if len(waits) != 1 || !strings.HasSuffix(waits[0].name, "(document settlement)") {
		t.Fatalf("a pending row younger than %s must be waited for: %+v", r4SettlementArmedFor, waits)
	}
	if want := "coalesce((select marked_at <= now() - interval '5 seconds' from"; !strings.Contains(waits[0].query, want) || len(waits[0].values) != 1 {
		t.Fatalf("the wait must end once the row is gone or %s old, read by its key: %s %v", r4SettlementArmedFor, waits[0].query, waits[0].values)
	}
	for name, delta := range map[string]*identifierRequestEffectDelta{
		"a pending row older than the settle's bound": row("added", pending(10*time.Second)),
		"a pending row the settlement deleted":        row("deleted", nil),
		"no pending row":                              {Tables: map[string][]r4TableRow{}},
	} {
		if got := r4UnsettledRowsOf(t, delta, after, 0); len(got) != 0 {
			t.Errorf("%s owes no settlement: %+v", name, got)
		}
	}
}

// TestR4SettleWaitsForEachCheckStateMarkDue holds a window's end to the check states settler's
// rule: a check_states_owed mark the window wrote that is due as the window ends, or whose due_at
// is no time, is waited for until the settler has deleted it, read by its id, and a mark a settle
// left due later, a mark the settler already deleted and no mark owe nothing.
func TestR4SettleWaitsForEachCheckStateMarkDue(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	after := identifierEffectSnapshot{At: at, Rows: map[string]identifierSnapshotTable{"check_states_owed": {PrimaryKey: []string{"id"}}}}
	row := func(operation string, image map[string]any) *identifierRequestEffectDelta {
		columns := map[string]any{"operation": operation}
		if image != nil {
			columns["after"] = image
		}
		return &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{"check_states_owed": {{Key: "id=7", Columns: columns}}}}
	}
	mark := func(dueAt any) map[string]any {
		return map[string]any{"id": json.Number("7"), "issue_key": "IDRF-9", "due_at": dueAt, "failures": json.Number("0")}
	}
	for name, dueAt := range map[string]any{
		"a mark due before the window ended": at.Add(-time.Second).Format(time.RFC3339Nano),
		"a mark due as the window ended":     at.Format(time.RFC3339Nano),
		"a mark whose due_at is no time":     "soon",
	} {
		waits := r4UnsettledRowsOf(t, row("added", mark(dueAt)), after, 0)
		if len(waits) != 1 || !strings.HasSuffix(waits[0].name, "(check states settler)") {
			t.Fatalf("%s must be waited for: %+v", name, waits)
		}
		if want := "coalesce((select due_at > now() from"; !strings.Contains(waits[0].query, want) || len(waits[0].values) != 1 || waits[0].values[0] != "7" {
			t.Fatalf("%s: the wait must end once the mark is gone, read by its id: %s %v", name, waits[0].query, waits[0].values)
		}
	}
	for name, delta := range map[string]*identifierRequestEffectDelta{
		"a mark a settle left due later": row("added", mark(at.Add(30*time.Second).Format(time.RFC3339Nano))),
		"a mark the settler deleted":     row("deleted", nil),
		"no mark":                        {Tables: map[string][]r4TableRow{}},
	} {
		if got := r4UnsettledRowsOf(t, delta, after, 0); len(got) != 0 {
			t.Errorf("%s owes no settle: %+v", name, got)
		}
	}
}

// TestR4SettleOutboxSQLAndImageCheckGiveEachEventOneVerdict holds the events outbox rule's two
// readings to one definition on a real events table: a published or pending event is settled, and
// an event never tried, due again or backing off to a later attempt is not. The image check reads
// each row as a window's snapshot holds it (row_to_json), at PostgreSQL's clock, and the wait a
// window's end polls (r4UnsettledRows, r4SettleWait.settled), opened from an image read while the
// event was still in flight, reads the row as it stands through the rule's settled SQL. Both must
// give that verdict, or a window's end could find a row settled by its poll and open the wait
// again until its bound. The wait polls coalesce((select settled ...), true), so a settled SQL
// that is null for an event reads it settled: the control that adds a back-off clause fails on the
// backed-off event alone where that clause is null-safe, and on the never-tried event too where
// it is not.
func TestR4SettleOutboxSQLAndImageCheckGiveEachEventOneVerdict(t *testing.T) {
	t.Parallel()
	var rule r4SettleRule
	for _, each := range r4SettleRules["events"] {
		if each.worker == "outbox" {
			rule = each
		}
	}
	if rule.settled == "" || rule.unsettled == nil {
		t.Fatal("the events table has no outbox settle rule")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the rule's database: %v", err)
	}
	t.Cleanup(pool.Close)
	for _, statement := range []string{
		`create table events (id bigint primary key, published_at timestamptz, payload jsonb not null, next_attempt_at timestamptz)`,
		`insert into events values
			(1, now() - interval '1 second', '{}', null),
			(2, null, '{"pending": true}', null),
			(3, null, '{}', null),
			(4, null, '{}', now() - interval '1 second'),
			(5, null, '{}', now() + interval '1 minute')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	events := map[string]struct {
		name    string
		settled bool
	}{
		"1": {"published", true},
		"2": {"pending", true},
		"3": {"never-tried", false},
		"4": {"unpublished-due", false},
		"5": {"backed-off", false},
	}
	rows, err := pool.Query(ctx, `select id::text, row_to_json(e)::text, now() from events e order by id`)
	if err != nil {
		t.Fatalf("read the events: %v", err)
	}
	images := map[string]map[string]any{}
	var clock time.Time
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text, &clock); err != nil {
			t.Fatalf("read an event: %v", err)
		}
		decoded, err := decodeStrictJSON([]byte(text))
		image, ok := decoded.(map[string]any)
		if err != nil || !ok {
			t.Fatalf("decode event %s: %T %v", id, decoded, err)
		}
		images[id] = image
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events: %v", err)
	}
	after := identifierEffectSnapshot{At: clock, Rows: map[string]identifierSnapshotTable{"events": {PrimaryKey: []string{"id"}}}}
	waits := func(t *testing.T, image func(id string) map[string]any) map[string]r4SettleWait {
		t.Helper()
		var changed []r4TableRow
		for _, id := range slices.Sorted(maps.Keys(events)) {
			changed = append(changed, r4TableRow{Key: "id=" + id, Columns: map[string]any{"operation": "added", "after": image(id)}})
		}
		out := map[string]r4SettleWait{}
		for _, wait := range r4UnsettledRowsOf(t, &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{"events": changed}}, after, 0) {
			if !strings.HasSuffix(wait.name, "(outbox)") || len(wait.values) != 1 || !strings.Contains(wait.query, rule.settled) {
				t.Fatalf("a wait that is not the outbox rule's own: %s %s %v", wait.name, wait.query, wait.values)
			}
			id, _ := wait.values[0].(string)
			out[id] = wait
		}
		return out
	}
	opened := waits(t, func(id string) map[string]any { return images[id] })
	var misread []string
	for id, event := range events {
		if _, waited := opened[id]; waited == event.settled {
			misread = append(misread, event.name)
		}
	}
	if len(misread) != 0 {
		t.Fatalf("the image check must open a wait for each event in flight and for no other; it reads these otherwise: %v", misread)
	}

	inFlight := waits(t, func(id string) map[string]any {
		return map[string]any{"id": json.Number(id), "published_at": nil, "payload": map[string]any{}, "next_attempt_at": nil}
	})
	if len(inFlight) != len(events) {
		t.Fatalf("an image of each event in flight must open its wait: opened %d of %d", len(inFlight), len(events))
	}
	sqlDisagreements := func(t *testing.T, settled string) []string {
		t.Helper()
		var out []string
		for id, wait := range inFlight {
			wait.query = strings.Replace(wait.query, rule.settled, settled, 1)
			if wait.settled(t, pool) != events[id].settled {
				out = append(out, events[id].name)
			}
		}
		slices.Sort(out)
		return out
	}
	if got := sqlDisagreements(t, rule.settled); len(got) != 0 {
		t.Fatalf("the wait's settled SQL must read each event as its verdict; it reads these otherwise: %v", got)
	}
	if got := sqlDisagreements(t, rule.settled+" or coalesce(next_attempt_at > now(), false)"); !slices.Equal(got, []string{"backed-off"}) {
		t.Fatalf("a settled SQL that reads a backed-off event settled must fail on that event alone, so this controls nothing: %v", got)
	}
	if got := sqlDisagreements(t, rule.settled+" or next_attempt_at > now()"); !slices.Equal(got, []string{"backed-off", "never-tried"}) {
		t.Fatalf("a back-off clause that is null for a never-tried event must read it settled through the wait's coalesce as well: %v", got)
	}
}

// TestR4SettleSpecVectorSQLAndImageCheckGiveEachIssueOneVerdict holds the keyword spec vector
// pass's rule (r4SpecVectorOwes, r4SpecVectorSettledSQL) to one definition on real keyword, mark
// and spec version tables of W's shape, read with W's left predicate (identifierSpecVectorLeftW),
// as TestR4SettleOutboxSQLAndImageCheckGiveEachEventOneVerdict does the outbox rule. A window's
// delta holds the keyword row its write added, its issue's newest version, and not the version that
// row replaced, the one the pass marks. An issue whose replaced version is marked, an issue of one
// version, an issue whose replaced version's spec version holds markdown and no vector (left for a
// later sweep) and a comment are settled; an issue whose replaced version has no mark is not. The
// image check reads the snapshot a window's end reads (captureSchemaRows), and the wait reads the
// tables as they stand through the rule's settled SQL in r4UnsettledRows' coalesce. Once the mark
// lands, the window's end opens no wait and the owed issue's wait reads settled. Two controls must
// fail: a settled SQL with no mark check reads the marked issue owed, and one that applies the
// condition to the delta's row alone reads the owed issue settled, since that row has no later
// version. B's predicate cannot read W's database at all, which names no form table, and a window
// whose database no build is named for fails naming the rule.
func TestR4SettleSpecVectorSQLAndImageCheckGiveEachIssueOneVerdict(t *testing.T) {
	t.Parallel()
	rules := r4SettleRules["search_text_versions"]
	if len(rules) != 1 || !rules[0].specLeft {
		t.Fatalf("the keyword table must have the spec vector pass's settle rule alone: %d rules", len(rules))
	}
	rule := rules[0]
	rule.settled = r4SpecVectorSettledSQL(identifierSpecVectorLeftW)
	onW := func() (identifierSpecVectorLeft, error) { return identifierSpecVectorLeftW, nil }
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the rule's database: %v", err)
	}
	t.Cleanup(pool.Close)
	const (
		owedSpec = "0195d1a0-3242-7000-8000-0000000000b1"
		leftSpec = "0195d1a0-3242-7000-8000-0000000000b2"
		comment  = "0195d1a0-3242-7000-8000-0000000000b3"
	)
	for _, statement := range []string{
		`create table search_text_versions (kind text not null, id text not null, event_seq integer not null,
			spec_artifact_id uuid, spec_version integer, primary key (kind, id, event_seq))`,
		`create table search_text_versions_spec (id text not null, event_seq integer not null, spec_vector text not null,
			primary key (id, event_seq))`,
		`create table artifact_versions (artifact_id uuid not null, number integer not null, markdown text, search tsvector,
			primary key (artifact_id, number))`,
		`insert into artifact_versions values
			('` + owedSpec + `', 1, '# alpha', 'alpha'), ('` + owedSpec + `', 2, '# beta', 'beta'),
			('` + leftSpec + `', 1, '# gamma', null), ('` + leftSpec + `', 2, '# delta', 'delta')`,
		`insert into search_text_versions values
			('issue', 'SPM-1', 1, null, null), ('issue', 'SPM-1', 2, null, null),
			('issue', 'SPO-1', 1, '` + owedSpec + `', 1), ('issue', 'SPO-1', 2, '` + owedSpec + `', 2),
			('issue', 'SPC-1', 1, null, null),
			('issue', 'SPL-1', 1, '` + leftSpec + `', 1), ('issue', 'SPL-1', 2, '` + leftSpec + `', 2),
			('comment', '` + comment + `', 1, null, null), ('comment', '` + comment + `', 2, null, null)`,
		`insert into search_text_versions_spec values ('SPM-1', 1, 'row')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	issues := map[string]struct {
		name, newest string
		settled      bool
	}{
		"SPM-1": {"marked", "2", true},
		"SPO-1": {"owed", "2", false},
		"SPC-1": {"one-version", "1", true},
		"SPL-1": {"left-for-sweep", "2", true},
		comment: {"comment", "2", true},
	}
	snapshot := func(t *testing.T) identifierEffectSnapshot {
		t.Helper()
		snap, err := captureSchemaRows(ctx, pool)
		if err != nil {
			t.Fatalf("snapshot the rule's tables: %v", err)
		}
		return snap
	}
	// added is the delta of a window whose write gave each issue, and the comment, its newest
	// version, each row as snap holds it.
	added := func(t *testing.T, snap identifierEffectSnapshot) *identifierRequestEffectDelta {
		t.Helper()
		var rows []r4TableRow
		for key, image := range identifierSnapshotRowsOf(snap, "search_text_versions") {
			id, _ := identifierLeafText(image["id"])
			seq, _ := identifierLeafText(image["event_seq"])
			if issue, ok := issues[id]; ok && issue.newest == seq {
				rows = append(rows, r4TableRow{Key: key, Columns: map[string]any{"operation": "added", "after": image}})
			}
		}
		if len(rows) != len(issues) {
			t.Fatalf("the delta must hold one added row of each issue: %d of %d", len(rows), len(issues))
		}
		return &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{"search_text_versions": rows}}
	}
	waits := func(t *testing.T, delta *identifierRequestEffectDelta, after identifierEffectSnapshot) map[string]r4SettleWait {
		t.Helper()
		out := map[string]r4SettleWait{}
		opened, err := r4UnsettledRows(delta, after, 0, onW)
		if err != nil {
			t.Fatal(err)
		}
		for _, wait := range opened {
			if !strings.HasSuffix(wait.name, "("+rule.worker+")") || len(wait.values) != 3 || !strings.Contains(wait.query, rule.settled) {
				t.Fatalf("a wait that is not the spec vector rule's own: %s %s %v", wait.name, wait.query, wait.values)
			}
			id, _ := wait.values[1].(string)
			out[id] = wait
		}
		return out
	}

	after := snapshot(t)
	delta := added(t, after)
	opened := waits(t, delta, after)
	var misread []string
	for id, issue := range issues {
		if _, waited := opened[id]; waited == issue.settled {
			misread = append(misread, issue.name)
		}
	}
	if len(misread) != 0 {
		slices.Sort(misread)
		t.Fatalf("the image check must open a wait for each issue the pass owes a mark and for no other; it reads these otherwise: %v", misread)
	}

	// owing is after's keyword table with an unmarked version 0 of each issue beside its own, and no
	// marks or spec versions, so the image check opens the wait of each issue, whose settled SQL
	// then reads the tables as they stand.
	keyword := after.Rows["search_text_versions"]
	forged := maps.Clone(keyword.Rows)
	for id := range issues {
		forged["forged/"+id] = map[string]json.RawMessage{"kind": json.RawMessage(`"issue"`), "id": json.RawMessage(strconv.Quote(id)), "event_seq": json.RawMessage(`0`)}
	}
	owing := identifierEffectSnapshot{At: after.At, Rows: map[string]identifierSnapshotTable{
		"search_text_versions": {PrimaryKey: keyword.PrimaryKey, Rows: forged},
	}}
	inFlight := waits(t, delta, owing)
	if _, waited := inFlight[comment]; waited || len(inFlight) != len(issues)-1 {
		t.Fatalf("an image of each issue owing a mark must open its wait, and a comment's row none: opened %v", slices.Sorted(maps.Keys(inFlight)))
	}
	sqlDisagreements := func(t *testing.T, settled string) []string {
		t.Helper()
		var out []string
		for id, wait := range inFlight {
			wait.query = strings.Replace(wait.query, rule.settled, settled, 1)
			if wait.settled(t, pool) != issues[id].settled {
				out = append(out, issues[id].name)
			}
		}
		slices.Sort(out)
		return out
	}
	if got := sqlDisagreements(t, rule.settled); len(got) != 0 {
		t.Fatalf("the wait's settled SQL must read each issue as its verdict; it reads these otherwise: %v", got)
	}
	const markCheck = "AND NOT EXISTS (SELECT FROM search_text_versions_spec s WHERE s.id = k.id AND s.event_seq = k.event_seq)"
	unmarked := strings.Replace(rule.settled, markCheck, "", 1)
	if unmarked == rule.settled {
		t.Fatal("the settled SQL holds no mark check for the control to drop")
	}
	if got := sqlDisagreements(t, unmarked); !slices.Equal(got, []string{"marked"}) {
		t.Fatalf("a settled SQL with no mark check must read the marked issue owed, and no other issue otherwise, or this controls nothing: %v", got)
	}
	const issueVersions = "k.id = search_text_versions.id and"
	rowAlone := strings.Replace(rule.settled, issueVersions, issueVersions+" k.event_seq = search_text_versions.event_seq and", 1)
	if rowAlone == rule.settled {
		t.Fatal("the settled SQL reads no version of the row's issue for the control to narrow to the row")
	}
	if got := sqlDisagreements(t, rowAlone); !slices.Equal(got, []string{"owed"}) {
		t.Fatalf("a settled SQL that reads the delta's row alone must read the owed issue settled, its row having no later version, and no other issue otherwise: %v", got)
	}

	if _, err := pool.Exec(ctx, `insert into search_text_versions_spec values ('SPO-1', 1, 'version')`); err != nil {
		t.Fatalf("land the owed mark: %v", err)
	}
	landed := snapshot(t)
	if got := waits(t, added(t, landed), landed); len(got) != 0 {
		t.Fatalf("once the pass has marked the replaced version, a window's end must open no wait: %v", slices.Sorted(maps.Keys(got)))
	}
	if !inFlight["SPO-1"].settled(t, pool) {
		t.Fatal("the owed issue's wait must read settled once its replaced version holds its mark")
	}
	if err := pool.QueryRow(ctx, identifierSpecVectorsOwedQuery(identifierSpecVectorLeftB)).Scan(new(int)); err == nil || !strings.Contains(err.Error(), "artifact_version_forms") {
		t.Fatalf("B's predicate must not read W's database, which has no form table: %v", err)
	} else {
		t.Logf("must-fail control B's predicate on W's database: %v", err)
	}
	if _, err := r4UnsettledRows(delta, after, 0, nil); err == nil || !strings.Contains(err.Error(), "no build serving the window's database names its predicate") {
		t.Fatalf("a window with no serving build must fail naming the rule: %v", err)
	} else {
		t.Logf("must-fail control a window with no serving build: %v", err)
	}
}

// TestIdentifierR4WindowSourceTimesKeepEachDeliveredMessagesCreation holds a window that writes a
// message's delivery attempt, as a retry's does, to the message's created_at as found before the
// window (r4WindowSourceTimes), which the attempt's delivery frame carries: each side's frame binds
// to its own stored message, and a time that is not its side's stored one fails.
func TestIdentifierR4WindowSourceTimesKeepEachDeliveredMessagesCreation(t *testing.T) {
	const message = "0195d1a0-3242-7000-8000-0000000000d3"
	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	window := func(win identifierTimeWindow, stored, sent time.Time) r4Observation {
		frame, err := json.Marshal(map[string]any{"event": map[string]any{"payload": map[string]any{"id": message, "created_at": sent.Format(time.RFC3339Nano)}}})
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(map[string]string{"target_session": "s", "payload": string(frame)})
		if err != nil {
			t.Fatal(err)
		}
		created, err := json.Marshal(stored.Format(time.RFC3339Nano))
		if err != nil {
			t.Fatal(err)
		}
		key, err := json.Marshal(map[string]any{"id": message})
		if err != nil {
			t.Fatal(err)
		}
		delta := &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"message_deliveries": {{Key: "message_id=" + message + ",attempt=2", Columns: map[string]any{
				"operation": "added", "after": map[string]any{"message_id": message, "attempt": json.Number("2"), "state": "sent"},
			}}}},
			Probes: map[string]int64{},
			Calls: map[string][]map[string]any{"listener": {identifierProbeCall(http.MethodPost, "/v1/messages/send", http.StatusOK, &identifierCapturedRequest{
				Host: "h", EscapedPath: "/v1/messages/send", RequestURI: "/v1/messages/send", Query: map[string]any{}, Header: map[string]any{}, Body: body,
			})}},
			Window: win,
		}
		delta.SourceTimes = r4WindowSourceTimes(delta, identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{
			"messages": {PrimaryKey: []string{"id"}, Rows: map[string]map[string]json.RawMessage{string(key): {"created_at": created}}},
		}})
		var obs r4Observation
		r4ObserveWindow(&obs, "retry", delta)
		return obs
	}
	compare := func(b, h r4Observation) identifierComparisonResult {
		var cfg r4ComparisonConfig
		r4BindWindows(&cfg, b, h)
		return compareR4BToH(b, h, cfg)
	}
	lStored, rStored := lWin.Start.Add(-time.Second), rWin.Start.Add(-2*time.Second)
	b := window(lWin, lStored, lStored)
	if res := compare(b, window(rWin, rStored, rStored)); !res.Equal {
		t.Fatalf("the created_at each side's delivery frame copied from its own stored message must bind: %v", res.Differences)
	}
	if res := compare(b, window(rWin, rStored, rStored.Add(time.Millisecond))); res.Equal {
		t.Fatal("a delivery frame's created_at that is not its side's stored message's must fail")
	}
}

// TestIdentifierR4WindowComparesItsCalls holds an R4 window to the calls its stack's fronts logged
// in it (r4WindowFronts): two sides whose windows logged the same call compare equal, a call that
// differs on one side fails, and a front the stack lacks leaves its log out of the window, named not
// collected, never read as an observed empty log.
func TestIdentifierR4WindowComparesItsCalls(t *testing.T) {
	capturing := idRefEffectCapture.Load()
	idRefEffectCapture.Store(true)
	t.Cleanup(func() { idRefEffectCapture.Store(capturing) })
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"sent"}`)
	}))
	t.Cleanup(listener.Close)
	client := &http.Client{Timeout: 10 * time.Second}
	window := func(session string) (r4Observation, *identifierRequestEffectDelta) {
		proxy := startIdentifierListenerProxy(t, listener.URL)
		probes := &identifierExternalProbes{ListenerProxy: proxy}
		read := func() identifierEffectSnapshot {
			return identifierEffectSnapshot{Probes: map[string]int64{}, Calls: r4KeepWindowLogs(probes, captureIdentifierProbeCalls(probes)), At: time.Now()}
		}
		before := read()
		resp, err := client.Post(proxy.URL()+"/v1/messages/send", "application/json", strings.NewReader(`{"target_session":"`+session+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("send through the listener proxy: status=%d err=%v", resp.StatusCode, err)
		}
		r4PreparedPoll(t, "the listener proxy logging the send", 10*time.Second, func() (string, bool) {
			proxy.mu.Lock()
			defer proxy.mu.Unlock()
			return fmt.Sprintf("logged=%d", len(proxy.inventoryCalls)), len(proxy.inventoryCalls) == 1
		})
		endpoint, err := url.Parse(proxy.URL())
		if err != nil {
			t.Fatal(err)
		}
		delta := &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{}, Window: identifierTimeWindow{Start: before.At}}
		if err := r4WindowFronts(delta, before, read(), map[string]string{"listener": endpoint.Host}, &identifierEffectConfig{}); err != nil {
			t.Fatal(err)
		}
		var obs r4Observation
		r4ObserveWindow(&obs, "send", delta)
		return obs, delta
	}
	b, delta := window("r4-window-a")
	t.Run("the same call on each side compares equal", func(t *testing.T) {
		h, _ := window("r4-window-a")
		if res := compareR4BToH(b, h, r4ComparisonConfig{}); !res.Equal {
			t.Fatalf("differences: %s", strings.Join(res.Differences, "; "))
		}
	})
	t.Run("a call that differs on one side fails", func(t *testing.T) {
		h, _ := window("r4-window-b")
		res := compareR4BToH(b, h, r4ComparisonConfig{})
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "effect:listener-calls[0]") }) {
			t.Fatalf("equal=%t differences=%s", res.Equal, strings.Join(res.Differences, "; "))
		}
	})
	t.Run("a front the stack lacks is not collected, not an empty log", func(t *testing.T) {
		if len(delta.Calls["listener"]) != 1 {
			t.Fatalf("the window logged %d listener calls, want the one send", len(delta.Calls["listener"]))
		}
		missing := identifierUnexaminedEffectDimensions(delta)
		every := identifierUnexaminedEffectDimensions(&identifierRequestEffectDelta{Calls: map[string][]map[string]any{}, Probes: map[string]int64{}})
		for _, log := range []string{"broker", "broker-introspection", "github", "blob", "nats"} {
			if _, observed := delta.Calls[log]; observed {
				t.Errorf("%s: the window holds a log of a front the stack lacks", log)
			}
			fields := 0
			for _, dimension := range every {
				if !strings.HasPrefix(dimension, log+".") {
					continue
				}
				fields++
				if !slices.Contains(missing, dimension) {
					t.Errorf("%s: %s is not named not collected", log, dimension)
				}
			}
			if fields == 0 {
				t.Errorf("%s: a delta with no log names none of its fields not collected", log)
			}
		}
		for _, dimension := range missing {
			if strings.HasPrefix(dimension, "listener.") {
				t.Errorf("the listener's log holds its call whole, yet %s is named not collected", dimension)
			}
		}
	})
}

// TestIdentifierR4WindowJudgesTheTokensTheRigPresents holds the harness's senders to the ledger
// of presented credentials its windows judge token rows by (identifierRecordPresentation): a
// token that a request presents to a process registered as a stack's launch registers its own
// (identifierServesDatabase), sent by the prepared rig's call, by r4PreparedSend or through a
// client's proxy (famClientForward), each with the User-Agent its access line repeats, may move
// its row's last_used_at where that line names the token's owner, and a token no request
// presented still may not.
func TestIdentifierR4WindowJudgesTheTokensTheRigPresents(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(address.Port())
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{"called": "dsp_r4-window-called", "sent": "dsp_r4-window-sent", "proxied": "dsp_r4-window-proxied", "unpresented": "dsp_r4-window-unpresented"}
	s := &r4PreparedStack{
		identifierRoleStack: &identifierRoleStack{
			Role:        "B",
			DatabaseURL: "postgres://r4-window-presented.invalid/" + strconv.Itoa(port),
			Process:     &dispatchProcess{port: port},
			DirectHTTP:  server.Client(),
			Creds:       identifierCredentials{PersonalPersonToken: tokens["called"]},
		},
		harness: &identifierRefusalsHarness{},
	}
	identifierServesDatabase(s.Process.url(""), s.DatabaseURL)
	from := identifierPresentedCount(s.DatabaseURL)
	window := identifierTimeWindow{Start: time.Now()}
	if answer := s.call(t, credPersonalPerson, http.MethodGet, "/api/v1/issues", "", nil); answer.status != http.StatusNoContent {
		t.Fatalf("the rig's call: status=%d", answer.status)
	}
	request, err := http.NewRequest(http.MethodGet, s.Process.url("/api/v1/issues"), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+tokens["sent"])
	request.Header.Set("User-Agent", "r4-window-sent")
	if sent := r4PreparedSend(server.Client(), request); sent.err != nil || sent.answer.status != http.StatusNoContent {
		t.Fatalf("r4PreparedSend: status=%d err=%v", sent.answer.status, sent.err)
	}
	proxy := famClientStartProxy(t, s.identifierRoleStack, "/api/v1/projects/R4WIN/artifacts", nil)
	proxied, err := http.NewRequest(http.MethodGet, proxy.server.URL+"/api/v1/issues", nil)
	if err != nil {
		t.Fatal(err)
	}
	proxied.Header.Set("Authorization", "Bearer "+tokens["proxied"])
	proxied.Header.Set("User-Agent", "r4-window-proxied")
	answer, err := server.Client().Do(proxied)
	if err != nil {
		t.Fatalf("the client's call through the proxy: %v", err)
	}
	_ = answer.Body.Close()
	if answer.StatusCode != http.StatusNoContent {
		t.Fatalf("the client's call through the proxy: status=%d", answer.StatusCode)
	}
	window.End = time.Now()
	used := window.End.UTC().Format(time.RFC3339Nano)
	const owner = "ada@example.com"
	before, after := map[string]map[string]any{}, map[string]map[string]any{}
	for name, token := range tokens {
		before[name] = map[string]any{"id": name, "owner": owner, "token_hash": `\x` + sha256HexString(token), "last_used_at": nil}
		after[name] = map[string]any{"id": name, "owner": owner, "token_hash": `\x` + sha256HexString(token), "last_used_at": used}
	}
	presented := identifierPresentedSince(s.DatabaseURL, from)
	var lines []identifierAccessLine
	for _, p := range presented {
		lines = append(lines, identifierAccessLine{UserAgent: p.UserAgent, CallerKind: "token", Caller: owner})
	}
	violations := identifierOwnRequestRowChanges("agent_tokens", before, after, identifierAccessSpan{Window: presented, Lines: lines}, window, false)
	if want := "agent_tokens row unpresented is the row of no token a request in the window presented"; len(violations) != 1 || violations[0] != want {
		t.Fatalf("violations=%q, want only %q", violations, want)
	}
}

// TestIdentifierR4WindowVerifiesCallsByItsStacksKeys holds an R4 window's comparison to the keys its
// stack signs with, which the window's delta carries (identifierDeltaEffectConfig): two App JWTs,
// each signed in its own side's window, bind where both sides' deltas carry the App's key, and stay
// a difference where one side's delta carries none.
func TestIdentifierR4WindowVerifiesCallsByItsStacksKeys(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwt := func(iat time.Time) string {
		claims, err := json.Marshal(map[string]any{"iss": idRefGitHubAppClientID, "iat": iat.Unix(), "exp": iat.Add(10 * time.Minute).Unix()})
		if err != nil {
			t.Fatal(err)
		}
		signing := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
		sum := sha256.Sum256([]byte(signing))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		return signing + "." + base64.RawURLEncoding.EncodeToString(signature)
	}
	keys := map[string]*rsa.PublicKey{identifierTokenKeyName(idRefGitHubAppClientID, ""): &key.PublicKey}
	window := func(at time.Time, effects *identifierEffectConfig) r4Observation {
		call := identifierProbeCall(http.MethodGet, "/app/installations", http.StatusOK, &identifierCapturedRequest{
			Host: "127.0.0.1:1", EscapedPath: "/app/installations", RequestURI: "/app/installations", Query: map[string]any{},
			Header: map[string]any{"Authorization": []any{"Bearer " + jwt(at)}},
		})
		before := identifierEffectSnapshot{Probes: map[string]int64{}, Calls: map[string][]map[string]any{"github": {}}, At: at}
		after := identifierEffectSnapshot{Probes: map[string]int64{}, Calls: map[string][]map[string]any{"github": {call}}, At: at.Add(time.Second)}
		delta := &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{}, Window: identifierTimeWindow{Start: at}}
		if err := r4WindowFronts(delta, before, after, map[string]string{"github": "127.0.0.1:1"}, effects); err != nil {
			t.Fatal(err)
		}
		var obs r4Observation
		r4ObserveWindow(&obs, "pass", delta)
		return obs
	}
	start := time.Now().Truncate(time.Second)
	b := window(start, &identifierEffectConfig{TokenKeys: keys})
	if res := compareR4BToH(b, window(start.Add(time.Minute), &identifierEffectConfig{TokenKeys: keys}), r4ComparisonConfig{}); !res.Equal {
		t.Fatalf("App JWTs each signed in its own window by the key both deltas carry: %s", strings.Join(res.Differences, "; "))
	}
	if res := compareR4BToH(b, window(start.Add(time.Minute), nil), r4ComparisonConfig{}); res.Equal {
		t.Fatal("an App JWT one side's delta carries no key for must stay a difference")
	}
}

func TestIdentifierR4StackRefusesAnUnknownDrivenDuty(t *testing.T) {
	t.Parallel()
	if held, err := identifierIdleDutiesBut([]string{"delivery-reconcil"}); err == nil {
		t.Errorf("a misspelt duty must be refused, not left held: holds %v", held)
	}
}

func TestIdentifierR4WindowRejectsAnAppRateReading(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	short, due := started.Add(githubrate.Interval-time.Second), started.Add(githubrate.Interval)
	for name, window := range map[string]struct {
		opened, current, end time.Time
		reaches              bool
	}{
		"ends a second before the reading":                         {started, started, short, false},
		"ends at the reading":                                      {started, started, due, true},
		"a process with no App":                                    {time.Time{}, time.Time{}, due.Add(time.Hour), false},
		"restarted inside it before the first process's reading":   {started, short, short.Add(time.Minute), false},
		"restarted inside it after the first process's reading":    {started, due, due.Add(time.Second), true},
		"restarted inside it, the second process reaching its own": {started, short, short.Add(githubrate.Interval), true},
	} {
		if got := r4WindowReachesRateReading(window.opened, window.current, window.end); got != window.reaches {
			t.Errorf("%s: reaches the rate reading=%t, want %t", name, got, window.reaches)
		}
	}
}

// identifierTestWake is a wake report's notification as a gap's held-wake log holds it: the shared
// wake subject, its key as Nats-Msg-Id, and an envelope keyed from the key, drawn trace and report.
func identifierTestWake(key, trace string, report map[string]any) map[string]any {
	text, err := json.Marshal(report)
	if err != nil {
		panic(err)
	}
	event := identifierKeyedEventID(key)
	env, err := json.Marshal(map[string]any{"event_id": event, "source_event_id": event, "dedupe_key": key, "trace_id": trace, "source": "legion", "payload": string(text)})
	if err != nil {
		panic(err)
	}
	return map[string]any{"subject": identifierSharedWakeSubject, "headers": map[string]any{"Nats-Msg-Id": []any{key}}, "data": identifierEffectPayload(env)}
}

// TestIdentifierHeldCopyWakesStayOutOfComparedSpans holds the wait that keeps a held copy's wake out
// of a compared span to what it may let through. A gap holds the wakes its wait named of copies its
// span sent and nothing else (identifierWakeGapProblems): an extra row, publish, call, probe move,
// second wake or missing wake fails it, named. A broadcast span that leaves its slice out compares
// equal to W, where the same span holding the wake fails W-to-B naming its stream head.
func TestIdentifierHeldCopyWakesStayOutOfComparedSpans(t *testing.T) {
	t.Parallel()
	const session = "r4p-bc-ok-0"
	copyEnvelope, err := json.Marshal(map[string]any{"event_id": "dispatch-7", "dedupe_key": "dispatch-7", "source": "dispatch", "payload": "{}"})
	if err != nil {
		t.Fatal(err)
	}
	key := "legion.wake.agent." + session + ".dispatch-7"
	copyMsg := &natsgo.RawStreamMsg{Subject: contracts.AgentTopicPrefix + session, Sequence: 5, Header: natsgo.Header{}, Data: copyEnvelope}
	wakeMsg := func(seq uint64, subject, id string) *natsgo.RawStreamMsg {
		return &natsgo.RawStreamMsg{Subject: subject, Sequence: seq, Header: natsgo.Header{natsgo.MsgIdHdr: []string{id}}, Data: []byte("{}")}
	}
	report := map[string]any{"kind": identifierAgentWakeKind, "session": session}
	const trace = "0123456789abcdef0123456789abcdef"
	good := func() identifierWakeGap {
		return identifierWakeGap{published: []*natsgo.RawStreamMsg{wakeMsg(6, bus.LegionWakeTopic, key)}, named: []string{key},
			copies: identifierCopyWakeKeys([]*natsgo.RawStreamMsg{copyMsg}), probes: map[string]int64{"nats_stream_head": 1, "listener_requests": 0},
			rows: map[string][]r4TableRow{"messages": nil}, calls: map[string][]map[string]any{"nats": {identifierTestWake(key, trace, report)}, "listener": nil}}
	}

	t.Run("gap-holds-only-its-owed-wakes", func(t *testing.T) {
		if problems := identifierWakeGapProblems(good()); len(problems) != 0 {
			t.Fatalf("a gap that holds its owed wake alone: %q", problems)
		}
		if problems := identifierWakeGapProblems(identifierWakeGap{}); len(problems) != 0 {
			t.Fatalf("W's empty gap: %q", problems)
		}
		for name, tc := range map[string]struct {
			edit func(*identifierWakeGap)
			want string
		}{
			"an extra write": {func(g *identifierWakeGap) {
				g.rows["messages"] = []r4TableRow{wtobFxRow("id=m-1", "added", nil, map[string]any{"id": "m-1"})}
			}, "table messages: the gap wrote 1 rows"},
			"a publish on another subject": {func(g *identifierWakeGap) {
				g.published = append(g.published, wakeMsg(7, "notifications.dispatch.issue.K-1.issue.updated", "dispatch-8"))
				g.probes["nats_stream_head"] = 2
			}, "which is no wake of a copy its span sent"},
			"a wake of a copy the span did not send": {func(g *identifierWakeGap) {
				g.published = []*natsgo.RawStreamMsg{wakeMsg(6, bus.LegionWakeTopic, "legion.wake.agent."+session+".dispatch-6")}
			}, "which is no wake of a copy its span sent"},
			"a second wake of one copy": {func(g *identifierWakeGap) {
				g.published = append(g.published, wakeMsg(7, bus.LegionWakeTopic, key))
				g.probes["nats_stream_head"] = 2
			}, "the gap stored the wake " + key + " twice"},
			"a named wake that did not come": {func(g *identifierWakeGap) {
				g.published, g.probes["nats_stream_head"], g.calls["nats"] = nil, 0, nil
			}, "the owed wake " + key + " did not come in the gap"},
			"another probe that moved": {func(g *identifierWakeGap) {
				g.probes["listener_requests"] = 1
			}, "probe listener_requests moved by 1 in the gap"},
			"a call of the gap that is no wake": {func(g *identifierWakeGap) {
				g.calls["listener"] = []map[string]any{{"method": http.MethodGet, "escaped_path": "/v1/sessions"}}
			}, "effect:listener-calls[0]: the gap made a call"},
		} {
			g := good()
			tc.edit(&g)
			problems := strings.Join(identifierWakeGapProblems(g), "; ")
			if !strings.Contains(problems, tc.want) {
				t.Errorf("%s: the gap's problems are %q, want one naming %q", name, problems, tc.want)
			}
		}
	})

	t.Run("slice-judges-the-stack's-own-renewals", func(t *testing.T) {
		start := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
		at := func(seconds int) string {
			return `"` + start.Add(time.Duration(seconds)*time.Second).Format(time.RFC3339Nano) + `"`
		}
		table := func(key string, rows ...map[string]string) identifierSnapshotTable {
			out := identifierSnapshotTable{PrimaryKey: []string{key}, Rows: map[string]map[string]json.RawMessage{}}
			for _, row := range rows {
				columns := map[string]json.RawMessage{}
				for column, value := range row {
					columns[column] = json.RawMessage(value)
				}
				out.Rows[row[key]] = columns
			}
			return out
		}
		hold := func(name, holder string, expires int) map[string]string {
			return map[string]string{"name": `"` + name + `"`, "holder": `"` + holder + `"`, "expires_at": at(expires)}
		}
		snapshot := func(seconds int, holds []map[string]string, heartbeat int) identifierEffectSnapshot {
			return identifierEffectSnapshot{At: start.Add(time.Duration(seconds) * time.Second), Rows: map[string]identifierSnapshotTable{
				"duty_holds":       table("name", holds...),
				"duty_passes":      table("lease"),
				"server_processes": table("instance", map[string]string{"instance": `"i-1"`, "heartbeat_at": at(heartbeat)}),
			}}
		}
		before := snapshot(0, []map[string]string{hold("dispatch-outbox", "h-1", 4), hold("search-text-versions-fill", "h-2", 10)}, -1)
		// The outbox's hold renewed at 6 s with its 6 s TTL, the fill's at 7 s with its 15 s, and the
		// registry row's heartbeat at 5 s, inside the slice's 9 s.
		renewed := []map[string]string{hold("dispatch-outbox", "h-1", 12), hold("search-text-versions-fill", "h-2", 22)}
		ownTables := map[string][]r4TableRow{"duty_holds": {wtobFxRow("name=dispatch-outbox", "changed", nil, nil)}, "server_processes": {wtobFxRow("instance=i-1", "changed", nil, nil)}}
		judge := func(after identifierEffectSnapshot, closed int, extra map[string][]r4TableRow) string {
			tables := maps.Clone(ownTables)
			maps.Copy(tables, extra)
			rows, renewals := r4SliceRows(before, after, start.Add(time.Duration(closed)*time.Second), tables, nil)
			g := good()
			g.rows = rows
			return strings.Join(append(identifierWakeGapProblems(g), renewals...), "; ")
		}
		if problems := judge(snapshot(9, renewed, 5), 9, map[string][]r4TableRow{"messages": nil}); problems != "" {
			t.Fatalf("a slice whose stack renewed its own holds and registry row holds nothing else: %q", problems)
		}
		// The outbox's hold renewed at 10 s, after the after snapshot began at 9 s and before it
		// closed at 11 s.
		late := []map[string]string{hold("dispatch-outbox", "h-1", 16), renewed[1]}
		if problems := judge(snapshot(9, late, 5), 11, nil); problems != "" {
			t.Fatalf("a renewal stamped while the after snapshot was read is the stack's own: %q", problems)
		}
		if problems := judge(snapshot(9, late, 5), 9, nil); !strings.HasPrefix(problems, "duty_holds row dispatch-outbox expires_at=") || !strings.Contains(problems, "after the window") {
			t.Fatalf("a renewal stamped after the slice closed must fail naming its hold, got %q", problems)
		}
		for _, tc := range []struct {
			name, want string
			holds      []map[string]string
			extra      map[string][]r4TableRow
		}{
			{"a hold the slice inserted", "duty_holds row webhook-redelivery inserted", append(slices.Clone(renewed), hold("webhook-redelivery", "h-3", 20)), nil},
			{"a hold that changed its holder", "duty_holds row dispatch-outbox changed expires_at, holder", []map[string]string{hold("dispatch-outbox", "h-9", 12), renewed[1]}, nil},
			{"a message beside the renewals", "table messages: the gap wrote 1 rows", renewed,
				map[string][]r4TableRow{"messages": {wtobFxRow("id=m-1", "added", nil, map[string]any{"id": "m-1"})}}},
		} {
			if problems := judge(snapshot(9, tc.holds, 5), 9, tc.extra); !strings.HasPrefix(problems, tc.want) || strings.Contains(problems, "; ") {
				t.Errorf("%s: the slice's problems are %q, want the one naming %q", tc.name, problems, tc.want)
			}
		}
	})

	t.Run("probe-span-leaves-its-slice-out", func(t *testing.T) {
		compare := func(w, b int64) identifierComparisonResult {
			observe := func(head int64) r4Observation {
				return r4Observation{Answers: map[string]identifierObservedAnswer{}, Tables: map[string][]r4TableRow{}, Logs: map[string][]r4LogEntry{},
					Probes: map[string]int64{"v1|nats_stream_head": head}}
			}
			return compareR4ObservationsUnrecorded(observe(w), observe(b), r4ComparisonConfig{Mode: compareWToB})
		}
		before, after := map[string]int64{"nats_stream_head": 10}, map[string]int64{"nats_stream_head": 12}
		slice := map[string]int64{"nats_stream_head": 1}
		res := compare(1, r4SpanProbes(before, after)["nats_stream_head"])
		if res.Equal || !strings.Contains(strings.Join(res.Differences, "; "), "v1|nats_stream_head") {
			t.Fatalf("a span that holds the wake must fail W-to-B naming its stream head: %v", res.Differences)
		}
		t.Logf("must-fail control, the wake inside the probe span: %v", res.Differences)
		if res := compare(1, r4SpanProbes(before, after, slice)["nats_stream_head"]); !res.Equal {
			t.Fatalf("a span that leaves its slice out must compare equal to W: %v", res.Differences)
		}
	})
}

// TestIdentifierR4WindowHoldsEveryRowAndReadsItsFrontsAlone holds a whole-schema window's two
// snapshots (captureSchemaRows), whose rows a pool of decoders keys, to every row of the schema,
// each as its table's own read gives it, with its xmin, in a keyed and a keyless table of more rows
// than several decoder batches: a row inserted, one updated and one deleted between the two
// snapshots are the window's delta, and no other row is. The window's reading of its fronts
// (readFronts) reads no table, here on a window with no database at all, and the delta still holds
// the call a front logged between its two readings.
func TestIdentifierR4WindowHoldsEveryRowAndReadsItsFrontsAlone(t *testing.T) {
	capturing := idRefEffectCapture.Load()
	idRefEffectCapture.Store(true)
	t.Cleanup(func() { idRefEffectCapture.Store(capturing) })
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	rows := 3*identifierSchemaDecodeBatch + 7
	for _, statement := range []string{
		`create table r4_keyed (id integer primary key, body text not null)`,
		`create table r4_keyless (n integer, body text)`,
		fmt.Sprintf(`insert into r4_keyed select g, 'keyed ' || g from generate_series(1, %d) g`, rows),
		fmt.Sprintf(`insert into r4_keyless select g, 'keyless ' || g from generate_series(1, %d) g`, rows),
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	snapshot := func() identifierEffectSnapshot {
		t.Helper()
		snap, err := captureSchemaRows(ctx, pool)
		if err != nil {
			t.Fatalf("snapshot the schema: %v", err)
		}
		return snap
	}
	before := snapshot()
	for _, table := range []string{"r4_keyed", "r4_keyless"} {
		read, err := pool.Query(ctx, `select row_to_json(r)::text, r.xmin::text from public.`+table+` r`)
		if err != nil {
			t.Fatal(err)
		}
		want, xmins := map[string]map[string]json.RawMessage{}, map[string]string{}
		for read.Next() {
			var line, xmin string
			var cols map[string]json.RawMessage
			if err := read.Scan(&line, &xmin); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(line), &cols); err != nil {
				t.Fatal(err)
			}
			key, err := identifierSnapshotRowKey(before.Rows[table].PrimaryKey, cols)
			if err != nil {
				t.Fatal(err)
			}
			want[key], xmins[key] = cols, xmin
		}
		if err := read.Err(); err != nil {
			t.Fatal(err)
		}
		got := before.Rows[table]
		if before.Counts[table] != rows || len(got.Rows) != len(want) || !maps.Equal(got.XMin, xmins) {
			t.Fatalf("%s: the snapshot holds %d rows (%d keys), want %d, and its xmins must be the table's", table, before.Counts[table], len(got.Rows), len(want))
		}
		for key, cols := range want {
			if !maps.EqualFunc(got.Rows[key], cols, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
				t.Fatalf("%s row %s: the snapshot holds %v, the table %v", table, key, got.Rows[key], cols)
			}
		}
	}

	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"sent"}`)
	}))
	t.Cleanup(listener.Close)
	proxy := startIdentifierListenerProxy(t, listener.URL)
	w := &identifierR4Window{label: "control", stack: &identifierRoleStack{Probes: &identifierExternalProbes{ListenerProxy: proxy}}}
	fronts := w.readFronts(t, ctx)
	for _, statement := range []string{
		fmt.Sprintf(`insert into r4_keyed values (%d, 'inserted')`, rows+1),
		`update r4_keyed set body = 'updated' where id = 1`,
		`delete from r4_keyless where n = 2`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	resp, err := http.Post(proxy.URL()+"/v1/messages/send", "application/json", strings.NewReader(`{"target_session":"r4-window-control"}`))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	r4PreparedPoll(t, "the listener proxy logging the send", 10*time.Second, func() (string, bool) {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		return fmt.Sprintf("logged=%d", len(proxy.inventoryCalls)), len(proxy.inventoryCalls) == 1
	})
	delta, err := identifierRequestEffectsDelta(before, snapshot())
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := url.Parse(proxy.URL())
	if err != nil {
		t.Fatal(err)
	}
	if err := r4WindowFronts(delta, fronts, w.readFronts(t, ctx), map[string]string{"listener": endpoint.Host}, &identifierEffectConfig{}); err != nil {
		t.Fatal(err)
	}
	changed := map[string]string{}
	for table, changes := range delta.Tables {
		for _, row := range changes {
			image, _ := row.Columns["after"].(map[string]any)
			if row.Columns["operation"] == "deleted" {
				image, _ = row.Columns["before"].(map[string]any)
			}
			changed[fmt.Sprintf("%s %v %v", table, row.Columns["operation"], image["body"])] = row.Key
		}
	}
	want := []string{"r4_keyed added inserted", "r4_keyed changed updated", "r4_keyless deleted keyless 2"}
	if !slices.Equal(slices.Sorted(maps.Keys(changed)), want) {
		t.Fatalf("the window's delta holds %v, want %v alone", slices.Sorted(maps.Keys(changed)), want)
	}
	if len(delta.Calls["listener"]) != 1 {
		t.Fatalf("the window's fronts hold %d listener calls, want the one send", len(delta.Calls["listener"]))
	}
}

// TestIdentifierR4WindowNamesAPartitionedTableByItsRoot holds an R4 window's delta
// (captureSchemaRows, r4WindowDelta) to the guards' partition rule on databases that carry every
// migration, each with this version's display tree partition made as a B or H boot makes it
// (store.EnsureTextTreePartition), and on one whose text_trees is W's ordinary table (migration
// 20261105121325_text_trees.up.sql:44-51 at W 6cece6d2). A display tree a window stores, through
// the root or into the partition itself, is a row of text_trees: an own row's text owns it where
// the request may change text_trees (identifierOwnTextTree), and it fails naming text_trees where
// the request may not; and W's tree on its ordinary table pairs with B's on its partition as rows
// of text_trees under WB-19. A row of an ordinary table named like a partition stays under that
// table's name. A partition one side creates in its window and the other does not is a difference
// of the two sides' deltas named by the partition, as one both create with other bounds is by its
// schema, one both create alike is none, and a window judged on its own fails naming it.
func TestIdentifierR4WindowNamesAPartitionedTableByItsRoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version := pmdoc.DisplayTreeVersion
	connect := func(t *testing.T, databaseURL string) *pgxpool.Pool {
		t.Helper()
		pool, err := pgxpool.New(ctx, databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	partitioned := func(t *testing.T) *pgxpool.Pool {
		t.Helper()
		database := storetest.Open(t)
		if err := store.EnsureTextTreePartition(ctx, database.Pool, version); err != nil {
			t.Fatalf("make the display tree partition of version %d: %v", version, err)
		}
		return connect(t, database.Pool.Config().ConnString())
	}
	window := func(t *testing.T, pool *pgxpool.Pool, writes ...string) *identifierRequestEffectDelta {
		t.Helper()
		before, err := captureSchemaRows(ctx, pool)
		if err != nil {
			t.Fatalf("before snapshot: %v", err)
		}
		for _, write := range writes {
			if _, err := pool.Exec(ctx, write); err != nil {
				t.Fatalf("%s: %v", write, err)
			}
		}
		after, err := captureSchemaRows(ctx, pool)
		if err != nil {
			t.Fatalf("after snapshot: %v", err)
		}
		delta, err := r4WindowDelta(before, after)
		if err != nil {
			t.Fatalf("the window's delta: %v", err)
		}
		return delta
	}
	bytea := func(b []byte) string { return `\x` + hex.EncodeToString(b) }
	storeTree := func(table, text string, version int) string {
		sum := pmdoc.TextSum(text)
		return fmt.Sprintf(`INSERT INTO %s (sum, mode, version, tree) VALUES ('%s', %d, %d, '%s')`,
			table, bytea(sum[:]), pmdoc.DisplayBody, version, bytea(pmdoc.DisplayTreeToStore(text, pmdoc.DisplayBody)))
	}
	b, h := partitioned(t), partitioned(t)
	leaf := fmt.Sprintf("text_trees_v%d", version)
	const comment = "0195d1a0-3242-7000-8000-0000000000b1"
	ans := httpAnswer{status: http.StatusOK, header: http.Header{}}

	t.Run("a-display-tree-is-a-text-trees-row-owned-where-text-trees-may-change", func(t *testing.T) {
		for i, table := range []string{"text_trees", leaf} {
			text := fmt.Sprintf("A reply that *matters*, stored through %s.\n", table)
			delta := window(t, b, storeTree(table, text, version))
			if tables := slices.Sorted(maps.Keys(delta.Tables)); !slices.Equal(tables, []string{"text_trees"}) || len(delta.Tables["text_trees"]) != 1 {
				t.Fatalf("a tree stored through %s: the delta holds %v, want one text_trees row", table, tables)
			}
			delta.Tables["comments"] = []r4TableRow{{Key: "id=" + comment, Columns: map[string]any{"operation": "changed",
				"before": map[string]any{"id": comment, "body": fmt.Sprint("before ", i)}, "after": map[string]any{"id": comment, "body": text}}}}
			owns := identifierBuiltRequest{Method: http.MethodPatch, Path: "/api/v1/comments/" + comment, ExtraTables: []string{"comments", "text_trees"}}
			if problems := identifierOwnRowProblems(owns, ans, delta, identifierMayChange(owns, ans, false)); len(problems) != 0 {
				t.Errorf("a tree stored through %s, of the text the request wrote, must be its own text_trees row: %v", table, problems)
			}
			lacks := identifierBuiltRequest{Method: http.MethodPatch, Path: "/api/v1/comments/" + comment, ExtraTables: []string{"comments"}}
			if problems := identifierOwnRowProblems(lacks, ans, delta, identifierMayChange(lacks, ans, false)); len(problems) != 1 ||
				!strings.HasPrefix(problems[0], "table text_trees: 1 rows changed outside the tables this request may change") {
				t.Errorf("a tree stored through %s where text_trees may not change must fail naming text_trees alone: %v", table, problems)
			}
		}
	})

	t.Run("w-and-b-trees-pair-as-text-trees-rows", func(t *testing.T) {
		w := connect(t, storetest.Empty(t))
		if _, err := w.Exec(ctx, `create table text_trees (
			sum bytea not null,
			mode smallint not null,
			version integer not null,
			tree bytea not null,
			created_at timestamptz not null default now(),
			primary key (sum, mode, version))`); err != nil {
			t.Fatalf("make W's text_trees: %v", err)
		}
		const text = "A tree W and B both store.\n"
		wDelta, bDelta := window(t, w, storeTree("text_trees", text, 8)), window(t, b, storeTree("text_trees", text, version))
		for side, delta := range map[string]*identifierRequestEffectDelta{"W": wDelta, "B": bDelta} {
			if tables := slices.Sorted(maps.Keys(delta.Tables)); !slices.Equal(tables, []string{"text_trees"}) {
				t.Fatalf("%s's window holds %v, want text_trees alone", side, tables)
			}
		}
		c := identifierWToBCase{Mode: compareWToB, W: wtobFxNeutral(wtobFxDelta(wDelta.Window, wDelta.Tables, nil, nil), nil),
			B: wtobFxNeutral(wtobFxDelta(bDelta.Window, bDelta.Tables, nil, nil), nil)}
		wtobFxExpect(t, "W's display tree on its ordinary table against B's on its partition", true, wtobFxEffects(compareWToB, c, wtobWB19Answer))
	})

	t.Run("a-table-named-like-a-partition-keeps-its-own-name", func(t *testing.T) {
		const plain = "text_trees_v99"
		if _, err := b.Exec(ctx, `CREATE TABLE `+plain+` (LIKE text_trees INCLUDING ALL)`); err != nil {
			t.Fatal(err)
		}
		delta := window(t, b, storeTree(plain, "A tree beside the partitions.\n", 99))
		if tables := slices.Sorted(maps.Keys(delta.Tables)); !slices.Equal(tables, []string{plain}) {
			t.Fatalf("a row of %s: the delta holds %v, want %s alone", plain, tables, plain)
		}
	})

	t.Run("a-partition-one-side-changes-is-a-difference-by-its-name", func(t *testing.T) {
		create := func(name string, from, to int) string {
			return fmt.Sprintf(`CREATE TABLE %s PARTITION OF text_trees FOR VALUES FROM (%d) TO (%d)`, name, from, to)
		}
		compare := func(left, right *identifierRequestEffectDelta) []string {
			var res identifierComparisonResult
			compareR4Tables(r4Observation{Tables: left.Tables}, r4Observation{Tables: right.Tables},
				r4ComparisonConfig{Mode: compareBToH, IDBinder: newIdentifierIDBinder(), TableIDPaths: map[string]string{}, TableTimestamps: map[string]identifierTimestampBinding{}},
				nil, nil, &res)
			return res.Differences
		}
		named := func(differences []string, want string) bool {
			return len(differences) > 0 && !slices.ContainsFunc(differences, func(difference string) bool { return !strings.Contains(difference, want) })
		}
		created := window(t, b, create("text_trees_v91", 91, 92))
		if differences := compare(created, window(t, h)); !named(differences, "table:partition:text_trees_v91 presence mismatch") {
			t.Errorf("a partition B created and H did not must differ by its name alone: %q", differences)
		}
		if differences := compare(window(t, b, create("text_trees_v92", 92, 93)), window(t, h, create("text_trees_v92", 92, 93))); len(differences) != 0 {
			t.Errorf("a partition both sides created alike must compare equal: %q", differences)
		}
		if differences := compare(window(t, b, create("text_trees_v93", 93, 94)), window(t, h, create("text_trees_v93", 93, 95))); !named(differences, "table:partition:text_trees_v93[text_trees_v93]") {
			t.Errorf("a partition both sides created with other bounds must differ by its name and schema: %q", differences)
		}
		owns := identifierBuiltRequest{Method: http.MethodPatch, Path: "/api/v1/comments/" + comment, ExtraTables: []string{"comments", "text_trees"}}
		want := "partition text_trees_v91: added in the window, absent before and of text_trees FOR VALUES FROM (91) TO (92) after, a change of the schema no request may make (status 200)"
		if problems := identifierOwnRowProblems(owns, ans, created, identifierMayChange(owns, ans, false)); !slices.Equal(problems, []string{want}) {
			t.Errorf("a window judged on its own that created a partition must fail naming it: %q, want %q", problems, want)
		}
	})
}

// TestIdentifierR4ListenerReadyLeadFollowsTheStacksOwnLastWindow holds the settle that readies an R4
// window to its stack's own previous window (r4ListenerReadyLead). A stack's first window has the
// lead of its bound plus the margin, and reads its listener's log once: it does not wait for a
// report due past that lead. Once one of its windows lay open longer (r4RecordReadyExposure), its
// next waits out a report due within that time plus the margin, here one the bound alone leaves to
// land inside the window: the report lands only once the settle has read the log again, having
// found it owed, and the settle answers after it. Another stack's lead stays its bound plus the
// margin, a shorter measured time keeps the bound's lead, and a settle inside another window has
// none. A report that still lands inside a window fails it by name
// (identifierListenerReadyInWindow).
func TestIdentifierR4ListenerReadyLeadFollowsTheStacksOwnLastWindow(t *testing.T) {
	t.Parallel()
	bound := identifierWindowSpanBound
	base := bound + identifierReadyLeadMargin
	measured := 45 * time.Second
	for _, c := range []struct {
		nested         bool
		measured, want time.Duration
	}{
		{false, 0, base}, {false, 5 * time.Second, base}, {false, measured, measured + identifierReadyLeadMargin}, {true, measured, 0},
	} {
		if got := identifierMeasuredReadyLead(c.nested, bound, c.measured); got != c.want {
			t.Errorf("nested=%t measured=%s: lead %s, want %s", c.nested, c.measured, got, c.want)
		}
	}
	report := func(output *cmdtest.LockedBuffer, at time.Time) {
		if _, err := fmt.Fprintf(output, "{\"time\":%q,\"level\":\"INFO\",\"msg\":\"legion wake report published\",\"kind\":\"listener_ready\"}\n", at.Format(time.RFC3339Nano)); err != nil {
			t.Error(err)
		}
	}
	// Each stack's listener last reported so that its next report is due 40 s on: past the bound
	// plus the margin, within the measured time plus the margin.
	stack := func(role string) (*identifierRoleStack, *cmdtest.LockedBuffer) {
		output := &cmdtest.LockedBuffer{}
		report(output, time.Now().Add(40*time.Second-idRefListenerReadyInterval))
		return &identifierRoleStack{Role: role, Listener: &nativeListenerProcess{Process: &cmdtest.Process{Output: output}}}, output
	}
	w, wOutput := stack("W-control")
	other, _ := stack("B-control")

	lead := r4ListenerReadyLead(t, w, "first", false, bound)
	if lead != base {
		t.Fatalf("a stack's first window has the lead %s, want its bound plus the margin, %s", lead, base)
	}
	// counted reads W's log as the settle does, counting the reads, and closes its channel at the
	// second: the settle reads again only where it found the next report owed.
	counted := func() (func() string, *atomic.Int32, chan struct{}) {
		reads := &atomic.Int32{}
		again := make(chan struct{})
		return func() string {
			if reads.Add(1) == 2 {
				close(again)
			}
			return wOutput.String()
		}, reads, again
	}
	read, reads, _ := counted()
	if readAt := r4AwaitListenerReport(t, "first", lead, read); readAt.IsZero() || reads.Load() != 1 {
		t.Fatalf("the first window's settle read W's log %d times (answered %s), want once: a report due past its lead is not owed", reads.Load(), readAt)
	}
	r4RecordReadyExposure(t, w, "first", measured)
	if got := r4ListenerReadyLead(t, other, "other", false, bound); got != base {
		t.Fatalf("another stack's window has the lead %s, want its own bound plus the margin, %s", got, base)
	}
	if lead = r4ListenerReadyLead(t, w, "second", false, bound); lead != measured+identifierReadyLeadMargin {
		t.Fatalf("the stack's next window has the lead %s, want the measured %s plus the margin", lead, measured)
	}
	read, reads, again := counted()
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	landed := make(chan time.Time, 1)
	go func() {
		select {
		case <-again:
		case <-done:
			return
		}
		at := time.Now()
		report(wOutput, at)
		landed <- at
	}()
	readAt := r4AwaitListenerReport(t, "second", lead, read)
	if n := reads.Load(); n < 2 {
		t.Fatalf("the second window's settle read W's log %d times and did not wait for the report due within its lead", n)
	}
	if at := <-landed; readAt.Before(at) {
		t.Fatalf("the second window's settle answered at %s, before the report due within its lead landed at %s", readAt, at)
	}

	opened := w.listenerReadyReports()
	report(wOutput, time.Now())
	err := identifierListenerReadyInWindow(w.Role, opened, w.listenerReadyReports())
	if err == nil || !strings.Contains(err.Error(), "W-control listener logged 1 listener_ready reports inside the window") {
		t.Fatalf("a report forced inside a window must fail it by name: %v", err)
	}
}

// TestIdentifierR4WindowWaitsForTheKeptCounts holds an R4 window's end to the kept backlink
// counts' worker: a mark and a pending row a window added wait until the worker deletes them, and
// an ask the window added waits for its count where the window read backlink_counts, and not on
// W's database, which has none.
func TestIdentifierR4WindowWaitsForTheKeptCounts(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"backlink_marks", "backlink_pending"} {
		rules := r4SettleRules[table]
		if len(rules) != 1 || !rules[0].gone || rules[0].worker != "kept backlink counts" {
			t.Errorf("a %s row must wait until the kept backlink counts' worker deletes it, got %+v", table, rules)
		}
	}
	const ask = "0b6f1e52-7c3a-4d8e-9f10-2a3b4c5d6e7f"
	counted := func(target string) identifierEffectSnapshot {
		return identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{"backlink_counts": {Rows: map[string]map[string]json.RawMessage{
			"k": {"target_kind": json.RawMessage(`"ask"`), "target_id": json.RawMessage(strconv.Quote(target))}}}}}
	}
	image := map[string]any{"id": ask}
	for _, c := range []struct {
		name  string
		after identifierEffectSnapshot
		want  bool
	}{
		{"an ask with no count", counted("another"), true},
		{"an ask with its count", counted(ask), false},
		{"W's database, which has no backlink_counts", identifierEffectSnapshot{Rows: map[string]identifierSnapshotTable{}}, false},
	} {
		if got := r4AskUncounted(image, c.after); got != c.want {
			t.Errorf("%s: uncounted=%t, want %t", c.name, got, c.want)
		}
	}
}

// identifierDrainKeptCounts runs the kept backlink counts' worker (refs.KeptCounts) on database
// until it has no unit to run, for a test of a database every migration made that no process
// serves: such a database holds the pending rows its migrations leave (20261222135742 marks
// everything at B'), which no worker drains, and a settle waits until none stands
// (identifierKeptCountsOwed). Its bound, 500 units, is main's fill of a test database
// (askCountFill, api/ask_kept_count_test.go). It first marks a pending row as the triggers mark
// one and fails unless that row is owed, the control that an undrained row holds a settle, and
// fails where the passes leave any work owed.
func identifierDrainKeptCounts(ctx context.Context, t *testing.T, database *store.Store) {
	t.Helper()
	owed := func() []string {
		t.Helper()
		var marks, pending, uncounted int
		if err := database.Pool.QueryRow(ctx, identifierKeptCountsOwedQuery).Scan(&marks, &pending, &uncounted); err != nil {
			t.Fatalf("read the kept backlink counts' work owed: %v", err)
		}
		kinds, _ := identifierKeptCountsOwed(true, marks, pending, uncounted)
		return kinds
	}
	if _, err := database.Pool.Exec(ctx, `select public.backlink_mark_pending('everything', array[''])`); err != nil {
		t.Fatalf("mark a pending backlink count: %v", err)
	}
	if kinds := owed(); !slices.Contains(kinds, "kept_counts_pending") {
		t.Fatalf("must-fail control: a pending row the kept backlink counts' worker has not expanded must be owed, got %v", kinds)
	}
	worker := &refs.KeptCounts{Pool: database.Pool}
	for range 500 {
		worked, err := worker.Pass(ctx)
		if err != nil {
			t.Fatalf("a kept backlink counts' unit: %v", err)
		}
		if !worked {
			if kinds := owed(); len(kinds) > 0 {
				t.Fatalf("the kept backlink counts' worker has no unit to run and leaves work owed: %v", kinds)
			}
			return
		}
	}
	t.Fatal("the kept backlink counts' worker still had work after 500 units")
}

// TestIdentifierClosingSettleWaitsForAKeptCountsMark holds a capture's closing settle to the kept
// backlink counts' worker on a database every migration made: a mark that stands when the settle
// starts holds it until a stand-in for the worker deletes it as the worker does, under the guard's
// setting, and the settle's reading states the mark it found and how long it waited; a settle that
// finds no mark states the same facts at zero.
func TestIdentifierClosingSettleWaitsForAKeptCountsMark(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	identifierDrainKeptCounts(ctx, t, database)
	pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	stack := &identifierRoleStack{Role: "H", Input: identifierRoleInput{Role: "H", DispatchCommit: identifierStoreTestBuild}, Pool: pool}
	settle := func() (identifierSettleWaits, *identifierKeptCountsSettle, error) {
		closing, kept := identifierSettleWaits{}, &identifierKeptCountsSettle{}
		err := stack.quiesceResult(ctx, "inventory after request", true, 0, closing, kept, true, nil)
		t.Logf("closing-settle: role=%s case=%s waits=[%s] %s", stack.Role, t.Name(), closing, kept)
		return closing, kept, err
	}
	if _, kept, err := settle(); err != nil || !kept.read || kept.marks != 0 || kept.pending != 0 || kept.uncounted != 0 || kept.waited != 0 {
		t.Fatalf("a settle with no mark must read the kept counts at zero and wait for none, got %s, %v", kept, err)
	}
	if _, err := pool.Exec(ctx, `insert into backlink_marks (target_kind, target_id) values ('ask', 'a-1')`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		closing identifierSettleWaits
		kept    *identifierKeptCountsSettle
		err     error
	}
	done := make(chan result, 1)
	go func() {
		closing, kept, err := settle()
		done <- result{closing, kept, err}
	}()
	const held = 500 * time.Millisecond
	testwait.Quiet(t, "the closing settle", done, held,
		"the settle polls the kept counts on its own loop, which no state of the test reaches: while the mark stands it must not close")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `set local dispatch.backlink_counts_worker = 'on'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `delete from backlink_marks`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the closing settle once the mark is gone", done)
	// The settle counts its wait up to its last poll that found the mark, a poll interval (25 ms)
	// and a read at most before the mark went.
	if least := held - 100*time.Millisecond; got.err != nil || !got.kept.read || got.kept.marks != 1 || got.kept.waited < least || got.closing["kept_counts_marks"] < least {
		t.Fatalf("the settle must wait for the mark, read as marks=1, at least %s, got %s waits=[%s], %v", least, got.kept, got.closing, got.err)
	}
}

// TestIdentifierClosingSettleWaitsForTheNodeBackfill holds a capture's closing settle to the
// decisions step's node backfill (identifierNodeBackfillOwed) on a database every migration made
// and two builds serve: an issue written with no node, as a build that writes none for its kind
// leaves it, holds the settle until a stand-in for the step's tick backfills it as the step does
// (graphcensus.BackfillAsks), so the issue's graph_nodes rows land in the request's delta. The
// B-on-H comparison of that delta with one whose backfilled row differs in one column fails naming
// that graph_nodes column, while the delta compared with itself passes.
func TestIdentifierClosingSettleWaitsForTheNodeBackfill(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	identifierDrainKeptCounts(ctx, t, database)
	pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	stack := &identifierRoleStack{Role: "B", Input: identifierRoleInput{Role: "B", DispatchCommit: identifierStoreTestBuild}, Pool: pool}
	if _, err := pool.Exec(ctx, `insert into server_processes (instance, commit, owner_lock_protocol) values (gen_random_uuid(), 'commit-b', $1), (gen_random_uuid(), 'commit-h', $1)`, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	before, err := captureEffectSnapshotResult(ctx, pool, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	// The request writes an issue with no node; the deletes stand in for the search index and the
	// coverage fold, which drain what its triggers queued.
	if _, err := pool.Exec(ctx, `
		with project as (
			insert into projects (key, name, default_assignee) values ('FNBF', 'Backfill', 'bob') returning key
		)
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'FNBF-1', key, 1, 'Backfilled', '{"kind":"user","id":"bob"}', 'U' from project`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `delete from search_items_queue; delete from search_coverage_deltas`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		closing identifierSettleWaits
		err     error
	}
	done := make(chan result, 1)
	go func() {
		closing := identifierSettleWaits{}
		err := stack.quiesceResult(ctx, "inventory after request", true, 0, closing, &identifierKeptCountsSettle{}, true, nil)
		t.Logf("closing-settle: role=%s case=%s waits=[%s]", stack.Role, t.Name(), closing)
		done <- result{closing, err}
	}()
	const held = 500 * time.Millisecond
	testwait.Quiet(t, "the closing settle", done, held,
		"the settle reads the node backfill on its own loop, which no state of the test reaches: while the issue owes its node it must not close")
	if _, err := graphcensus.BackfillAsks(ctx, database); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the closing settle once the backfill committed", done)
	if least := held - 100*time.Millisecond; got.err != nil || got.closing["node_backfill"] < least {
		t.Fatalf("the settle must wait for the node backfill at least %s, got waits=[%s], %v", least, got.closing, got.err)
	}
	after, err := captureEffectSnapshotResult(ctx, pool, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := identifierRequestEffectsDelta(before, after)
	if err != nil {
		t.Fatal(err)
	}
	if len(shared.Tables["graph_nodes"]) == 0 {
		t.Fatalf("the backfilled nodes must land in the request's delta: %v", shared.Tables)
	}
	t.Logf("the request's delta holds %d graph_nodes and %d graph_tuples rows", len(shared.Tables["graph_nodes"]), len(shared.Tables["graph_tuples"]))
	own := *shared
	own.Tables = maps.Clone(shared.Tables)
	own.Tables["graph_nodes"] = slices.Clone(shared.Tables["graph_nodes"])
	first := own.Tables["graph_nodes"][0]
	image, _ := first.Columns["after"].(map[string]any)
	changed := ""
	for _, col := range slices.Sorted(maps.Keys(image)) {
		if v, ok := image[col].(string); ok && col != "kind" && col != "id" && !famMiscIsTimestamp(v) {
			changed = col
			break
		}
	}
	if changed == "" {
		t.Fatalf("the backfilled node holds no text column to differ in: %v", first.Columns)
	}
	differing := maps.Clone(image)
	differing[changed] = image[changed].(string) + "-differs"
	first.Columns = maps.Clone(first.Columns)
	first.Columns["after"] = differing
	own.Tables["graph_nodes"][0] = first
	window := identifierTimeWindow{Start: before.At, End: after.At}
	compare := func(left, right *identifierRequestEffectDelta) identifierComparisonResult {
		var obs [2]identifierObservedAnswer
		var reqs [2]identifierBuiltRequest
		for side, delta := range []*identifierRequestEffectDelta{left, right} {
			obs[side] = identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated, Header: http.Header{}, Body: []byte(`{"key":"FNBF-1"}`), Window: window}
			effects := *delta
			effects.Window = window
			reqs[side] = identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues", inventoryEffects: &effects}
		}
		return famMiscBOnHDatabase(obs[0], obs[1], reqs[0], reqs[1], newIdentifierIDBinder(), identifierEffectConfig{})
	}
	if res := compare(shared, shared); !res.Equal {
		t.Fatalf("the request's delta compared with itself must compare equal: %v", res.Differences)
	}
	res := compare(&own, shared)
	at := slices.IndexFunc(res.Differences, func(d string) bool { return strings.Contains(d, "graph_nodes") && strings.Contains(d, changed) })
	if res.Equal || at < 0 {
		t.Fatalf("a backfilled row that differs in %s must fail naming it: %v", changed, res.Differences)
	}
	t.Logf("must-fail control a backfilled row that differs in %s: %s", changed, res.Differences[at])
}

// TestIdentifierSettleReadsEveryKindAgainAfterABackfill holds the closing settle's end to a read
// of every kind after a backfill it waited for (identifierBackfillReadAgain): a poll that finds
// the backfill owed reads on; the first poll after it that finds none reads every kind once more;
// the poll after that, and a poll that never found one owed, may end the settle.
func TestIdentifierSettleReadsEveryKindAgainAfterABackfill(t *testing.T) {
	t.Parallel()
	backfilling := false
	if identifierBackfillReadAgain(false, &backfilling) {
		t.Errorf("a settle that never found the backfill owed must end on its first quiet poll")
	}
	if identifierBackfillReadAgain(true, &backfilling) || !backfilling {
		t.Errorf("a poll that finds the backfill owed must read on and keep that it did")
	}
	if !identifierBackfillReadAgain(false, &backfilling) {
		t.Errorf("the first quiet poll after a backfill must read every kind once more")
	}
	if identifierBackfillReadAgain(false, &backfilling) {
		t.Errorf("the quiet poll after that read again must end the settle")
	}
}

// TestIdentifierClosingSettleWaitsForARequestsTermStatsRefresh holds a request's window to the
// term-statistics refresh its request started, through the capture's own opening (openCapture) and
// closing settle (closingSettle) on a database every migration made: a related check committed in
// the window on a project with no totals row as it opened holds the settle until the project's
// totals row commits, past the limit bounding the close's reads and past the settle's own 20 s,
// since a read that finds the refresh owed moves the settle's deadline to identifierTermStatsBound
// from its start (poll); a failure line of that project logged before the window does not end the
// wait, and one logged since does; a poll that finds the refresh owed leaves the project's deferred
// checks on the database, and the poll that reads its fact settles them (settleDeferred); a check
// committed before the window opened, and one on a project
// that held its totals, owe nothing; a check in the window whose reason does not show whether it
// started a refresh fails the settle by name, as does a search_failed check that recorded no
// terms; and a search_failed check in the window that recorded its pick's terms owes its refresh.
func TestIdentifierClosingSettleWaitsForARequestsTermStatsRefresh(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	identifierDrainKeptCounts(ctx, t, database)
	pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	failedAt := func(at time.Time) string {
		return `time=` + at.UTC().Format(time.RFC3339Nano) + ` level=WARN msg="dispatch: ` + identifierTermStatsFailedLine + `" project=FTSR error=boom` + "\n"
	}
	earlier := failedAt(time.Now().Add(-time.Hour))
	var servedMu sync.Mutex
	served := earlier
	stack := &identifierRoleStack{Role: "B", Input: identifierRoleInput{Role: "B", DispatchCommit: identifierStoreTestBuild}, Pool: pool, DatabaseURL: database.Pool.Config().ConnString(), servingOutput: func(text string) (string, error) {
		servedMu.Lock()
		defer servedMu.Unlock()
		var out strings.Builder
		for line := range strings.Lines(served) {
			if strings.Contains(line, text) {
				out.WriteString(line)
			}
		}
		return out.String(), nil
	}}
	serve := func(lines string) {
		servedMu.Lock()
		defer servedMu.Unlock()
		served = lines
	}
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FTSR', 'Refreshed', 'bob'), ('FTSH', 'Held', 'bob'), ('FTSA', 'Ambiguous', 'bob'), ('FTSP', 'Picked', 'bob'), ('FTSQ', 'Unpicked', 'bob');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('FTSR-1', 'FTSR', 1, 'Refreshed', '{"kind":"user","id":"bob"}', 'U'),
			('FTSH-1', 'FTSH', 1, 'Held', '{"kind":"user","id":"bob"}', 'U'),
			('FTSA-1', 'FTSA', 1, 'Ambiguous', '{"kind":"user","id":"bob"}', 'U'),
			('FTSP-1', 'FTSP', 1, 'Picked', '{"kind":"user","id":"bob"}', 'U'),
			('FTSQ-1', 'FTSQ', 1, 'Unpicked', '{"kind":"user","id":"bob"}', 'U');
		insert into search_term_totals (project_key, items, refreshed_at) values ('FTSH', 1, now());
		delete from search_items_queue; delete from search_coverage_deltas`); err != nil {
		t.Fatal(err)
	}
	check := func(project, reason string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into related_checks (project_key, source_kind, source_issue_key, actor_kind, actor_id, outcome, search, reason, total_ms)
			values ($1, 'issue', $1 || '-1', 'user', 'bob', case when $2 = 'timeout' then 'not_made' else 'found' end,
				case when $2 = 'timeout' then null else 'meaning_and_keywords' end, nullif($2, ''), 1)`, project, reason); err != nil {
			t.Fatal(err)
		}
	}
	open := func() identifierInventoryEffectCapture {
		t.Helper()
		capture := identifierInventoryEffectCapture{t: t}
		if err := stack.openCapture(ctx, &capture, nil, nil); err != nil {
			t.Fatal(err)
		}
		return capture
	}
	workNow := func(capture identifierInventoryEffectCapture) (*identifierStepWork, []string, error) {
		t.Helper()
		returned, err := identifierReadXact(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return stack.stepWork(ctx, identifierXactWindow{Before: capture.before.XactEnd, After: returned}, capture.termTotals, capture.before.At)
	}
	check("FTSR", "")
	capture := open()
	if _, owed, err := workNow(capture); err != nil || len(owed) != 0 {
		t.Fatalf("a check committed before the window opened must owe nothing: owed=%v, %v", owed, err)
	}
	check("FTSH", "")
	check("FTSR", "")
	set := identifierControlDeferredSet(t, stack.DatabaseURL)
	set.add([]identifierRelatedCheck{{project: "FTSR", reason: "timeout"}, {project: "FTSK", reason: "cancelled"}}, "control/earlier", "earlier window")
	deferredProjects := func() []string { return identifierProjectsOf(identifierDeferredChecksOf(set)) }
	work, owed, err := workNow(capture)
	if err != nil || !slices.Equal(owed, []string{"FTSR"}) {
		t.Fatalf("the window's check on a project without totals must owe its refresh, and the one on a project with totals none: owed=%v, %v", owed, err)
	}
	if deferred := deferredProjects(); !slices.Equal(deferred, []string{"FTSR", "FTSK"}) {
		t.Fatalf("a write's work, read before any poll, must leave its projects' deferred checks: %v", deferred)
	}
	start := time.Now()
	deadline := start.Add(20 * time.Second)
	if _, owing, err := work.poll(ctx, start, &deadline); err != nil || !owing || !deadline.Equal(start.Add(10*time.Minute)) {
		t.Fatalf("a read that finds the refresh owed, though a failure line of its project was logged before the window, must hold the settle SearchTermStatsInterval, 10 minutes, from its start: owing=%t deadline=%s, %v", owing, deadline.Sub(start), err)
	} else {
		t.Logf("must-fail control the settle's bound while a refresh is owed: %s", deadline.Sub(start))
	}
	if deferred := deferredProjects(); !slices.Equal(deferred, []string{"FTSR", "FTSK"}) {
		t.Fatalf("a poll that finds a write's refresh owed must leave its project's deferred checks: %v", deferred)
	}
	serve(earlier + failedAt(time.Now()))
	deadline = start.Add(20 * time.Second)
	if _, owing, err := work.poll(ctx, start, &deadline); err != nil || owing || !deadline.Equal(start.Add(20*time.Second)) {
		t.Fatalf("a failure line of the project logged since the window opened must end the wait and keep the settle's deadline: owing=%t deadline=%s, %v", owing, deadline.Sub(start), err)
	} else {
		t.Logf("must-fail control a failure line logged since the window: owing=%t", owing)
	}
	if deferred := deferredProjects(); !slices.Equal(deferred, []string{"FTSK"}) {
		t.Fatalf("the poll that reads a write's refresh settled must settle its project's deferred checks, and no other project's: %v", deferred)
	}
	serve(earlier)
	type result struct {
		closing identifierSettleWaits
		err     error
	}
	const limit, held = 200 * time.Millisecond, 20*time.Second + 500*time.Millisecond
	done := make(chan result, 1)
	go func() {
		closing := identifierSettleWaits{}
		err := stack.closingSettle(ctx, capture, limit, closing, &identifierKeptCountsSettle{})
		t.Logf("closing-settle: role=%s case=%s waits=[%s]", stack.Role, t.Name(), closing)
		done <- result{closing, err}
	}()
	testwait.Quiet(t, "the closing settle", done, held,
		"the settle reads the refresh on its own loop, which no state of the test reaches: while the project lacks its totals it must not close, past the limit bounding the close's reads too")
	if _, err := pool.Exec(ctx, `insert into search_term_totals (project_key, items, refreshed_at) values ('FTSR', 1, now())`); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the closing settle once the refresh committed", done)
	if least := held - 100*time.Millisecond; got.err != nil || got.closing["term_stats"] < least {
		t.Fatalf("the settle must wait for the refresh at least %s, past the %s limit of the close's reads, got waits=[%s], %v", least, limit, got.closing, got.err)
	}
	ambiguous := open()
	check("FTSA", "timeout")
	if err := stack.closingSettle(ctx, ambiguous, limit, identifierSettleWaits{}, &identifierKeptCountsSettle{}); err == nil || !strings.Contains(err.Error(), "related check on project FTSA whose record (reason timeout) does not show whether it started a term-statistics refresh") {
		t.Fatalf("a check in the window whose reason does not show whether it started a refresh must fail the settle by name: %v", err)
	} else {
		t.Logf("must-fail control an ambiguous check in the window: %v", err)
	}
	picked := open()
	if _, err := pool.Exec(ctx, `insert into related_checks (project_key, source_kind, source_issue_key, actor_kind, actor_id, outcome, reason, terms, total_ms)
		values ('FTSP', 'issue', 'FTSP-1', 'user', 'bob', 'not_made', 'search_failed', '{lexeme}', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, owed, err := workNow(picked); err != nil || !slices.Equal(owed, []string{"FTSP"}) {
		t.Fatalf("a search_failed check in the window that recorded its pick's terms started its refresh, so it must owe it: owed=%v, %v", owed, err)
	}
	unpicked := open()
	if _, err := pool.Exec(ctx, `insert into related_checks (project_key, source_kind, source_issue_key, actor_kind, actor_id, outcome, reason, terms, total_ms)
		values ('FTSQ', 'issue', 'FTSQ-1', 'user', 'bob', 'not_made', 'search_failed', '{}', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := workNow(unpicked); err == nil || !strings.Contains(err.Error(), "related check on project FTSQ whose record (reason search_failed) does not show whether it started a term-statistics refresh") {
		t.Fatalf("a search_failed check in the window that recorded no terms must fail by name: %v", err)
	} else {
		t.Logf("must-fail control a search_failed check with no terms: %v", err)
	}
}
