package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The near_copy_checks record: one row for each answer the near-copy gate gives a create, read
// back through GET /api/v1/near-copy-checks. Its fixtures are the gate tests' own, which score at
// the extremes or between the two bars wherever those bars stand.

func nearCopyChecksOf(t *testing.T, handler http.Handler, query url.Values) model.NearCopyChecksPage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/near-copy-checks?"+query.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("near-copy checks %v: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return decodeBody[model.NearCopyChecksPage](t, response)
}

func nearCopyCheckOf(t *testing.T, handler http.Handler, id string) model.NearCopyCheck {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/near-copy-checks/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("near-copy check %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return decodeBody[model.NearCopyCheck](t, response)
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// Every state of the gate leaves its row: the refusal, which writes nothing else anywhere, keeps
// the text it refused and what it named; each create that went in names its issue.
func TestNearCopyChecksRecordEveryAnswerOfTheGate(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	createDuplicateTestProject(t, handler, "TEST")
	title := "Astrolabe calibration drifts after a reseat"

	first := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": duplicateSpecAstrolabe,
	}))
	requireDuplicateRefusal(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": duplicateSpecAstrolabe,
	}))
	forced := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": duplicateSpecAstrolabe, "force": true,
	}))
	plain := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Orchard pickers cannot log a crate", "spec": duplicateSpecHarvest,
	}))

	page := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}})
	if page.Project != "TEST" || page.NextAfter != nil {
		t.Fatalf("page project = %q, next_after = %v", page.Project, page.NextAfter)
	}
	type want struct {
		outcome string
		issue   string
		force   bool
	}
	var got []want
	for _, check := range page.Checks {
		issue := ""
		if check.Issue != nil {
			issue = *check.Issue
		}
		got = append(got, want{check.Outcome, issue, check.Force})
	}
	expected := []want{
		{nearCopyPassed, first.Key, false},
		{nearCopyRefused, "", false},
		{nearCopyForced, forced.Key, true},
		{nearCopyPassed, plain.Key, false},
	}
	if len(got) != len(expected) {
		t.Fatalf("rows = %+v, want %+v", got, expected)
	}
	for index := range expected {
		if got[index] != expected[index] {
			t.Fatalf("row %d = %+v, want %+v (all rows %+v)", index, got[index], expected[index], got)
		}
	}
	// Every read answered, so each row, the refusal's too, ends at the score step and holds how
	// long its read took.
	for index, check := range page.Checks {
		if check.ReadMS == nil || *check.ReadMS < 0 || deref(check.ReadStage) != nearCopyStageScore {
			t.Fatalf("row %d holds read_ms set %t, read_stage %q, want a read time and %q",
				index, check.ReadMS != nil, deref(check.ReadStage), nearCopyStageScore)
		}
	}

	refused := page.Checks[1]
	if refused.Spec != nil || refused.Title != title {
		t.Fatalf("refused row on the page = title %q, spec %v, want its title and no spec", refused.Title, refused.Spec)
	}
	if refused.SpecSHA256 != sha256Hex(duplicateSpecAstrolabe) || refused.Reason != nil || refused.Parent != nil {
		t.Fatalf("refused row = %+v", refused)
	}
	if one := nearCopyCheckOf(t, handler, refused.ID); one.Spec == nil || *one.Spec != duplicateSpecAstrolabe ||
		one.ID != refused.ID || one.Outcome != nearCopyRefused || one.ReadMS == nil ||
		*one.ReadMS != *refused.ReadMS || deref(one.ReadStage) != nearCopyStageScore {
		t.Fatalf("refused row read by id = %+v, want it with the spec it refused and the page's read time and step", one)
	}
	if one := nearCopyCheckOf(t, handler, page.Checks[3].ID); one.Spec != nil || one.Issue == nil || *one.Issue != plain.Key {
		t.Fatalf("passed row read by id = %+v, want %s and no spec, which its issue holds", one, plain.Key)
	}
	if len(refused.Candidates) != 1 || refused.Candidates[0].Key != first.Key ||
		refused.Candidates[0].Title != title || refused.Candidates[0].Score < refused.RefuseScore {
		t.Fatalf("refused row's candidates = %+v, want %s at or above %v", refused.Candidates, first.Key, refused.RefuseScore)
	}
	if refused.RefuseScore != duplicateRefuseScore || refused.NudgeScore != duplicateNudgeScore {
		t.Fatalf("refused row's bars = %v and %v", refused.RefuseScore, refused.NudgeScore)
	}
	if refused.ActorKind == "" || refused.ActorID == "" {
		t.Fatalf("refused row names no actor: %+v", refused)
	}
	forcedRow := page.Checks[2]
	if forcedRow.Spec != nil || forcedRow.SpecSHA256 != sha256Hex(duplicateSpecAstrolabe) ||
		len(forcedRow.Candidates) == 0 || forcedRow.Candidates[0].Key != first.Key {
		t.Fatalf("forced row = %+v, want no spec and the issue it went past", forcedRow)
	}
	if plainRow := page.Checks[3]; len(plainRow.Candidates) != 0 || plainRow.Spec != nil {
		t.Fatalf("passed row of a text sharing nothing = %+v", plainRow)
	}
}

