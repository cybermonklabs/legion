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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const (
	statesHeadOne    = "1111111111111111111111111111111111111111"
	statesHeadTwo    = "2222222222222222222222222222222222222222"
	statesHeadThree  = "3333333333333333333333333333333333333333"
	statesHeadSHA256 = "4d2f6a0c8e1b3d5f7a9c0e2b4d6f8a1c3e5b7d904d2f6a0c8e1b3d5f7a9c0e2b"

	checkStatesMigrationFile       = "internal/store/migrations/20261207134402_check_states.up.sql"
	checkStatesCursorMigrationFile = "internal/store/migrations/20261207134403_check_states_seq.up.sql"
	checkStatesSerialMigrationFile = "internal/store/migrations/20261224064840_check_states_serial.up.sql"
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

func passedAt(t *testing.T, issue string, seq, serial int64, head, check string, checks ...string) json.RawMessage {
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
	payload["serial"] = serial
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

func catchUpSeqs(t *testing.T, pool *store.Pool, key string) []int64 {
	t.Helper()
	var seqs []int64
	for _, id := range textRows(t, pool, `select event_id from processed_events where source = $1 and event_id like $2`,
		catchUpSource, "check-states-catch-up:"+key+":%") {
		parts := strings.Split(id, ":")
		if len(parts) != 4 {
			t.Fatalf("the catch-up's processed_events row %q is not check-states-catch-up:<issue>:<sequence>:<boot>", id)
		}
		seq, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			t.Fatalf("the catch-up's processed_events row %q names no sequence: %v", id, err)
		}
		seqs = append(seqs, seq)
	}
	slices.Sort(seqs)
	return seqs
}

func applyLiveState(t *testing.T, pool *store.Pool, event json.RawMessage, handlers ...intake.Handler) {
	t.Helper()
	fact, unread, err := intake.DecodeDispatchEvent("ACME", "ACME-1", event)
	state, ok := fact.(intake.DispatchCheckState)
	if err != nil || len(unread) != 0 || !ok {
		t.Fatalf("decode the live state event %s: %v, unread %q", event, err, unread)
	}
	applyFact(t, pool, "dispatch", fmt.Sprintf("dispatch-%d", 5000+state.Mark.Seq), fact, handlers...)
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
		return records.SetCheckStatesSeq(ctx, tx, "ACME-4", 41, 0)
	})
	board.logEvents("ACME-1", passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2"), passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k2", "k1", "k2"),
		issueEvent("ACME-1", 12, "comment.created", alice, map[string]any{"id": "comment-1"}))
	board.logEvents("ACME-2", passedAt(t, "ACME-2", 20, 1, statesHeadTwo, "k1", "k1", "k2"), passedAt(t, "ACME-2", 21, 2, statesHeadTwo, "k2", "k1", "k2"))
	board.logEvents("ACME-3", passedAt(t, "ACME-3", 30, 1, statesHeadThree, "k1", "k1"))
	board.logEvents("ACME-4", passedAt(t, "ACME-4", 40, 1, statesHeadThree, "k1", "k1"), issueEvent("ACME-4", 41, "comment.created", alice, map[string]any{"id": "comment-41"}))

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

func TestTheCheckStatesCatchUpReadsAnEventThatFailedAgainAtTheNextBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2", "k3"), passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k2", "k1", "k2", "k3"),
		passedAt(t, "ACME-1", 12, 3, statesHeadOne, "k3", "k1", "k2", "k3"),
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
	live := passedAt(t, "ACME-1", 13, 4, statesHeadOne, "k1", "k1", "k2", "k3")
	client.logs["ACME-1"] = append(client.logs["ACME-1"], live)
	applyLiveState(t, pool, live, healthy...)
	if got := statesCursor(t, pool, "ACME-1"); got != 10 {
		t.Fatalf("the cursor after the live state event of serial 4 at 13 = %d, want 10: the boot recorded no serial past the event that failed at 11", got)
	}

	w.handlers, w.checkStatesRead, w.bootID = healthy, nil, "boot-2"
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the second boot's catch-up: %v", err)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes"}; !slices.Equal(got, want) {
		t.Fatalf("the states after the second boot = %v, want %v", got, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 13 {
		t.Fatalf("the cursor after the second boot = %d, want 13", got)
	}
	if got, want := client.readsOf("ACME-1"), []string{"ACME-1>0", "ACME-1>10"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of ACME-1's log = %v, want %v", got, want)
	}
}

