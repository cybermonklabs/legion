package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The heads the state events of these tests name, each a full commit id, as a check.state_changed
// event names its head; the migrations whose ways back the rollback test runs as a block of their
// header, as the failures of wayBackBlockOfTheHeader name them; and the migration whose header
// ends with its way back (migrations.WayBack).
const (
	statesHeadOne   = "1111111111111111111111111111111111111111"
	statesHeadTwo   = "2222222222222222222222222222222222222222"
	statesHeadThree = "3333333333333333333333333333333333333333"

	checkStatesMigrationFile       = "internal/store/migrations/20261206060717_check_states.up.sql"
	checkStatesCursorMigrationFile = "internal/store/migrations/20261206060718_check_states_seq.up.sql"
	checkStateSerialsVersion       = 20261206060720
)

// stateLogs is the stand-in Dispatch of the boot's catch-up (awaitingDispatch) holding one event
// log for each issue: EventsPage serves a page of key's own log past after, as Dispatch's events
// route does, at most page events and the whole rest of the log where page is 0, saying whether
// the log holds more past the page; records each read as key>after; and answers a key of refused
// with that status, as Dispatch answers a refusal. The read of key's log after the sequence that
// stalled names waits, once, until the attempt's deadline passes, as a page Dispatch does not
// serve in time.
type stateLogs struct {
	awaitingDispatch
	logs    map[string][]json.RawMessage
	refused map[string]int
	page    int
	stalled map[string]int64
	reads   []string
}

func (d *stateLogs) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	d.reads = append(d.reads, fmt.Sprintf("%s>%d", key, after))
	if status, ok := d.refused[key]; ok {
		return dispatch.EventPage{}, &dispatch.Error{Status: status, Message: http.StatusText(status)}
	}
	if at, ok := d.stalled[key]; ok && at == after {
		delete(d.stalled, key)
		<-ctx.Done()
		return dispatch.EventPage{}, ctx.Err()
	}
	page := dispatch.EventPage{Last: after}
	for _, raw := range d.logs[key] {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.EventPage{}, err
		}
		if event.Seq <= after {
			continue
		}
		if d.page > 0 && len(page.Events) == d.page {
			page.More = true
			break
		}
		page.Events, page.Last = append(page.Events, raw), event.Seq
	}
	return page, nil
}

// readsOf is every read of key's event log the stand-in answered, by the sequence it was read after.
func (d *stateLogs) readsOf(key string) []string {
	var reads []string
	for _, read := range d.reads {
		if strings.HasPrefix(read, key+">") {
			reads = append(reads, read)
		}
	}
	return reads
}

// passedAt is the state event at seq of issue's check: yes from the tester at head, at serial, the
// head's set of checks being checks (checkstatetest.Event).
func passedAt(t *testing.T, issue string, seq, serial int64, head, check string, checks ...string) json.RawMessage {
	t.Helper()
	return checkstatetest.Event(t, issue, "acme/widgets", head, seq,
		intake.DispatchCheckState{Check: check, State: "yes", Roles: []string{"tester"}, Checks: checks, Serial: serial})
}

// checkStatesRig is the daemon's workflow runtime over a fresh store of project ACME, against
// client, as the boot's catch-up of check states runs on it: the records scoped to the project
// (projectRecords), as the boot reads them, and the workflow's engine as the handler that holds a
// state and moves a tested issue.
func checkStatesRig(t *testing.T, client dispatch.Client) (*store.Pool, *workflowRuntime) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "ACME", Repositories: testRepositories, Clock: catchUpClock}, log)
	return pool, &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: "ACME"}, dispatch: client,
		dispatchProject: "ACME", engine: engine, handlers: []intake.Handler{engine}, log: log, bootID: "boot-1",
		catchUpRetryDelay: time.Millisecond}
}

// acmeIssue is key, a root of project ACME standing in at with status, of generation 1.
func acmeIssue(key string, at phase.Phase, status string) record.Issue {
	return record.Issue{Key: key, Tree: key, Project: "ACME", Title: key, Phase: at, Generation: 1, Status: status, Rank: "A",
		HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", LastDispatchSeq: 1}
}

// openAt records key's pull request number, open at head, the head its checks settled on.
func openAt(ctx context.Context, tx pgx.Tx, records *record.Postgres, key string, number int, head string) error {
	return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: number,
		Branch: "legion/" + key, HeadSHA: head, CheckedHead: head, Failing: []string{}, Generation: 1})
}

// testerCompletes applies the tester's completion of key's testing at head, its test record
// naming serial, through the rig's handlers, as the API route applies it.
func testerCompletes(t *testing.T, w *workflowRuntime, key, head string, serial int64) {
	t.Helper()
	applyFact(t, w.pool, "api", "test-complete:"+key, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester,
		Claim: "test-claim", Summary: "tested", Commit: head, HandoffRecord: "test-" + key, HandoffVersion: 1, StatesSerial: serial},
		w.handlers...)
}