// A nudge is recorded as one, with the closest issue below the refusal bar.
func TestNearCopyChecksRecordANudge(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	fixture := newDuplicateVocabulary(t, handler, "NUDGE", (duplicateNudgeScore+duplicateRefuseScore)/2)

	nudged := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": fixture.project, "title": fixture.title, "spec": fixture.spec,
	}))
	page := nearCopyChecksOf(t, handler, url.Values{"project": {fixture.project}})
	if len(page.Checks) == 0 {
		t.Fatalf("project %s holds no near-copy check rows, want the nudged create's last", fixture.project)
	}
	last := page.Checks[len(page.Checks)-1]
	if last.Outcome != nearCopyNudged || last.Issue == nil || *last.Issue != nudged.Key {
		t.Fatalf("last row = %+v, want %s nudged", last, nudged.Key)
	}
	if len(last.Candidates) == 0 || last.Candidates[0].Key != fixture.candidate.Key ||
		last.Candidates[0].Score < duplicateNudgeScore || last.Candidates[0].Score >= duplicateRefuseScore {
		t.Fatalf("nudged row's candidates = %+v, want %s between the bars", last.Candidates, fixture.candidate.Key)
	}
}

// A create whose check did not answer is recorded as not made, with why; a create naming a
// GitHub issue runs no gate and leaves no row. Only the near-copy read is held: a lock
// on search_term_stats also stalls the later related-item check, which is not under test.
func TestNearCopyChecksRecordACheckNotMadeAndNoneForAnExternalCreate(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(fakeClockEpoch)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{clock: fake})
	createDuplicateTestProject(t, handler, "TEST")
	requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))
	requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"external": "owner/repo#41", "project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe,
	}))

	const bound = 200 * time.Millisecond
	served.duplicateBound = bound
	standIn := gateBoundStandIn{began: make(chan context.Context, 1)}
	served.beforeDuplicateRead = standIn.read
	deadline := fake.Now().Add(bound)
	answered := createIssueOnTheSide(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": duplicateSpecAstrolabe, "force": true,
	})
	testwait.Receive(t, "the forced create's gate read to begin", standIn.began)
	fake.AwaitArmedAt(t, "the forced create's gate bound", deadline)
	fake.Set(deadline)
	unchecked := requireCreatedIssue(t, testwait.Receive(t, "the forced create to answer unchecked", answered))

	page := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}})
	if len(page.Checks) != 2 {
		t.Fatalf("rows = %+v, want the first create's and the unchecked one's, none for the external create", page.Checks)
	}
	row := page.Checks[1]
	if row.Outcome != nearCopyNotMade || row.Reason == nil || *row.Reason != nearCopyNotMadeBound ||
		!row.Force || row.Issue == nil || *row.Issue != unchecked.Key || len(row.Candidates) != 0 {
		t.Fatalf("unchecked row = %+v", row)
	}
	// On the fake, the read time is exactly the bound, regardless of the time spent
	// writing the issue. The stand-in holds the connect step, before any SQL runs.
	if readMS, stage := row.ReadMS, deref(row.ReadStage); readMS == nil || *readMS != int(bound.Milliseconds()) ||
		stage != nearCopyStageConnect {
		t.Fatalf("unchecked row = %+v, want read_stage %q and read_ms %d", row, nearCopyStageConnect, bound.Milliseconds())
	}
}

