package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The heads the state events of these tests name, each a full commit id, as a check.state_changed
// event names its head (statesHeadSHA256 a SHA-256 repository's, 64 lowercase hex digits, as GitHub
// names a pull request's head there); and the migrations whose complete rollback SQL the rollback
// test reads through wayBackOf.
const (
	statesHeadOne    = "1111111111111111111111111111111111111111"
	statesHeadTwo    = "2222222222222222222222222222222222222222"
	statesHeadThree  = "3333333333333333333333333333333333333333"
	statesHeadSHA256 = "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d904d2f6a0c8e1b3d5f7a9c0e2b"

	checkStatesMigrationFile       = "internal/store/migrations/20261207134402_check_states.up.sql"
	checkStatesCursorMigrationFile = "internal/store/migrations/20261207134403_check_states_seq.up.sql"
)

// stateLogs is the stand-in Dispatch of the boot's catch-up (awaitingDispatch) holding one event
// log for each issue: EventsPage serves the whole of key's own log past after, as Dispatch's events
// route serves a log shorter than a page, saying the log holds no more; records each read as
// key>after, under mu, since the catch-up reads several issues side by side; and answers a key of
// refused with that status, as Dispatch answers a refusal.
type stateLogs struct {
	awaitingDispatch
	logs    map[string][]json.RawMessage
	refused map[string]int
	mu      sync.Mutex
	reads   []string
}

func (d *stateLogs) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	d.mu.Lock()
	d.reads = append(d.reads, fmt.Sprintf("%s>%d", key, after))
	d.mu.Unlock()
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
	d.mu.Lock()
	defer d.mu.Unlock()
	var reads []string
	for _, read := range d.reads {
		if strings.HasPrefix(read, key+">") {
			reads = append(reads, read)
		}
	}
	return reads
}