// textRows is every row query answers over pool, each as the text of its one column.
func textRows(t *testing.T, pool *store.Pool, query string, args ...any) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("run %q: %v", query, err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	return texts
}

// heldStates is each check and its state the store holds of key at head, by check.
func heldStates(t *testing.T, pool *store.Pool, key, head string) []string {
	t.Helper()
	return textRows(t, pool, `select check_id || '=' || state from check_states where issue = $1 and head = $2 order by check_id`, key, head)
}

// heldSerials is every serial of key's state events the store holds, ascending.
func heldSerials(t *testing.T, pool *store.Pool, key string) []string {
	t.Helper()
	return textRows(t, pool, `select serial::text from check_state_serials where issue = $1 order by serial`, key)
}

// statesCursor is key's cursor of the boot's catch-up of check states, issues.check_states_seq.
func statesCursor(t *testing.T, pool *store.Pool, key string) int64 {
	t.Helper()
	var cursor int64
	if err := pool.QueryRow(context.Background(), `select check_states_seq from issues where key = $1`, key).Scan(&cursor); err != nil {
		t.Fatalf("read the check states cursor of %s: %v", key, err)
	}
	return cursor
}

// ACME-1 is in testing, and its tester completed at its head while the daemon ran, its test record
// naming serial 2. The daemon goes down, and Dispatch appends the state events of k1 and k2 at that
// head, both yes from the tester, to ACME-1's event log, which no consumer delivers. The test boots
// the daemon against the Dispatch stand-in that holds that log (liveDispatch), as the daemon's
// other boot tests do, and does not call the catch-up itself. At the boot, the daemon's catch-up of
// check states reads ACME-1's log after its cursor and applies both, so the move reaches its fence
// and ACME-1 goes to reviewing, and the cursor moves to the last sequence the read went through,
// past an event that is no state. ACME-2, in planning, gets its state events at the same boot, so
// its later testing move reaches its fence at once. ACME-3, done, is not read. Before this catch-up
// the boot read only the roots that wait on a person, so ACME-1 stayed in testing. Controls: with
// catchUpCheckStates passing over each issue in testing, or with its step deleted from the boot
// (run), ACME-1's states stay missing, and the test fails at its read of them, before the phase.
func TestTheBootCatchUpTakesTheStateEventsTheDaemonMissed(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "ACME")
	// The board lists the issues it holds: the boot lingers closed every recorded issue Dispatch's
	// listing does not name.
	board.lists = true
	cfg := workflowConfigOn(t, workflowNATS(t), func(*testing.T, string) string { return board.url })
	cfg.Project, cfg.Projects = "ACME", map[string]config.Project{"ACME": {}}
	pool, rig := checkStatesRig(t, nil)
	cfg.PostgresDSN = pool.Config().ConnString()
	// Each issue stands in its phase with the status that phase shows, on the record and on the
	// board alike, so the boot's listing moves none of them; each in work holds its admission slot
	// and its tree's open lifecycle, as an admitted root does, so the boot releases neither.
	stands := func(key string, at phase.Phase) record.Issue {
		issue := acmeIssue(key, at, workflow.PhaseStatus(at))
		issue.DispatchStatus = issue.Status
		board.show(key, issue.Status)
		return issue
	}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutIssue(ctx, tx, stands("ACME-3", phase.Done)); err != nil {
			return err
		}
		for index, issue := range []record.Issue{stands("ACME-1", phase.Testing), stands("ACME-2", phase.Planning)} {
			if err := records.PutIssue(ctx, tx, issue); err != nil {
				return err
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: index, AdmittedAt: time.Now().UTC()}); err != nil {
				return err
			}
			if err := openTreeTx(ctx, tx, "ACME", issue.Key); err != nil {
				return err
			}
		}
		return openAt(ctx, tx, records, "ACME-1", 70, statesHeadOne)
	})
	testerCompletes(t, rig, "ACME-1", statesHeadOne, 2)
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing {
		t.Fatalf("ACME-1 stands in %s after its tester's completion with no state held, want testing: the case's own premise", got)
	}
	board.logEvents("ACME-1", passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2"), passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k2", "k1", "k2"),
		issueEvent("ACME-1", 12, "comment.created", alice, map[string]any{"id": "comment-1"}))
	board.logEvents("ACME-2", passedAt(t, "ACME-2", 20, 1, statesHeadTwo, "k1", "k1", "k2"), passedAt(t, "ACME-2", 21, 2, statesHeadTwo, "k2", "k1", "k2"))
	board.logEvents("ACME-3", passedAt(t, "ACME-3", 30, 1, statesHeadThree, "k1", "k1"))

	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	d := startDaemon(t, cfg, o)

	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states ACME-1 holds at its head after the boot = %v, want %v", got, want)
	}
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Reviewing {
		t.Fatalf("ACME-1 stands in %s after the boot, want reviewing: both checks read yes at the tested head", got)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 12 {
		t.Fatalf("ACME-1's cursor after the boot = %d, want 12, the last sequence the read went through", got)
	}
	if got, want := heldStates(t, pool, "ACME-2", statesHeadTwo), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states ACME-2 holds after the boot = %v, want %v: an issue in planning takes its state events too", got, want)
	}
	if got, want := heldSerials(t, pool, "ACME-2"), []string{"1", "2"}; !slices.Equal(got, want) {
		t.Fatalf("the serials ACME-2 holds after the boot = %v, want %v", got, want)
	}
	if got := readIssue(t, pool, "ACME-2").Phase; got != phase.Planning {
		t.Fatalf("ACME-2 stands in %s after the boot, want planning: a state moves no issue outside testing", got)
	}
	if got := statesCursor(t, pool, "ACME-2"); got != 21 {
		t.Fatalf("ACME-2's cursor after the boot = %d, want 21", got)
	}
	if got := board.logReads("ACME-3"); len(got) != 0 {
		t.Fatalf("the boot read ACME-3's log %v, want no read of a done issue", got)
	}
	if got := heldStates(t, pool, "ACME-3", statesHeadThree); len(got) != 0 || statesCursor(t, pool, "ACME-3") != 0 {
		t.Fatalf("done ACME-3 holds the states %v at cursor %d after the boot, want none at 0", got, statesCursor(t, pool, "ACME-3"))
	}
	if got, want := board.allLogReads(), []string{"ACME-1>0", "ACME-2>0"}; !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Fatalf("the boot read the logs %v, want %v: each issue in work once, from its cursor", got, want)
	}

	// The daemon stops. ACME-2's planning and implementing rounds end, standing in for which the
	// record moves it to testing at its pull request's head, and its tester completes there naming
	// serial 2.
	d.stop()
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutIssue(ctx, tx, acmeIssue("ACME-2", phase.Testing, "in_progress")); err != nil {
			return err
		}
		return openAt(ctx, tx, records, "ACME-2", 71, statesHeadTwo)
	})
	testerCompletes(t, rig, "ACME-2", statesHeadTwo, 2)
	if got := readIssue(t, pool, "ACME-2").Phase; got != phase.Reviewing {
		t.Fatalf("ACME-2 stands in %s after its tester's completion naming serial 2, want reviewing: the boot held every serial through it", got)
	}
}

