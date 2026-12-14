package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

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
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The heads the state events of these tests name, each a full commit id, as a check.state_changed
// event names its head; the migrations whose complete rollback SQL the rollback test reads
// through wayBackOf; and the migration whose header ends with its way back (migrations.WayBack).
const (
	statesHeadOne   = "1111111111111111111111111111111111111111"
	statesHeadTwo   = "2222222222222222222222222222222222222222"
	statesHeadThree = "3333333333333333333333333333333333333333"

	checkStatesMigrationFile       = "internal/store/migrations/20261207134402_check_states.up.sql"
	checkStatesCursorMigrationFile = "internal/store/migrations/20261207134403_check_states_seq.up.sql"
	checkStateSerialsVersion       = 20261207134404
)

// stateLogs is the stand-in Dispatch of the boot's catch-up (awaitingDispatch) holding one event
// log for each issue: EventsPage serves the whole of key's own log past after, as Dispatch's events
// route serves a log shorter than a page, saying the log holds no more; records each read as
// key>after; and answers a key of refused with that status, as Dispatch answers a refusal.
type stateLogs struct {
	awaitingDispatch
	logs    map[string][]json.RawMessage
	refused map[string]int
	reads   []string
}

func (d *stateLogs) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	d.reads = append(d.reads, fmt.Sprintf("%s>%d", key, after))
	if status, ok := d.refused[key]; ok {
		return dispatch.EventPage{}, &dispatch.Error{Status: status, Message: http.StatusText(status)}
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
		Claim: "test-claim", Summary: "tested", Commit: head, HandoffRecord: "test-" + key, HandoffVersion: 1, StatesSerial: new(serial)},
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

// heldStatesQuery reads each check and its state the store holds of the issue $1 at the head $2,
// by check; statesCursorQuery reads the issue $1's cursor of the boot's catch-up of check states,
// issues.check_states_seq.
const (
	heldStatesQuery   = `select check_id || '=' || state from check_states where issue = $1 and head = $2 order by check_id`
	statesCursorQuery = `select check_states_seq from issues where key = $1`
)

// heldStates is each check and its state the store holds of key at head, by check.
func heldStates(t *testing.T, pool *store.Pool, key, head string) []string {
	t.Helper()
	return textRows(t, pool, heldStatesQuery, key, head)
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
	if err := pool.QueryRow(context.Background(), statesCursorQuery, key).Scan(&cursor); err != nil {
		t.Fatalf("read the check states cursor of %s: %v", key, err)
	}
	return cursor
}

// statesOf is heldStates and statesCursor of key read on ctx, with the error either read met, for a
// reader off the test's goroutine, which may not end the test itself.
func statesOf(ctx context.Context, pool *store.Pool, key, head string) ([]string, int64, error) {
	rows, err := pool.Query(ctx, heldStatesQuery, key, head)
	if err != nil {
		return nil, 0, err
	}
	states, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, 0, err
	}
	var cursor int64
	err = pool.QueryRow(ctx, statesCursorQuery, key).Scan(&cursor)
	return states, cursor, err
}

