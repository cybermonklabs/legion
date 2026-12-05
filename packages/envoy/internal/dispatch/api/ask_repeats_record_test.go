package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The ask repeat check's record, bound, failure, unrecorded and keyed-retry cases (R2 keyed
// retries and R3). The notes an ask create carries when its check did not answer are the words
// of the shared contract, so a test names them here rather than reading them from the code.

const (
	// askRepeatQ3 shares no word with askRepeatQ1 or askRepeatQ2.
	askRepeatQ3 = "Which beekeeper registry stores the swarm permits for the apiary season?"

	askRepeatNotePrefix = "the repeat check before this ask did not answer in "
	askRepeatNoteSuffix = ", so it was not checked against earlier answers and decisions"
	askRepeatNoteFailed = "the repeat check before this ask failed, so it was not checked against earlier answers and decisions"
)

// requireNoneOf fails t for each secret that body holds.
func requireNoneOf(t *testing.T, what, body string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(body, secret) {
			t.Errorf("%s leaked %q: %s", what, secret, body)
		}
	}
}

// refuseNearCopyRefusals makes every write of a refused near_copy_checks row err, as a refusal
// whose record cannot be written (putUnseenRefusal's trigger): rows of every other outcome, the
// unrecorded create's among them, are written as usual.
func refuseNearCopyRefusals(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`create function ask_repeat_lose_refusal() returns trigger language plpgsql as $$
		begin raise exception 'the refusal''s record was lost'; end $$`,
		`create trigger ask_repeat_lose_refusal before insert on near_copy_checks
		  for each row when (new.outcome = 'refused') execute function ask_repeat_lose_refusal()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("make the write of a refusal's record err: %v", err)
		}
	}
}

// recordNearCopyRefusals undoes refuseNearCopyRefusals.
func recordNearCopyRefusals(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`drop trigger ask_repeat_lose_refusal on near_copy_checks; drop function ask_repeat_lose_refusal()`); err != nil {
		t.Fatalf("let a refusal's record be written again: %v", err)
	}
}

// askNearCopyRowFor is the near_copy_checks row of kind ask that names askID, read through
// GET /api/v1/near-copy-checks as login.
func askNearCopyRowFor(t *testing.T, handler http.Handler, project, login, askID string) askNearCopyCheckWire {
	t.Helper()
	var held []string
	for _, row := range askNearCopyChecksV1(t, handler, project, login).Checks {
		if row.Kind == "ask" {
			held = append(held, row.Outcome+" ask "+deref(row.Ask))
			if deref(row.Ask) == askID {
				return row
			}
		}
	}
	t.Fatalf("project %s holds no near_copy_checks row of kind ask for ask %s (rows of kind ask: %v)", project, askID, held)
	return askNearCopyCheckWire{}
}

// requireNoteOf fails t unless the create's advice.suggestions.near_copy_check is want.
func requireNoteOf(t *testing.T, created askCreateWire, want string) {
	t.Helper()
	if created.Advice == nil || created.Advice.Suggestions == nil {
		t.Fatalf("create of ask %s carries no advice.suggestions, want near_copy_check %q", created.ID, want)
	}
	if got := created.Advice.Suggestions.NearCopyCheck; got != want {
		t.Fatalf("advice.suggestions.near_copy_check = %q, want %q", got, want)
	}
}

// ---------------------------------------------------------------------------
// R2: keyed retries
// ---------------------------------------------------------------------------

// A refusal is not kept under its key, so the same key and body run the check again with the
// access the caller has then: the parent's project taken from the caller's credential between
// the two, the retry names no match of that project and, with nothing else matching, creates
// the ask once.
func TestCreateAskRepeatKeyedRetryRunsTheCheckAgain(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	parent := seedAskProjectAndIssue(t, rig.handler, "KRPR", "Private parent", "Spec.\n")
	seedAskProjectAndIssue(t, rig.handler, "KRCH", "Child project", "Spec.\n")
	child := seedAskIssue(t, rig.handler, "KRCH", "Child under a private parent", parent.Key)
	const parentAnswer = "Keep the offset where the parent project keeps it."
	parentAskID, parentAskRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+parent.Key+"/asks",
		askRepeatQ1, parentAnswer, nil)
	rig.makeProjectPrivate(t, "KRPR", "alice")

	const session, key = "ses_keyed_retry", "ask-repeat-keyed-retry"
	token := rig.brokerToken(session, "alice", "KRCH", "KRPR")
	path := "/api/v1/issues/" + child.Key + "/asks"
	body := map[string]any{"question": askRepeatQ1}

	refusal := requireAskRepeatRefusal(t, rig.asBrokerKeyed(t, token, key, http.MethodPost, path, body))
	if refs := askCandidateRefs(refusal.Candidates); !slices.Equal(refs, []string{parentAskRef}) {
		t.Fatalf("first attempt's candidates = %v, want [%s]", refs, parentAskRef)
	}

	rig.updateBrokerProjects(token, session, "alice", "KRCH")
	retry := rig.asBrokerKeyed(t, token, key, http.MethodPost, path, body)
	if replayed(retry) {
		t.Fatalf("the retry was answered from a record the refusal left under its key: status=%d body=%s", retry.Code, retry.Body.String())
	}
	requireAnsweredAskCreate(t, retry)
	requireNoneOf(t, "the retry's answer", retry.Body.String(), parentAskID, parentAskRef, parentAnswer)
	if opened := countAskOpenedEvents(t, rig.handler, child.Key); opened != 1 {
		t.Fatalf("ask.opened events of %s = %d, want 1", child.Key, opened)
	}
}

// A replay of the forced request, under the key it was sent with, answers the same ask.
func TestCreateAskForcedUnderAFreshKeyCreatesOnce(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "FKEY", "Forced under a key", "Spec.\n")
	_, answeredRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)
	path := "/api/v1/issues/" + issue.Key + "/asks"

	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost, path,
		askBody(askRepeatQ1, nil), "agent-token", "ask-repeat-refused-key"))
	before := countAskOpenedEvents(t, handler, issue.Key)

	const key = "ask-repeat-forced-key"
	forcedBody := askBody(askRepeatQ1, map[string]any{"force": true})
	first := askSessionRequest(t, handler, http.MethodPost, path, forcedBody, "agent-token", key)
	created := requireAnsweredAskCreate(t, first)
	_, forced := askOpenedPayloadFor(t, handler, issue.Key, created.ID)
	if forced == nil || len(forced.Past) != 1 || forced.Past[0].Ref != answeredRef {
		t.Fatalf("the forced ask's ask.opened forced = %+v, want it past [%s]", forced, answeredRef)
	}

	again := askSessionRequest(t, handler, http.MethodPost, path, forcedBody, "agent-token", key)
	if !replayed(again) {
		t.Fatalf("a replay of the forced request was not answered from its key: status=%d body=%s", again.Code, again.Body.String())
	}
	if replay := requireCreatedAsk(t, again); replay.ID != created.ID {
		t.Fatalf("replay answered ask %s, want the ask %s the first request created", replay.ID, created.ID)
	}
	if after := countAskOpenedEvents(t, handler, issue.Key); after != before+1 {
		t.Fatalf("ask.opened events of %s = %d, want %d: the forced request made one ask", issue.Key, after, before+1)
	}
}

// ---------------------------------------------------------------------------
// R3: a refusal that cannot be recorded
// ---------------------------------------------------------------------------

// A refusal row that cannot be written, whose only candidate is an answered ask reserved to its
// author in the ask's own project: the ask goes in with a note that names no match, and the
// row's candidates hold none, the match standing in restricted_candidates.
func TestAnUnrecordedAsksNoteNamesNoAuthorReservedMatch(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "UNAR", "Unrecorded and reserved", "Spec.\n")
	const reservedAnswer = "Author-only offset rule."
	reservedID, reservedRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, reservedAnswer, nil)
	reserveAskForItsAuthor(t, database, reservedID, model.Actor{Kind: "user", ID: "alice"})
	author := mintPersonalToken(t, handler, "alice", "alice-unrecorded", nil)
	refuseNearCopyRefusals(t, database)

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, nil), author.Token, "")
	created := requireCreatedAsk(t, resp)
	if created.Advice == nil || created.Advice.Suggestions == nil || created.Advice.Suggestions.NearCopyCheck == "" {
		t.Fatalf("an ask whose refusal could not be recorded carries no near_copy_check note: %s", resp.Body.String())
	}
	note := created.Advice.Suggestions.NearCopyCheck
	requireNoneOf(t, "the note", note, reservedID, reservedRef, reservedAnswer)
	if !strings.Contains(note, "refusal") {
		t.Errorf("note = %q, want it to say that the refusal found a match it does not name", note)
	}

	row := askNearCopyRowFor(t, handler, "UNAR", "alice", created.ID)
	if row.Outcome != nearCopyNotMade || deref(row.Reason) != nearCopyNotMadeUnrecorded {
		t.Fatalf("row = %+v, want not_made, unrecorded", row)
	}
	if len(row.Candidates) != 0 {
		t.Errorf("row's candidates = %+v, want none: the reserved match is restricted", row.Candidates)
	}
	if len(row.RestrictedCandidates) != 1 || row.RestrictedCandidates[0].Key != reservedRef {
		t.Errorf("row's restricted_candidates = %+v, want [%s]", row.RestrictedCandidates, reservedRef)
	}
}

// A refusal row that cannot be written, whose only candidate is on a parent in another project:
// the ask goes in with a note that names no match, and a retry under the same key, once the
// caller has lost that project, answers the same ask and names none. With the row writable and
// the caller reading that project, the same question is refused naming that answer.
func TestAnUnrecordedAsksKeyedRetryNamesNoMatchOfAnotherProject(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	parent := seedAskProjectAndIssue(t, rig.handler, "UKRP", "Private parent", "Spec.\n")
	seedAskProjectAndIssue(t, rig.handler, "UKRC", "Child project", "Spec.\n")
	child := seedAskIssue(t, rig.handler, "UKRC", "Child under a private parent", parent.Key)
	const parentAnswer = "Unrecorded parent answer about the offset."
	parentAskID, parentAskRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+parent.Key+"/asks",
		askRepeatQ1, parentAnswer, nil)
	rig.makeProjectPrivate(t, "UKRP", "alice")

	const session, key = "ses_unrecorded_retry", "ask-repeat-unrecorded-retry"
	token := rig.brokerToken(session, "alice", "UKRC", "UKRP")
	path := "/api/v1/issues/" + child.Key + "/asks"
	body := map[string]any{"question": askRepeatQ1}
	secrets := []string{parentAskID, parentAskRef, parentAnswer}

	refuseNearCopyRefusals(t, rig.database)
	first := rig.asBrokerKeyed(t, token, key, http.MethodPost, path, body)
	created := requireCreatedAsk(t, first)
	if created.Advice == nil || created.Advice.Suggestions == nil || created.Advice.Suggestions.NearCopyCheck == "" {
		t.Fatalf("an ask whose refusal could not be recorded carries no near_copy_check note: %s", first.Body.String())
	}
	requireNoneOf(t, "the first answer", first.Body.String(), secrets...)

	rig.updateBrokerProjects(token, session, "alice", "UKRC")
	retry := rig.asBrokerKeyed(t, token, key, http.MethodPost, path, body)
	if !replayed(retry) {
		t.Fatalf("the retry was not answered from its key: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if replay := requireCreatedAsk(t, retry); replay.ID != created.ID {
		t.Fatalf("retry answered ask %s, want the ask %s the first attempt made", replay.ID, created.ID)
	}
	requireNoneOf(t, "the retry's answer", retry.Body.String(), secrets...)
	if opened := countAskOpenedEvents(t, rig.handler, child.Key); opened != 1 {
		t.Fatalf("ask.opened events of %s = %d, want 1", child.Key, opened)
	}

	// The control: the row writable and the caller reading the parent's project, the same
	// question is refused, naming that answer.
	recordNearCopyRefusals(t, rig.database)
	rig.updateBrokerProjects(token, session, "alice", "UKRC", "UKRP")
	refusal := requireAskRepeatRefusal(t, rig.asBrokerKeyed(t, token, "ask-repeat-unrecorded-control", http.MethodPost, path, body))
	if refs := askCandidateRefs(refusal.Candidates); !slices.Equal(refs, []string{parentAskRef}) {
		t.Fatalf("control's candidates = %v, want [%s]", refs, parentAskRef)
	}
}

// A forced create past an answer on a parent in a private project, then the caller's credential
// loses that project, then a retry under the same key: the same ask, replayed, no second ask or
// ask.opened, and nothing of that project's answer in what it answers. Before the credential
// loses the project, the same question without force is refused naming that answer.
func TestAForcedAsksKeyedRetryNamesNoMatchTheCallerLostAccessTo(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	parent := seedAskProjectAndIssue(t, rig.handler, "FLRP", "Private parent", "Spec.\n")
	seedAskProjectAndIssue(t, rig.handler, "FLRC", "Child project", "Spec.\n")
	child := seedAskIssue(t, rig.handler, "FLRC", "Child under a private parent", parent.Key)
	const parentAnswer = "Forced retry parent answer about the offset."
	parentAskID, parentAskRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+parent.Key+"/asks",
		askRepeatQ1, parentAnswer, nil)
	rig.makeProjectPrivate(t, "FLRP", "alice")

	const session, key = "ses_forced_retry", "ask-repeat-forced-retry"
	token := rig.brokerToken(session, "alice", "FLRC", "FLRP")
	path := "/api/v1/issues/" + child.Key + "/asks"
	secrets := []string{parentAskID, parentAskRef, parentAnswer}

	// The control, before the credential loses the project.
	refusal := requireAskRepeatRefusal(t, rig.asBroker(t, token, http.MethodPost, path, map[string]any{"question": askRepeatQ1}))
	if refs := askCandidateRefs(refusal.Candidates); !slices.Equal(refs, []string{parentAskRef}) {
		t.Fatalf("control's candidates = %v, want [%s]", refs, parentAskRef)
	}

	forcedBody := map[string]any{"question": askRepeatQ1, "force": true}
	first := rig.asBrokerKeyed(t, token, key, http.MethodPost, path, forcedBody)
	created := requireAnsweredAskCreate(t, first)
	requireNoneOf(t, "the forced create's answer", first.Body.String(), secrets...)

	rig.updateBrokerProjects(token, session, "alice", "FLRC")
	retry := rig.asBrokerKeyed(t, token, key, http.MethodPost, path, forcedBody)
	if !replayed(retry) {
		t.Fatalf("the retry was not answered from its key: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if replay := requireCreatedAsk(t, retry); replay.ID != created.ID {
		t.Fatalf("retry answered ask %s, want the ask %s the forced create made", replay.ID, created.ID)
	}
	requireNoneOf(t, "the retry's answer", retry.Body.String(), secrets...)
	if opened := countAskOpenedEvents(t, rig.handler, child.Key); opened != 1 {
		t.Fatalf("ask.opened events of %s = %d, want 1", child.Key, opened)
	}
}

// ---------------------------------------------------------------------------
// R3: the bound, a failure, a refusal that cannot be recorded
// ---------------------------------------------------------------------------

// awaitHeldRead waits for the check's read to begin, and fails at once if the create answered
// without one: a create that never reaches the check answers at once, and a wait for the read
// would then hold the test to the binary's deadline.
func awaitHeldRead(t *testing.T, what string, began <-chan context.Context, answered <-chan *httptest.ResponseRecorder) context.Context {
	t.Helper()
	type step struct {
		ctx   context.Context
		early *httptest.ResponseRecorder
	}
	got := testwait.Until(t, what, func() (step, bool) {
		select {
		case ctx := <-began:
			return step{ctx: ctx}, true
		case response := <-answered:
			return step{early: response}, true
		default:
			return step{}, false
		}
	})
	if got.early != nil {
		t.Fatalf("the create answered (status=%d) before %s: %s", got.early.Code, what, got.early.Body.String())
	}
	return got.ctx
}

// The check's read, held by beforeDuplicateRead past the bound, goes in unchecked: one ask, a
// note that names the bound, and the related-item check still answering.
func TestCreateAskGoesInUncheckedWhenTheRepeatCheckRunsPastItsBound(t *testing.T) {
	// Not parallel: a read held by gateBoundStandIn ends only with the fake clock's bound.
	fake := clocktest.New(fakeClockEpoch)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{clock: fake})
	issue := seedAskProjectAndIssue(t, handler, "ABND", "Check past its bound", "Spec.\n")
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)
	before := countAskOpenedEvents(t, handler, issue.Key)
	standIn := gateBoundStandIn{began: make(chan context.Context, 1)}
	served.beforeDuplicateRead = standIn.read

	bound := fake.Now().Add(duplicateGateTimeout)
	answered := startAskSessionRequest(t, t.Context(), handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token")
	gateCtx := awaitHeldRead(t, "the repeat check's read began", standIn.began, answered)
	fake.AwaitArmedAt(t, "the repeat check's bound", bound)
	if err := gateCtx.Err(); err != nil {
		t.Fatalf("the repeat check's read ended before its bound: %v", err)
	}
	fake.Set(bound)
	response := testwait.Receive(t, "the create's answer after the check's bound", answered)
	created := requireCreatedAsk(t, response)
	if ended := gateCtx.Err(); !errors.Is(ended, context.DeadlineExceeded) {
		t.Fatalf("the check's read ended with %v, want its bound's %v", ended, context.DeadlineExceeded)
	}
	requireNoteOf(t, created, askRepeatNotePrefix+duplicateGateTimeout.String()+askRepeatNoteSuffix)
	if created.Advice.Suggestions.Outcome == "" {
		t.Errorf("the related-item check answered no outcome: %s", response.Body.String())
	}
	if after := countAskOpenedEvents(t, handler, issue.Key); after != before+1 {
		t.Fatalf("ask.opened events of %s = %d, want %d: one ask", issue.Key, after, before+1)
	}
	if _, forced := askOpenedPayloadFor(t, handler, issue.Key, created.ID); forced != nil {
		t.Errorf("an unforced ask the check could not answer carries forced = %+v", forced)
	}
}

// askVisibilityLookupWaiting is the backend of this test's database whose read of what the caller
// may see (access.VisibleProjectsSQL) waits for a lock on access_group_members, or 0 when none
// does.
func askVisibilityLookupWaiting(t *testing.T, ctx context.Context, database *store.Store) int {
	t.Helper()
	var pid int
	err := database.Pool.QueryRow(ctx, `
		select l.pid from pg_locks l join pg_stat_activity a on a.pid = l.pid
		 where not l.granted and l.relation = 'access_group_members'::regclass
		   and l.database = (select oid from pg_database where datname = current_database())
		   and a.query like '%project access: VisibleProjectsSQL%'
		 limit 1`).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the waiters on access_group_members: %v", err)
	}
	return pid
}

// The caller's visibility lookup is a step of the check's read and runs inside its bound: held
// past it, here by a lock on a table the lookup reads and ended as a bound ends a statement
// (SQLSTATE 57014), the ask goes in unchecked, its row is not_made for time and it names no
// candidate.
func TestCreateAskGoesInUncheckedWhenTheVisibilityLookupRunsPastTheBound(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	issue := seedAskProjectAndIssue(t, handler, "VISB", "Lookup past the bound", "Spec.\n")
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)
	before := countAskOpenedEvents(t, handler, issue.Key)

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock transaction: %v", err)
	}
	t.Cleanup(func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table access_group_members in access exclusive mode"); err != nil {
		t.Fatalf("lock access_group_members: %v", err)
	}
	answered := startAskSessionRequest(t, t.Context(), handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token")
	ctx := testwait.Context(t)
	type hold struct {
		pid   int
		early *httptest.ResponseRecorder
	}
	held := testwait.Until(t, "the caller's visibility lookup to wait for access_group_members", func() (hold, bool) {
		select {
		case response := <-answered:
			return hold{early: response}, true
		default:
		}
		pid := askVisibilityLookupWaiting(t, ctx, database)
		return hold{pid: pid}, pid != 0
	})
	if held.early != nil {
		t.Fatalf("the create answered (status=%d) without waiting on the caller's visibility lookup: %s",
			held.early.Code, held.early.Body.String())
	}
	var cancelled bool
	if err := database.Pool.QueryRow(ctx, `select pg_cancel_backend($1)`, held.pid).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel the visibility lookup on backend %d: cancelled %t, %v", held.pid, cancelled, err)
	}
	// The lock is let go only once the cancelled statement waits no more, so the lookup cannot
	// take the lock and answer instead.
	testwait.Until(t, "the cancelled visibility lookup to stop waiting", func() (int, bool) {
		pid := askVisibilityLookupWaiting(t, ctx, database)
		return pid, pid != held.pid
	})
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release access_group_members: %v", err)
	}
	response := testwait.Receive(t, "the create's answer", answered)
	created := requireCreatedAsk(t, response)
	if created.Advice == nil || created.Advice.Suggestions == nil ||
		!strings.HasPrefix(created.Advice.Suggestions.NearCopyCheck, askRepeatNotePrefix) ||
		!strings.HasSuffix(created.Advice.Suggestions.NearCopyCheck, askRepeatNoteSuffix) {
		t.Fatalf("advice.suggestions = %+v, want the note that the repeat check did not answer in its bound: %s",
			created.Advice, response.Body.String())
	}
	if after := countAskOpenedEvents(t, handler, issue.Key); after != before+1 {
		t.Fatalf("ask.opened events of %s = %d, want %d: one ask", issue.Key, after, before+1)
	}
	row := askNearCopyRowFor(t, handler, "VISB", "alice", created.ID)
	if row.Outcome != nearCopyNotMade || deref(row.Reason) != nearCopyNotMadeBound || len(row.Candidates) != 0 ||
		len(row.RestrictedCandidates) != 0 {
		t.Fatalf("row = %+v, want not_made for time and no candidate named", row)
	}
}

// A check whose read fails goes in unchecked with a note of its own, worded apart from the bound's.
func TestCreateAskGoesInUncheckedWhenTheRepeatCheckFails(t *testing.T) {
	// Not parallel: a failed check logs at ERROR through the default logger.
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := seedAskProjectAndIssue(t, handler, "AFLD", "Check that fails", "Spec.\n")
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)
	before := countAskOpenedEvents(t, handler, issue.Key)
	served.beforeDuplicateRead = func(context.Context) error { return errors.New("the repeat check's read broke") }

	response := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	created := requireCreatedAsk(t, response)
	requireNoteOf(t, created, askRepeatNoteFailed)
	if created.Advice.Suggestions.Outcome == "" {
		t.Errorf("the related-item check answered no outcome: %s", response.Body.String())
	}
	if after := countAskOpenedEvents(t, handler, issue.Key); after != before+1 {
		t.Fatalf("ask.opened events of %s = %d, want %d: one ask", issue.Key, after, before+1)
	}
}

// A refusal that cannot be recorded refuses nothing: the ask goes in, the note names the first
// candidate, and the row, written in the ask's transaction, is not_made and unrecorded. No
// refused row stands beside the ask.
func TestCreateAskARefusalThatCannotBeRecordedRefusesNothing(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "AUNR", "Refusal that cannot be recorded", "Spec.\n")
	_, answeredRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)
	refuseNearCopyRefusals(t, database)
	before := countAskOpenedEvents(t, handler, issue.Key)

	response := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	created := requireCreatedAsk(t, response)
	if created.Advice == nil || created.Advice.Suggestions == nil ||
		!strings.Contains(created.Advice.Suggestions.NearCopyCheck, answeredRef) {
		t.Fatalf("advice.suggestions = %+v, want a note that names the first candidate %s: %s",
			created.Advice, answeredRef, response.Body.String())
	}
	if after := countAskOpenedEvents(t, handler, issue.Key); after != before+1 {
		t.Fatalf("ask.opened events of %s = %d, want %d: one ask", issue.Key, after, before+1)
	}

	var rows []askNearCopyCheckWire
	for _, row := range askNearCopyChecksV1(t, handler, "AUNR", "alice").Checks {
		if row.Outcome == nearCopyRefused {
			t.Fatalf("a refused row was written for an ask that went in: %+v", row)
		}
		if row.Kind == "ask" && deref(row.Ask) == created.ID {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 || rows[0].Outcome != nearCopyNotMade || deref(rows[0].Reason) != nearCopyNotMadeUnrecorded ||
		len(rows[0].Candidates) == 0 || rows[0].Candidates[0].Key != answeredRef {
		t.Fatalf("rows of ask %s = %+v, want one, not_made and unrecorded, naming %s", created.ID, rows, answeredRef)
	}
}

// ---------------------------------------------------------------------------
// R3: recorded as the issue check records its own
// ---------------------------------------------------------------------------

// sameAskRow fails t unless the two reads of one near_copy_checks row agree on what a reader of
// the row relies on.
func sameAskRow(t *testing.T, what string, want, got askNearCopyCheckWire) {
	t.Helper()
	keys := func(candidates []askNearCopyCandidateWire) []string {
		held := make([]string, len(candidates))
		for index, candidate := range candidates {
			held[index] = candidate.Kind + " " + candidate.Key
		}
		return held
	}
	if got.ID != want.ID || got.Kind != want.Kind || got.Outcome != want.Outcome || got.Force != want.Force ||
		got.Title != want.Title || deref(got.Ask) != deref(want.Ask) || deref(got.Artifact) != deref(want.Artifact) ||
		deref(got.Issue) != deref(want.Issue) || deref(got.Reason) != deref(want.Reason) ||
		got.RefuseScore != want.RefuseScore || !slices.Equal(keys(got.Candidates), keys(want.Candidates)) {
		t.Errorf("%s read row %s as %+v, want %+v", what, want.ID, got, want)
	}
}

// Each answer the check gives is a row of the project's near_copy_checks, read back through the
// four near-copy-check routes: refused, forced, passed (on an issue and on a project document)
// and not made, each of kind ask with the ask's id, the question and the candidates.
func TestNearCopyChecksRecordEveryAnswerOfTheAskCheck(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	issue := seedAskProjectAndIssue(t, handler, "NCAK", "The ask check's record", "Spec.\n")
	doc := createProjectDocument(t, handler, "NCAK", "ledger.md", "# Ledger\n")
	const answer = "Persist the calibration offset after every reseat."
	_, answeredRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks", askRepeatQ1, answer, nil)
	issueAsks, docAsks := "/api/v1/issues/"+issue.Key+"/asks", "/api/v1/artifacts/"+doc.ID+"/asks"

	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost, issueAsks, askBody(askRepeatQ1, nil), "agent-token", ""))
	forced := requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, issueAsks,
		askBody(askRepeatQ1, map[string]any{"force": true}), "agent-token", ""))
	passed := requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, issueAsks, askBody(askRepeatQ2, nil), "agent-token", ""))
	passedOnDoc := requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost, docAsks, askBody(askRepeatQ3, nil), "agent-token", ""))
	served.duplicateBound = spentGateBound
	notMade := requireCreatedAsk(t, askSessionRequest(t, handler, http.MethodPost, issueAsks, askBody(askRepeatQ1, nil), "agent-token", ""))

	page := askNearCopyChecksV1(t, handler, "NCAK", "alice")
	if len(askNearCopyRowsOfKind(page.Checks, "issue")) == 0 {
		t.Errorf("rows of project NCAK = %+v, want the issue creates' rows of kind issue", page.Checks)
	}
	rows := askNearCopyRowsOfKind(page.Checks, "ask")
	type want struct {
		outcome, title string
		ask            string
		force          bool
		candidates     []string
	}
	expected := []want{
		{nearCopyRefused, askRepeatQ1, "", false, []string{answeredRef}},
		{nearCopyForced, askRepeatQ1, forced.ID, true, []string{answeredRef}},
		{nearCopyPassed, askRepeatQ2, passed.ID, false, nil},
		{nearCopyPassed, askRepeatQ3, passedOnDoc.ID, false, nil},
		{nearCopyNotMade, askRepeatQ1, notMade.ID, false, nil},
	}
	if len(rows) != len(expected) {
		t.Fatalf("rows of kind ask = %+v, want %d: refused, forced, passed, passed on a document and not made (the person's seed ask leaves none)", rows, len(expected))
	}
	for index, want := range expected {
		row := rows[index]
		if row.Outcome != want.outcome || row.Title != want.title || deref(row.Ask) != want.ask || row.Force != want.force ||
			row.Spec != nil || row.Parent != nil || row.ActorKind != "session" || row.ActorID != askRepeatSession {
			t.Fatalf("row %d = %+v, want %s of %q for ask %q, force %t, no spec or parent, by session %s",
				index, row, want.outcome, want.title, want.ask, want.force, askRepeatSession)
		}
		if row.RefuseScore != askRepeatRefuseScore {
			t.Errorf("row %d's refuse_score = %v, want the ask bar %v", index, row.RefuseScore, askRepeatRefuseScore)
		}
		var got []string
		for _, candidate := range row.Candidates {
			got = append(got, candidate.Key)
			if candidate.Kind != "ask" || candidate.Score < askRepeatRefuseScore {
				t.Errorf("row %d's candidate = %+v, want an ask at or above %v", index, candidate, askRepeatRefuseScore)
			}
		}
		if !slices.Equal(got, want.candidates) {
			t.Errorf("row %d's candidates = %v, want %v", index, got, want.candidates)
		}
		if row.Outcome != nearCopyRefused && row.Outcome != nearCopyNotMade && (row.ReadMS == nil || row.ReadStage == nil) {
			t.Errorf("row %d records no read time or step: %+v", index, row)
		}
	}
	if rows[0].Issue != nil {
		t.Errorf("the refused row names issue %q, want none: nothing was written", *rows[0].Issue)
	}
	for _, index := range []int{1, 2, 4} {
		if deref(rows[index].Issue) != issue.Key {
			t.Errorf("row %d names issue %q, want %s", index, deref(rows[index].Issue), issue.Key)
		}
	}
	if rows[3].Issue != nil || deref(rows[3].Artifact) != doc.ID {
		t.Errorf("the document ask's row = issue %v, artifact %q, want no issue and document %s", rows[3].Issue, deref(rows[3].Artifact), doc.ID)
	}
	if deref(rows[4].Reason) != nearCopyNotMadeBound {
		t.Errorf("the not-made row's reason = %q, want %q", deref(rows[4].Reason), nearCopyNotMadeBound)
	}

	// The same rows through the other three reads.
	v2 := askNearCopyRowsOfKind(askNearCopyChecksV2(t, handler, "NCAK", "alice").Items, "ask")
	if len(v2) != len(rows) {
		t.Fatalf("GET /api/v2/projects/NCAK/near-copy-checks holds %d rows of kind ask, want %d: %+v", len(v2), len(rows), v2)
	}
	for index, row := range rows {
		sameAskRow(t, "GET /api/v2/projects/NCAK/near-copy-checks", row, v2[index])
		for _, route := range []string{"/api/v1/near-copy-checks/" + row.ID, "/api/v2/near-copy-checks/" + row.ID} {
			read := dispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", route, read.Code, read.Body.String())
			}
			sameAskRow(t, "GET "+route, row, decodeBody[askNearCopyCheckWire](t, read))
		}
	}
}