// failingState fails the state event of serial, as a handler that refuses one event would.
type failingState struct{ serial int64 }

func (f failingState) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if state, ok := fact.(intake.DispatchCheckState); ok && state.Serial == f.serial {
		return intake.Result{}, errors.New("this event fails to apply")
	}
	return intake.Result{}, nil
}

// A state event whose fact fails to apply is logged, and the rest of the log is still applied, but
// the cursor stops just below it, so the next boot reads it again, as the live consumer retries it,
// and holds its state then.
func TestTheCheckStatesCatchUpReadsAnEventThatFailedAgainAtTheNextBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2", "k3"), passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k2", "k1", "k2", "k3"),
		passedAt(t, "ACME-1", 12, 3, statesHeadOne, "k3", "k1", "k2", "k3"),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutIssue(ctx, tx, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
	})
	healthy := w.handlers
	w.handlers = append([]intake.Handler{failingState{serial: 2}}, healthy...)
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the first boot's catch-up: %v", err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k3=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states after the first boot = %v, want %v: the events around the failing one applied", got, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 10 {
		t.Fatalf("the cursor after the first boot = %d, want 10, just below the failing event at 11", got)
	}

	w.handlers, w.checkStatesRead, w.bootID = healthy, nil, "boot-2"
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the second boot's catch-up: %v", err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states after the second boot = %v, want %v", got, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 12 {
		t.Fatalf("the cursor after the second boot = %d, want 12", got)
	}
	if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>10"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v", got, want)
	}
}

// stalledPagesRig is the catch-up of check states over ACME-1, in testing, whose log holds five
// state events at statesHeadOne, at 10 to 14, one for each of k1 to k5 at serials 1 to 5, each
// naming the five as the head's set, which the stand-in serves two events a page, its read after 11
// waiting once until the attempt's deadline passes.
func stalledPagesRig(t *testing.T) (*stateLogs, *store.Pool, *workflowRuntime) {
	t.Helper()
	checks := []string{"k1", "k2", "k3", "k4", "k5"}
	log := make([]json.RawMessage, 0, len(checks))
	for i, check := range checks {
		log = append(log, passedAt(t, "ACME-1", int64(10+i), int64(1+i), statesHeadOne, check, checks...))
	}
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": log}, page: 2, stalled: map[string]int64{"ACME-1": 11}}
	pool, w := checkStatesRig(t, client)
	// The bound is the stalled page's only wait; each other page applies its two facts well inside
	// it, also under a loaded suite.
	w.catchUpRootTimeout = 3 * time.Second
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutIssue(ctx, tx, acmeIssue("ACME-1", phase.Testing, "in_progress"))
	})
	return client, pool, w
}