// ACME-1 is in testing, and its tester completed at its head while the daemon ran, its test record
// naming serial 2. The daemon goes down, and Dispatch appends the state events of k1 and k2 at that
// head, both yes from the tester, to ACME-1's event log, which no consumer delivers. The test boots
// the daemon against the Dispatch stand-in that holds that log (liveDispatch), as the daemon's
// other boot tests do, and does not call the catch-up itself. At the boot, the daemon's catch-up of
// check states reads ACME-1's log after its cursor and applies both, so the move reaches its fence
// and ACME-1 goes to reviewing, and the cursor moves to the last sequence the read went through,
// past an event that is no state. ACME-2, in planning, gets its state events at the same boot, so
// its later testing move reaches its fence at once. ACME-3, done, is not read. Controls: with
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
	if got := board.issueLogReads("ACME-3"); len(got) != 0 {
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

// ACME-2's first two state events, k1 and then k2 yes from the tester at its head, came while the
// workflow did not record it: the daemon's live consumer applied each, and the workflow held it
// nowhere. The workflow then records ACME-2 in testing, the live consumer holds its third event,
// the head's set with no check, and its tester completes, its test record naming serial 3. The
// daemon holds serial 3 alone, so the move waits on its fence; since it holds no serial 1, the
// completion has the daemon read ACME-2's event log on from its cursor, 0, through the boot
// catch-up's own per-issue read, with no restart. That read applies serials 1 and 2, and the move
// decides once it holds every serial through 3, on both checks' states, which only those two
// events carry: ACME-2 goes to reviewing, its log read once and its cursor at the read's last
// sequence. ACME-1, which the boot read, holds serial 1 and completes naming serial 2, whose event
// Dispatch logged and the live consumer has not delivered yet: its move waits for that event, and
// the daemon reads ACME-1's log at its boot alone, until the event arrives and moves ACME-1 to
// reviewing. Control: a fence that counts from the lowest serial held passes at ACME-2's
// completion, where it holds no state of k1 or k2, so the move waits for those checks, reads
// nothing, and ACME-2 stays in testing.
func TestATestingMoveReadsTheStatesOfAnIssueTheWorkflowRecordedAfterThem(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "ACME")
	// The board lists the issues it holds: the boot lingers closed every recorded issue Dispatch's
	// listing does not name. It holds ACME-2 only from the moment the workflow records it, so the
	// boot's listing admits nothing of it.
	board.lists = true
	cfg := workflowConfigOn(t, workflowNATS(t), func(*testing.T, string) string { return board.url })
	cfg.Project, cfg.Projects = "ACME", map[string]config.Project{"ACME": {}}
	pool, _ := checkStatesRig(t, nil)
	cfg.PostgresDSN = pool.Config().ConnString()
	// admitted records key in testing, with the status testing shows on the record and on the
	// board, as an admitted root: its admission slot at index, its tree's open lifecycle, and its
	// pull request number open at head.
	admitted := func(key string, index, number int, head string) {
		t.Helper()
		issue := acmeIssue(key, phase.Testing, workflow.PhaseStatus(phase.Testing))
		issue.DispatchStatus = issue.Status
		board.show(key, issue.Status)
		seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			if err := records.PutIssue(ctx, tx, issue); err != nil {
				return err
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now().UTC()}); err != nil {
				return err
			}
			if err := openTreeTx(ctx, tx, "ACME", key); err != nil {
				return err
			}
			return openAt(ctx, tx, records, key, number, head)
		})
	}
	admitted("ACME-1", 0, 70, statesHeadOne)
	board.logEvents("ACME-1", passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2"))
	early := []json.RawMessage{passedAt(t, "ACME-2", 20, 1, statesHeadTwo, "k1", "k1", "k2"), passedAt(t, "ACME-2", 21, 2, statesHeadTwo, "k2", "k1", "k2")}
	board.logEvents("ACME-2", early...)

	var mu sync.Mutex
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.supervising = func(_ *supervisor, daemonApply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		mu.Lock()
		defer mu.Unlock()
		apply = daemonApply
	}
	startDaemon(t, cfg, o)
	mu.Lock()
	daemonApply := apply
	mu.Unlock()
	// applied applies fact through the daemon's own handlers, as its consumers and its API do.
	applied := func(source, id string, fact intake.Fact) {
		t.Helper()
		if result, err := daemonApply(t.Context(), source, id, fact); err != nil || result.Refusal != nil {
			t.Fatalf("apply %s through the daemon: %+v, %v", id, result.Refusal, err)
		}
	}
	// live applies event, a state event of key's log, as the daemon's live consumer applies it.
	live := func(key string, event json.RawMessage) {
		t.Helper()
		fact, _, err := intake.DecodeDispatchEvent("ACME", key, event)
		if err != nil {
			t.Fatalf("decode the live state event of %s: %v", key, err)
		}
		var header struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(event, &header); err != nil {
			t.Fatalf("read the id of the live state event of %s: %v", key, err)
		}
		applied("dispatch", fmt.Sprintf("dispatch-%d", header.ID), fact)
	}
	// completes is the tester's completion of key's testing at head, its test record naming
	// serial, as the daemon's API applies it.
	completes := func(key, head string, serial int64) {
		t.Helper()
		applied("api", "test-complete:"+key, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester, Claim: "test-claim",
			Summary: "tested", Commit: head, HandoffRecord: "test-" + key, HandoffVersion: 1, StatesSerial: new(serial)})
	}

	for _, event := range early {
		live("ACME-2", event)
	}
	if got := heldSerials(t, pool, "ACME-2"); len(got) != 0 {
		t.Fatalf("ACME-2 holds the serials %v before the workflow records it, want none: the case's own premise", got)
	}
	admitted("ACME-2", 1, 71, statesHeadTwo)
	setOnly := stateEventAt(t, "ACME-2", 22, statesHeadTwo, intake.DispatchCheckState{Checks: []string{"k1", "k2"}, Serial: 3})
	board.logEvents("ACME-2", setOnly)
	live("ACME-2", setOnly)
	if got, want := heldSerials(t, pool, "ACME-2"), []string{"3"}; !slices.Equal(got, want) {
		t.Fatalf("ACME-2 holds the serials %v once the workflow records it, want %v: the case's own premise", got, want)
	}
	unsent := passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k2", "k1", "k2")
	board.logEvents("ACME-1", unsent)
	completes("ACME-1", statesHeadOne, 2)
	completes("ACME-2", statesHeadTwo, 3)

	moved := testwait.Until(t, "ACME-2 to leave testing", func() (phase.Phase, bool) {
		at := readIssue(t, pool, "ACME-2").Phase
		return at, at != phase.Testing
	})
	if moved != phase.Reviewing {
		t.Fatalf("ACME-2 stands in %s after the read of its log, want reviewing: k1 and k2 read yes at its head", moved)
	}
	if got, want := heldSerials(t, pool, "ACME-2"), []string{"1", "2", "3"}; !slices.Equal(got, want) {
		t.Fatalf("the serials ACME-2 holds once its move decided = %v, want %v", got, want)
	}
	if got, want := heldStates(t, pool, "ACME-2", statesHeadTwo), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states ACME-2 holds once its move decided = %v, want %v: those its first two events carry", got, want)
	}
	if got, want := board.issueLogReads("ACME-2"), []string{"ACME-2>0"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-2's log = %v, want %v: once, from its cursor", got, want)
	}
	testwait.Eventually(t, "ACME-2's cursor at 22, the last sequence of its log", func() bool { return statesCursor(t, pool, "ACME-2") == 22 })

	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing {
		t.Fatalf("ACME-1 stands in %s before its serial 2 arrives, want testing: its move waits for that event", got)
	}
	if got, want := board.issueLogReads("ACME-1"), []string{"ACME-1>0"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v: its boot's alone, since it holds serial 1", got, want)
	}
	live("ACME-1", unsent)
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Reviewing {
		t.Fatalf("ACME-1 stands in %s after its serial 2 arrived, want reviewing", got)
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
// the cursor stops just below it, so the next boot reads it again and holds its state then.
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

// heldApplication is a handler of the boot's catch-up of check states that lets the first per
// applications of each attempt through and holds the next one until that attempt's deadline
// passes, as a page whose applications take longer than its deadline: readWithRetries gives each
// attempt a deadline of its own, which tells the attempts apart. It holds in its read before the
// fact's transaction (intake.Reader), which ApplyFact makes for an event it applied before too,
// as it opens a transaction for it, so a retry that applied the page's events again from its start
// would be held at the same event. At each hold it reads the states issue holds at head and its
// durable cursor (seen).
type heldApplication struct {
	pool        *store.Pool
	issue, head string
	per         int

	deadline time.Time
	applied  int
	seen     []stallSeen
}

func (h *heldApplication) ReadFact(ctx context.Context, _ store.TxPool, _ intake.Fact) context.Context {
	if deadline, _ := ctx.Deadline(); !deadline.Equal(h.deadline) {
		h.deadline, h.applied = deadline, 0
	}
	if h.applied++; h.applied <= h.per {
		return ctx
	}
	var seen stallSeen
	seen.states, seen.cursor, seen.err = statesOf(context.Background(), h.pool, h.issue, h.head)
	h.seen = append(h.seen, seen)
	<-ctx.Done()
	return ctx
}

func (*heldApplication) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

// A page whose applications take longer than its deadline is still read to its end. ACME-1's log
// is one page of four state events, k1 to k4 at 10 to 13, and each attempt of its read applies two
// of them and holds the third until the attempt's deadline passes (heldApplication). The boot runs
// the catch-up again after an attempt that ran out of time, as its readiness retry does, and the
// retry reads on after the last event the attempt applied: at the hold ACME-1 holds k1 and k2 with
// its durable cursor at 11, since each state event's transaction raises the cursor; the second
// attempt reads the log after 11, applies k3 and k4, and ends with the cursor at 13. Controls: with
// progress moved only after a whole page, each retry reads the page from 0 again, lets k1 and k2
// through again and is held at k3 again, and the test fails at its bound on attempts; with the
// cursor raised only after a page, the hold finds it at 0.
func TestTheCheckStatesCatchUpReadsOnFromTheLastEventAnAttemptApplied(t *testing.T) {
	t.Parallel()
	checks := []string{"k1", "k2", "k3", "k4"}
	log := make([]json.RawMessage, 0, len(checks))
	for i, check := range checks {
		log = append(log, passedAt(t, "ACME-1", int64(10+i), int64(1+i), statesHeadOne, check, checks...))
	}
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": log}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutIssue(ctx, tx, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
	})
	held := &heldApplication{pool: pool, issue: "ACME-1", head: statesHeadOne, per: 2}
	w.handlers = append([]intake.Handler{held}, w.handlers...)
	// The deadline of each attempt is the hold's only wait: the two applications let through and
	// the page's read end well inside it, also under a loaded suite.
	w.catchUpRootTimeout = 3 * time.Second

	for attempt := 1; ; attempt++ {
		err := w.catchUpCheckStates(context.Background())
		if err == nil {
			break
		}
		var transient *dispatch.TransientError
		if !errors.As(err, &transient) {
			t.Fatalf("attempt %d of the catch-up = %v, want an error the boot's readiness runs the catch-up again after (dispatch.TransientError)", attempt, err)
		}
		if attempt == stallBound {
			t.Fatalf("the catch-up ran out of time on %d attempts, its bound on attempts: it read ACME-1's log %v, each retry from the start of the page",
				attempt, client.readsOf("ACME-1"))
		}
	}
	if len(held.seen) != 1 {
		t.Fatalf("the catch-up was held %d times, want once: %+v", len(held.seen), held.seen)
	}
	if seen := held.seen[0]; seen.err != nil || !slices.Equal(seen.states, []string{"k1=yes", "k2=yes"}) || seen.cursor != 11 {
		t.Fatalf("at the hold ACME-1 holds %v at cursor %d (%v), want [k1=yes k2=yes] at 11: each applied event raises the cursor", seen.states, seen.cursor, seen.err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, "ACME-1") != 13 {
		t.Fatalf("after the catch-up ACME-1 holds %v at cursor %d, want %v at 13", got, statesCursor(t, pool, "ACME-1"), want)
	}
	if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>11"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v: the retry reads on after the last event it applied", got, want)
	}
}

