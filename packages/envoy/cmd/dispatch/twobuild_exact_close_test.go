//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestExactCloseDrainsBeforeRollback(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	_, currentSource := twoBuildCurrentSource(t)
	dispatchSlots.reserve(t, 2)
	const measuredPredecessor = "d8e9c87e2c6ca5d54643a1ab2a618ea4155d249a"
	const specText = "# Spec\n\n:::requirement{#ship}\nShip together.\n:::\n"
	const offerText = `{"kind":"exact_edit","question":"How should we ship?","options":[{"label":"Split","exact_edit":{"replacements":[{"block_id":"ship","before":"Ship together.","after":"Ship separately."}]}},{"label":"Keep"}]}`
	const retract = `{"kind":"retracted","reason":"The release no longer needs a wording change."}`
	const close = `{"status":"done"}`
	ctx := t.Context()
	pool := builds.database.Pool
	settlementSettings := map[string]string{
		"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SETTLE_DELAY": "1h", "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": "1h",
	}
	current := builds.startCurrent(t, map[string]string{
		"DISPATCH_EXACT_EDIT_OFFERS": "on",
		"DISPATCH_TEST_HOOKS":        "1", "DISPATCH_TEST_SETTLE_DELAY": "1h", "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": "1h",
	})
	project := uniqueProjectKey(t, "DRN")
	current.createProject(t, project, "Exact choice rollback")
	setup := func(title string) (string, string) {
		t.Helper()
		issue, spec := current.createIssueIn(t, project, title, specText)
		checks := uploadExcerptDoc(t, current, issue, "verification.md", "# Verification\n\nRead the release.\n")
		for _, artifact := range []string{spec, checks.ID} {
			current.call(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", `{"state":"approved"}`, http.StatusCreated)
		}
		raw := current.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", offerText, http.StatusCreated)
		var ask model.Ask
		if err := json.Unmarshal(raw, &ask); err != nil || ask.ID == "" || len(ask.Options) < 1 || ask.Options[0].ExactEdit == nil {
			t.Fatalf("create the exact rollback fixture: %s (%v)", raw, err)
		}
		return issue, ask.ID
	}
	legacyIssue, legacyAsk := setup("Unsupported predecessor close")
	drainIssue, drainAsk := setup("Supported compatible drain")
	memo := uploadExcerptDoc(t, current, legacyIssue, "notes.md",
		"# Notes\n\n:::ask{#handover urgency=\"med\" multiple=\"false\"}\nWho will take the release?\n:::\n")
	request := func(p *dispatchProcess, issue, key, body string) httpAnswer {
		t.Helper()
		header := asUser(dispatchTestLogin)
		header.Set(contracts.IdempotencyKeyHeader, key)
		return p.send(t, http.MethodPatch, "/api/v1/issues/"+issue, body, header)
	}
	status := func(p *dispatchProcess, issue string, closed bool) model.Issue {
		t.Helper()
		var got model.Issue
		getJSON(t, p, "/api/v1/issues/"+issue, &got)
		if got.Key != issue || (got.Status == "done") != closed {
			t.Fatalf("issue %s: status %s, closed expected %v", got.Key, got.Status, closed)
		}
		return got
	}
	heldCount := func(want int) {
		t.Helper()
		var all, held int
		if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where state = 'open')
			from asks where options @> '[{"exact_edit":{}}]'`).Scan(&all, &held); err != nil || all != 2 || held != want {
			t.Fatalf("isolated board has %d exact offers, %d open, want 2 and %d (%v)", all, held, want, err)
		}
	}
	heldCount(2)
	previous := builds.startPrevious(t, settlementSettings)
	priorCommit := defectsServerCommit(t, previous)
	if priorCommit != builds.build.commit {
		t.Fatalf("predecessor endpoint served %s, want %s", priorCommit, builds.build.commit)
	}
	settlementOf := func(wantPending, wantOpened, wantClosed int) {
		t.Helper()
		var pending, opened, closed int
		if err := pool.QueryRow(ctx, `select
			(select count(*) from doc_settlements_pending where artifact_id=$1),
			(select count(*) from events where issue_key=$2 and type='ask.opened' and payload->>'block_id'='handover'),
			(select count(*) from events where issue_key=$2 and type='issue.closed')`, memo.ID, legacyIssue).
			Scan(&pending, &opened, &closed); err != nil || pending != wantPending || opened != wantOpened || closed != wantClosed {
			t.Fatalf("legacy fixture: pending settlement %d, handover opened %d, issue closed %d; want %d, %d, %d (%v)",
				pending, opened, closed, wantPending, wantOpened, wantClosed, err)
		}
	}
	settlementOf(1, 0, 0)
	legacyBefore := status(previous, legacyIssue, false)
	fenceSQLState := ""
	if priorCommit == measuredPredecessor {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		_, rejected := tx.Exec(ctx, `update asks set state = 'resolved',
			resolution = '{"kind":"withdrawn","reason":"The issue closed."}' where id = $1`, legacyAsk)
		pgErr := store.ReadSQLState(rejected).PgError()
		if pgErr == nil || pgErr.Code != "23514" ||
			!strings.Contains(pgErr.Where, "dispatch_fence_exact_ask()") {
			t.Fatalf("withdrawing the held choice without an exact protocol must hit its database fence: %v", rejected)
		}
		fenceSQLState = pgErr.Code
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	beforeLog := len(previous.Output.String())
	old := request(previous, legacyIssue, "legacy-exact-close", close)
	if old.status < 400 || status(previous, legacyIssue, false).LastSeq <= legacyBefore.LastSeq {
		t.Fatalf("the first close must have committed the memo settlement and refused the status write: %s", old)
	}
	if fenceSQLState != "" && (old.status != http.StatusInternalServerError || old.code() != "INTERNAL" ||
		!strings.Contains(previous.Output.String()[beforeLog:], "error.sqlstate="+fenceSQLState)) {
		t.Fatalf("the earlier writer must surface the database fence's SQLSTATE %s after settling: %s\n%s",
			fenceSQLState, old, previous.Output.String()[beforeLog:])
	}
	settlementOf(0, 1, 0)
	heldCount(2)
	legacyKey := func() (committed, recovery, answered bool, status int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select committed_at is not null, recovery is not null, response is not null, coalesce(status, 0)
			from request_keys where idempotency_key='legacy-exact-close'`).Scan(&committed, &recovery, &answered, &status); err != nil {
			t.Fatalf("read predecessor's refused key: %v", err)
		}
		return
	}
	committed, recovery, answered, storedStatus := legacyKey()
	t.Logf("legacy control: build %s, HTTP %s, SQLSTATE %s, key committed %t, recovery %t, stored answer %t, stored status %d",
		priorCommit, old, fenceSQLState, committed, recovery, answered, storedStatus)
	if priorCommit == measuredPredecessor && (!committed || recovery || answered || storedStatus != 0) {
		t.Fatal("the measured predecessor did not exhibit the settlement-only committed key")
	}
	current.call(t, http.MethodPost, "/api/v1/asks/"+legacyAsk+"/resolve", retract, http.StatusOK)
	if priorCommit == measuredPredecessor {
		if retry := request(previous, legacyIssue, "legacy-exact-close", close); retry.status != http.StatusConflict || retry.code() != "KEY_COMMITTED" {
			t.Fatalf("predecessor retry should show the stranded key after retraction: %s", retry)
		}
		if committed, recovery, answered, stored := legacyKey(); !committed || recovery || answered || stored != 0 {
			t.Fatalf("the retried legacy key changed after disposition: committed=%t recovery=%t answer=%t status=%d",
				committed, recovery, answered, stored)
		}
	}
	status(previous, legacyIssue, false)
	settlementOf(0, 1, 0)
	stop(t, previous)
	waitForThePreviousBuildToLeaveTheFleet(t, builds)
	stop(t, current)
	current = builds.startCurrent(t, nil)
	if currentSource != priorCommit && defectsServerCommit(t, current) != currentSource {
		t.Fatalf("compatible listener must serve the exact tested source %s", currentSource)
	}
	if fleet := builds.fleet(t); fleet.live != 1 {
		t.Fatalf("the drain must have one live compatible listener: %+v", fleet)
	}
	current.call(t, http.MethodPost, "/api/v1/issues/"+drainIssue+"/asks", offerText, http.StatusConflict)
	heldCount(1)
	before := status(current, drainIssue, false)
	waiting := request(current, drainIssue, "compatible-held-close", close)
	if waiting.status != http.StatusConflict || waiting.code() != "EXACT_OFFER_OPEN" || status(current, drainIssue, false).LastSeq != before.LastSeq {
		t.Fatalf("compatible close did not retain the pending decision: %s", waiting)
	}
	var blocker struct {
		Guard json.RawMessage `json:"exact_offer"`
	}
	if err := json.Unmarshal(waiting.body, &blocker); err != nil || len(blocker.Guard) == 0 {
		t.Fatalf("compatible refusal did not carry the original close basis: %s (%v)", waiting, err)
	}
	current.call(t, http.MethodPost, "/api/v1/asks/"+drainAsk+"/resolve", retract, http.StatusOK)
	if replay := request(current, drainIssue, "compatible-held-close", close); replay.status != waiting.status || string(replay.body) != string(waiting.body) || replay.header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("identical retry should replay the refusal: %s", replay)
	}
	fresh := jsonBody(t, map[string]any{"status": "done_with_exact_basis", "expected_sequence": status(current, drainIssue, false).LastSeq, "exact_close": blocker.Guard})
	if landed := request(current, drainIssue, "compatible-fresh-close", fresh); landed.status != http.StatusOK {
		t.Fatalf("fresh guarded close after explicit disposition: %s", landed)
	}
	status(current, drainIssue, true)
	heldCount(0)
	var retracted int
	if err := pool.QueryRow(ctx, `select count(*) from asks
		where id = any($1::uuid[]) and state='resolved' and resolution->>'kind'='retracted'`,
		[]string{legacyAsk, drainAsk}).Scan(&retracted); err != nil || retracted != 2 {
		t.Fatalf("the two exact offers must have explicit dispositions before rollback: %d (%v)", retracted, err)
	}
	t.Logf("compatible drain: build %s, offers disabled, two retractions, zero open exact offers, one close", currentSource)
	stop(t, current)
	previous = builds.startPrevious(t, nil)
	if defectsServerCommit(t, previous) != priorCommit {
		t.Fatal("rollback endpoint did not serve the measured predecessor")
	}
	if fleet := builds.fleet(t); fleet.live != 1 {
		t.Fatalf("rollback must have one live predecessor listener: %+v", fleet)
	}
	ordinary, _ := previous.createIssueIn(t, project, "Ordinary work after rollback", "# Ordinary work\n")
	if priorCommit == measuredPredecessor {
		probe := jsonBody(t, map[string]any{"status": "done_with_exact_basis", "expected_sequence": status(previous, ordinary, false).LastSeq, "exact_close": blocker.Guard})
		if refused := request(previous, ordinary, "guard-consumer-control", probe); refused.status != http.StatusBadRequest || refused.code() != "INVALID_STATUS" {
			t.Fatalf("the older server must refuse the guarded close's status rather than discard its guard: %s", refused)
		}
		status(previous, ordinary, false)
	}
	if closed := request(previous, ordinary, "ordinary-after-drain", close); closed.status != http.StatusOK {
		t.Fatalf("ordinary close after rollback: %s", closed)
	}
	status(previous, ordinary, true)
	status(previous, drainIssue, true)
	heldCount(0)
	var closedEvents int
	if err := pool.QueryRow(ctx, `select count(*) from events where issue_key=$1 and type='issue.closed'`, drainIssue).Scan(&closedEvents); err != nil || closedEvents != 1 {
		t.Fatalf("the drained issue has %d committed close events, want one (%v)", closedEvents, err)
	}
}