// The boot's catch-up of check states resumes a log page by page. In each row ACME-1's log is
// served two events a page, and the read of its second page, after 11, waits once until the
// attempt's deadline passes (stalledPagesRig, a rig of the row's own): the attempt fails as one the
// boot's readiness retry runs again, and the retry, the same boot's catch-up run again, reads on
// after 11, past the first page, rather than from the start.
func TestTheCheckStatesCatchUpResumesPageByPage(t *testing.T) {
	t.Parallel()

	// A page that does not answer within its deadline fails the boot's attempt, but keeps what the
	// pages before it applied. ACME-1's log is served two events a page (stalledPagesRig), and the
	// read of its second page, after 11, waits once until its deadline passes (catchUpRootTimeout, the
	// bound of each attempt): the attempt fails as one the boot's readiness retry runs again, with the
	// first page's states held and the cursor at 11, that page's last sequence. The retry, the same
	// boot's catch-up run again, reads on after 11, not from the start, and applies every later event.
	// Control: with the cursor raised only after the whole log is read, the failed attempt leaves it
	// at 0.
	t.Run("page-two-deadline", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		client, pool, w := stalledPagesRig(t)

		if err := w.catchUpCheckStates(ctx); !dispatch.Unreachable(err) {
			t.Fatalf("the catch-up with a page past its deadline = %v, want a transient error the boot's readiness retry runs again", err)
		}
		if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-1") != 11 {
			t.Fatalf("after the failed attempt ACME-1 holds %v at cursor %d, want %v at 11: the first page kept", got, statesCursor(t, pool, "ACME-1"), want)
		}
		if err := w.catchUpCheckStates(ctx); err != nil {
			t.Fatalf("the retry = %v, want it to finish", err)
		}
		if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-1") != 14 {
			t.Fatalf("after the retry ACME-1 holds %v at cursor %d, want %v at 14", got, statesCursor(t, pool, "ACME-1"), want)
		}
		if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>11", "ACME-1>11", "ACME-1>13"}; !slices.Equal(got, want) {
			t.Fatalf("the reads of ACME-1's log = %v, want %v: the retry reads on after the page it kept", got, want)
		}
	})

	// A failed event and a missed deadline in one log. The fact of ACME-1's first state event, at 10
	// on the first page, fails to apply, and the read of the second page, after 11, waits once until
	// its deadline passes. The failed attempt leaves the cursor at 9, just below the failed event,
	// though the first page applied through 11. The retry reads on after 11, from how far the boot read
	// the log, not from the cursor, applies every later event, and leaves the cursor at 9, so the next
	// boot reads the failed event again, and holds its state then. Control: with how far the boot read
	// each issue not kept across the retry, the retry reads the log after 9, the cursor.
	t.Run("floor", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		client, pool, w := stalledPagesRig(t)
		healthy := w.handlers
		w.handlers = append([]intake.Handler{failingState{serial: 1}}, healthy...)

		if err := w.catchUpCheckStates(ctx); !dispatch.Unreachable(err) {
			t.Fatalf("the catch-up with a page past its deadline = %v, want a transient error the boot's readiness retry runs again", err)
		}
		if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k2=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-1") != 9 {
			t.Fatalf("after the failed attempt ACME-1 holds %v at cursor %d, want %v at 9, just below the failed event", got, statesCursor(t, pool, "ACME-1"), want)
		}
		if err := w.catchUpCheckStates(ctx); err != nil {
			t.Fatalf("the retry = %v, want it to finish", err)
		}
		if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-1") != 9 {
			t.Fatalf("after the retry ACME-1 holds %v at cursor %d, want %v at 9: the cursor stays below the failed event", got, statesCursor(t, pool, "ACME-1"), want)
		}
		if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>11", "ACME-1>11", "ACME-1>13"}; !slices.Equal(got, want) {
			t.Fatalf("the reads of ACME-1's log = %v, want %v: the retry reads on after the page it applied, not after the cursor", got, want)
		}

		w.handlers, w.checkStatesRead, w.bootID = healthy, nil, "boot-2"
		if err := w.catchUpCheckStates(ctx); err != nil {
			t.Fatalf("the next boot's catch-up: %v", err)
		}
		if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-1") != 14 {
			t.Fatalf("after the next boot ACME-1 holds %v at cursor %d, want %v at 14", got, statesCursor(t, pool, "ACME-1"), want)
		}
		if got, want := client.readsOf("ACME-1")[4:], []string{"ACME-1>9", "ACME-1>11", "ACME-1>13"}; !slices.Equal(got, want) {
			t.Fatalf("the next boot's reads of ACME-1's log = %v, want %v: it reads the failed event again", got, want)
		}
	})
}