func TestALiveStateEventRaisesTheCursorFromWhereTheBootCatchUpLeftIt(t *testing.T) {
	t.Parallel()
	checks := []string{"k1", "k2", "k3"}
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		issueEvent("ACME-1", 41, "comment.created", alice, map[string]any{"id": "comment-41"}),
		passedAt(t, "ACME-1", 42, 5, statesHeadOne, "k1", checks...),
	}}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress")); err != nil {
			return err
		}
		return records.SetCheckStatesSeq(ctx, tx, "ACME-1", 41, 0)
	})
	live := func(seq, serial int64, check string) {
		t.Helper()
		event := passedAt(t, "ACME-1", seq, serial, statesHeadOne, check, checks...)
		client.logs["ACME-1"] = append(client.logs["ACME-1"], event)
		applyLiveState(t, pool, event, w.handlers...)
	}

	live(43, 6, "k2")
	if got := statesCursor(t, pool, "ACME-1"); got != 41 {
		t.Fatalf("the cursor after the live state event of serial 6 at 43, with serial 5 at 42 unapplied = %d, want 41: it never passes a state event nobody applied", got)
	}
	if err := w.catchUpCheckStates(context.Background()); err != nil {
		t.Fatalf("the boot's catch-up: %v", err)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 43 {
		t.Fatalf("the cursor after the boot's catch-up = %d, want 43, the end of the log", got)
	}
	live(44, 7, "k3")
	if got := statesCursor(t, pool, "ACME-1"); got != 44 {
		t.Fatalf("the cursor after the live state event of serial 7 at 44 = %d, want 44: the boot's catch-up took serials 5 and 6, so the live consumer raises the cursor from there", got)
	}
	if got, want := heldStates(t, pool, "ACME-1", statesHeadOne), []string{"k1=yes", "k2=yes", "k3=yes"}; !slices.Equal(got, want) {
		t.Fatalf("ACME-1 holds %v, want %v", got, want)
	}
}