// gateTermReadWaiting is the backend of this test's database whose term pick (relatedTermsSQL)
// waits for a lock on search_term_stats, or 0 when none does. It matches any term pick, the
// related-item check's too, so it names the gate's only before the gate's pick is cancelled.
func gateTermReadWaiting(t *testing.T, ctx context.Context, database *store.Store) int {
	t.Helper()
	var pid int
	err := database.Pool.QueryRow(ctx, `
		select l.pid from pg_locks l join pg_stat_activity a on a.pid = l.pid
		 where not l.granted and l.relation = 'search_term_stats'::regclass
		   and l.database = (select oid from pg_database where datname = current_database())
		   and a.query like '%search_document_text($2::text)%'
		 limit 1`).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the waiters on search_term_stats: %v", err)
	}
	return pid
}

// A read that does not answer names the step it was waiting at. The server clock is held and
// the test keeps its long statement_timeout so it can cancel the statement itself.
// It holds search_term_stats, sees the term pick wait for it, and cancels that statement
// (SQLSTATE 57014, nearCopyBoundHit). It releases the lock once the cancelled term pick has
// ended; the related-item check's term pick waits for the lock until then.
func TestNearCopyChecksRecordTheStepAReadWaitedAt(t *testing.T) {
	t.Parallel()
	trace := &statementTrace{}
	handler, database, _ := newTestServer(t, testServerOptions{
		clock: clocktest.Held(), duplicateBound: nearCopyVerdictBound(t), tracer: trace,
	})
	createDuplicateTestProject(t, handler, "STEP")
	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table search_term_stats in access exclusive mode"); err != nil {
		t.Fatalf("lock search_term_stats: %v", err)
	}
	mark := len(trace.recorded())
	answered := createIssueOnTheSide(t, handler, map[string]any{
		"project": "STEP", "title": "Astrolabe calibration drifts after a reseat", "spec": duplicateSpecAstrolabe,
	})
	ctx := testwait.Context(t)
	reader := testwait.Until(t, "the gate's term pick to wait for search_term_stats", func() (int, bool) {
		pid := gateTermReadWaiting(t, ctx, database)
		return pid, pid != 0
	})
	var cancelled bool
	if err := database.Pool.QueryRow(ctx, `select pg_cancel_backend($1)`, reader).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel the gate's term pick on backend %d: cancelled %t, %v", reader, cancelled, err)
	}
	// The lock is let go only once the cancelled statement has ended, so the read cannot take
	// the lock and answer instead. The test waits for that statement's end (statementTrace), not
	// for its backend to stop waiting: the related-item check's term pick can take the same backend
	// back from the pool and wait on the same lock, and it waits until the lock is let go.
	testwait.Until(t, "the cancelled term pick to end", func() (string, bool) {
		ended := slices.ContainsFunc(trace.recorded()[mark:], func(event statementTraceEvent) bool {
			return event.ended && event.err != nil && int(event.pid) == reader && event.sql == relatedTermsSQL
		})
		return fmt.Sprintf("the term pick on backend %d has ended with an error: %t", reader, ended), ended
	})
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release search_term_stats: %v", err)
	}
	created := requireCreatedIssue(t, testwait.Receive(t, "the create's answer", answered))

	page := nearCopyChecksOf(t, handler, url.Values{"project": {"STEP"}})
	if len(page.Checks) != 1 {
		t.Fatalf("rows = %+v, want the one create's", page.Checks)
	}
	row := page.Checks[0]
	if row.Outcome != nearCopyNotMade || deref(row.Reason) != nearCopyNotMadeBound || deref(row.Issue) != created.Key ||
		deref(row.ReadStage) != nearCopyStageTerms || row.ReadMS == nil {
		t.Fatalf("row = %+v (reason %q, read_stage %q, read_ms set %t), want %s not made, bound, at %q with a read time",
			row, deref(row.Reason), deref(row.ReadStage), row.ReadMS != nil, created.Key, nearCopyStageTerms)
	}
}