// An issue whose log Dispatch keeps refusing does not stop the boot: the catch-up reads it again
// after an error Dispatch may stop giving (a 5xx) up to catchUpAttempts times, after a credential
// refusal (401) not again, then passes over it with its cursor where it stood, and the next issue
// is caught up all the same.
func TestTheCheckStatesCatchUpSkipsAnIssueDispatchKeepsRefusing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		reads  int
	}{
		{status: http.StatusBadGateway, reads: catchUpAttempts},
		{status: http.StatusUnauthorized, reads: 1},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			client := &stateLogs{refused: map[string]int{"ACME-1": tc.status},
				logs: map[string][]json.RawMessage{"ACME-2": {passedAt(t, "ACME-2", 20, 1, statesHeadTwo, "k1", "k1")}}}
			pool, w := checkStatesRig(t, client)
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if err := records.PutIssue(ctx, tx, acmeIssue("ACME-1", phase.Implementing, "in_progress")); err != nil {
					return err
				}
				return records.PutIssue(ctx, tx, acmeIssue("ACME-2", phase.Implementing, "in_progress"))
			})
			if err := w.catchUpCheckStates(context.Background()); err != nil {
				t.Fatalf("the catch-up with an issue Dispatch refuses = %v, want the issue passed over", err)
			}
			if got := len(client.readsOf("ACME-1")); got != tc.reads {
				t.Fatalf("reads of the refused issue = %d, want %d", got, tc.reads)
			}
			if got := statesCursor(t, pool, "ACME-1"); got != 0 {
				t.Fatalf("the refused issue's cursor = %d, want 0, where it stood", got)
			}
			if got, want := heldStates(t, pool, "ACME-2", statesHeadTwo), []string{"k1=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-2") != 20 {
				t.Fatalf("the next issue holds %v at cursor %d, want %v at 20", got, statesCursor(t, pool, "ACME-2"), want)
			}
		})
	}
}

