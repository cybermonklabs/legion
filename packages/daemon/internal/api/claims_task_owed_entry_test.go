package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func owedEntryStarts(t *testing.T, h *harness, role claim.Role) int {
	t.Helper()
	var starts int
	if err := h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox where kind = 'supervise'
		and issue = 'LEGION-208' and payload->>'op' = 'start' and payload->>'role' = $1`, string(role)).Scan(&starts); err != nil {
		t.Fatalf("count the %s's starts: %v", role, err)
	}
	return starts
}

func testerBehindItsEntry(t *testing.T) (*harness, liveClaim) {
	t.Helper()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:entry-1", "test LEGION-208", 1, 1)
	tester.betweenTurns(t)
	if given, run := tester.claimNow(t).GivenEntryOf(claim.RoleTester), entryRunOf(t, h, "LEGION-208", claim.RoleTester); given != 1 || run.Entry.Entry != 2 {
		t.Fatalf("the tester was given entry %d under a run at entry %d, want 1 under 2: the case's own premise", given, run.Entry.Entry)
	}
	return h, tester
}

func TestClaimTaskQueuesAWorkerBehindItsEntryThatEntrysStart(t *testing.T) {
	h, tester := testerBehindItsEntry(t)
	tester.owesNothing(t)

	before := len(statusLines(t, h, claimTaskLogMessage))
	if got := tester.task(t); got != (taskAnswer{}) {
		t.Fatalf("the tester behind its entry was answered %+v, want no task: its entry's start comes as a delivery", got)
	}
	entries := statusLines(t, h, claimTaskLogMessage)
	if len(entries) != before+1 {
		t.Fatalf("the ask wrote %d entries, want one", len(entries)-before)
	}
	wantEntry(t, entries[before], tester, "D7", "")
	_, start := queuedStart(t, h, "LEGION-208", claim.RoleTester)
	if start.Entry != 2 || start.Task != "work this phase entry" || start.Generation != 1 || start.Phase != phase.Testing {
		t.Fatalf("the ask queued %+v, want the start of entry 2 with that entry's task", start)
	}
	if got := tester.task(t); got != (taskAnswer{}) || owedEntryStarts(t, h, claim.RoleTester) != 1 {
		t.Fatalf("the second ask was answered %+v with %d tester starts queued, want no task and the one start", got, owedEntryStarts(t, h, claim.RoleTester))
	}

	if entry := takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester); entry != 2 {
		t.Fatalf("the tester took entry %d, want 2", entry)
	}
	tester.owes(t, "the testing phase of LEGION-208")
}

func lockWaitsOfAsks(t *testing.T, h *harness) int {
	t.Helper()
	var waits int
	if err := h.store.Pool().QueryRow(context.Background(), `select count(distinct l.pid) from pg_locks l
		join pg_stat_activity a on a.pid = l.pid
		where not l.granted and a.datname = current_database()
			and (a.query like '%legion_take_trees%' or a.query like '%issue_claims as materialized%')`).Scan(&waits); err != nil {
		t.Fatalf("count the asks that wait on a lock: %v", err)
	}
	return waits
}

func TestClaimTaskTwoAsksOfAWorkerBehindItsEntryQueueOneStart(t *testing.T) {
	h, tester := testerBehindItsEntry(t)
	ctx := context.Background()
	held, err := h.store.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the transaction that holds the outbox: %v", err)
	}
	defer func() { _ = held.Rollback(ctx) }()
	if _, err := held.Exec(ctx, `lock table outbox in share mode`); err != nil {
		t.Fatalf("hold the outbox against writes: %v", err)
	}
	codes := make([]int, 2)
	bodies := make([]string, 2)
	var asks sync.WaitGroup
	for i := range codes {
		asks.Go(func() {
			recorder := h.requestUnsettled(http.MethodPost, "/legion/v1/claims/task",
				map[string]string{"claimToken": string(tester.token), "sessionId": tester.session, "secret": tester.secret}, nil)
			codes[i], bodies[i] = recorder.Code, strings.TrimSpace(recorder.Body.String())
		})
	}
	deadline := time.Now().Add(30 * time.Second)
	for lockWaitsOfAsks(t, h) < 2 {
		if time.Now().After(deadline) {
			_ = held.Rollback(ctx)
			asks.Wait()
			t.Fatalf("UNKNOWN: the two asks never both waited on a lock (%d do), so the case's premise, both in flight at once, was not reached", lockWaitsOfAsks(t, h))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("let the outbox go: %v", err)
	}
	asks.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Fatalf("ask %d = %d %s, want 200", i+1, code, bodies[i])
		}
	}
	if starts := owedEntryStarts(t, h, claim.RoleTester); starts != 1 {
		t.Fatalf("two asks of one claim behind its entry, in flight at once, queued %d tester starts, want 1", starts)
	}
}

func lockRetriesOf(t *testing.T, operation string) func() []string {
	t.Helper()
	var logged testlog.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return func() []string {
		var retries []string
		for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
			var entry struct {
				Msg       string `json:"msg"`
				Operation string `json:"operation"`
			}
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == "tree lock: retrying transaction" && entry.Operation == operation {
				retries = append(retries, line)
			}
		}
		return retries
	}
}

func TestClaimTaskQueuesARootArchitectBehindItsEntryThatEntrysStart(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	retries := lockRetriesOf(t, "queue the start of a claim's owed entry")
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)})
	}); err != nil {
		t.Fatalf("give LEGION-208 a slot: %v", err)
	}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	takeTask(t, h, architect.token, "outbox:architect-1", "design LEGION-208", 1, 1)
	architect.betweenTurns(t)
	seedEntry(t, h, "LEGION-208", claim.RoleArchitect, 2)
	if given, entry := architect.claimNow(t).GivenEntryOf(claim.RoleArchitect), roleEntry(t, h, "LEGION-208", claim.RoleArchitect); given != 1 || entry != 2 {
		t.Fatalf("the architect was given entry %d under a row at entry %d, want 1 under 2: the case's own premise", given, entry)
	}

	if got := architect.task(t); got != (taskAnswer{}) {
		t.Fatalf("the architect behind its entry was answered %+v, want no task: its entry's start comes as a delivery", got)
	}
	row, start := queuedStart(t, h, "LEGION-208", claim.RoleArchitect)
	if start.Entry != 2 || start.Task == "" {
		t.Fatalf("the ask queued %+v, want the architect's start of entry 2", start)
	}
	if got := architect.task(t); got != (taskAnswer{}) || owedEntryStarts(t, h, claim.RoleArchitect) != 1 {
		t.Fatalf("the second ask was answered %+v with %d architect starts queued, want no task and the one start", got, owedEntryStarts(t, h, claim.RoleArchitect))
	}

	if entry := takeStart(t, h, architect.token, "LEGION-208", claim.RoleArchitect); entry != 2 {
		t.Fatalf("the architect took entry %d, want 2", entry)
	}
	architect.betweenTurns(t)
	if _, err := h.store.Pool().Exec(context.Background(), `delete from outbox where id = $1`, row); err != nil {
		t.Fatalf("drop the start the architect took: %v", err)
	}
	if got := architect.task(t); got != (taskAnswer{}) || owedEntryStarts(t, h, claim.RoleArchitect) != 0 {
		t.Fatalf("the architect level with its entry was answered %+v with %d architect starts queued, want no task and no start",
			got, owedEntryStarts(t, h, claim.RoleArchitect))
	}
	if logged := retries(); len(logged) != 0 {
		t.Fatalf("the architect's asks logged %d lock retries, want none: %q", len(logged), logged)
	}
}

func rootArchitectBeforeItsFirstEntry(t *testing.T) (*harness, liveClaim) {
	t.Helper()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)})
	}); err != nil {
		t.Fatalf("give LEGION-208 a slot: %v", err)
	}
	token, boot := h.launchIn("LEGION-208", "LEGION-208", claim.RoleArchitect)
	session := "ses_architect_LEGION-208"
	architect := liveClaim{h: h, token: token, session: session, secret: h.registered(boot, session).Secret, tree: "LEGION-208", issue: "LEGION-208"}
	machine := machineOf(t, architect)
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: session}); err != nil {
		t.Fatalf("ready %s: %v", token, err)
	}
	seedEntry(t, h, "LEGION-208", claim.RoleArchitect, 0)
	if held, entry := architect.claimNow(t), roleEntry(t, h, "LEGION-208", claim.RoleArchitect); held.State != supervise.StateReady ||
		held.GivenEntryOf(claim.RoleArchitect) != 0 || entry != 0 {
		t.Fatalf("the architect is %s, given entry %d under a row at entry %d, want ready, given 0 under 0: the case's own premise",
			held.State, held.GivenEntryOf(claim.RoleArchitect), entry)
	}
	return h, architect
}

func TestClaimTaskRaisesTheFirstEntryOfALiveRootArchitectWhoseRowNamesNoEntryAndQueuesItsStartOnce(t *testing.T) {
	h, architect := rootArchitectBeforeItsFirstEntry(t)
	retries := lockRetriesOf(t, "queue the start of a claim's owed entry")

	if got := architect.task(t); got != (taskAnswer{}) {
		t.Fatalf("the architect whose row names no entry was answered %+v, want no task: its first entry's start comes as a delivery", got)
	}
	raised := roleEntry(t, h, "LEGION-208", claim.RoleArchitect)
	if _, start := queuedStart(t, h, "LEGION-208", claim.RoleArchitect); raised == 0 || start.Entry != raised || start.Task == "" {
		t.Fatalf("the ask raised the row to entry %d and queued %+v, want the row's first entry raised and that entry's start", raised, start)
	}
	if got := architect.task(t); got != (taskAnswer{}) || owedEntryStarts(t, h, claim.RoleArchitect) != 1 ||
		roleEntry(t, h, "LEGION-208", claim.RoleArchitect) != raised {
		t.Fatalf("the second ask was answered %+v with %d architect starts queued and the row at entry %d, want no task, the one start and entry %d",
			got, owedEntryStarts(t, h, claim.RoleArchitect), roleEntry(t, h, "LEGION-208", claim.RoleArchitect), raised)
	}
	if logged := retries(); len(logged) != 0 {
		t.Fatalf("the architect's asks logged %d lock retries, want none: %q", len(logged), logged)
	}
}

// The pass holds the issue's row, as one that admits the root does, and asks for what the root is owed once the request
// waits. The architect has no row in this run yet, so the request inserts one, and that needs the issue's row.
func TestClaimTaskOfARootArchitectAndAPassOfAdmissionDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()
	h, architect := rootArchitectBeforeItsFirstEntry(t)
	records := record.NewStore()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "delete from phases where issue = 'LEGION-208' and role = 'architect'"); err != nil {
			return err
		}
		return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-208", Ref: "dispatch://LEGION-208/ask/ask-1",
			Decision: record.DecisionAskAnswered, Actor: "user:alice", At: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)})
	}); err != nil {
		t.Fatalf("drop the architect's row and keep a decision for LEGION-208: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	if err := store.TransactAdmission(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "select 1 from issues where key = 'LEGION-208' for update"); err != nil {
			return err
		}
		go func() {
			answered <- h.requestUnsettled(http.MethodPost, "/legion/v1/claims/task",
				map[string]string{"claimToken": string(architect.token), "sessionId": architect.session, "secret": architect.secret}, nil)
		}()
		testwait.Eventually(t, "the request to wait for the pass, or to end", func() bool {
			var waiting int
			err := h.store.Pool().QueryRow(t.Context(), "select count(*) from pg_stat_activity where datname = current_database() and "+lockwaittest.Waiting).Scan(&waiting)
			return len(answered) == 1 || err == nil && waiting == 1
		})
		if len(answered) == 1 {
			t.Error("the request ended during the pass")
		}
		_, _, err := records.UnclaimedKept(ctx, tx, "LEGION-208")
		return err
	}); err != nil {
		t.Errorf("the pass that asks for what the root is owed ended with %v", err)
	}
	select {
	case got := <-answered:
		if got.Code != http.StatusOK {
			t.Errorf("the request was answered %d %s, want 200", got.Code, strings.TrimSpace(got.Body.String()))
		}
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatal("the request did not end after the pass")
	}
	if starts := owedEntryStarts(t, h, claim.RoleArchitect); starts != 1 {
		t.Errorf("the request queued %d starts of the architect, want one", starts)
	}
}