func TestTheBootCatchUpSubmitsNoFactForAStateEventTheHeldStatesCarry(t *testing.T) {
	t.Parallel()
	checks := []string{"k1", "k2"}
	log := make([]json.RawMessage, 0, 7)
	for i := range 7 {
		log = append(log, passedAt(t, "ACME-1", int64(10+i), int64(i+1), statesHeadOne, checks[i%2], checks...))
	}
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": log}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress"))
	})
	for _, event := range log[4:6] {
		applyLiveState(t, pool, event, w.handlers...)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 0 {
		t.Fatalf("the cursor after the live state events of serials 5 and 6 = %d, want 0: the case's own premise, serials 1 to 4 unapplied", got)
	}

	if err := w.catchUpCheckStates(context.Background()); err != nil {
		t.Fatalf("the boot's catch-up: %v", err)
	}
	applied := catchUpSeqs(t, pool, "ACME-1")
	const heldSeqs = `select check_id || '@' || dispatch_seq from check_states where issue = $1 order by check_id`
	if got, want := textRows(t, pool, heldSeqs, "ACME-1"), []string{"k1@16", "k2@15"}; !slices.Contains(applied, 16) || !slices.Equal(got, want) {
		t.Fatalf("the boot's catch-up applied the state events at %v and ACME-1 holds %v, want 16 among them and %v: the event at 16 is newer than k1's held state at 14, so it applies",
			applied, got, want)
	}
	if want := []int64{16}; !slices.Equal(applied, want) {
		t.Fatalf("the boot's catch-up committed facts for the state events at %v, want only %v: the held states carry each event at 10 to 15 (the set and k2 at 15, k1 at 14), so applying one changes no row",
			applied, want)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 16 {
		t.Fatalf("the cursor after the boot's catch-up = %d, want 16, the end of the log", got)
	}
}

func TestTheBootCatchUpCommitsNoFactForABacklogItsHeldStatesAreAheadOf(t *testing.T) {
	t.Parallel()
	checks := []string{"k1", "k2"}
	log := make([]json.RawMessage, 0, 6)
	for i := range 6 {
		log = append(log, passedAt(t, "ACME-1", int64(10+i), int64(i+1), statesHeadOne, checks[i%2], checks...))
	}
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": log}}
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := seedCheckStateIssue(ctx, tx, records, acmeIssue("ACME-1", phase.Implementing, "in_progress")); err != nil {
			return err
		}
		if err := records.SetCheckStatesSeq(ctx, tx, "ACME-1", 5, 0); err != nil {
			return err
		}
		if _, err := records.PutCheckSet(ctx, tx, "ACME-1", "acme/widgets", statesHeadOne, checks, 30); err != nil {
			return err
		}
		for _, check := range checks {
			state := record.HeldCheckState{Issue: "ACME-1", Repo: "acme/widgets", Head: statesHeadOne, Check: check, State: "yes", Roles: []string{"tester"}, Seq: 30}
			if _, err := records.PutCheckState(ctx, tx, state); err != nil {
				return err
			}
		}
		return nil
	})

	if err := w.catchUpCheckStates(context.Background()); err != nil {
		t.Fatalf("the boot's catch-up: %v", err)
	}
	if got := statesCursor(t, pool, "ACME-1"); got != 15 {
		t.Fatalf("the cursor after the boot's catch-up = %d, want 15, the tail of the backlog read from cursor 5", got)
	}
	const heldSeqs = `select check_id || '@' || dispatch_seq from check_states where issue = $1 order by check_id`
	if got, want := textRows(t, pool, heldSeqs, "ACME-1"), []string{"k1@30", "k2@30"}; !slices.Equal(got, want) {
		t.Fatalf("ACME-1 holds %v after the boot's catch-up, want %v: no event of the backlog is newer than a held state", got, want)
	}
	if applied := catchUpSeqs(t, pool, "ACME-1"); len(applied) != 0 {
		t.Fatalf("the boot's catch-up committed facts for the state events at %v, want none: the held set and each held state are at 30, ahead of every event of the backlog at 10 to 15", applied)
	}
}

func TestTheCheckStatesCatchUpHoldsAStateAtAHeadOfASHA256Repository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, 1, statesHeadSHA256, "k1", "k1"), passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k1", "k1"),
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