// The ways back of the check states' three migrations drop the three tables and the cursor column,
// and the roll-forward creates them again empty, every cursor at 0. processed_events still holds
// the id of every state event applied before the ways back, including live and catch-up ids.
// The roll-forward's first catch-up reads from the start the log of each issue that is not done
// and does not linger, and applies each state event it reads whatever processed_events records of
// it, so the states and serials of each such issue are held again.
func TestTheCheckStatesCatchUpHoldsTheStatesAgainAfterTheWayBackAndTheRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2"), passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k2", "k1", "k2"),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutIssue(ctx, tx, acmeIssue("ACME-1", phase.Implementing, "in_progress")); err != nil {
			return err
		}
		return openAt(ctx, tx, records, "ACME-1", 70, statesHeadOne)
	})
	// k1's event reached the daemon live, under the id the live consumer applies a Dispatch event
	// under, and the first boot's catch-up took both.
	live, unread, err := intake.DecodeDispatchEvent("ACME", "ACME-1", client.logs["ACME-1"][0])
	if err != nil || len(unread) != 0 {
		t.Fatalf("decode k1's event: %v, unread %q", err, unread)
	}
	applyFact(t, pool, "dispatch", "dispatch-5010", live, w.handlers...)
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the first boot's catch-up: %v", err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states before the ways back = %v, want %v: the case's own premise", got, want)
	}
	recorded := textRows(t, pool, `select source || ':' || event_id from processed_events order by 1`)

	// The ways back, as an operator runs them with the daemon stopped, the newest first, then the
	// roll-forward's Migrate.
	serials, err := migrations.WayBack(checkStateSerialsVersion)
	if err != nil {
		t.Fatalf("read the way back of migration %d: %v", checkStateSerialsVersion, err)
	}
	if _, err := pool.Exec(ctx, serials, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back of migration %d as the one transaction an operator runs: %v", checkStateSerialsVersion, err)
	}
	for _, file := range []string{checkStatesCursorMigrationFile, checkStatesMigrationFile} {
		block := strings.Split(strings.TrimSuffix(wayBackBlockOfTheHeader(t, file), "\n"), "\n")
		if _, err := pool.Exec(ctx, strings.Join(block[1:len(block)-1], "\n"), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back's block of %s as the one transaction an operator runs: %v", file, err)
		}
	}
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if applied, err := st.Migrate(ctx); err != nil || applied != 3 {
		t.Fatalf("the roll-forward's migrate applied %d, %v; want the check states' three migrations alone", applied, err)
	}
	if got := heldStates(t, pool, "ACME-1", statesHeadOne); len(got) != 0 || len(heldSerials(t, pool, "ACME-1")) != 0 || statesCursor(t, pool, "ACME-1") != 0 {
		t.Fatalf("after the roll-forward ACME-1 holds %v, serials %v, at cursor %d, want nothing at 0: the case's own premise",
			got, heldSerials(t, pool, "ACME-1"), statesCursor(t, pool, "ACME-1"))
	}
	if got := textRows(t, pool, `select source || ':' || event_id from processed_events order by 1`); !slices.Equal(got, recorded) ||
		!slices.Contains(got, "dispatch:dispatch-5010") {
		t.Fatalf("processed_events after the roll-forward = %v, want every id applied before the ways back, %v, the live one among them", got, recorded)
	}

	w.bootID, w.checkStatesRead = "boot-2", nil
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the roll-forward's first boot's catch-up: %v", err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states after the roll-forward's first boot = %v, want %v: each state event held again", got, want)
	}
	if got, want := heldSerials(t, pool, "ACME-1"), []string{"1", "2"}; !slices.Equal(got, want) {
		t.Fatalf("the serials after the roll-forward's first boot = %v, want %v", got, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 11 {
		t.Fatalf("the cursor after the roll-forward's first boot = %d, want 11", got)
	}
}

// stateEventAt is the event at seq of issue's Dispatch event log that carries state at head of
// acme/widgets (checkstatetest.Event), whatever words state names.
func stateEventAt(t *testing.T, issue string, seq int64, head string, state intake.DispatchCheckState) json.RawMessage {
	t.Helper()
	return checkstatetest.Event(t, issue, "acme/widgets", head, seq, state)
}

// deliverLive applies event, a state event of issue's log, as the live consumer applies it:
// decoded by the intake's decoder, under the id the consumer applies a Dispatch event under.
func deliverLive(t *testing.T, w *workflowRuntime, issue string, event json.RawMessage) {
	t.Helper()
	fact, _, err := intake.DecodeDispatchEvent("ACME", issue, event)
	if err != nil {
		t.Fatalf("decode the live state event of %s: %v", issue, err)
	}
	var header struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(event, &header); err != nil {
		t.Fatalf("read the id of the live state event of %s: %v", issue, err)
	}
	applyFact(t, w.pool, "dispatch", fmt.Sprintf("dispatch-%d", header.ID), fact, w.handlers...)
}

// ACME-1 is in testing, and a boot of the release before read its two state events, k1 and k2 at
// its head, both yes, and raised its cursor past them: that release held each state and recorded no
// serial. The test stands that store up on this release's schema — it applies both events, raises
// the cursor to 11 and runs the way back of 20261206060720, which drops the serials and the
// migration's row — and then runs Migrate, which applies 20261206060720 to that store as the
// upgrade does. The first boot's catch-up reads ACME-1's log from the start and holds both
// serials, and the tester's completion after the boot, its test record naming serial 2, passes the
// fence on the states held and moves ACME-1 to reviewing, though no state event arrives after the
// upgrade, since each check already read yes. Control: without the migration's update of the
// cursors, the catch-up reads ACME-1's log after 11, holds no serial and the test fails at its read
// of the serials; past that read, the completion would wait on an empty table.
func TestTheFirstBootAfterTheUpgradeHoldsTheSerialsAnEarlierBootRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2"), passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k2", "k1", "k2"),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutIssue(ctx, tx, acmeIssue("ACME-1", phase.Testing, "in_progress")); err != nil {
			return err
		}
		return openAt(ctx, tx, records, "ACME-1", 70, statesHeadOne)
	})
	for _, event := range client.logs["ACME-1"] {
		deliverLive(t, w, "ACME-1", event)
	}
	if _, err := pool.Exec(ctx, `update issues set check_states_seq = 11 where key = 'ACME-1'`); err != nil {
		t.Fatalf("raise ACME-1's cursor as the release before's boot did: %v", err)
	}
	serials, err := migrations.WayBack(checkStateSerialsVersion)
	if err != nil {
		t.Fatalf("read the way back of migration %d: %v", checkStateSerialsVersion, err)
	}
	if _, err := pool.Exec(ctx, serials, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back of migration %d: %v", checkStateSerialsVersion, err)
	}
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the upgrade's migrate applied %d, %v; want the check state serials' migration alone", applied, err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) || len(heldSerials(t, pool, "ACME-1")) != 0 {
		t.Fatalf("after the upgrade's migrate ACME-1 holds %v and the serials %v, want %v and none: the case's own premise",
			got, heldSerials(t, pool, "ACME-1"), want)
	}

	w.bootID, w.checkStatesRead = "boot-2", nil
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the first boot's catch-up: %v", err)
	}
	if got, want := heldSerials(t, pool, "ACME-1"), []string{"1", "2"}; !slices.Equal(got, want) {
		t.Fatalf("the serials after the first boot = %v, want %v: each state event an earlier boot read", got, want)
	}
	if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v: from the start", got, want)
	}
	testerCompletes(t, w, "ACME-1", statesHeadOne, 2)
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Reviewing {
		t.Fatalf("ACME-1 stands in %s after its tester's completion naming serial 2, want reviewing: both serials held, both checks yes", got)
	}
}