// createWaitsForNearCopyChecks reports whether a create's transaction waits for a lock on this
// test's near_copy_checks: a backend that holds the lock its issue insert took on issues and waits
// on near_copy_checks. A refusal's write runs outside any create transaction and holds no lock on
// issues, so it is never this backend.
func createWaitsForNearCopyChecks(t *testing.T, ctx context.Context, database *store.Store) bool {
	t.Helper()
	var waiting bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (
		  select 1 from pg_locks l
		   where not l.granted and l.relation = 'near_copy_checks'::regclass
		     and l.database = (select oid from pg_database where datname = current_database())
		     and exists (select 1 from pg_locks i
		                  where i.pid = l.pid and i.granted and i.relation = 'issues'::regclass))`,
	).Scan(&waiting); err != nil {
		t.Fatalf("read the waiters on near_copy_checks: %v", err)
	}
	return waiting
}

// A refusal is answered only once its row is written, so a count of refused rows misses no 409.
// While near_copy_checks cannot take a row, a near copy that would be refused goes in instead,
// unchecked: its answer names the issue the refusal would have named, and its row, written in the
// create's own transaction, waits for the table and commits with the create. The test moves
// the server's clock to the refusal write's bound while the write is blocked.
func TestNearCopyChecksARefusalThatCannotBeRecordedRefusesNothing(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(fakeClockEpoch)
	handler, database, _ := newTestServer(t, testServerOptions{clock: fake, duplicateBound: nearCopyVerdictBound(t)})
	createDuplicateTestProject(t, handler, "TEST")
	title := "Astrolabe calibration drifts after a reseat"
	first := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": duplicateSpecAstrolabe,
	}))

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table near_copy_checks in access exclusive mode"); err != nil {
		t.Fatalf("lock near_copy_checks: %v", err)
	}
	answered := createIssueOnTheSide(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": duplicateSpecAstrolabe,
	})
	firstWrite := awaitNearCopyInsert(t, database)
	end := fake.Now().Add(nearCopyRecordTimeout)
	fake.AwaitArmedAt(t, "the refusal record's bound", end)
	fake.Set(end)
	// Wait for both the cancellation and the create's own write before letting go of the table.
	awaitNearCopyInsertCancelled(t, database, firstWrite)
	ctx := testwait.Context(t)
	testwait.Until(t, "the create's transaction to wait for near_copy_checks", func() (bool, bool) {
		waiting := createWaitsForNearCopyChecks(t, ctx, database)
		return waiting, waiting
	})
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release near_copy_checks: %v", err)
	}
	response := testwait.Receive(t, "the create's answer once near_copy_checks is released", answered)

	created := requireCreatedIssue(t, response)
	suggestions := createdSuggestions(t, response)
	if suggestions.NearCopyCheck != nearCopyCheckUnrecorded(model.DuplicateCandidate{Key: first.Key, Title: title}) {
		t.Fatalf("create %s's near_copy_check = %q, want the unrecorded refusal of %s", created.Key,
			suggestions.NearCopyCheck, first.Key)
	}
	if suggestions.LikelyDuplicate != nil || len(suggestions.TitleMatches) != 0 {
		t.Fatalf("an unchecked create named issues as a nudge or a force: %#v %#v",
			suggestions.LikelyDuplicate, suggestions.TitleMatches)
	}
	if _, ok := rawCreatedPayload(t, handler, created.Key)["forced"]; ok {
		t.Fatalf("an unforced create carries a forced record")
	}
	var rows []model.NearCopyCheck
	for _, row := range nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}}).Checks {
		if row.Outcome == nearCopyRefused {
			t.Fatalf("a refused row was written for a create that went in: %+v", row)
		}
		if row.Issue != nil && *row.Issue == created.Key {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 || rows[0].Outcome != nearCopyNotMade || rows[0].Reason == nil ||
		*rows[0].Reason != nearCopyNotMadeUnrecorded || len(rows[0].Candidates) == 0 ||
		rows[0].Candidates[0].Key != first.Key {
		t.Fatalf("rows of %s = %+v, want one, not made and unrecorded, naming %s", created.Key, rows, first.Key)
	}
}

// A refusal whose insert landed though the server never learned it did is not answered: the create
// goes in, and its row, written in its transaction under the same id, replaces the refused one. So
// a committed create never keeps a refused row. The refused row put in place under the create's
// own id stands for that insert, and the refusal's write, which errs, for an answer the server
// could not read (putUnseenRefusal).
func TestNearCopyChecksARefusalRowTheServerCannotConfirmGivesWayToTheCreate(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	createDuplicateTestProject(t, handler, "TEST")
	title := "Astrolabe calibration drifts after a reseat"
	first := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": duplicateSpecAstrolabe,
	}))

	const id = "6f1e2d3c-4b5a-4978-8a1b-2c3d4e5f6a7b"
	putUnseenRefusal(t, database, id, title)
	served.nearCopyRowID = func() string { return id }

	created := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": duplicateSpecAstrolabe,
	}))

	var rows []model.NearCopyCheck
	for _, row := range nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}}).Checks {
		if row.Outcome == nearCopyRefused {
			t.Fatalf("a refused row stands beside the create it did not stop: %+v", row)
		}
		if row.ID == id {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("rows under %s = %+v, want the one create row that replaced the refusal", id, rows)
	}
	row := rows[0]
	if row.Outcome != nearCopyNotMade || row.Reason == nil || *row.Reason != nearCopyNotMadeUnrecorded ||
		row.Issue == nil || *row.Issue != created.Key || row.Spec != nil {
		t.Fatalf("row under %s = %+v, want %s not made, unrecorded, with no spec", id, row, created.Key)
	}
	if len(row.Candidates) == 0 || row.Candidates[0].Key != first.Key {
		t.Fatalf("row under %s names candidates %+v, want %s, the issue the refusal named", id, row.Candidates, first.Key)
	}
}

// putUnseenRefusal puts a refused row of title under id in project TEST and makes every later
// refusal's write err, as a refusal's insert that landed though the server never read its answer:
// the row stands, and the write the create waited on answers an error, not the row. A write that
// found the row and read it back as its own would rightly answer the 409.
func putUnseenRefusal(t *testing.T, database *store.Store, id, title string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into near_copy_checks
			(id, project_key, actor_kind, actor_id, outcome, force, title, spec, spec_sha256,
			 candidates, refuse_score, nudge_score)
		values ($1::uuid, 'TEST', 'user', 'alice', 'refused', false, $2, $3, $4, '[]', $5, $6)`,
		id, title, duplicateSpecAstrolabe, sha256Hex(duplicateSpecAstrolabe),
		duplicateRefuseScore, duplicateNudgeScore); err != nil {
		t.Fatalf("put the unseen refusal's row in place: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		create function near_copy_checks_lose_refusal() returns trigger language plpgsql as $$
		begin raise exception 'the refusal''s answer was lost'; end $$;
		create trigger near_copy_checks_lose_refusal before insert on near_copy_checks
		  for each row when (new.outcome = 'refused') execute function near_copy_checks_lose_refusal()
	`); err != nil {
		t.Fatalf("make the refusal's write err: %v", err)
	}
}

// A refusal's row whose COMMIT got no answer may have landed (CutAfterCommit forwards the COMMIT),
// so it makes the request's attempt durable, and no new attempt follows it with a create under
// another row id. A refusal's row whose write timed out before its COMMIT landed nothing, and the
// attempt stays free to run again.
func TestNearCopyChecksARefusalRowWhoseCommitHadNoAnswerMakesTheAttemptDurable(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	createDuplicateTestProject(t, handler, "TEST")
	readMS := 5
	check := &nearCopyCheck{outcome: nearCopyRefused, readMS: &readMS, readStage: nearCopyStageScore}
	row := func(id string) nearCopyCheckRow {
		return newNearCopyCheckRow(id, "TEST", model.Actor{Kind: "user", ID: "alice"},
			"Astrolabe calibration drifts after a reseat", duplicateSpecAstrolabe, "", check)
	}
	t.Run("unanswered commit", func(t *testing.T) {
		cut := &server{deps: Deps{Store: &store.Store{Pool: storetest.CutAfterCommit(t, database)}}}
		ctx, attempt := store.WithAttempt(t.Context())
		if cut.recordNearCopyRefusal(ctx, row("8b3c4d5e-6f7a-4b2c-8d3e-4f5a6b7c8d9e"), check) {
			t.Fatal("a refusal whose COMMIT had no answer was reported landed")
		}
		durable, reasons := attempt.Durable()
		if !durable || !slices.ContainsFunc(reasons, func(reason string) bool { return strings.Contains(reason, "COMMIT had no answer") }) {
			t.Fatalf("attempt durable=%t %q, want it durable for the row's unanswered COMMIT", durable, reasons)
		}
	})
	t.Run("write timed out before its commit", func(t *testing.T) {
		lock, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Rollback(context.Background())
		if _, err := lock.Exec(t.Context(), "lock table near_copy_checks in access exclusive mode"); err != nil {
			t.Fatal(err)
		}
		served := &server{deps: Deps{Store: database}}
		ctx, attempt := store.WithAttempt(t.Context())
		if served.recordNearCopyRefusal(ctx, row("9c4d5e6f-7a8b-4c3d-9e4f-5a6b7c8d9e0f"), check) {
			t.Fatal("a refusal whose insert timed out was reported landed")
		}
		if durable, reasons := attempt.Durable(); durable {
			t.Fatalf("attempt durable for %q, want it free to run again after a write that landed nothing", reasons)
		}
	})
}

// The create let in past a refusal it could not confirm writes its row in its own transaction:
// when that row cannot replace the refused one, the create is not admitted at all, and the refused
// row stands beside no issue. So the refusal and the issue never both stand.
func TestNearCopyChecksACreateWhoseRowCannotReplaceTheRefusalIsNotAdmitted(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	createDuplicateTestProject(t, handler, "TEST")
	title := "Astrolabe calibration drifts after a reseat"
	requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": duplicateSpecAstrolabe,
	}))

	const id = "7a2b3c4d-5e6f-4a1b-9c2d-3e4f5a6b7c8d"
	putUnseenRefusal(t, database, id, title)
	if _, err := database.Pool.Exec(t.Context(), `
		create function near_copy_checks_keep_refusal() returns trigger language plpgsql as $$
		begin raise exception 'the refused row cannot be replaced'; end $$;
		create trigger near_copy_checks_keep_refusal before update on near_copy_checks
		  for each row execute function near_copy_checks_keep_refusal()
	`); err != nil {
		t.Fatalf("make the refused row's replacement fail: %v", err)
	}
	served.nearCopyRowID = func() string { return id }

	response := createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": duplicateSpecAstrolabe,
	})
	if response.Code == http.StatusCreated || response.Code == http.StatusConflict {
		t.Fatalf("create whose row could not replace the refusal: status=%d body=%s, want an error",
			response.Code, response.Body.String())
	}
	var issues int
	var outcome string
	var issue *string
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from issues where project_key = 'TEST'), outcome, issue_key
		  from near_copy_checks where id = $1::uuid
	`, id).Scan(&issues, &outcome, &issue); err != nil {
		t.Fatalf("read TEST's issue count and the row under %s: %v", id, err)
	}
	if issues != 1 {
		t.Fatalf("TEST holds %d issues, want only the first: the create was admitted", issues)
	}
	if outcome != nearCopyRefused || issue != nil {
		t.Fatalf("row under %s = %s naming %v, want the refusal, naming no issue", id, outcome, issue)
	}
}