func TestTheCheckStatesCatchUpReadsOnFromTheLastEventAnAttemptApplied(t *testing.T) {
	t.Parallel()
	checks := []string{"k1", "k2", "k3", "k4"}
	log := make([]json.RawMessage, 0, len(checks))
	for i, check := range checks {
		log = append(log, passedAt(t, "ACME-1", int64(10+i), int64(i+1), statesHeadOne, check, checks...))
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

type heldPageLogs struct {
	*stateLogs
	held, peer, queued string
	holding            atomic.Bool
	release            chan struct{}
	released           sync.Once
}

func (d *heldPageLogs) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	switch {
	case key == d.held && d.holding.CompareAndSwap(true, false):
		return dispatch.EventPage{}, fmt.Errorf("the page of %s ran past its deadline: %w", key, context.DeadlineExceeded)
	case key == d.queued:
		d.released.Do(func() { close(d.release) })
	case key == d.peer && after == 0:
		page, err := d.stateLogs.EventsPage(ctx, key, after)
		page.Events, page.Last, page.More = page.Events[:1], 20, true
		return page, err
	case key != d.held:
		select {
		case <-d.release:
		case <-ctx.Done():
			return dispatch.EventPage{}, ctx.Err()
		}
	}
	return d.stateLogs.EventsPage(ctx, key, after)
}

func TestOneIssuesPageDeadlineLeavesTheOtherReadersToFinish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	keys := make([]string, 0, checkStatesReaders+1)
	for index := range checkStatesReaders + 1 {
		keys = append(keys, fmt.Sprintf("ACME-%d", 101+index))
	}
	held, peer, queued := keys[0], keys[1], keys[checkStatesReaders]
	client := &heldPageLogs{stateLogs: &stateLogs{logs: map[string][]json.RawMessage{
		held: {passedAt(t, held, 10, 1, statesHeadOne, "k1", "k1")},
		peer: {passedAt(t, peer, 20, 1, statesHeadTwo, "k1", "k1", "k2"), passedAt(t, peer, 21, 2, statesHeadTwo, "k2", "k1", "k2")},
	}}, held: held, peer: peer, queued: queued, release: make(chan struct{})}
	client.holding.Store(true)
	pool, w := checkStatesRig(t, client)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for _, key := range keys {
			if err := seedCheckStateIssue(ctx, tx, records, acmeIssue(key, phase.Implementing, "in_progress")); err != nil {
				return err
			}
		}
		return nil
	})

	err := w.catchUpCheckStates(ctx)
	var transient *dispatch.TransientError
	if !errors.As(err, &transient) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the attempt whose read of %s's page ran past its deadline = %v, want the page's deadline as an error the boot's readiness runs the catch-up again after (dispatch.TransientError)", held, err)
	}
	if got, want := heldStates(t, pool, peer, statesHeadTwo), []string{"k1=yes", "k2=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, peer) != 21 {
		t.Fatalf("after the attempt %s holds %v at cursor %d, want %v at 21: the deadline of %s's page frees its reader's slot to %s, queued behind %d readers, and leaves the readers that hold the other slots to finish reading their logs in the same attempt",
			peer, got, statesCursor(t, pool, peer), want, held, queued, checkStatesReaders)
	}

	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the next attempt: %v", err)
	}
	if got, want := heldStates(t, pool, held, statesHeadOne), []string{"k1=yes"}; !slices.Equal(got, want) || statesCursor(t, pool, held) != 10 {
		t.Fatalf("after the next attempt %s holds %v at cursor %d, want %v at 10", held, got, statesCursor(t, pool, held), want)
	}
	if got, want := client.readsOf(peer), []string{peer + ">0", peer + ">20"}; !slices.Equal(got, want) {
		t.Fatalf("the reads of %s's log = %v, want %v: the next attempt reads only the issue whose page ran past its deadline", peer, got, want)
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
			log = append(log, passedAt(t, "ACME-1", seq, int64(2*page+at+1), statesHeadOne, checks[2*page+at], checks...))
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

func refuseCheckState(t *testing.T, pool *store.Pool, check string) (lift func()) {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_check_state() returns trigger language plpgsql as $$
			begin raise exception 'the store refuses the state of %', new.check_id; end $$`,
		`create trigger refuse_check_state before insert or update on check_states for each row
			when (new.check_id = '` + check + `') execute function refuse_check_state()`,
	} {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("have the store refuse the state of %s: %v", check, err)
		}
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(context.Background(), `drop trigger refuse_check_state on check_states`); err != nil {
			t.Fatalf("have the store take the state of %s again: %v", check, err)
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
		return err == nil && pulls["legion-go-ACME-dispatch"] > 0 && pulls["legion-go-ACME-github"] > 0 && pulls["legion-go-ACME-wake"] > 0 &&
			pulls["legion-go-ACME-kept"] > 0
	})
}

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
		lift := refuseCheckState(t, r.pool, "k1")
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

func TestTheCheckStatesCatchUpHoldsTheStatesAgainAfterTheWayBackAndTheRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	client := &stateLogs{logs: map[string][]json.RawMessage{"ACME-1": {
		passedAt(t, "ACME-1", 10, 1, statesHeadOne, "k1", "k1", "k2"), passedAt(t, "ACME-1", 11, 2, statesHeadOne, "k2", "k1", "k2"),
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

	for _, file := range []string{checkStatesSerialMigrationFile, checkStatesCursorMigrationFile, checkStatesMigrationFile} {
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
	if applied, err := st.Migrate(ctx); err != nil || applied != 3 {
		t.Fatalf("the roll-forward's migrate applied %d, %v; want the check states' three migrations alone", applied, err)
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