// A state event whose CI case this release does not know, a case a later contract of Dispatch's
// added, is held with that case at the boot, its serial with it, and the cursor moves past it, as
// past any state it reads. k2's state names no result under that case, so the tester's completion,
// its test record naming serial 2, waits for k2 as for a CI job that has not ended rather than
// sending k2 back, and a later state of k2, yes under the same case, moves ACME-1 on to reviewing.
// Controls: a decoder that refuses the case leaves serial 2 unheld, and the test fails at the read
// of the serials; a judgement that reads the unknown case as a job that ended sends ACME-1 back to
// implementing at the completion, and the test fails at the read of its phase.
func TestTheBootHoldsAStateOfACICaseThisReleaseDoesNotKnow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const laterCase = "a_case_no_dispatch_writes"
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2"),
		stateEventAt(t, "ACME-1", 11, statesHeadOne, intake.DispatchCheckState{Check: "k2", State: "no", Reason: "no_result", CICase: laterCase,
			Checks: []string{"k1", "k2"}, Serial: 2}),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutIssue(ctx, tx, acmeIssue("ACME-1", phase.Testing, "in_progress")); err != nil {
			return err
		}
		return openAt(ctx, tx, records, "ACME-1", 70, statesHeadOne)
	})
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the boot's catch-up: %v", err)
	}
	if got, want := heldSerials(t, pool, "ACME-1"), []string{"1", "2"}; !slices.Equal(got, want) {
		t.Fatalf("the serials after the boot = %v, want %v: the state of the unknown case is held", got, want)
	}
	if got, want := textRows(t, pool, `select check_id || '=' || state || ':' || ci_case from check_states where issue = 'ACME-1' and check_id = 'k2'`),
		[]string{"k2=no:" + laterCase}; !slices.Equal(got, want) {
		t.Fatalf("k2's state after the boot = %v, want %v: kept with the case as Dispatch wrote it", got, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 11 {
		t.Fatalf("the cursor after the boot = %d, want 11, past the state of the unknown case", got)
	}
	testerCompletes(t, w, "ACME-1", statesHeadOne, 2)
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing {
		t.Fatalf("ACME-1 stands in %s after its tester's completion, want testing: k2 names no result under a case not known to have ended", got)
	}
	deliverLive(t, w, "ACME-1", stateEventAt(t, "ACME-1", 12, statesHeadOne, intake.DispatchCheckState{Check: "k2", State: "yes", CICase: laterCase,
		Roles: []string{"ci"}, Checks: []string{"k1", "k2"}, Serial: 3}))
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Reviewing {
		t.Fatalf("ACME-1 stands in %s after k2's later state, yes, want reviewing", got)
	}
}

// A state event whose state is a word this release does not know, a state a later contract of
// Dispatch's added, is refused: its serial, 2, is held nowhere, so no testing move whose fence
// reaches it decides on the states held, and the boot's cursor stops just below it, so each boot
// reads it again. Before it, k2 read yes; the unread event may say k2 no longer does. The tester's
// completion, its test record naming serial 3, waits, and so does a later valid result, k2 no for
// fail at serial 4: neither decides across the unread serial. The next boot of this release reads
// the log again from just below the event and decides nothing either. The boot of a release that
// reads the word, which the stand-in serves as the event at the same place in a word this release
// reads, holds serial 2, and the move then decides on the states it holds at that moment, k2's fail
// at serial 4 among them, and sends ACME-1 back to implementing. Controls: a catch-up that passed
// over the event for good leaves the cursor at 13 after the first boot and reads nothing again;
// a fence that counted the refused serial as held would move ACME-1 to reviewing at the tester's
// completion on k2's stale yes.
func TestTheCheckStatesCatchUpReadsAStateWordItDoesNotKnowAgainAtEachBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	unknown := stateEventAt(t, "ACME-1", 11, statesHeadOne, intake.DispatchCheckState{Check: "k2", State: "pending",
		Checks: []string{"k1", "k2"}, Serial: 2})
	if _, _, err := intake.DecodeDispatchEvent("ACME", "ACME-1", unknown); !errors.Is(err, intake.ErrUnknownCheckStateWord) {
		t.Fatalf("the event of an unknown state word decoded with %v, want intake.ErrUnknownCheckStateWord: the case's own premise", err)
	}
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k2", "k1", "k2"), unknown, passedAt(t, "ACME-1", 12, 3, statesHeadOne, "k1", "k1", "k2"),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutIssue(ctx, tx, acmeIssue("ACME-1", phase.Testing, "in_progress")); err != nil {
			return err
		}
		return openAt(ctx, tx, records, "ACME-1", 70, statesHeadOne)
	})
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the first boot's catch-up: %v", err)
	}
	if got, want := heldSerials(t, pool, "ACME-1"), []string{"1", "3"}; !slices.Equal(got, want) {
		t.Fatalf("the serials after the first boot = %v, want %v: the unknown state's serial held nowhere", got, want)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states after the first boot = %v, want %v: k2's yes from before the unknown state", got, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 10 {
		t.Fatalf("the cursor after the first boot = %d, want 10, just below the unknown state at 11", got)
	}
	testerCompletes(t, w, "ACME-1", statesHeadOne, 3)
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing {
		t.Fatalf("ACME-1 stands in %s after its tester's completion naming serial 3, want testing: serial 2 is unread, so k2's yes may be stale", got)
	}
	failed := stateEventAt(t, "ACME-1", 13, statesHeadOne, intake.DispatchCheckState{Check: "k2", State: "no", Reason: "fail",
		Checks: []string{"k1", "k2"}, Serial: 4})
	deliverLive(t, w, "ACME-1", failed)
	client.logs["ACME-1"] = append(client.logs["ACME-1"], failed)
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing {
		t.Fatalf("ACME-1 stands in %s after the later fail of k2, want testing: nothing decides across the unread serial 2", got)
	}

	w.bootID, w.checkStatesRead = "boot-2", nil
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the second boot's catch-up: %v", err)
	}
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing || statesCursor(t, pool, "ACME-1") != 10 {
		t.Fatalf("after the second boot ACME-1 stands in %s at cursor %d, want testing at 10", got, statesCursor(t, pool, "ACME-1"))
	}

	// A release that reads the word: the stand-in serves the event at 11 in a word this release reads.
	client.logs["ACME-1"][1] = stateEventAt(t, "ACME-1", 11, statesHeadOne, intake.DispatchCheckState{Check: "k2", State: "unknown", Reason: "read_failed",
		Checks: []string{"k1", "k2"}, Serial: 2})
	w.bootID, w.checkStatesRead = "boot-3", nil
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the third boot's catch-up: %v", err)
	}
	if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>10", "ACME-1>10"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v: each boot from just below the unknown state", got, want)
	}
	if got, want := heldSerials(t, pool, "ACME-1"), []string{"1", "2", "3", "4"}; !slices.Equal(got, want) {
		t.Fatalf("the serials after the third boot = %v, want %v", got, want)
	}
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Implementing {
		t.Fatalf("ACME-1 stands in %s after the third boot, want implementing: k2's fail at serial 4 is the state held once serial 2 is", got)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 13 {
		t.Fatalf("the cursor after the third boot = %d, want 13", got)
	}
}