// The route pages by id, refuses a cursor that is no row of the project, and needs a project.
func TestNearCopyChecksPagesAndRefusesBadQueries(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{clock: clocktest.Held(), duplicateBound: nearCopyVerdictBound(t)})
	createDuplicateTestProject(t, handler, "TEST")
	createDuplicateTestProject(t, handler, "OTHER")
	for _, title := range []string{"Astrolabe drifts", "Weighbridge loses power", "Orchard crates pile up"} {
		requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{"project": "TEST", "title": title}))
	}
	requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{"project": "OTHER", "title": "Gnomon reseated"}))

	all := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}})
	if len(all.Checks) != 3 {
		t.Fatalf("TEST rows = %d, want 3", len(all.Checks))
	}
	first := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}, "limit": {"2"}})
	if len(first.Checks) != 2 || first.NextAfter == nil || *first.NextAfter != all.Checks[1].ID {
		t.Fatalf("first page = %+v", first)
	}
	second := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}, "limit": {"2"}, "after": {*first.NextAfter}})
	if len(second.Checks) != 1 || second.Checks[0].ID != all.Checks[2].ID || second.NextAfter != nil {
		t.Fatalf("second page = %+v", second)
	}
	after := databaseNow(t, database.Pool).Add(time.Second).UTC().Format(time.RFC3339)
	future := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}, "from": {after}})
	if len(future.Checks) != 0 || future.From == nil {
		t.Fatalf("a window after every row = %+v", future)
	}

	other := nearCopyChecksOf(t, handler, url.Values{"project": {"OTHER"}})
	if len(other.Checks) != 1 {
		t.Fatalf("OTHER rows = %d, want 1", len(other.Checks))
	}
	for name, query := range map[string]url.Values{
		"no project":            {},
		"another project's id":  {"project": {"TEST"}, "after": {other.Checks[0].ID}},
		"an id that is no id":   {"project": {"TEST"}, "after": {"TEST-1"}},
		"an empty window":       {"project": {"TEST"}, "from": {"2026-11-15T00:00:00Z"}, "to": {"2026-11-15T00:00:00Z"}},
		"a limit past the most": {"project": {"TEST"}, "limit": {"1001"}},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/near-copy-checks?"+query.Encode(), nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d body=%s, want 400", name, response.Code, response.Body.String())
		}
	}
	for id, want := range map[string]struct {
		status int
		code   string
	}{
		"6f1e2d3c-4b5a-4978-8a1b-2c3d4e5f6a7b": {http.StatusNotFound, "NEAR_COPY_CHECK_NOT_FOUND"},
		"TEST-1":                               {http.StatusBadRequest, "NEAR_COPY_CHECK_ID_INPUT"},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/near-copy-checks/"+id, nil, "alice")
		if response.Code != want.status || !strings.Contains(response.Body.String(), `"code":"`+want.code+`"`) {
			t.Errorf("near-copy check %s: status=%d body=%s, want %d %s", id, response.Code, response.Body.String(), want.status, want.code)
		}
	}
}