// The page cursor an attempt lost is written by its retry. ACME-1's log is one page: k1 at 10, k2
// at 11 and a comment at 12. The first attempt applies k1 and k2, whose transactions raise the
// cursor to 11, passes over the comment, and its write of the page's last sequence, 12, is held
// once past the attempt's deadline (a trigger sleeps on it). The retry reads the log after 12, an
// empty page, and still writes 12, since the store holds 11. Control: with the page cursor written
// only above how far the boot read before the page, the retry writes nothing and the cursor stays
// at 11.
func TestTheCheckStatesCatchUpWritesThePageCursorAnAttemptLost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2"),
		passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k2", "k1", "k2"),
		issueEvent("ACME-1", 12, "comment.created", alice, map[string]any{"id": "comment-12"}),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutIssue(ctx, tx, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
	})
	for _, statement := range []string{
		`create sequence slow_cursor_once`,
		`create function slow_cursor() returns trigger language plpgsql as $$
			begin if nextval('slow_cursor_once') = 1 then perform pg_sleep(6); end if; return new; end $$`,
		`create trigger slow_cursor before update of check_states_seq on issues for each row
			when (new.check_states_seq = 12) execute function slow_cursor()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("have the store hold the write of cursor 12 once: %s: %v", statement, err)
		}
	}
	// The deadline of each attempt is shorter than the held write and longer than the rest of the
	// page, also under a loaded suite.
	w.catchUpRootTimeout = 3 * time.Second

	var failed []string
	for attempt := 1; ; attempt++ {
		err := w.catchUpCheckStates(ctx)
		if err == nil {
			break
		}
		failed = append(failed, err.Error())
		var transient *dispatch.TransientError
		if !errors.As(err, &transient) || attempt == stallBound {
			t.Fatalf("attempt %d of the catch-up = %v; the attempts' errors %q", attempt, err, failed)
		}
	}
	if len(failed) != 1 {
		t.Fatalf("the catch-up met %d failed attempts, want 1, at the held write of cursor 12: %q; the reads %v", len(failed), failed, client.readsOf("ACME-1"))
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("ACME-1 holds %v, want %v", got, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 12 {
		t.Fatalf("ACME-1's durable cursor after the catch-up = %d, want 12, the page's last sequence; the reads %v", got, client.readsOf("ACME-1"))
	}
	if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>12"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v: the retry reads on after the comment", got, want)
	}
}

// The layout of the page rows' log of ACME-1 (pagedStatesLog): statesPage is how many events of an
// issue's log the daemon's Dispatch client asks for a page (dispatch's eventPageLimit), and it reads
// a page that many long as one the log may go on past (dispatch.EventPage's More); the log's first
// event is at statesLogFirst, so its first page ends at pageOneEnd. stallBound is how many times
// the rows' stand-in holds the read of the page after it (stallingLog): the rows' bound on the
// attempts of the boot's catch-up.
const (
	statesPage     = 200
	statesLogFirst = 10
	pageOneEnd     = statesLogFirst + statesPage - 1
	stallBound     = 3
)

// pagedStatesLog is ACME-1's event log of the page rows, two full pages of statesPage events from
// statesLogFirst and a third of one: a state event at statesHeadOne for each of k1 to k5 at
// serials 1 to 5, each naming the five as the head's set, k1 and k2 opening the first page, at 10
// and 11, k3 and k4 the second, at 210 and 211, and k5 alone on the third, at 410. The rest of
// each full page is comments, which the catch-up passes over before it decodes an event. k1 is
// the log's first event, so a read from the cursor just below it, 9, serves the same first page as
// a read from 0.
func pagedStatesLog(t *testing.T) []json.RawMessage {
	t.Helper()
	checks := []string{"k1", "k2", "k3", "k4", "k5"}
	log := make([]json.RawMessage, 0, 2*statesPage+1)
	for seq := int64(statesLogFirst); seq <= statesLogFirst+2*statesPage; seq++ {
		page, at := (seq-statesLogFirst)/statesPage, (seq-statesLogFirst)%statesPage
		if at < 2 {
			log = append(log, passedAt(t, "ACME-1", seq, 2*page+at+1, statesHeadOne, checks[2*page+at], checks...))
			continue
		}
		log = append(log, issueEvent("ACME-1", seq, "comment.created", alice, map[string]any{"id": fmt.Sprintf("comment-%d", seq)}))
	}
	return log
}

// stallSeen is what the daemon held at one hold of ACME-1's page two (stallingLog): the reads of
// ACME-1's log up to that one, the states ACME-1 held at statesHeadOne and its durable cursor, and
// how many pulls of each durable consumer of the notification stream waited at JetStream, which a
// consumer the daemon's intake runs keeps above none and one it opened and does not run yet keeps
// at none (intake.Consumers.Run). err is the read of them that failed.
type stallSeen struct {
	reads  []string
	states []string
	cursor int64
	pulls  map[string]int
	err    error
}

// stallingLog is the page rows' stand-in for Dispatch. board, the stand-in the boot tests read,
// answers every call, ACME-1's log among them (pagedStatesLog, a page of the asked limit at a time);
// in front of it, the read of ACME-1's log after pageOneEnd is held until the read's own deadline
// passes, as a page Dispatch does not serve in time, whenever the read just before it served the
// first page. So a retry that reads on after the page it kept is served at once, and one that
// reads the first page again is held again. It holds no more than stallBound reads, and none once
// disarmed, so a boot that would retry for ever still ends. At each hold it reads what the daemon
// holds (seen) before it waits, and it records every read of ACME-1's log as ACME-1>after.
type stallingLog struct {
	t     *testing.T
	board *liveDispatch
	seen  func(ctx context.Context, reads []string) stallSeen

	mu     sync.Mutex
	armed  bool
	repeat bool // Hold successive page-two reads too, to exercise other queued issues.
	// pageOne is whether the read before served the first page.
	pageOne bool
	reads   []string
	stalls  []stallSeen
}

func (s *stallingLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	after, err := strconv.ParseInt(query.Get("after"), 10, 64)
	if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues/ACME-1/events" || err != nil {
		s.board.ServeHTTP(w, r)
		return
	}
	if limit := query.Get("limit"); limit != strconv.Itoa(statesPage) {
		s.t.Errorf("the daemon reads ACME-1's log with limit %q, and the page rows lay it out in pages of %d", limit, statesPage)
	}
	s.mu.Lock()
	s.reads = append(s.reads, fmt.Sprintf("ACME-1>%d", after))
	holds := s.armed && (s.pageOne || s.repeat) && after == pageOneEnd && len(s.stalls) < stallBound
	s.pageOne = !holds && after < statesLogFirst
	reads := slices.Clone(s.reads)
	s.mu.Unlock()
	if !holds {
		s.board.ServeHTTP(w, r)
		return
	}
	seen := s.seen(s.t.Context(), reads)
	s.mu.Lock()
	s.stalls = append(s.stalls, seen)
	s.mu.Unlock()
	select {
	case <-r.Context().Done():
	case <-s.t.Context().Done():
	}
}

// held is what the daemon held at each hold the stand-in made, and every read of ACME-1's log it
// was asked, in order.
func (s *stallingLog) held() ([]stallSeen, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stalls), slices.Clone(s.reads)
}

// disarm has the stand-in serve every later read at once, as a Dispatch that answers in time.
func (s *stallingLog) disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = false
}

// pullsWaiting is how many pulls of each durable consumer of the notification stream wait at
// JetStream, by the consumer's name.
func pullsWaiting(ctx context.Context, js jetstream.JetStream) (map[string]int, error) {
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		return nil, err
	}
	pulls := map[string]int{}
	listed := stream.ListConsumers(ctx)
	for info := range listed.Info() {
		pulls[info.Name] = info.NumWaiting
	}
	return pulls, listed.Err()
}

// stalledPagesRig is a page row's daemon of project ACME, which the row boots (boot), over a store
// of its own, the NATS server js reads, and the stand-in log in front of the board the boot tests
// read (liveDispatch), whose log of ACME-1 is pagedStatesLog. ACME-1 stands in testing, on the
// record and on the board alike, with its admission slot and its tree's open lifecycle, as
// TestTheBootCatchUpTakesTheStateEventsTheDaemonMissed stands its issues, so the boot's listing
// moves it nowhere and releases nothing.
type stalledPagesRig struct {
	t    *testing.T
	pool *store.Pool
	cfg  config.Config
	js   jetstream.JetStream
	log  *stallingLog
}

// newStatesPagesRig leaves the workflow empty, so a runtime replay can recover events the live
// consumer took before the workflow recorded the issue.
func newStatesPagesRig(t *testing.T) *stalledPagesRig {
	t.Helper()
	board := newLiveDispatch(t, "ACME")
	// The board lists the issues it holds: the boot lingers closed every recorded issue Dispatch's
	// listing does not name.
	board.lists = true
	board.logEvents("ACME-1", pagedStatesLog(t)...)
	r := &stalledPagesRig{t: t, pool: isolatedOutboxPool(t)}
	natsURL := workflowNATS(t)
	r.js = workflowJetStream(t, natsURL)
	r.log = &stallingLog{t: t, board: board, seen: r.seenAt, armed: true}
	server := httptest.NewServer(r.log)
	t.Cleanup(server.Close)
	r.cfg = workflowConfigOn(t, natsURL, func(*testing.T, string) string { return server.URL })
	r.cfg.Project, r.cfg.Projects = "ACME", map[string]config.Project{"ACME": {}}
	r.cfg.PostgresDSN = r.pool.Config().ConnString()
	return r
}

func newStalledPagesRig(t *testing.T) *stalledPagesRig {
	t.Helper()
	r := newStatesPagesRig(t)
	issue := acmeIssue("ACME-1", phase.Testing, workflow.PhaseStatus(phase.Testing))
	issue.DispatchStatus = issue.Status
	r.log.board.show(issue.Key, issue.Status)
	seedCatchUp(t, r.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutIssue(ctx, tx, issue); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "ACME", issue.Key)
	})
	return r
}

// boot boots the rig's daemon, as the boot test above boots its own, and returns once it serves,
// its boot ended. Each page the catch-up reads has a deadline of 3 s (catchUpRootTimeout): the held
// page's only wait, which each other page, two facts applied and comments passed over, ends well
// inside, also under a loaded suite.
func (r *stalledPagesRig) boot() *daemon {
	r.t.Helper()
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.catchUpRootTimeout = 3 * time.Second
	return startDaemon(r.t, r.cfg, o)
}

// seenAt is what the daemon holds now, read off the test's goroutine (stallSeen).
func (r *stalledPagesRig) seenAt(ctx context.Context, reads []string) stallSeen {
	seen := stallSeen{reads: reads}
	if seen.states, seen.cursor, seen.err = statesOf(ctx, r.pool, "ACME-1", statesHeadOne); seen.err == nil {
		seen.pulls, seen.err = pullsWaiting(ctx, r.js)
	}
	return seen
}

// failState has the store refuse every write of check's state, as a database that refuses a
// fact's transaction does, so each application of check's state event fails, until lift.
func (r *stalledPagesRig) failState(check string) (lift func()) {
	r.t.Helper()
	for _, statement := range []string{
		`create function refuse_check_state() returns trigger language plpgsql as $$
			begin raise exception 'the store refuses the state of %', new.check_id; end $$`,
		`create trigger refuse_check_state before insert or update on check_states for each row
			when (new.check_id = '` + check + `') execute function refuse_check_state()`,
	} {
		if _, err := r.pool.Exec(context.Background(), statement); err != nil {
			r.t.Fatalf("have the store refuse the state of %s: %v", check, err)
		}
	}
	return func() {
		r.t.Helper()
		if _, err := r.pool.Exec(context.Background(), `drop trigger refuse_check_state on check_states`); err != nil {
			r.t.Fatalf("have the store take the state of %s again: %v", check, err)
		}
	}
}

// stalledOnce is what the daemon held at the one hold of ACME-1's page two its boot met. It fails
// the test where the boot met no hold; where it met stallBound of them, the bound on attempts, each
// retry having read the log from the first page again, so that the boot would have run its catch-up
// again for ever; where it met more than one and fewer than that; and where a durable consumer had
// a pull waiting at the hold, since the daemon's consumers start only after its catch-up ends.
func (r *stalledPagesRig) stalledOnce() stallSeen {
	r.t.Helper()
	stalls, reads := r.log.held()
	for i, seen := range stalls {
		if seen.err != nil {
			r.t.Fatalf("read what the daemon held at hold %d of ACME-1's page two: %v", i+1, seen.err)
		}
	}
	switch last := len(stalls) - 1; {
	case len(stalls) == 0:
		r.t.Fatalf("the boot's catch-up never met the deadline of ACME-1's page two: it read ACME-1's log %v", reads)
	case len(stalls) >= stallBound:
		r.t.Fatalf("the boot's catch-up met the deadline of ACME-1's page two on %d attempts, its bound on attempts: each retry read the log from page one again, and at the last hold ACME-1 held %v at cursor %d, the events after page one never applied; the reads %v",
			len(stalls), stalls[last].states, stalls[last].cursor, stalls[last].reads)
	case len(stalls) > 1:
		r.t.Fatalf("the boot's catch-up met the deadline of ACME-1's page two on %d attempts, want 1: the reads %v", len(stalls), reads)
	}
	for consumer, pulls := range stalls[0].pulls {
		if pulls > 0 {
			r.t.Fatalf("at the hold of ACME-1's page two %d pulls of %s waited (pulls waiting %v): the daemon's consumers started before its catch-up of check states ended",
				pulls, consumer, stalls[0].pulls)
		}
	}
	return stalls[0]
}

// consumersStarted waits until a pull of each of ACME's three durable consumers waits at JetStream,
// as one does once the daemon's intake runs them, after its boot (intake.Consumers.Run).
func (r *stalledPagesRig) consumersStarted() {
	r.t.Helper()
	testwait.Eventually(r.t, "a pull of each of ACME's durable consumers waiting once the boot ended", func() bool {
		pulls, err := pullsWaiting(r.t.Context(), r.js)
		return err == nil && pulls["legion-go-ACME-dispatch"] > 0 && pulls["legion-go-ACME-github"] > 0 && pulls["legion-go-ACME-wake"] > 0
	})
}

// One tester completion recovers states lost before the workflow recorded its issue, even when
// page one holds serial 1 and page two times out. Retries read after the kept page, not after a
// cursor held below an unknown word or a failed application. Repeated timeouts must let another
// queued issue move, and a finished traversal must not retry an unsupported word.
func TestATestingMoveResumesAnInterruptedStatesRead(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"page-two-deadline", "unknown-word", "application-floor"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStatesPagesRig(t)
			events := pagedStatesLog(t)
			if name == "unknown-word" {
				events[1] = stateEventAt(t, "ACME-1", 11, statesHeadOne, intake.DispatchCheckState{Check: "k2", State: "pending",
					Checks: []string{"k1", "k2", "k3", "k4", "k5"}, Serial: 2})
				r.log.board.mu.Lock()
				r.log.board.logs["ACME-1"][1] = events[1]
				r.log.board.mu.Unlock()
			}
			if name == "application-floor" {
				r.failState("k2")
			}
			r.log.repeat = name == "page-two-deadline"
			var mu sync.Mutex
			var peerAt []phase.Phase
			r.log.seen = func(ctx context.Context, reads []string) stallSeen {
				seen := r.seenAt(ctx, reads)
				var at phase.Phase
				err := r.pool.QueryRow(ctx, `select phase from issues where key = 'ACME-2'`).Scan(&at)
				seen.err = errors.Join(seen.err, err)
				mu.Lock()
				peerAt = append(peerAt, at)
				mu.Unlock()
				return seen
			}
			var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.workflowTokens = &workflowTokenRecorder{}
			o.catchUpRootTimeout = 3 * time.Second
			// The replay and phase moves run normally; worker starts stay pending so this
			// state-recovery test provisions no GitHub working copy.
			o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindSupervise }
			o.supervising = func(_ *supervisor, daemonApply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
				mu.Lock()
				apply = daemonApply
				mu.Unlock()
			}
			logs := &syncBuffer{}
			d := startDaemonLogging(t, r.cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
			r.consumersStarted()
			if _, reads := r.log.held(); len(reads) != 0 {
				t.Fatalf("the boot read an issue the workflow does not record: %v", reads)
			}
			mu.Lock()
			daemonApply := apply
			mu.Unlock()
			applied := func(source, id string, fact intake.Fact) {
				t.Helper()
				if result, err := daemonApply(t.Context(), source, id, fact); err != nil || result.Refusal != nil {
					t.Fatalf("apply %s through the daemon: %+v, %v", id, result.Refusal, err)
				}
			}
			for _, index := range []int{0, statesPage, statesPage + 1, 2 * statesPage} {
				fact, _, err := intake.DecodeDispatchEvent("ACME", "ACME-1", events[index])
				if err != nil {
					t.Fatalf("decode a pre-recorded event: %v", err)
				}
				applied("dispatch", fmt.Sprintf("lost-state-%d", index), fact)
			}
			if got := heldSerials(t, r.pool, "ACME-1"); len(got) != 0 {
				t.Fatalf("the unrecorded issue holds serials %v, want none", got)
			}
			for index, key := range []string{"ACME-1", "ACME-2"} {
				issue := acmeIssue(key, phase.Testing, workflow.PhaseStatus(phase.Testing))
				issue.DispatchStatus = issue.Status
				r.log.board.show(key, issue.Status)
				seedCatchUp(t, r.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					if err := records.PutIssue(ctx, tx, issue); err != nil {
						return err
					}
					if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now().UTC()}); err != nil {
						return err
					}
					if err := openTreeTx(ctx, tx, "ACME", key); err != nil {
						return err
					}
					return openAt(ctx, tx, records, key, 80+index, statesHeadOne)
				})
			}
			r.log.board.logEvents("ACME-2", passedAt(t, "ACME-2", 500, 1, statesHeadOne, "k1", "k1"))
			completes := func(key string, serial int64) {
				t.Helper()
				applied("api", "test-complete:"+key, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester,
					Claim: "test-claim", Summary: "tested", Commit: statesHeadOne, HandoffRecord: "test-" + key,
					HandoffVersion: 1, StatesSerial: new(serial)})
			}
			completes("ACME-1", 5)
			testwait.Eventually(t, "page two to hold after page one applied serial 1", func() bool {
				stalls, _ := r.log.held()
				return len(stalls) > 0
			})
			stalls, _ := r.log.held()
			wantFirst, wantCursor := []string{"k1=yes", "k2=yes"}, int64(pageOneEnd)
			if name != "page-two-deadline" {
				wantFirst, wantCursor = []string{"k1=yes"}, 10
			}
			if seen := stalls[0]; seen.err != nil || !slices.Equal(seen.states, wantFirst) || seen.cursor != wantCursor {
				t.Fatalf("at page two's hold: states %v cursor %d error %v, want %v at %d", seen.states, seen.cursor, seen.err, wantFirst, wantCursor)
			}
			if got := heldSerials(t, r.pool, "ACME-1"); !slices.Contains(got, "1") {
				t.Fatalf("page one held no serial 1: %v", got)
			}
			t.Logf("page one applied serial 1: states %v, cursor %d; page two held until its deadline", stalls[0].states, stalls[0].cursor)
			completes("ACME-2", 1)
			testwait.Eventually(t, "the other queued issue to reach reviewing", func() bool {
				return readIssue(t, r.pool, "ACME-2").Phase == phase.Reviewing
			})
			testwait.Eventually(t, "automatic replay to apply page three without another completion", func() bool {
				return slices.Contains(heldSerials(t, r.pool, "ACME-1"), "5")
			})
			testwait.Eventually(t, "the runtime read to finish", func() bool {
				return strings.Contains(logs.String(), `"msg":"read the check states of an issue whose testing move waits","issue":"ACME-1"`)
			})
			var retryLine string
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, "retained for retry") && strings.Contains(line, `"issue":"ACME-1"`) && strings.Contains(line, "context deadline exceeded") {
					retryLine = line
					break
				}
			}
			if retryLine == "" {
				t.Fatal("the interrupted read logged no retained retry naming ACME-1 and its page deadline")
			}
			t.Log(retryLine)
			wantStates, wantSerials, wantPhase := []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes", "k5=yes"}, []string{"1", "2", "3", "4", "5"}, phase.Reviewing
			wantReads := []string{"ACME-1>0", "ACME-1>209", "ACME-1>209", "ACME-1>409"}
			if name == "page-two-deadline" {
				wantCursor = 410
				wantReads = []string{"ACME-1>0", "ACME-1>209", "ACME-1>209", "ACME-1>209", "ACME-1>209", "ACME-1>409"}
				mu.Lock()
				phases := slices.Clone(peerAt)
				mu.Unlock()
				if len(phases) != stallBound || phases[stallBound-1] != phase.Reviewing {
					t.Fatalf("the other issue's phases at successive page-two timeouts = %v, want reviewing while ACME-1 still fails", phases)
				}
			} else {
				wantStates, wantSerials, wantPhase = []string{"k1=yes", "k3=yes", "k4=yes", "k5=yes"}, []string{"1", "3", "4", "5"}, phase.Testing
			}
			if got := heldStates(t, r.pool, "ACME-1", statesHeadOne); !slices.Equal(got, wantStates) {
				t.Fatalf("the recovered states = %v, want %v", got, wantStates)
			}
			if got := heldSerials(t, r.pool, "ACME-1"); !slices.Equal(got, wantSerials) {
				t.Fatalf("the recovered serials = %v, want %v", got, wantSerials)
			}
			if got := statesCursor(t, r.pool, "ACME-1"); got != wantCursor {
				t.Fatalf("the recovered cursor = %d, want %d", got, wantCursor)
			}
			if got := readIssue(t, r.pool, "ACME-1").Phase; got != wantPhase {
				t.Fatalf("the recovered issue stands in %s, want %s", got, wantPhase)
			}
			// A completed traversal with an incomplete fence is not unfinished work. Observe two
			// retry delays, then stop the daemon and read its final request log.
			if name == "unknown-word" {
				testwait.Receive(t, "two retry delays without an unsupported-word loop", time.After(2*catchUpRetryDelay))
			}
			d.stop()
			if _, got := r.log.held(); !slices.Equal(got, wantReads) {
				t.Fatalf("the runtime reads = %v, want %v: resume after page one, not the safe cursor", got, wantReads)
			}
			t.Logf("automatic retry reads %v; final states %v, serials %v, cursor %d, phase %s; one completion per issue", wantReads, wantStates, wantSerials, wantCursor, wantPhase)
		})
	}
}

// The boot's catch-up of check states resumes a log page by page. Each row boots the daemon
// (stalledPagesRig) against a Dispatch stand-in that serves ACME-1's log statesPage events a page
// and holds the read of its second page, after 209, until that read's deadline passes (the bound of
// each page's attempt, catchUpRootTimeout) whenever the read just before it served the first page
// (stallingLog): the attempt fails as one the boot's readiness retry runs again, and the retry, the
// same boot's catch-up run again, reads on after 209, past the first page, is served, and the boot
// ends after its second attempt. A retry that read the first page again would be held again, and
// the boot would retry for ever: the stand-in holds the page at most stallBound times, the rows'
// bound on attempts, and the row fails there. At the hold no durable consumer of the daemon has a
// pull waiting, and once the boot has ended each has: the consumers start only after the catch-up
// ends.
func TestTheCheckStatesCatchUpResumesPageByPage(t *testing.T) {
	t.Parallel()

	// A page that does not answer within its deadline fails the boot's attempt, but keeps what the
	// pages before it applied: at the hold ACME-1 holds the first page's states with its cursor at
	// 209, that page's last sequence. The retry reads on after 209, not from the start, applies
	// every later event, and the boot ends. Control: with the whole log read under one deadline and
	// the cursor raised only once all of it is read, each retry starts again
	// from the same cursor, is held at page two again and applies no later event, and the row fails
	// at its bound on attempts.
	t.Run("page-two-deadline", func(t *testing.T) {
		t.Parallel()
		r := newStalledPagesRig(t)
		r.boot()

		stall := r.stalledOnce()
		if want := []string{"k1=yes", "k2=yes"}; !slices.Equal(stall.states, want) || stall.cursor != pageOneEnd {
			t.Fatalf("at the hold of page two ACME-1 holds %v at cursor %d, want %v at %d: the first page kept", stall.states, stall.cursor, want, pageOneEnd)
		}
		if got, want := heldStates(t, r.pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, r.pool, "ACME-1") != 410 {
			t.Fatalf("after the boot ACME-1 holds %v at cursor %d, want %v at 410", got, statesCursor(t, r.pool, "ACME-1"), want)
		}
		if _, got := r.log.held(); !slices.Equal(got, []string{"ACME-1>0", "ACME-1>209", "ACME-1>209", "ACME-1>409"}) {
			t.Fatalf("the boot read ACME-1's log %v, want [ACME-1>0 ACME-1>209 ACME-1>209 ACME-1>409]: the retry reads on after the page it kept", got)
		}
		r.consumersStarted()
	})

	// A failed event and a missed deadline in one log. The store refuses the state of k1, the log's
	// first event, at 10 (failState), and the read of the second page is held once until its deadline
	// passes. At the hold the durable cursor is 9, just below the failed event, though the first page
	// applied through 209. The retry reads on after 209, from how far the boot read the log, not from
	// the cursor, applies every later event, and leaves the cursor at 9, so the next boot, with the
	// store taking k1's state again, reads the failed event again and holds its state. Controls: with
	// the durable cursor let past a failed application, the hold finds it above the failed event, and
	// the row fails there; with how far the boot read reset on each retry, each retry reads the first
	// page again from the cursor and is held again, the events after page one are never applied, and
	// the row fails at its bound on attempts.
	t.Run("floor", func(t *testing.T) {
		t.Parallel()
		r := newStalledPagesRig(t)
		lift := r.failState("k1")
		d := r.boot()

		stall := r.stalledOnce()
		if want := []string{"k2=yes"}; !slices.Equal(stall.states, want) {
			t.Fatalf("at the hold of page two ACME-1 holds %v, want %v: the first page applied around its failed event", stall.states, want)
		}
		if stall.cursor != 9 {
			t.Fatalf("ACME-1's durable cursor at the hold of page two = %d, want 9, just below the failed event at 10, never above it", stall.cursor)
		}
		if got, want := heldStates(t, r.pool, "ACME-1", statesHeadOne), []string{"k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, r.pool, "ACME-1") != 9 {
			t.Fatalf("after the boot ACME-1 holds %v at cursor %d, want %v at 9: the cursor stays below the failed event", got, statesCursor(t, r.pool, "ACME-1"), want)
		}
		_, reads := r.log.held()
		if want := []string{"ACME-1>0", "ACME-1>209", "ACME-1>209", "ACME-1>409"}; !slices.Equal(reads, want) {
			t.Fatalf("the boot read ACME-1's log %v, want %v: the retry reads on after the page it applied, not after the cursor", reads, want)
		}
		r.consumersStarted()

		d.stop()
		lift()
		r.log.disarm()
		rebindHeldPorts(t, &r.cfg)
		r.boot()
		if got, want := heldStates(t, r.pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, r.pool, "ACME-1") != 410 {
			t.Fatalf("after the next boot ACME-1 holds %v at cursor %d, want %v at 410", got, statesCursor(t, r.pool, "ACME-1"), want)
		}
		if _, got := r.log.held(); !slices.Equal(got[len(reads):], []string{"ACME-1>9", "ACME-1>209", "ACME-1>409"}) {
			t.Fatalf("the next boot read ACME-1's log %v, want [ACME-1>9 ACME-1>209 ACME-1>409]: it reads the failed event again", got[len(reads):])
		}
	})

	// A state word this release does not know on the first page, and a missed deadline on the second.
	// ACME-1's state event at 11, the second of the first page, names k2 at serial 2 in a state word
	// this release does not know (intake.ErrUnknownCheckStateWord); the read of the second page,
	// after 209, is held once until its deadline passes. At the hold ACME-1 holds k1's state and its
	// durable cursor is 10, just below the unknown word, though the first page was read through 209.
	// The retry reads on after 209, from how far the boot read the log, not from the cursor, and
	// applies every later event, k3 to k5; the cursor stays at 10 and serial 2 is held nowhere, so
	// the next boot reads the log again from just below the unknown word. Controls: with the unknown
	// word passed over for good, the hold finds the cursor at 209; with its hold kept for its own page
	// alone, the retry's pages raise the cursor to 410; with how far the boot read each issue not kept
	// across the retry, the retry reads the log after 10, the cursor.
	t.Run("unknown-word", func(t *testing.T) {
		t.Parallel()
		r := newStalledPagesRig(t)
		unknown := stateEventAt(t, "ACME-1", 11, statesHeadOne, intake.DispatchCheckState{Check: "k2", State: "pending",
			Checks: []string{"k1", "k2", "k3", "k4", "k5"}, Serial: 2})
		if _, _, err := intake.DecodeDispatchEvent("ACME", "ACME-1", unknown); !errors.Is(err, intake.ErrUnknownCheckStateWord) {
			t.Fatalf("the event of an unknown state word decoded with %v, want intake.ErrUnknownCheckStateWord: the case's own premise", err)
		}
		r.log.board.mu.Lock()
		r.log.board.logs["ACME-1"][1] = unknown
		r.log.board.mu.Unlock()
		r.boot()

		stall := r.stalledOnce()
		if want := []string{"k1=yes"}; !slices.Equal(stall.states, want) || stall.cursor != 10 {
			t.Fatalf("at the hold of page two ACME-1 holds %v at cursor %d, want %v at 10, just below the unknown state word", stall.states, stall.cursor, want)
		}
		if got, want := heldStates(t, r.pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) {
			t.Fatalf("the states after the boot = %v, want %v: every event after the unknown state word applied", got, want)
		}
		if got := statesCursor(t, r.pool, "ACME-1"); got != 10 {
			t.Fatalf("the cursor after the boot = %d, want 10, just below the unknown state word at 11", got)
		}
		if got, want := heldSerials(t, r.pool, "ACME-1"), []string{"1", "3", "4", "5"}; !slices.Equal(got, want) {
			t.Fatalf("the serials after the boot = %v, want %v: the unknown state word's serial held nowhere", got, want)
		}
		if _, got := r.log.held(); !slices.Equal(got, []string{"ACME-1>0", "ACME-1>209", "ACME-1>209", "ACME-1>409"}) {
			t.Fatalf("the boot read ACME-1's log %v, want [ACME-1>0 ACME-1>209 ACME-1>209 ACME-1>409]: the retry reads on after the first page, not from the cursor below the unknown state word", got)
		}
		r.consumersStarted()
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
		block := wayBackOf(t, filepath.Base(file))
		if _, err := pool.Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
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
// the cursor to 11 and runs the way back of 20261207134404, which drops the serials and the
// migration's row — and then runs Migrate, which applies 20261207134404 to that store as the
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