// A state word this release does not know on the first page, and a missed deadline on the second.
// ACME-1's log is served two events a page (stalledPagesRig), and its state event at 11, the
// second of the first page, names k2 at serial 2 in a state word this release does not know
// (intake.ErrUnknownCheckStateWord); the read of the second page, after 11, waits once until its
// deadline passes. The failed attempt holds k1's state and leaves the cursor at 10, just below the
// unknown word, though the first page was read through 11. The retry reads on after 11, from how
// far the boot read the log, not from the cursor, and applies every later event, k3 to k5; the
// cursor stays at 10 and serial 2 is held nowhere, so the next boot reads the log again from just
// below the unknown word. Controls: with the unknown word passed over for good, the failed attempt
// leaves the cursor at 11; with its hold kept for its own page alone, the retry's pages raise the
// cursor to 14; with how far the boot read each issue not kept across the retry, the retry reads
// the log after 10, the cursor.
func TestTheCheckStatesCatchUpReadsOnPastAStateWordItDoesNotKnowWhenALaterPageMissesItsDeadline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client, pool, w := stalledPagesRig(t)
	unknown := stateEventAt(t, "ACME-1", 11, statesHeadOne, intake.DispatchCheckState{Check: "k2", State: "pending",
		Checks: []string{"k1", "k2", "k3", "k4", "k5"}, Serial: 2})
	if _, _, err := intake.DecodeDispatchEvent("ACME", "ACME-1", unknown); !errors.Is(err, intake.ErrUnknownCheckStateWord) {
		t.Fatalf("the event of an unknown state word decoded with %v, want intake.ErrUnknownCheckStateWord: the case's own premise", err)
	}
	client.logs["ACME-1"][1] = unknown

	if err := w.catchUpCheckStates(ctx); !dispatch.Unreachable(err) {
		t.Fatalf("the catch-up with a page past its deadline = %v, want a transient error the boot's readiness retry runs again", err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-1") != 10 {
		t.Fatalf("after the failed attempt ACME-1 holds %v at cursor %d, want %v at 10, just below the unknown state word", got, statesCursor(t, pool, "ACME-1"), want)
	}
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the retry = %v, want it to finish", err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states after the retry = %v, want %v: every event after the unknown state word applied", got, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 10 {
		t.Fatalf("the cursor after the retry = %d, want 10, just below the unknown state word at 11", got)
	}
	if got, want := heldSerials(t, pool, "ACME-1"), []string{"1", "3", "4", "5"}; !slices.Equal(got, want) {
		t.Fatalf("the serials after the retry = %v, want %v: the unknown state word's serial held nowhere", got, want)
	}
	if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>11", "ACME-1>11", "ACME-1>13"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v: the retry reads on after the first page, not from the cursor below the unknown state word", got, want)
	}
}