// nearCopyOutcomesOf is the outcome of each near_copy_checks row that names issue, read from the
// table itself.
func nearCopyOutcomesOf(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select outcome from near_copy_checks where issue_key = $1 order by created_at, id`, issue)
	if err != nil {
		t.Fatalf("read the rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var outcomes []string
	for rows.Next() {
		var outcome string
		if err := rows.Scan(&outcome); err != nil {
			t.Fatalf("read a row of %s: %v", issue, err)
		}
		outcomes = append(outcomes, outcome)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of %s: %v", issue, err)
	}
	return outcomes
}

// nearCopyInsert identifies one attempt even if a retry reuses its connection.
type nearCopyInsert struct {
	pid   int
	start time.Time
}

func awaitNearCopyInsert(t *testing.T, database *store.Store) nearCopyInsert {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, "the first near-copy insert waiting for the table lock", func() (nearCopyInsert, bool) {
		var first nearCopyInsert
		err := database.Pool.QueryRow(ctx, `
			select a.pid, a.query_start
			  from pg_locks l join pg_stat_activity a on a.pid = l.pid
			 where l.database = (select oid from pg_database where datname = current_database())
			   and l.relation = 'near_copy_checks'::regclass and not l.granted
			   and a.query like '%insert into near_copy_checks%'
			 order by a.query_start limit 1
		`).Scan(&first.pid, &first.start)
		if errors.Is(err, pgx.ErrNoRows) {
			return first, false
		}
		if err != nil {
			t.Fatalf("read the waiting inserts: %v", err)
		}
		return first, true
	})
}

func awaitNearCopyInsertCancelled(t *testing.T, database *store.Store, first nearCopyInsert) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the first near-copy insert to stop after cancellation", func() (bool, bool) {
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select from pg_stat_activity
			 where pid = $1 and query_start = $2 and state = 'active')
		`, first.pid, first.start).Scan(&waiting); err != nil {
			t.Fatalf("read the first attempt: %v", err)
		}
		return waiting, !waiting
	})
}

