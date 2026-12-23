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

const (
	statesHeadOne    = "1111111111111111111111111111111111111111"
	statesHeadTwo    = "2222222222222222222222222222222222222222"
	statesHeadThree  = "3333333333333333333333333333333333333333"
	statesHeadSHA256 = "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d904d2f6a0c8e1b3d5f7a9c0e2b"

	checkStatesMigrationFile       = "internal/store/migrations/20261207134402_check_states.up.sql"
	checkStatesCursorMigrationFile = "internal/store/migrations/20261207134403_check_states_seq.up.sql"
)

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

func checkStatesRig(t *testing.T, client dispatch.Client) (*store.Pool, *workflowRuntime) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "ACME", Repositories: testRepositories, Clock: catchUpClock}, log, workflowtest.Core)
	return pool, &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: "ACME"}, dispatch: client,
		dispatchProject: "ACME", engine: engine, handlers: []intake.Handler{engine}, log: log, bootID: "boot-1",
		catchUpRetryDelay: time.Millisecond}
}

func acmeIssue(key string, at phase.Phase, status string) record.Issue {
	return record.Issue{Key: key, Tree: key, Project: "ACME", Title: key, Phase: at, Generation: 1, Status: status, Rank: "A",
		HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", LastDispatchSeq: 1}
}

func seedCheckStateIssue(ctx context.Context, tx pgx.Tx, records *record.Postgres, issue record.Issue) error {
	_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
	return err
}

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

const (
	heldStatesQuery   = `select check_id || '=' || state from check_states where issue = $1 and head = $2 order by check_id`
	statesCursorQuery = `select check_states_seq from issues where key = $1`
)

func heldStates(t *testing.T, pool *store.Pool, key, head string) []string {
	t.Helper()
	return textRows(t, pool, heldStatesQuery, key, head)
}

func statesCursor(t *testing.T, pool *store.Pool, key string) int64 {
	t.Helper()
	var cursor int64
	if err := pool.QueryRow(context.Background(), statesCursorQuery, key).Scan(&cursor); err != nil {
		t.Fatalf("read the check states cursor of %s: %v", key, err)
	}
	return cursor
}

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
// ACME-2, in planning, which no consumer delivers. The test boots the daemon against the Dispatch
// stand-in that holds those logs (liveDispatch), as the daemon's other boot tests do, and does not
// call the catch-up itself. At the boot, the daemon's catch-up of check states reads each log after
// its cursor and applies its state events, so ACME-1 holds both states at its head, and its cursor
// moves to the last sequence the read went through, past an event that is no state. ACME-2 holds
// its states too, and stays in planning, as ACME-1 stays in testing: a state moves no issue. ACME-3,
// done, is not read. ACME-4, implementing, has a log that runs to 41, the sequence the board lists
// it at, and an earlier boot's catch-up left its cursor at 41, so its log holds nothing to read and
// the boot reads none of it. Controls: with catchUpCheckStates passing over each issue in testing,
// or with its step deleted from the boot (run), ACME-1's states stay missing, and the test fails at
// its read of them; with the catch-up reading every issue whatever the listing shows, the boot reads
// ACME-4>41, and the test fails at its list of the logs read.
func TestTheBootCatchUpTakesTheStateEventsTheDaemonMissed(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "ACME")
	board.lists = true
	cfg := workflowConfigOn(t, workflowNATS(t), func(*testing.T, string) string { return board.url })
	cfg.Project, cfg.Projects = "ACME", map[string]config.Project{"ACME": {}}
	pool, _ := checkStatesRig(t, nil)
	cfg.PostgresDSN = pool.Config().ConnString()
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
	board.logEvents("ACME-1", passedAt(t, "ACME-1", 10, statesHeadOne, "k1", "k1", "k2"), passedAt(t, "ACME-1", 11, statesHeadOne, "k2", "k1", "k2"),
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
	if got := readIssue(t, pool, "ACME-1").Phase; got != phase.Testing {
		t.Fatalf("ACME-1 stands in %s after the boot, want testing: a state moves no issue", got)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 12 {
		t.Fatalf("ACME-1's cursor after the boot = %d, want 12, the last sequence the read went through", got)
	}
	if got, want := heldStates(t, pool, "ACME-2", statesHeadTwo), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states ACME-2 holds after the boot = %v, want %v: an issue in planning takes its state events too", got, want)
	}
	if got := readIssue(t, pool, "ACME-2").Phase; got != phase.Planning {
		t.Fatalf("ACME-2 stands in %s after the boot, want planning: a state moves no issue", got)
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
// as a head, it refuses the event at the SHA-256 head as poison, the catch-up passes it over for
// good, and the test fails at its read of the state there.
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

const (
	statesPage     = 200
	statesLogFirst = 10
	pageOneEnd     = statesLogFirst + statesPage - 1
	stallBound     = 3
)

func pagedStatesLog(t *testing.T) []json.RawMessage {
	t.Helper()
	checks := []string{"k1", "k2", "k3", "k4", "k5"}
	log := make([]json.RawMessage, 0, 2*statesPage+1)
	for seq := int64(statesLogFirst); seq <= statesLogFirst+2*statesPage; seq++ {
		page, at := (seq-statesLogFirst)/statesPage, (seq-statesLogFirst)%statesPage
		if at < 2 {
			log = append(log, passedAt(t, "ACME-1", seq, statesHeadOne, checks[2*page+at], checks...))
			continue
		}
		log = append(log, issueEvent("ACME-1", seq, "comment.created", alice, map[string]any{"id": fmt.Sprintf("comment-%d", seq)}))
	}
	return log
}

type stallSeen struct {
	reads  []string
	states []string
	cursor int64
	pulls  map[string]int
	err    error
}

type stallingLog struct {
	t     *testing.T
	board *liveDispatch
	seen  func(ctx context.Context, reads []string) stallSeen

	mu      sync.Mutex
	armed   bool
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

func (s *stallingLog) held() ([]stallSeen, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stalls), slices.Clone(s.reads)
}

func (s *stallingLog) disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = false
}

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

type stalledPagesRig struct {
	t    *testing.T
	pool *store.Pool
	cfg  config.Config
	js   jetstream.JetStream
	log  *stallingLog
}

func newStalledPagesRig(t *testing.T) *stalledPagesRig {
	t.Helper()
	board := newLiveDispatch(t, "ACME")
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

func (r *stalledPagesRig) boot() *daemon {
	r.t.Helper()
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.catchUpRootTimeout = 3 * time.Second
	return startDaemon(r.t, r.cfg, o)
}

func (r *stalledPagesRig) seenAt(ctx context.Context, reads []string) stallSeen {
	seen := stallSeen{reads: reads}
	if seen.states, seen.cursor, seen.err = statesOf(ctx, r.pool, "ACME-1", statesHeadOne); seen.err == nil {
		seen.pulls, seen.err = pullsWaiting(ctx, r.js)
	}
	return seen
}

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