// passedAt is the event of issue's Dispatch event log at seq that says check reads yes from the
// tester at head of acme/widgets, the head's set of checks being checks: the check form of
// packages/contracts/fixtures/dispatch-events/check-state-changed.json, which Envoy's golden writes
// from the payload Dispatch publishes, with those fields written over it, wrapped as Dispatch's
// event log serves an event, under the Dispatch event id 5000+seq.
func passedAt(t *testing.T, issue string, seq int64, head, check string, checks ...string) json.RawMessage {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-events", "check-state-changed.json"))
	if err != nil {
		t.Fatalf("read the shared fixture of check.state_changed: %v", err)
	}
	var fixture struct {
		Type      string          `json:"type"`
		Actor     json.RawMessage `json:"actor"`
		CheckForm map[string]any  `json:"check_form"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil || fixture.Type == "" || fixture.CheckForm == nil {
		t.Fatalf("the shared fixture of check.state_changed = %+v, %v; want its type and its check form", fixture, err)
	}
	payload := fixture.CheckForm
	payload["issue"], payload["repo"], payload["head"], payload["checks"] = issue, "acme/widgets", head, checks
	payload["check"], payload["state"], payload["reason"], payload["roles"], payload["ci_case"] = check, "yes", "", []string{"tester"}, ""
	event, err := json.Marshal(map[string]any{
		"id": 5000 + seq, "issue_key": issue, "seq": seq, "type": fixture.Type, "notify": false,
		"created_at": "2026-11-21T06:00:00Z", "actor": fixture.Actor, "payload": payload,
	})
	if err != nil {
		t.Fatalf("encode the state event of %s at %d: %v", issue, seq, err)
	}
	return event
}

// payloadWith is event, a state event passedAt wrote, with each field of fields written over its
// payload: its serial, or a state word, as Dispatch would publish them.
func payloadWith(t *testing.T, event json.RawMessage, fields map[string]any) json.RawMessage {
	t.Helper()
	var wrapped struct {
		Payload map[string]any `json:"payload"`
	}
	var envelope map[string]any
	if err := json.Unmarshal(event, &wrapped); err != nil || wrapped.Payload == nil {
		t.Fatalf("read the payload of the state event %s: %v", event, err)
	}
	if err := json.Unmarshal(event, &envelope); err != nil {
		t.Fatalf("read the state event %s: %v", event, err)
	}
	for field, value := range fields {
		wrapped.Payload[field] = value
	}
	envelope["payload"] = wrapped.Payload
	rewritten, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode the state event with %v: %v", fields, err)
	}
	return rewritten
}

// checkStatesRig is the daemon's workflow runtime over a fresh store of project ACME, against
// client, as the boot's catch-up of check states runs on it: the records scoped to the project
// (projectRecords), as the boot reads them, and the workflow's engine as the handler that holds a
// state.
func checkStatesRig(t *testing.T, client dispatch.Client) (*store.Pool, *workflowRuntime) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "ACME", Repositories: testRepositories, Clock: catchUpClock}, log, workflowtest.Core)
	return pool, &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: "ACME"}, dispatch: client,
		dispatchProject: "ACME", engine: engine, handlers: []intake.Handler{engine}, log: log, bootID: "boot-1",
		catchUpRetryDelay: time.Millisecond}
}

// acmeIssue is key, a root of project ACME standing in at with status, of generation 1.
func acmeIssue(key string, at phase.Phase, status string) record.Issue {
	return record.Issue{Key: key, Tree: key, Project: "ACME", Title: key, Phase: at, Generation: 1, Status: status, Rank: "A",
		HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", LastDispatchSeq: 1}
}

// seedCheckStateIssue writes the issue and the task/run rows that put it at its requested phase.
func seedCheckStateIssue(ctx context.Context, tx pgx.Tx, records *record.Postgres, issue record.Issue) error {
	_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
	return err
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

// The daemon is down while Dispatch appends state events to the logs of ACME-1, in testing, and
// ACME-2, in planning, which no consumer delivers. ACME-1's tester completed at its head before the
// boot, with a test record naming serial 2, the serial of k2's event, so its testing move waits for
// the fence. The test boots the daemon against the Dispatch stand-in that holds those logs
// (liveDispatch), as the daemon's other boot tests do, and does not call the catch-up itself. At
// the boot, the daemon's catch-up of check states reads each log after its cursor and applies its
// state events, so ACME-1 holds both states at its head, and its cursor moves to the last sequence
// the read went through, past an event that is no state; with serials 1 and 2 held the fence is
// reached, the testing move is decided again, and ACME-1 goes to reviewing. ACME-2 holds its states
// too, and stays in planning: it has no testing move to decide. ACME-3, done, is not read. ACME-4,
// implementing, has a log that runs to 41, the sequence the board lists it at, and an earlier boot's
// catch-up left its cursor at 41, so its log holds nothing to read and the boot reads none of it.
// Controls: with catchUpCheckStates passing over each issue in testing, or with its step deleted
// from the boot (run), ACME-1's states stay missing, and the test fails at its read of them, before
// it reads the phase; with the workflow's handler holding a state without deciding the testing move
// again, ACME-1 stays in testing, and the test fails at its read of the phase; with the catch-up
// reading every issue whatever the listing shows, the boot reads ACME-4>41, and the test fails at
// its list of the logs read.
func TestTheBootCatchUpTakesTheStateEventsTheDaemonMissed(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "ACME")
	// The board lists the issues it holds: the boot lingers closed every recorded issue Dispatch's
	// listing does not name.
	board.lists = true
	cfg := workflowConfigOn(t, workflowNATS(t), func(*testing.T, string) string { return board.url })
	cfg.Project, cfg.Projects = "ACME", map[string]config.Project{"ACME": {}}
	pool, w := checkStatesRig(t, nil)
	// The tester's report is taken on the real clock, so the bound of its wait (the workflow's
	// testingWaitBound) falls due long after the test ends: only the state events the boot applies
	// can decide the move.
	reporter := workflow.New(record.NewStore(), workflow.Config{Project: "ACME", Repositories: testRepositories, Clock: time.Now}, quietLogger(), workflowtest.Core)
	w.handlers = []intake.Handler{reporter}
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
		if err := seedCheckStateIssue(ctx, tx, records, stands("ACME-3", phase.Done)); err != nil {
			return err
		}
		acme4 := stands("ACME-4", phase.Implementing)
		acme4.LastDispatchSeq = 41
		board.sequence("ACME-4", "U", 41)
		for index, issue := range []record.Issue{stands("ACME-1", phase.Testing), stands("ACME-2", phase.Planning), acme4} {
			if err := seedCheckStateIssue(ctx, tx, records, issue); err != nil {
				return err
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: index, AdmittedAt: time.Now().UTC()}); err != nil {
				return err
			}
			if err := openTreeTx(ctx, tx, "ACME", issue.Key); err != nil {
				return err
			}
		}
		return records.SetCheckStatesSeq(ctx, tx, "ACME-4", 41)
	})
	testerCompletes(t, w, "ACME-1", statesHeadOne, 2)
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing {
		t.Fatalf("ACME-1 stands in %s after its tester's report, before the boot, want testing: the move waits for the fence, the case's own premise", got)
	}
	board.logEvents("ACME-1", payloadWith(t, passedAt(t, "ACME-1", 10, statesHeadOne, "k1", "k1", "k2"), map[string]any{"serial": 1}),
		payloadWith(t, passedAt(t, "ACME-1", 11, statesHeadOne, "k2", "k1", "k2"), map[string]any{"serial": 2}),
		issueEvent("ACME-1", 12, "comment.created", alice, map[string]any{"id": "comment-1"}))
	board.logEvents("ACME-2", passedAt(t, "ACME-2", 20, statesHeadTwo, "k1", "k1", "k2"), passedAt(t, "ACME-2", 21, statesHeadTwo, "k2", "k1", "k2"))
	board.logEvents("ACME-3", passedAt(t, "ACME-3", 30, statesHeadThree, "k1", "k1"))
	board.logEvents("ACME-4", passedAt(t, "ACME-4", 40, statesHeadThree, "k1", "k1"), issueEvent("ACME-4", 41, "comment.created", alice, map[string]any{"id": "comment-41"}))

	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	startDaemon(t, cfg, o)

	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states ACME-1 holds at its head after the boot = %v, want %v", got, want)
	}
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Reviewing {
		t.Fatalf("ACME-1 stands in %s after the boot, want reviewing: the catch-up holds serials 1 and 2, its tester's fence, and the testing move is decided again", got)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 12 {
		t.Fatalf("ACME-1's cursor after the boot = %d, want 12, the last sequence the read went through", got)
	}
	if got, want := heldStates(t, pool, "ACME-2", statesHeadTwo), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states ACME-2 holds after the boot = %v, want %v: an issue in planning takes its state events too", got, want)
	}
	if got := readIssue(t, pool, "ACME-2").Phase; got != phase.Planning {
		t.Fatalf("ACME-2 stands in %s after the boot, want planning: an issue in planning has no testing move to decide", got)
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
	if got := statesCursor(t, pool, "ACME-4"); got != 41 {
		t.Fatalf("ACME-4's cursor after the boot = %d, want 41, where the earlier boot left it", got)
	}
	if got, want := board.allLogReads(), []string{"ACME-1>0", "ACME-2>0"}; !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Fatalf("the boot read the logs %v, want %v: each issue in work whose log the listing shows past its cursor, once, from its cursor", got, want)
	}
}

// failingState fails the state event of check, as a handler that refuses one event would.
type failingState struct{ check string }

func (f failingState) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if state, ok := fact.(intake.DispatchCheckState); ok && state.Check == f.check {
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
		passedAt(t, "ACME-1", 10, statesHeadOne, "k1", "k1", "k2", "k3"), passedAt(t, "ACME-1", 11, statesHeadOne, "k2", "k1", "k2", "k3"),
		passedAt(t, "ACME-1", 12, statesHeadOne, "k3", "k1", "k2", "k3"),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
	})
	healthy := w.handlers
	w.handlers = append([]intake.Handler{failingState{check: "k2"}}, healthy...)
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

// A state event at a head of a SHA-256 repository is held as one at a SHA-1 repository's head is:
// the catch-up reads both through the live decoder and the workflow's handler, the store holds the
// state at each head, and the cursor passes both. Control: with the decoder taking 40 digits alone
// as a head, it reads the event at the SHA-256 head as unreadable (intake.ErrUnreadableCheckState),
// the catch-up holds no state of it, and the test fails at its read of the state there.
func TestTheCheckStatesCatchUpHoldsAStateAtAHeadOfASHA256Repository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, statesHeadSHA256, "k1", "k1"), passedAt(t, "ACME-1", 11, statesHeadOne, "k1", "k1"),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
	})
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the boot's catch-up: %v", err)
	}
	for _, head := range []string{statesHeadSHA256, statesHeadOne} {
		if got, want := heldStates(t, pool, "ACME-1", head), []string{"k1=yes"}; !slices.Equal(got, want) {
			t.Fatalf("the states ACME-1 holds at %s after the boot = %v, want %v", head, got, want)
		}
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 11 {
		t.Fatalf("the cursor after the boot = %d, want 11, past both events", got)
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
		log = append(log, passedAt(t, "ACME-1", int64(10+i), statesHeadOne, check, checks...))
	}
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": log}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
	})
	held := &heldApplication{pool: pool, issue: "ACME-1", head: statesHeadOne, per: 2}
	w.handlers = append([]intake.Handler{held}, w.handlers...)
	// The deadline of each attempt is the hold's only wait: the two applications let through and
	// the page's read end well inside it, also under a loaded suite.
	w.catchUpRootTimeout = 3 * time.Second

	for attempt := 1; ; attempt++ {
		err := w.catchUpCheckStates(testwait.Context(t))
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
		passedAt(t, "ACME-1", 10, statesHeadOne, "k1", "k1", "k2"),
		passedAt(t, "ACME-1", 11, statesHeadOne, "k2", "k1", "k2"),
		issueEvent("ACME-1", 12, "comment.created", alice, map[string]any{"id": "comment-12"}),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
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
// statesLogFirst and a third of one: a state event at statesHeadOne for each of k1 to k5, each
// naming the five as the head's set, k1 and k2 opening the first page, at 10 and 11, k3 and k4 the
// second, at 210 and 211, and k5 alone on the third, at 410, with the serials 1 to 5 in that
// order. The rest of each full page is comments, which the catch-up passes over before it decodes
// an event. k1 is the log's first event, so a read from the cursor just below it, 9, serves the
// same first page as a read from 0.
func pagedStatesLog(t *testing.T) []json.RawMessage {
	t.Helper()
	checks := []string{"k1", "k2", "k3", "k4", "k5"}
	log := make([]json.RawMessage, 0, 2*statesPage+1)
	for seq := int64(statesLogFirst); seq <= statesLogFirst+2*statesPage; seq++ {
		page, at := (seq-statesLogFirst)/statesPage, (seq-statesLogFirst)%statesPage
		if at < 2 {
			check := 2*page + at
			log = append(log, payloadWith(t, passedAt(t, "ACME-1", seq, statesHeadOne, checks[check], checks...), map[string]any{"serial": check + 1}))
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

	mu    sync.Mutex
	armed bool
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
	holds := s.armed && s.pageOne && after == pageOneEnd && len(s.stalls) < stallBound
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
// read (liveDispatch), whose log of ACME-1 is the row's: pagedStatesLog, or that log with one event
// changed. ACME-1 stands in testing, on the record and on the board alike, with its admission slot
// and its tree's open lifecycle, as TestTheBootCatchUpTakesTheStateEventsTheDaemonMissed stands its
// issues, so the boot's listing moves it nowhere and releases nothing.
type stalledPagesRig struct {
	t    *testing.T
	pool *store.Pool
	cfg  config.Config
	js   jetstream.JetStream
	log  *stallingLog
}

func newStalledPagesRig(t *testing.T, log []json.RawMessage) *stalledPagesRig {
	t.Helper()
	board := newLiveDispatch(t, "ACME")
	// The board lists the issues it holds: the boot lingers closed every recorded issue Dispatch's
	// listing does not name.
	board.lists = true
	board.logEvents("ACME-1", log...)
	r := &stalledPagesRig{t: t, pool: isolatedOutboxPool(t)}
	natsURL := workflowNATS(t)
	r.js = workflowJetStream(t, natsURL)
	r.log = &stallingLog{t: t, board: board, seen: r.seenAt, armed: true}
	server := httptest.NewServer(r.log)
	t.Cleanup(server.Close)
	r.cfg = workflowConfigOn(t, natsURL, func(*testing.T, string) string { return server.URL })
	r.cfg.Project, r.cfg.Projects = "ACME", map[string]config.Project{"ACME": {}}
	r.cfg.PostgresDSN = r.pool.Config().ConnString()
	// Dispatch lists an issue at its log's last sequence, and the record stands there too, so the
	// boot's listing finds ACME-1 caught up on its own facts and shows its log past every cursor
	// the rows leave.
	last := int64(statesLogFirst + 2*statesPage)
	issue := acmeIssue("ACME-1", phase.Testing, workflow.PhaseStatus(phase.Testing))
	issue.DispatchStatus, issue.LastDispatchSeq = issue.Status, last
	board.show(issue.Key, issue.Status)
	board.sequence(issue.Key, "U", last)
	seedCatchUp(t, r.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := seedCheckStateIssue(ctx, tx, records, issue); err != nil {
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
		r := newStalledPagesRig(t, pagedStatesLog(t))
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
		r := newStalledPagesRig(t, pagedStatesLog(t))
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

	// An event whose state word this release does not know and a missed deadline in one log. k1's
	// event at 10, serial 1, reads "pending" (intake.ErrUnknownCheckStateWord), and the read of the
	// second page is held once until its deadline passes. The catch-up holds no state and no serial
	// of that event, as the live consumer holds none, and applies every other event, but at the hold
	// the durable cursor is 9, just below it, though the first page applied through 209. The retry
	// reads on after 209, applies every later event, and leaves the cursor at 9 and serial 1 unheld,
	// so the first boot of a release that reads the word applies it, and a fence through serial 1
	// stays unmet until then. Control: with the event passed over for good, as an event no release
	// can read, the cursor passes it, and the row fails at the hold, which finds the cursor at 209.
	t.Run("unknown-word", func(t *testing.T) {
		t.Parallel()
		log := pagedStatesLog(t)
		log[0] = payloadWith(t, log[0], map[string]any{"state": "pending"})
		r := newStalledPagesRig(t, log)
		r.boot()

		stall := r.stalledOnce()
		if want := []string{"k2=yes"}; !slices.Equal(stall.states, want) || stall.cursor != 9 {
			t.Fatalf("at the hold of page two ACME-1 holds %v at durable cursor %d, want %v at 9, just below the unknown-word event at 10, never above it",
				stall.states, stall.cursor, want)
		}
		if got, want := heldStates(t, r.pool, "ACME-1", statesHeadOne), []string{"k2=yes", "k3=yes", "k4=yes", "k5=yes"}; !slices.Equal(got, want) || statesCursor(t, r.pool, "ACME-1") != 9 {
			t.Fatalf("after the boot ACME-1 holds %v at cursor %d, want %v at 9: the retry applies every later event, and the cursor stays below the unknown-word event",
				got, statesCursor(t, r.pool, "ACME-1"), want)
		}
		if got, want := textRows(t, r.pool, `select serial::text from check_state_serials where issue = 'ACME-1' order by serial`), []string{"2", "3", "4", "5"}; !slices.Equal(got, want) {
			t.Fatalf("after the boot ACME-1 holds the serials %v, want %v: the unknown-word event's serial 1 stays unheld", got, want)
		}
		if _, reads := r.log.held(); !slices.Equal(reads, []string{"ACME-1>0", "ACME-1>209", "ACME-1>209", "ACME-1>409"}) {
			t.Fatalf("the boot read ACME-1's log %v, want [ACME-1>0 ACME-1>209 ACME-1>209 ACME-1>409]: the retry reads on after the page it applied, not after the cursor", reads)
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
				logs: map[string][]json.RawMessage{"ACME-2": {passedAt(t, "ACME-2", 20, statesHeadTwo, "k1", "k1")}}}
			pool, w := checkStatesRig(t, client)
			seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if err := seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress")); err != nil {
					return err
				}
				return seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-2", phase.Implementing, "in_progress"))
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

// The ways back of the check states' two migrations drop the two tables and the cursor column, and
// the roll-forward creates them again empty, every cursor at 0. processed_events is not dropped: it
// still holds the id of every state event the daemon applied before the ways back, both the id the
// live consumer applied one under (dispatch-<event id>) and the id an earlier catch-up applied one
// under. The roll-forward's first catch-up reads from the start the log of each issue that is not
// done and does not linger, and applies each state event it reads whatever processed_events records
// of it, so the states of each such issue are held again, as the headers of the migrations say.
func TestTheCheckStatesCatchUpHoldsTheStatesAgainAfterTheWayBackAndTheRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, statesHeadOne, "k1", "k1", "k2"), passedAt(t, "ACME-1", 11, statesHeadOne, "k2", "k1", "k2"),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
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

	// The ways back, as an operator runs them with the daemon stopped, then the roll-forward's
	// Migrate.
	for _, file := range []string{checkStatesCursorMigrationFile, checkStatesMigrationFile} {
		block := wayBackOf(t, filepath.Base(file))
		if _, err := pool.Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back's block of %s as the one transaction an operator runs: %v", file, err)
		}
	}
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if applied, err := st.Migrate(ctx); err != nil || applied != 2 {
		t.Fatalf("the roll-forward's migrate applied %d, %v; want the check states' two migrations alone", applied, err)
	}
	if got := heldStates(t, pool, "ACME-1", statesHeadOne); len(got) != 0 || statesCursor(t, pool, "ACME-1") != 0 {
		t.Fatalf("after the roll-forward ACME-1 holds %v at cursor %d, want nothing at 0: the case's own premise", got, statesCursor(t, pool, "ACME-1"))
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
	if got := statesCursor(t, pool, "ACME-1"); got != 11 {
		t.Fatalf("the cursor after the roll-forward's first boot = %d, want 11", got)
	}
}