// A create's row held up past its second, here by a lock on near_copy_checks such as a migration
// takes on a table the insert locks, is tried once more in the background: the create answers at
// once, and the row is written once the lock is released. The test moves the server clock to
// the first attempt's deadline and holds the lock until that insert is cancelled.
func TestNearCopyChecksARowHeldUpPastItsSecondIsWrittenOnceTheLockIsReleased(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(fakeClockEpoch)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{clock: fake, duplicateBound: nearCopyVerdictBound(t)})
	createDuplicateTestProject(t, handler, "TEST")

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table near_copy_checks in access exclusive mode"); err != nil {
		t.Fatalf("lock near_copy_checks: %v", err)
	}
	answered := createIssueOnTheSide(t, handler, map[string]any{
		"project": "TEST", "title": "Orchard pickers cannot log a crate", "spec": duplicateSpecHarvest,
	})
	firstWrite := awaitNearCopyInsert(t, database)
	end := fake.Now().Add(nearCopyRecordTimeout)
	fake.AwaitArmedAt(t, "the first record attempt's bound", end)
	fake.Set(end)
	created := requireCreatedIssue(t, testwait.Receive(t, "the create's answer with the record still blocked", answered))
	if got := served.relatedRecordRetrying.Load(); got != 1 {
		t.Fatalf("records being retried after the create answered = %d, want 1 (its row's first attempt held up by the lock)", got)
	}
	awaitNearCopyInsertCancelled(t, database, firstWrite)
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release near_copy_checks: %v", err)
	}
	outcomes := testwait.Until(t, "the create's row written after the lock's release", func() ([]string, bool) {
		rows := nearCopyOutcomesOf(t, database, created.Key)
		return rows, len(rows) > 0
	})
	if len(outcomes) != 1 || outcomes[0] != nearCopyPassed {
		t.Fatalf("rows of %s = %v, want one, passed", created.Key, outcomes)
	}
}

// A write that finds a row under its id holding the very answer it writes - an earlier attempt that
// landed though nobody read its answer - has landed. Another answer under that id has not.
func TestNearCopyChecksAWriteThatFindsItsOwnRowHasLanded(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createDuplicateTestProject(t, handler, "TEST")
	passed := &nearCopyCheck{outcome: nearCopyPassed}
	row := newNearCopyCheckRow("8b3c4d5e-6f7a-4b2c-8d3e-4f5a6b7c8d9e", "TEST", model.Actor{Kind: "user", ID: "alice"},
		"Orchard pickers cannot log a crate", duplicateSpecHarvest, "", passed)
	row.issue = "TEST-9"
	for attempt := 1; attempt <= 2; attempt++ {
		if err := served.writeNearCopyCheck(context.Background(), database.Pool, row, passed); err != nil {
			t.Fatalf("attempt %d of one write: %v", attempt, err)
		}
	}
	if err := served.writeNearCopyCheck(context.Background(), database.Pool, row, &nearCopyCheck{outcome: nearCopyNudged}); err == nil {
		t.Fatalf("a write of another outcome under %s answered that it landed", row.id)
	}
	other := row
	other.issue = "TEST-10"
	if err := served.writeNearCopyCheck(context.Background(), database.Pool, other, passed); err == nil {
		t.Fatalf("a write naming another issue under %s answered that it landed", row.id)
	}
	if outcomes := nearCopyOutcomesOf(t, database, "TEST-9"); len(outcomes) != 1 || outcomes[0] != nearCopyPassed {
		t.Fatalf("rows of TEST-9 = %v, want the one passed row", outcomes)
	}
	if outcomes := nearCopyOutcomesOf(t, database, "TEST-10"); len(outcomes) != 0 {
		t.Fatalf("rows of TEST-10 = %v, want none", outcomes)
	}
}

// A create's row that cannot be written for a reason no retry cures is logged and dropped: the
// create still answers 201 and stands, with no row and no retry.
func TestNearCopyChecksARowThatCannotBeWrittenIsLoggedAndTheCreateStands(t *testing.T) {
	t.Parallel()
	logs, logger := serverLog()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{logger: logger})
	createDuplicateTestProject(t, handler, "TEST")
	for _, statement := range []string{
		`create function near_copy_checks_refuse_rows() returns trigger language plpgsql as $$
		begin raise exception 'near_copy_checks takes no row'; end $$`,
		`create trigger near_copy_checks_refuse_rows before insert on near_copy_checks
		  for each row execute function near_copy_checks_refuse_rows()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("make near_copy_checks refuse every row: %v", err)
		}
	}

	created := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Orchard pickers cannot log a crate", "spec": duplicateSpecHarvest,
	}))
	if got := served.relatedRecordRetrying.Load(); got != 0 {
		t.Fatalf("records being retried = %d, want 0: a row the table refuses is not tried again", got)
	}
	if outcomes := nearCopyOutcomesOf(t, database, created.Key); len(outcomes) != 0 {
		t.Fatalf("rows of %s = %v, want none", created.Key, outcomes)
	}
	var issues int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from issues where key = $1`, created.Key).Scan(&issues); err != nil {
		t.Fatalf("count the issue %s: %v", created.Key, err)
	}
	if issues != 1 {
		t.Fatalf("issue %s stands %d times, want once", created.Key, issues)
	}
	if lines := logs.Lines("the near-copy check's record was not written"); !strings.Contains(lines, "issue="+created.Key) ||
		!strings.Contains(lines, "near_copy_checks takes no row") {
		t.Fatalf("log lines of the lost row = %q, want one naming %s and the table's refusal", lines, created.Key)
	}
}
