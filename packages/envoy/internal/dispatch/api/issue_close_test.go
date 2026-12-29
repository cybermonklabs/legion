package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const closeRepo = "acme/widgets"

type closeRig struct {
	*routeTour
	project string
	issue   string
	daemon  tourCaller
}

func newCloseRig(t *testing.T, project string) closeRig {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	options := resultsGitHubOptions(t, map[string]bool{closeRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == mergeCommit {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	options.brokerTokens = stubBrokerTokens(t, broker)
	handler, database, _, served := newRegisteredTestServer(t, options)
	tour := &routeTour{handler: handler, database: database, served: served, brokerTokens: broker}
	issue := issueInRepository(t, handler, project, closeRepo, "A verified close")
	seedExec(t, database, "the default branch of "+closeRepo,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, closeRepo)
	caller := newBrokerCaller(t)
	token := "a-close-daemon-token-" + project
	tour.brokerSays(token, liveDaemonTokenOf(caller.jkt, project))
	return closeRig{routeTour: tour, project: project, issue: issue.Key, daemon: tourCaller{Token: token, Broker: caller}}
}

func (rig closeRig) close(t *testing.T, caller tourCaller, request string, revision int) *httptest.ResponseRecorder {
	t.Helper()
	route := apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v2/issues/" + rig.issue + "/close"}}
	return rig.serve(rig.request(t, route, tourRequest{As: caller, Body: map[string]any{"request_id": request, "expected_revision": revision}}, ""))
}

func (rig closeRig) revision(t *testing.T) int {
	t.Helper()
	return readMarkedIssueState(t, rig.database, rig.issue).lastSeq
}

func (rig closeRig) protectedMerge(t *testing.T, number int) {
	t.Helper()
	writeKnownMergeOnBase(t, rig.database, closeRepo, number, headCommit, rig.issue, "main", mergeCommit)
	verifyFixturePullRepository(t, rig.database, closeRepo, number)
}

func verifyFixturePullRepository(t *testing.T, database *store.Store, repo string, number int) {
	t.Helper()
	seedExec(t, database, "the fixture's exact pull repository",
		`update pull_request_heads
		   set event_at = observed.at, verified_head_repository = repo,
		       verified_repository_head_sha = head_sha, verified_repository_event_at = observed.at
		  from (select clock_timestamp() as at) observed
		 where repo = $1 and number = $2`, repo, number)
}

func (rig closeRig) verification(t *testing.T, content string) string {
	t.Helper()
	return uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "verification.md", content).Artifact.ID
}

func (rig closeRig) approveVerification(t *testing.T, content string) {
	t.Helper()
	approveVersion(t, rig.handler, rig.verification(t, content), "alice", 1)
}

func (rig closeRig) record(t *testing.T, check, verdict, commit string) {
	t.Helper()
	if response := recordResult(t, rig.handler, rig.issue, resultBody(check, verdict, commit, nil)); response.Code != http.StatusCreated {
		t.Fatalf("record a %s of %s at %s: %d %s", verdict, check, commit, response.Code, response.Body.String())
	}
}

func (rig closeRig) passStands(t *testing.T, check, answer string) {
	t.Helper()
	if got := checkOf(t, readResults(t, rig.handler, rig.issue), check).PassStands; got.Answer != answer {
		t.Fatalf("before the close %s answers pass_stands %+v, want %s", check, got, answer)
	}
}

func (rig closeRig) events(t *testing.T, eventType string) int {
	t.Helper()
	return rig.eventCount(t, rig.issue, eventType)
}

func (rig closeRig) closeRecords(t *testing.T) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from issue_close_requests where issue_key = $1`, rig.issue).Scan(&count); err != nil {
		t.Fatalf("count the close answers of %s: %v", rig.issue, err)
	}
	return count
}

func wantClosed(t *testing.T, response *httptest.ResponseRecorder, outcome string) issueCloseRecord {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the close answered %d %s, want 200", response.Code, response.Body.String())
	}
	record := decodeBody[issueCloseRecord](t, response)
	if record.Outcome != outcome || record.Code != nil || record.RequestID == "" || record.AnsweredAt.IsZero() {
		t.Fatalf("the close answered %+v, want outcome %s, no code, its request_id and when it answered", record, outcome)
	}
	return record
}

func wantCloseRefused(t *testing.T, response *httptest.ResponseRecorder, code apicode.Code, names ...string) issueCloseRefusalBody {
	t.Helper()
	body := decodeBody[issueCloseRefusalBody](t, response)
	if response.Code != code.Status() || body.Code == nil || *body.Code != code.Name() || body.Outcome != closeOutcomeRefused ||
		body.Reason == "" || body.Error != body.Reason {
		t.Fatalf("the close answered %d %s, want %d %s, outcome refused, with a reason", response.Code, response.Body.String(), code.Status(), code.Name())
	}
	for _, name := range names {
		if !strings.Contains(body.Reason, name) {
			t.Fatalf("the refusal's reason %q names no %q", body.Reason, name)
		}
	}
	return body
}

func wantCloseError(t *testing.T, response *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	body := decodeBody[errorBody](t, response)
	if response.Code != code.Status() || body.Code != code.Name() {
		t.Fatalf("the close answered %d %s, want %d %s", response.Code, response.Body.String(), code.Status(), code.Name())
	}
}

func sameCloseRecord(again, first *httptest.ResponseRecorder) bool {
	return again.Code == first.Code && bytes.Equal(again.Body.Bytes(), first.Body.Bytes())
}

func (rig closeRig) status(t *testing.T) string {
	t.Helper()
	return readMarkedIssueState(t, rig.database, rig.issue).status
}

func (rig closeRig) closeState(t *testing.T, caller tourCaller) issueCloseState {
	t.Helper()
	route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.issue + "/close"}}
	return decodeBody[issueCloseState](t, wantStatus(t, "read the close state", rig.serve(rig.request(t, route, tourRequest{As: caller}, "")), http.StatusOK))
}

func (rig closeRig) closedMark(t *testing.T) *model.IssueCloseMark {
	t.Helper()
	var mark *model.IssueCloseMark
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload->'close' from events where issue_key = $1 and type = 'issue.closed'
		order by seq desc limit 1`, rig.issue).Scan(&mark); err != nil {
		t.Fatalf("read the issue.closed of %s: %v", rig.issue, err)
	}
	return mark
}

func (rig closeRig) patchDone(t *testing.T, key string) {
	t.Helper()
	if response := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: %d %s", key, response.Code, response.Body.String())
	}
}

func TestAVerifiedCloseByTheDaemonClosesAProtectedMergeWithPassingChecksOnce(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLA")
	rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
	rig.protectedMerge(t, 70)
	rig.record(t, "k1", "pass", headCommit)
	rig.passStands(t, "k1", model.PassStandsYes)
	request := uuid.NewString()
	expected := rig.revision(t)
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	rig.served.resultsPrefetched = func() {
		arrived <- struct{}{}
		<-release
	}
	replies := make(chan *httptest.ResponseRecorder, 2)
	func() {
		defer close(release)
		for range 2 {
			go func() { replies <- rig.close(t, rig.daemon, request, expected) }()
		}
		for range 2 {
			testwait.Receive(t, "a concurrent close to finish the preliminary request lookup", arrived)
		}
	}()
	first := testwait.Receive(t, "the first close response", replies)
	second := testwait.Receive(t, "the second close response", replies)
	rig.served.resultsPrefetched = nil
	answer := wantClosed(t, first, closeOutcomeClosed)
	if !sameCloseRecord(second, first) || rig.closeRecords(t) != 1 {
		t.Fatalf("concurrent closes answered %d %s and %d %s, want the same response and one record", first.Code, first.Body, second.Code, second.Body)
	}
	if status := rig.status(t); status != "done" {
		t.Fatalf("after the close %s is %s, want done", rig.issue, status)
	}
	if revision := rig.revision(t); answer.Revision != int64(revision) || answer.ExpectedRevision != int64(expected) || answer.Issue != rig.issue ||
		answer.RequestID != request || answer.Actor.ID != legionDaemonSessionPrefix+rig.project {
		t.Fatalf("the close answered %+v, want the issue, the request, the revision %d after it and the daemon as actor", answer, revision)
	}
	if closed := rig.events(t, "issue.closed"); closed != 1 {
		t.Fatalf("%s holds %d issue.closed events, want 1", rig.issue, closed)
	}

	t.Run("the issue.closed event names the verified close", func(t *testing.T) {
		mark := rig.closedMark(t)
		if mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request ||
			mark.Actor.ID != answer.Actor.ID {
			t.Fatalf("the issue.closed marks %+v, want verified by request %s of %s", mark, request, answer.Actor.ID)
		}
	})

	t.Run("the same request_id answers the first answer and writes nothing", func(t *testing.T) {
		before := rig.eventsBesideReceipts(t)
		again := rig.close(t, rig.daemon, request, expected)
		if again.Code != http.StatusOK || !sameCloseRecord(again, first) {
			t.Fatalf("the repeated close answered %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
		}
		if after := rig.eventsBesideReceipts(t); after != before || rig.events(t, "issue.closed") != 1 {
			t.Fatalf("the repeated close moved the event log from %d to %d", before, after)
		}
	})

	t.Run("a lost reply's retry after the revision moved answers the first answer", func(t *testing.T) {
		comment := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": "After the close."}, "alice")
		if comment.Code != http.StatusCreated {
			t.Fatalf("comment on the closed issue: %d %s", comment.Code, comment.Body.String())
		}
		if moved := rig.revision(t); int64(moved) == answer.Revision {
			t.Fatalf("the comment left %s at revision %d", rig.issue, moved)
		}
		if again := rig.close(t, rig.daemon, request, expected); again.Code != http.StatusOK || !sameCloseRecord(again, first) {
			t.Fatalf("the retry answered %s, want the first answer %s", again.Body.String(), first.Body.String())
		}
	})

	t.Run("a new request_id on the closed issue is answered already_closed and recorded", func(t *testing.T) {
		before, records := rig.eventsBesideReceipts(t), rig.closeRecords(t)
		wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeAlreadyClosed)
		if after := rig.eventsBesideReceipts(t); after != before || rig.closeRecords(t) != records+1 {
			t.Fatalf("closing a closed issue moved the event log from %d to %d and the records from %d to %d", before, after, records, rig.closeRecords(t))
		}
	})

	t.Run("the close state names the verified close and its newest request", func(t *testing.T) {
		state := rig.closeState(t, tourPerson("alice"))
		if state.State != "closed" || state.Disposition == nil || *state.Disposition != model.IssueCloseVerified || len(state.Blockers) != 0 ||
			state.Request == nil || state.Request.Outcome != closeOutcomeAlreadyClosed {
			t.Fatalf("the close state is %+v, want closed, verified, no blocker and the already_closed request", state)
		}
	})
}

func TestAVerifiedCloseRefusesACallerThatIsNeitherTheDaemonNorAPerson(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLC")
	rig.protectedMerge(t, 70)
	agent := newBrokerCaller(t)
	answer := liveNamedToken(agent.jkt)
	answer.Projects, answer.Session = []string{rig.project}, "session-close-agent"
	rig.brokerSays("a-close-agent-token", answer)
	before := rig.eventsBesideReceipts(t)
	wantCloseError(t, rig.close(t, tourCaller{Token: "a-close-agent-token", Broker: agent}, uuid.NewString(), rig.revision(t)), apicode.CloseCallerForbidden)
	if rig.status(t) == "done" || rig.eventsBesideReceipts(t) != before || rig.closeRecords(t) != 0 {
		t.Fatalf("the refused close wrote: status %s, records %d", rig.status(t), rig.closeRecords(t))
	}
	wantClosed(t, rig.close(t, tourPerson("alice"), uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
}

func TestAVerifiedCloseRecordsAStaleRevisionAndRefusesItsIdChanged(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLR")
	rig.protectedMerge(t, 70)
	waiting := createOutcomeIssue(t, rig.handler, rig.project, "Waits on the verified close")
	requireTaken(t, "link the waiting issue", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+waiting,
		map[string]any{"blocked_by": []string{rig.issue}}, "alice"), http.StatusOK)
	request := "AEBD2CAD-B6EA-45C4-82A3-64B37BABEDC7"
	current := rig.revision(t)
	wantCloseError(t, rig.close(t, rig.daemon, "not-a-uuid", current), apicode.CloseInput)
	route := apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v2/issues/" + rig.issue + "/close"}}
	stale := rig.request(t, route, tourRequest{As: rig.daemon, Body: map[string]any{
		"request_id": request, "expected_revision": current - 1,
	}}, "")
	first := answeredWhileHeld(t, rig.served.deps, waiting, stale, "the stale verified close")
	wantCloseRefused(t, first, apicode.CloseRevisionStale, "revision is "+strconv.Itoa(current))
	if records := rig.closeRecords(t); records != 1 || rig.status(t) == "done" {
		t.Fatalf("the stale close left %d records and status %s, want its one record and the issue open", records, rig.status(t))
	}
	for _, spelling := range []string{request, strings.ToLower(request)} {
		if again := rig.close(t, rig.daemon, spelling, current-1); !sameCloseRecord(again, first) {
			t.Fatalf("the repeated stale close answered %d %s, want its first answer %s", again.Code, again.Body.String(), first.Body.String())
		}
	}
	if record := decodeBody[issueCloseRefusalBody](t, first); record.RequestID != strings.ToLower(request) {
		t.Fatalf("the first answer has request_id %q, want %q", record.RequestID, strings.ToLower(request))
	}
	wantCloseError(t, rig.close(t, rig.daemon, request, current), apicode.CloseRequestReused)
	wantCloseError(t, rig.close(t, tourPerson("alice"), request, current-1), apicode.CloseRequestReused)
	if records := rig.closeRecords(t); records != 1 || rig.status(t) == "done" {
		t.Fatalf("the changed repeats left %d records and status %s, want one record and the issue open", records, rig.status(t))
	}
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), current), closeOutcomeClosed)
}

func TestAVerifiedCloseRefusesAnOpenChildAndReplaysTheRefusal(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLK")
	rig.protectedMerge(t, 70)
	child := createChildIssue(t, rig.handler, rig.project, rig.issue, "A child spec\n")
	request := uuid.NewString()
	expected := rig.revision(t)
	first := rig.close(t, rig.daemon, request, expected)
	wantCloseRefused(t, first, apicode.CloseChildOpen, child.Key)
	if records := rig.closeRecords(t); records != 1 {
		t.Fatalf("the refusal left %d records, want 1", records)
	}
	rig.patchDone(t, child.Key)
	rig.patchDone(t, rig.issue)
	before := rig.eventsBesideReceipts(t)
	if again := rig.close(t, rig.daemon, request, expected); again.Code != http.StatusConflict || !sameCloseRecord(again, first) ||
		rig.eventsBesideReceipts(t) != before || rig.closeRecords(t) != 1 {
		t.Fatalf("the repeated request answered %d %s, want the first refusal %s and no write", again.Code, again.Body.String(), first.Body.String())
	}
	if mark := rig.closedMark(t); mark == nil || mark.Disposition != model.IssueCloseOrdinary || mark.RequestID != nil || mark.Actor.ID != "alice" {
		t.Fatalf("a PATCH close marks %+v, want ordinary, no request, alice", mark)
	}
	if state := rig.closeState(t, tourPerson("alice")); state.Disposition == nil || *state.Disposition != model.IssueCloseOrdinary {
		t.Fatalf("the close state of a PATCH close is %+v, want ordinary", state)
	}
}

func newExactVerifiedCloseRig(t *testing.T) (closeRig, *atomic.Int32, *afterMergeGitHub) {
	t.Helper()
	fixture := newBranchNewestRig(t)
	rig := closeRig{routeTour: &routeTour{
		handler: fixture.rig.handler, database: fixture.rig.database, served: fixture.rig.served,
	}, issue: fixture.issue, project: afterMergeProject}
	writeKnownMergeOnBase(t, rig.database, closeRepo, 31, branchNewestH, rig.issue, "main", branchNewestC)
	verifyFixturePullRepository(t, rig.database, closeRepo, 31)
	earlier := recordBranchResultAsPerson(t, rig.handler, rig.issue, "bob", resultBody("c9", "fail", branchNewestX,
		map[string]any{"run_branch": "main", "failed": 1}))
	later := recordBranchResultAsPerson(t, rig.handler, rig.issue, "bob", resultBody("c9", "pass", branchNewestX,
		map[string]any{"run_branch": "main"}))
	annotateTestResult(t, rig.handler, later.ID, earlier.ID)
	recordBranchResultAsPerson(t, rig.handler, rig.issue, "bob", resultBody("d9", "pass", branchNewestC,
		map[string]any{"run_branch": "main"}))
	read, err := rig.served.readVerifiedCloseChecks(t.Context(), rig.issue)
	if err != nil || !read.readsExactBranches() {
		t.Fatalf("the close must sample an exact branch before it takes locks: %+v, %v", read, err)
	}
	branchReads := new(atomic.Int32)
	fixture.rig.github.mu.Lock()
	fixture.rig.github.beforeExactBranch = func() { branchReads.Add(1) }
	fixture.rig.github.mu.Unlock()
	return rig, branchReads, fixture.rig.github
}

func TestAnExactVerifiedCloseRecordsAnOpenChildRefusalWhileItsRecipientIsHeld(t *testing.T) {
	t.Parallel()
	rig, branchReads, _ := newExactVerifiedCloseRig(t)
	child := createChildIssue(t, rig.handler, rig.project, rig.issue, "An open child\n")
	waiting := createOutcomeIssue(t, rig.handler, rig.project, "Waits on the issue that has an open child")
	requireTaken(t, "link the waiting issue", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+waiting,
		map[string]any{"blocked_by": []string{rig.issue}}, "alice"), http.StatusOK)

	requestID, revision := uuid.NewString(), rig.revision(t)
	eventsBefore := rig.eventsBesideReceipts(t)
	recipientBefore := countRows(t, rig.database, `select count(*) from events where issue_key = $1`, waiting)
	route := apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v2/issues/" + rig.issue + "/close"}}
	request := rig.request(t, route, tourRequest{As: tourPerson("alice"), Body: map[string]any{
		"request_id": requestID, "expected_revision": revision,
	}}, "")
	handler, pid := oneConnectionHandler(t, rig.served.deps)
	hold := holdKeyOwner(t, rig.database, waiting)
	defer hold.Release()
	reply := answeredAtOnce(t, hold, handler, pid, request, "the exact verified close with an open child")
	refusal := wantCloseRefused(t, reply, apicode.CloseChildOpen, child.Key)
	if refusal.RequestID != requestID || rig.closeRecords(t) != 1 || rig.revision(t) != revision || rig.status(t) == "done" {
		t.Fatalf("the refusal did not leave one receipt for %s and keep the issue at revision %d: %+v", requestID, revision, refusal)
	}
	if got := branchReads.Load(); got < 2 {
		t.Fatalf("the close read the exact branch %d times, want a sample and a confirmation", got)
	}
	if got := countRows(t, rig.database, `select count(*) from events where issue_key = $1`, waiting); got != recipientBefore || rig.eventsBesideReceipts(t) != eventsBefore {
		t.Fatal("the refused close published an issue event")
	}
	requireReadOnlyIssueHold(t, hold.Tx, waiting)
	t.Logf("alice received 409 CLOSE_CHILD_OPEN with one recorded receipt, %d exact branch reads and no new events while %s's owner stayed held", branchReads.Load(), waiting)
}

func TestAnExactVerifiedCloseSamplesAgainAfterWaitingForAProjectOwner(t *testing.T) {
	t.Parallel()
	rig, branchReads, github := newExactVerifiedCloseRig(t)
	waiting := createOutcomeIssue(t, rig.handler, rig.project, "Waits on the issue being closed")
	requireTaken(t, "link the waiting issue", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+waiting,
		map[string]any{"blocked_by": []string{rig.issue}}, "alice"), http.StatusOK)
	ctx := testwait.Context(t)
	pool := rig.database.Pool
	holdProject := func() pgx.Tx {
		held, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.LockOwners(ctx, held, store.ProjectOwner(rig.project)); err != nil {
			_ = held.Rollback(ctx)
			t.Fatal(err)
		}
		return held
	}
	held := holdProject()
	defer held.Rollback(t.Context())
	const attemptName = "verified close with an eligibility recipient"
	trace := newCrossRankTrace(nil)
	config := pool.Config()
	config.ConnConfig.Tracer = trace
	_, handler, pid := oneConnectionServerOn(t, rig.served.deps, config)
	samples := func() int {
		count := 0
		for _, statement := range trace.of(attemptName) {
			if strings.Contains(statement.SQL, "where check_artifact_id = $1::uuid") &&
				strings.Contains(statement.SQL, "order by check_block_id,") {
				count++
			}
		}
		return count
	}
	route := apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v2/issues/" + rig.issue + "/close"}}
	request := rig.request(t, route, tourRequest{As: tourPerson("alice"), Body: map[string]any{
		"request_id": uuid.NewString(), "expected_revision": rig.revision(t),
	}}, "")
	samplesBefore := samples()
	done := startResultRequest(handler, request.WithContext(crossRankMark(ctx, attemptName)))
	const projectWaits = 3
	var readsBefore int32
	for attempt := 1; attempt <= projectWaits; attempt++ {
		if reply, early := storetest.WaitForQueuedBehind(t, held, pid, done); early {
			t.Fatalf("close answered %d %s before project wait %d", reply.Code, reply.Body, attempt)
		}
		var hasXID bool
		var heldOwners int
		if err := pool.QueryRow(ctx, `select backend_xid is not null, (
			select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted
				and objsubid = 2 and classid = $2::int::oid)
			from pg_stat_activity where pid = $1`, pid, store.OwnerLockNamespace).Scan(&hasXID, &heldOwners); err != nil {
			t.Fatal(err)
		}
		if hasXID || heldOwners != 0 {
			t.Fatalf("project wait %d held %d owners and xid=%v, want zero and false", attempt, heldOwners, hasXID)
		}
		if reads := branchReads.Load(); reads-readsBefore < 2 {
			t.Fatalf("before project wait %d, the close made %d exact branch reads, want a fresh sample and confirmation", attempt, reads-readsBefore)
		} else {
			readsBefore = reads
		}
		if count := samples(); count <= samplesBefore {
			t.Fatalf("before project wait %d, the close loaded the same check results %d times as before; want a fresh sample", attempt, count)
		} else {
			samplesBefore = count
		}
		if attempt == 1 {
			waitPastOnTheDatabasesClock(t, rig.database, closeLockRetryWindow)
		}
		if attempt == projectWaits {
			if err := held.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			break
		}
		nextRead := readsBefore + 1
		reached := make(chan struct{})
		gate, resume := context.WithCancel(ctx)
		defer resume()
		github.mu.Lock()
		github.beforeExactBranch = func() {
			if branchReads.Add(1) == nextRead {
				close(reached)
				<-gate.Done()
			}
		}
		github.mu.Unlock()
		if err := held.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case <-reached:
		case reply := <-done:
			t.Fatalf("after project wait %d the close answered %d %s before sampling again", attempt, reply.Code, reply.Body)
		case <-ctx.Done():
			t.Fatalf("after project wait %d the close did not sample again", attempt)
		}
		held = holdProject()
		defer held.Rollback(t.Context())
		resume()
	}
	wantClosed(t, awaitAnswer(t, done, "the close after the project owner releases"), closeOutcomeClosed)
	if got := branchReads.Load() - readsBefore; got < 2 {
		t.Fatalf("after the project wait the close made %d exact branch reads, want a fresh sample and confirmation", got)
	}
	if count := samples(); count <= samplesBefore {
		t.Fatalf("after the final project wait, the close loaded the same check results %d times as before; want a fresh sample", count)
	}
	if rig.closeRecords(t) != 1 || rig.events(t, "issue.closed") != 1 {
		t.Fatal("the close retry did not leave exactly one receipt and close event")
	}
	t.Logf("alice received 200 after %d project waits, with fresh exact branch samples, one close event and one receipt", projectWaits)
}

func TestAnExactVerifiedCloseCanConfirmSlowlyWhenItAddsRecipients(t *testing.T) {
	t.Parallel()
	rig, branchReads, github := newExactVerifiedCloseRig(t)
	waiting := createOutcomeIssue(t, rig.handler, rig.project, "Waits on the issue being closed")
	requireTaken(t, "link the waiting issue", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+waiting,
		map[string]any{"blocked_by": []string{rig.issue}}, "alice"), http.StatusOK)
	previous := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = $2`,
		waiting, model.IssueEligibilityChangedEventType)
	server, handler, _ := oneConnectionServerOn(t, rig.served.deps, rig.database.Pool.Config())
	loaded := new(atomic.Bool)
	server.afterIssueLoad = func(_ context.Context, key string) {
		if key == rig.issue {
			loaded.Store(true)
		}
	}
	ctx := testwait.Context(t)
	gate, resume := context.WithCancel(ctx)
	defer resume()
	confirming := make(chan struct{})
	paused := new(atomic.Bool)
	github.mu.Lock()
	github.beforeExactBranch = func() {
		branchReads.Add(1)
		if loaded.Load() && paused.CompareAndSwap(false, true) {
			close(confirming)
			<-gate.Done()
		}
	}
	github.mu.Unlock()
	route := apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v2/issues/" + rig.issue + "/close"}}
	request := rig.request(t, route, tourRequest{As: tourPerson("alice"), Body: map[string]any{
		"request_id": uuid.NewString(), "expected_revision": rig.revision(t),
	}}, "")
	done := startResultRequest(handler, request.WithContext(ctx))
	select {
	case <-confirming:
	case reply := <-done:
		t.Fatalf("close answered %d %s before confirming with the recipient set", reply.Code, reply.Body)
	case <-ctx.Done():
		t.Fatal("the close did not reach the second confirmation")
	}
	owners, err := store.TryLockOwners(ctx, rig.database.Pool,
		store.IssueOwner(rig.issue), store.IssueOwner(waiting), store.ProjectOwner(rig.project))
	if err != nil || len(owners) != 3 {
		t.Fatalf("the owners were not free during the second confirmation: %v, %v", owners, err)
	}
	waitPastOnTheDatabasesClock(t, rig.database, closeLockRetryWindow)
	resume()
	wantClosed(t, awaitAnswer(t, done, "the uncontended close after slow GitHub confirmation"), closeOutcomeClosed)
	eligibility := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = $2`,
		waiting, model.IssueEligibilityChangedEventType)
	if rig.closeRecords(t) != 1 || rig.events(t, "issue.closed") != 1 || eligibility-previous != 1 {
		t.Fatalf("the close added %d receipts, %d close events and %d eligibility events, want one each",
			rig.closeRecords(t), rig.events(t, "issue.closed"), eligibility-previous)
	}
	t.Logf("alice received 200 with %d exact branch reads and one receipt after an uncontended confirmation longer than %s",
		branchReads.Load(), closeLockRetryWindow)
}

// The daemon's close_root asks this close and refuses nothing on its own children, so this is the one
// judge of R41: every child Dispatch shows at a status but done holds the close, whatever work a
// daemon holds for it. A child a stop parked shows backlog here; icebox and another project's child
// hold it too. The control shows a done child does not.
func TestAVerifiedCloseRefusesEachChildNotDoneInIceboxParkedOrOfAnotherProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, foreign, status string
	}{
		{name: "a child in icebox", project: "VCIA", status: "icebox"},
		{name: "a child a stop parked in backlog", project: "VCIB", status: "backlog"},
		{name: "a child of another project in icebox", project: "VCIC", foreign: "VCIX", status: "icebox"},
		{name: "control: a child done", project: "VCID", status: "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, tc.project)
			rig.protectedMerge(t, 70)
			childProject := rig.project
			if tc.foreign != "" {
				if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": tc.foreign, "name": "Elsewhere"}, "alice"); response.Code != http.StatusCreated {
					t.Fatalf("create project %s: %d %s", tc.foreign, response.Code, response.Body.String())
				}
				childProject = tc.foreign
			}
			child := createChildIssue(t, rig.handler, childProject, rig.issue, "A child spec\n")
			if response := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": tc.status}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("move %s to %s: %d %s", child.Key, tc.status, response.Code, response.Body.String())
			}
			closed := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
			if tc.status == "done" {
				wantClosed(t, closed, closeOutcomeClosed)
				return
			}
			wantCloseRefused(t, closed, apicode.CloseChildOpen, child.Key)
			if status := rig.status(t); status == "done" {
				t.Fatalf("%s after the refused close stands %s, want it open while %s is %s", rig.issue, status, child.Key, tc.status)
			}
		})
	}
}

// R41 (approved spec v176, #w-close-tree): "A parent cannot close before its children." The child
// rule holds at each level and counts the closing issue's direct children (Main's ruling on
// INFRA-3570, 2026-12-28). A person's done of a child runs no close check where the parent status
// rule holds in no project, so a child can be done with its own child still open; that grandchild
// does not hold its grandparent's verified close, which is no cancellation and notifies no one.
func TestAVerifiedCloseAboveAClosedChildSucceedsWithItsGrandchildOpenAndNotifiesNoOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, project, foreign string }{
		{name: "a grandchild of the same project", project: "VCIG"},
		{name: "a grandchild of another project", project: "VCIK", foreign: "VCIL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, tc.project)
			rig.protectedMerge(t, 70)
			grandchildProject := rig.project
			if tc.foreign != "" {
				if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": tc.foreign, "name": "Elsewhere"}, "alice"); response.Code != http.StatusCreated {
					t.Fatalf("create project %s: %d %s", tc.foreign, response.Code, response.Body.String())
				}
				grandchildProject = tc.foreign
			}
			child := createChildIssue(t, rig.handler, rig.project, rig.issue, "A child spec\n")
			grandchild := createChildIssue(t, rig.handler, grandchildProject, child.Key, "A grandchild spec\n")
			rig.patchDone(t, child.Key)
			if status := readMarkedIssueState(t, rig.database, child.Key).status; status != "done" {
				t.Fatalf("premise: %s after a person's done stands %s, want done with %s open beneath it", child.Key, status, grandchild.Key)
			}
			wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
			if mark := rig.closedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
				t.Fatalf("the close of %s with %s open beneath its done child recorded %+v, want verified", rig.issue, grandchild.Key, mark)
			}
			if status := readMarkedIssueState(t, rig.database, grandchild.Key).status; status == "done" {
				t.Fatalf("%s after the close of %s stands done, want it open: a close moves no issue beneath it", grandchild.Key, rig.issue)
			}
			var notices int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where type = $1`, contracts.DispatchIssueStopped).Scan(&notices); err != nil {
				t.Fatalf("count the stop notifications: %v", err)
			}
			if notices != 0 {
				t.Fatalf("the verified close of %s with %s open beneath its done child %s notified %d issues, want none", rig.issue, grandchild.Key, child.Key, notices)
			}
		})
	}
}

// TestAReasonedCancellationAboveAClosedChildSucceedsAndNotifiesItsOpenGrandchild is the pair of the
// case above on a reasoned cancellation, in both scopes: every direct child of the cancelled issue
// closed and the closed child's own child open. The cancellation succeeds, the closed child is
// passed through, and the open grandchild alone is notified, with the cancelled cause.
func TestAReasonedCancellationAboveAClosedChildSucceedsAndNotifiesItsOpenGrandchild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, project string }{
		{name: "a grandchild of the same project", project: brokerTestProject},
		{name: "a grandchild of another project", project: legionOtherProject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFoldRig(t)
			closedChild := f.rig.issueIn(t, brokerTestProject, f.child, "in_progress", "legion")
			openUnderClosed := f.rig.issueIn(t, tc.project, closedChild, "in_progress", "legion")
			for _, key := range []string{f.grandchild, closedChild} {
				f.rig.moveAsPerson(t, key, "done")
			}
			wantClosed(t, f.reasonedClose(t), closeOutcomeClosed)
			payload := newestEventPayload[map[string]any](t, f.rig.database, "issue.closed", f.child)
			if mark, ok := payload["close"].(map[string]any); !ok || mark["disposition"] != model.IssueCloseCancelled {
				t.Fatalf("premise: the reasoned close of %s recorded close %v, want disposition cancelled", f.child, payload["close"])
			}
			f.requireCancelledNotices(t, "the reasoned cancellation", []string{openUnderClosed})
			if status := f.rig.issueStatus(t, openUnderClosed); status == "done" {
				t.Fatalf("the cancellation of %s closed %s, want it left open after the notice", f.child, openUnderClosed)
			}
		})
	}
}

func TestAVerifiedCloseNamesOnlyTheChildrenItsCallerMayRead(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLV")
	rig.protectedMerge(t, 70)
	own := createChildIssue(t, rig.handler, rig.project, rig.issue, "An own child\n")
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "VCLW", "name": "Elsewhere"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project VCLW: %d %s", response.Code, response.Body.String())
	}
	foreign := createChildIssue(t, rig.handler, "VCLW", rig.issue, "A child of another project\n")
	seedExec(t, rig.database, "make VCLW private", `update projects set visibility = 'private' where key = 'VCLW'`)
	refusal := wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseChildOpen, own.Key, "1 more it cannot name")
	if strings.Contains(refusal.Reason, foreign.Key) {
		t.Fatalf("the reason %q names %s, which the daemon of %s may not read", refusal.Reason, foreign.Key, rig.project)
	}
	state := rig.closeState(t, rig.daemon)
	if len(state.Blockers) == 0 || state.Blockers[0].Rule != apicode.CloseChildOpen.Name() || state.Blockers[0].Count != 2 ||
		len(state.Blockers[0].Keys) != 1 || state.Blockers[0].Keys[0] != own.Key {
		t.Fatalf("the daemon reads blockers %+v, want the child rule naming %s alone and counting 2", state.Blockers, own.Key)
	}
}

func TestTheCloseStateNamesARefusalsChildrenOnlyAsItsReaderMayRead(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLG")
	rig.protectedMerge(t, 70)
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "VCLH", "name": "Private"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project VCLH: %d %s", response.Code, response.Body.String())
	}
	private := createChildIssue(t, rig.handler, "VCLH", rig.issue, "A child of a private project\n")
	seedExec(t, rig.database, "make VCLH private", `update projects set visibility = 'private' where key = 'VCLH'`)
	actor, requestID, revision := tourPerson("alice"), uuid.NewString(), rig.revision(t)
	first := rig.close(t, actor, requestID, revision)
	wantCloseRefused(t, first, apicode.CloseChildOpen, private.Key)
	if state := rig.closeState(t, actor); state.Request == nil || !strings.Contains(state.Request.Reason, private.Key) {
		t.Fatalf("alice reads the newest request %+v, want its reason naming %s", state.Request, private.Key)
	}
	state := rig.closeState(t, rig.daemon)
	if state.Request == nil || state.Request.RequestID != requestID || state.Request.Code == nil || *state.Request.Code != apicode.CloseChildOpen.Name() {
		t.Fatalf("the restricted reader got request %+v, want the recorded child refusal %s", state.Request, requestID)
	}
	if strings.Contains(state.Request.Reason, private.Key) || !strings.Contains(state.Request.Reason, "1 it cannot name") {
		t.Fatalf("the restricted reader got child reason %q, want a count of 1 and no private child key", state.Request.Reason)
	}
	if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseChildOpen.Name() ||
		state.Blockers[0].Count != 1 || len(state.Blockers[0].Keys) != 0 {
		t.Fatalf("the restricted reader got blockers %+v, want one child counted with no keys", state.Blockers)
	}
	rig.patchDone(t, private.Key)
	if again := rig.close(t, actor, requestID, revision); !sameCloseRecord(again, first) {
		t.Fatalf("the actor's replay got %d %s, want the first answer %d %s", again.Code, again.Body, first.Code, first.Body)
	}
}

func TestAVerifiedCloseReplaysTheActorsFirstAnswerAfterSightChanges(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLRS")
	rig.protectedMerge(t, 70)
	const childProject = "VCLRT"
	wantStatus(t, "create the child's public project", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": childProject, "name": "Child project"}, "alice"), http.StatusCreated)
	child := createChildIssue(t, rig.handler, childProject, rig.issue, "A child initially readable by the daemon\n")
	requestID, revision := uuid.NewString(), rig.revision(t)
	first := rig.close(t, rig.daemon, requestID, revision)
	wantCloseRefused(t, first, apicode.CloseChildOpen, child.Key)

	seedExec(t, rig.database, "make the child's project private", `update projects set visibility = 'private' where key = $1`, childProject)
	state := rig.closeState(t, rig.daemon)
	if state.Request == nil || strings.Contains(state.Request.Reason, child.Key) || !strings.Contains(state.Request.Reason, "1 it cannot name") {
		t.Fatalf("after sight changed, GET got request %+v, want a count of 1 and no private child key", state.Request)
	}
	if again := rig.close(t, rig.daemon, requestID, revision); !sameCloseRecord(again, first) {
		t.Fatalf("after sight changed, POST replay got %d %s, want the first answer %d %s", again.Code, again.Body, first.Code, first.Body)
	}
}

func TestTheCloseStateNamesARefusalsJoiningPullRequestsOnlyAsItsReaderMayRead(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLJS")
	actor := tourPerson("alice")
	const joinerProject, joiner = "VCLJH", closeRepo + "#1360"
	wantStatus(t, "create the joiner's project", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": joinerProject, "name": "Joiner project"}, "alice"), http.StatusCreated)
	joinerIssue := issueOfProject(t, rig.handler, joinerProject, "The joiner's issue", afterMergeChecks)
	seedExec(t, rig.database, "make the joiner's project private", `update projects set visibility = 'private' where key = $1`, joinerProject)
	seedJoinedPulls(t, rig.database, rig.issue, &joinerIssue, true)
	requestID, revision := uuid.NewString(), rig.revision(t)
	first := rig.close(t, actor, requestID, revision)
	wantCloseRefused(t, first, apicode.CloseDeliveryMissing, closeRepo+"#1358", closeRepo+"#1359", joiner)

	if state := rig.closeState(t, actor); state.Request == nil || !strings.Contains(state.Request.Reason, joiner) {
		t.Fatalf("the actor reads request %+v, want its reason naming %s", state.Request, joiner)
	}
	wantRestrictedReason := func(t *testing.T, state issueCloseState) {
		t.Helper()
		if state.Request == nil || state.Request.RequestID != requestID || state.Request.Code == nil ||
			*state.Request.Code != apicode.CloseDeliveryMissing.Name() {
			t.Fatalf("the restricted reader got request %+v, want the recorded delivery refusal %s", state.Request, requestID)
		}
		if strings.Contains(state.Request.Reason, joiner) || strings.Contains(state.Request.Reason, joinerIssue) ||
			!strings.Contains(state.Request.Reason, "1 joining pull request it cannot name") {
			t.Fatalf("the restricted reader got delivery reason %q, want a count of 1 and no private joiner", state.Request.Reason)
		}
	}
	t.Run("while the joiner is open", func(t *testing.T) {
		state := rig.closeState(t, rig.daemon)
		wantRestrictedReason(t, state)
		if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseDeliveryMissing.Name() ||
			state.Blockers[0].Count != 2 || !slices.Equal(state.Blockers[0].Keys, []string{closeRepo + "#1358", closeRepo + "#1359"}) {
			t.Fatalf("the restricted reader got blockers %+v, want the two input pulls and no private joiner", state.Blockers)
		}
	})
	finishJoinedPull(t, rig.database)
	t.Run("after the joiner delivers", func(t *testing.T) {
		state := rig.closeState(t, rig.daemon)
		wantRestrictedReason(t, state)
		if len(state.Blockers) != 0 {
			t.Fatalf("the delivered joiner's inputs still block the close: %+v", state.Blockers)
		}
	})
	t.Run("before Dispatch stored the joiner's project", func(t *testing.T) {
		seedExec(t, rig.database, "use the earlier refusal storage", `update issue_close_requests set children = '[]' where issue_key = $1 and request_id = $2`,
			rig.issue, requestID)
		wantRestrictedReason(t, rig.closeState(t, rig.daemon))
	})
	if again := rig.close(t, actor, requestID, revision); !sameCloseRecord(again, first) {
		t.Fatalf("the actor's replay got %d %s, want the first answer %d %s", again.Code, again.Body, first.Code, first.Body)
	}
}

func TestTheCloseStateListsEveryBlockerInRuleOrder(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLB")
	child := createChildIssue(t, rig.handler, rig.project, rig.issue, "A child spec\n")
	writeHead(t, rig.database, closeRepo, 71, headCommit, "open", rig.issue)
	writeHead(t, rig.database, closeRepo, 72, newHeadCommit, "open", rig.issue)
	actor := tourPerson("alice")
	state := rig.closeState(t, actor)
	var rules []string
	for _, blocker := range state.Blockers {
		rules = append(rules, blocker.Rule)
	}
	want := []string{apicode.CloseChildOpen.Name(), apicode.ClosePullRequestOpen.Name(), apicode.CloseDeliveryMissing.Name()}
	if state.State != "open" || state.Disposition != nil || state.Request != nil || !slices.Equal(rules, want) ||
		!slices.Equal(state.Blockers[0].Keys, []string{child.Key}) || state.Revision != int64(rig.revision(t)) {
		t.Fatalf("the close state is %+v, want open with the rules %v and child %s", state, want, child.Key)
	}
	if blocker, pulls := state.Blockers[1], []string{closeRepo + "#71", closeRepo + "#72"}; blocker.Count != len(pulls) || !slices.Equal(blocker.Keys, pulls) {
		t.Fatalf("open-pull blocker = %+v, want count %d and keys %v", blocker, len(pulls), pulls)
	}

	rig.protectedMerge(t, 71)
	state = rig.closeState(t, actor)
	var openPulls []issueCloseBlocker
	for _, blocker := range state.Blockers {
		if blocker.Rule == apicode.ClosePullRequestOpen.Name() {
			openPulls = append(openPulls, blocker)
		}
	}
	if len(openPulls) != 1 || openPulls[0].Count != 1 || !slices.Equal(openPulls[0].Keys, []string{closeRepo + "#72"}) {
		t.Fatalf("after pull #71 merged, the open-pull blockers are %+v, want only %s#72 with count 1", openPulls, closeRepo)
	}
}

func TestAVerifiedCloseRefusesAnAttributedPullRequestStillOpen(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLP")
	rig.protectedMerge(t, 70)
	stream, unsubscribe := rig.served.deps.Events.Subscribe()
	defer unsubscribe()
	pull := delivery.PullRequestHead{Repo: closeRepo, Number: 71, HeadSHA: newHeadCommit, HeadRef: "legion/work", BaseRef: "main",
		IssueKey: &rig.issue, AttributionSource: "title", AttributionComplete: true}
	at := databaseNow(t, rig.database.Pool)
	write := func(state, merge string) {
		t.Helper()
		at = at.Add(time.Second)
		pull.State, pull.MergeCommitSHA, pull.EventAt, pull.CheckedAt = state, merge, &at, &at
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.Events, pull); err != nil {
			t.Fatalf("record the pull request as %s: %v", state, err)
		}
	}
	wantPublished := func(state string, count int) {
		t.Helper()
		for {
			select {
			case event := <-stream:
				if event.Type != delivery.FinalizedEventType {
					continue
				}
				payload, ok := event.Payload.(delivery.PullRequestFinalizedEventPayload)
				if !ok || payload.Number != pull.Number || payload.State != state || payload.Merge != pull.MergeCommitSHA ||
					payload.Protected != (state == "merged") || event.IssueKey == nil || *event.IssueKey != rig.issue {
					t.Fatalf("published finalization %+v, want %s for %s#%d on %s", event, state, closeRepo, pull.Number, rig.issue)
				}
				if stored := rig.events(t, delivery.FinalizedEventType); stored != count {
					t.Fatalf("stored %d finalizations, want %d", stored, count)
				}
				return
			default:
				t.Fatalf("recording the pull request as %s did not publish a finalization", state)
			}
		}
	}
	write("open", "")
	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.ClosePullRequestOpen, closeRepo+"#71")
	if rig.status(t) == "done" {
		t.Fatalf("the refused close closed %s", rig.issue)
	}
	write("closed", "")
	wantPublished("closed", 1)
	write("open", "")
	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.ClosePullRequestOpen, closeRepo+"#71")
	write("merged", mergeCommit)
	wantPublished("merged", 2)
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
}

func TestAVerifiedCloseRefusesWorkWithNoDelivery(t *testing.T) {
	t.Parallel()
	t.Run("nothing merged and no check", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t, "VCLD")
		wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing, "default branch")
	})
	t.Run("a merge into another branch", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t, "VCLI")
		writeKnownMergeOnBase(t, rig.database, closeRepo, 72, headCommit, rig.issue, "integration/x", integrationCommit)
		wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing, closeRepo+"#72")
	})
	t.Run("a merge into the default branch with no merge commit", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t, "VCLMC")
		seedExec(t, rig.database, "remove the merge window's default branch", `delete from merge_window_repositories where repo = $1`, closeRepo)
		seedExec(t, rig.database, "remove the default branch the project's setup read from GitHub",
			`delete from repository_default_branches where repo = $1`, closeRepo)
		seedExec(t, rig.database, "record the repository's discovered default branch",
			`insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())`, closeRepo)
		writeKnownMergeOnBase(t, rig.database, closeRepo, 73, headCommit, rig.issue, "main", "")
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+rig.issue+"/workflow", nil, "alice")
		workflow := decodeBody[struct {
			PullRequests []struct {
				Number    int    `json:"number"`
				Base      string `json:"base"`
				Merge     string `json:"merge"`
				State     string `json:"state"`
				Protected *bool  `json:"protected"`
			} `json:"pull_requests"`
		}](t, wantStatus(t, "read the workflow's merged pull request", response, http.StatusOK))
		pulls := workflow.PullRequests
		if len(pulls) != 1 || pulls[0].Number != 73 || pulls[0].Base != "main" || pulls[0].State != "merged" ||
			pulls[0].Merge != "" || pulls[0].Protected == nil || *pulls[0].Protected {
			t.Fatalf("workflow pull requests = %+v, want one merged pull request with protected false and no merge SHA on main; body = %s", pulls, response.Body)
		}
		wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing, closeRepo+"#73")
	})
	t.Run("no recorded default branch", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t, "VCLM")
		seedExec(t, rig.database, "remove the recorded default branch", `delete from merge_window_repositories where repo = $1`, closeRepo)
		seedExec(t, rig.database, "remove the default branch the project's setup read from GitHub",
			`delete from repository_default_branches where repo = $1`, closeRepo)
		rig.protectedMerge(t, 70)
		wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing,
			closeRepo+"#70", "no default branch is recorded for "+closeRepo)
		seedExec(t, rig.database, "record the default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', 'base', '{}', now())`, closeRepo)
		wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	})
	t.Run("every planned merge must deliver", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t, "VCLT")
		plan := map[string]any{"tasks": []any{
			closeTask("first", map[string]any{"merges": true}),
			closeTask("prep", nil),
			closeTask("second", map[string]any{"needs": []string{"prep"}}),
			closeTask("notes", map[string]any{"merges": false}),
		}}
		wantStatus(t, "register the task plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
		rig.seedAttempt(t, "first", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, closeRepo))
		rig.protectedMerge(t, 70)
		writeKnownMergeOnBase(t, rig.database, closeRepo, 72, headCommit, rig.issue, "integration/x", integrationCommit)
		assertSecondMissing := func(t *testing.T) {
			t.Helper()
			refusal := wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing, "second")
			if strings.Contains(refusal.Reason, "first") || strings.Contains(refusal.Reason, "notes") || strings.Contains(refusal.Reason, "prep") {
				t.Fatalf("the missing delivery names a task that does not block the close: %q", refusal.Reason)
			}
			state := rig.closeState(t, rig.daemon)
			if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseDeliveryMissing.Name() ||
				state.Blockers[0].Count != 1 || len(state.Blockers[0].Keys) != 1 || state.Blockers[0].Keys[0] != "second" {
				t.Fatalf("the close state has blockers %+v, want only the undelivered second task", state.Blockers)
			}
		}
		assertSecondMissing(t)
		rig.seedAttempt(t, "second", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":71}`, strings.ToUpper(closeRepo)))
		writeKnownMergeOnBase(t, rig.database, closeRepo, 71, headCommit, rig.issue, "integration/x", integrationCommit)
		assertSecondMissing(t)
		rig.protectedMerge(t, 71)
		wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	})
	t.Run("only the joined pull request delivers its task", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			task, head string
			reported   int
		}{
			{"joiner", integrationCommit, 1360},
			{"input", headCommit, 1358},
		} {
			t.Run(tc.task, func(t *testing.T) {
				t.Parallel()
				rig := newCloseRig(t, "VCLJ")
				plan := map[string]any{"tasks": []any{closeTask(tc.task, map[string]any{"merges": true})}}
				wantStatus(t, "register the task plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
				receipt := uuid.NewString()
				rig.seedAttempt(t, tc.task, uuid.NewString(), receipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, closeRepo, tc.reported))
				seedExec(t, rig.database, "the commit the task reported",
					`update workflow_run_reports set commit_id = $2 where id = $1`, receipt, tc.head)

				seedJoinedPulls(t, rig.database, rig.issue, &rig.issue, false)

				response := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
				if tc.reported == 1360 {
					wantClosed(t, response, closeOutcomeClosed)
				} else {
					wantCloseRefused(t, response, apicode.CloseDeliveryMissing, tc.task)
				}
			})
		}
	})
}

func TestAVerifiedCloseFollowsTheJoinersMergeOutsideTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		attributed bool
	}{{"another issue", true}, {"no issue", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, "VCLJT")
			var joiner *string
			if tc.attributed {
				other := issueOfProject(t, rig.handler, rig.project, "The joiner's issue", afterMergeChecks)
				joiner = &other
			}
			seedJoinedPulls(t, rig.database, rig.issue, joiner, true)
			t.Run("pending without a plan", func(t *testing.T) {
				wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing,
					"acme/widgets#1358", "merged through acme/widgets#1360")
			})
			plan := map[string]any{"tasks": []any{closeTask("input", map[string]any{"merges": true})}}
			wantStatus(t, "register the input task's plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
			rig.seedAttempt(t, "input", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":1358}`, closeRepo))
			t.Run("pending with a plan", func(t *testing.T) {
				wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing,
					"input", "merged through acme/widgets#1360")
			})
			finishJoinedPull(t, rig.database)
			if joiner != nil {
				t.Run("terminal row without the owning issue's finalization", func(t *testing.T) {
					wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing, "input")
					tx, err := rig.database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(t.Context())
					if _, err := rig.served.deps.Events.Append(t.Context(), tx, issueOwner(rig.issue).event(
						"pull_request.finalized", model.Actor{Kind: "system", ID: "fixture-delivery"}, map[string]any{
							"repository": closeRepo, "number": 1360, "head": integrationCommit, "base": "main",
							"merge": mergeCommit, "state": "merged", "protected": true,
						})); err != nil {
						t.Fatal(err)
					}
					if err := tx.Commit(t.Context()); err != nil {
						t.Fatal(err)
					}
					wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing, "input")
				})
				now := time.Now().UTC()
				terminal := withTestPullIDs(delivery.PullRequestHead{
					Repo: closeRepo, Number: 1360, HeadSHA: integrationCommit, HeadRef: "legion/join",
					BaseRef: "main", State: "merged", MergeCommitSHA: mergeCommit, VerifiedHeadRepository: closeRepo,
					IssueKey: joiner, AttributionComplete: true, AttributionSource: "title",
					MergedAt: &now, EventAt: &now, CheckedAt: &now,
				})
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.Events, terminal); err != nil {
					t.Fatal(err)
				}
			}
			t.Run("delivered", func(t *testing.T) {
				wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
			})
		})
	}
}

func TestAVerifiedCloseJudgesTheProductionCheckAtTheJoinersMerge(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLJP")
	seedJoinedPulls(t, rig.database, rig.issue, nil, false)
	plan := map[string]any{"tasks": []any{closeTask("input", map[string]any{"merges": true})}}
	wantStatus(t, "register the input task's plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
	input := uuid.NewString()
	rig.seedAttempt(t, "input", input, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":1358}`, closeRepo))
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue)
	if err != nil || workflow.Plan == nil {
		t.Fatalf("read the input's plan: %v", err)
	}
	key := workflowstore.GeneratedProductionTaskKey(workflow.Plan.Generation, "default/input")
	seedExec(t, rig.database, "the input's production check slot",
		`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)`, rig.issue, key)

	rig.seedProductionCheck(t, key, input, "pass", integrationCommit)
	t.Run("pass at the input's recorded merge", func(t *testing.T) {
		state := rig.closeState(t, rig.daemon)
		if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseCheckPending.Name() ||
			!slices.Equal(state.Blockers[0].Keys, []string{key}) {
			t.Fatalf("an input-SHA pass left blockers %+v, want %s for %s", state.Blockers, apicode.CloseCheckPending.Name(), key)
		}
	})
	rig.seedProductionCheck(t, key, input, "fail", mergeCommit)
	t.Run("failure at the joiner's merge", func(t *testing.T) {
		wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseCheckFailed, key)
	})
	rig.seedProductionCheck(t, key, input, "pass", mergeCommit)
	t.Run("pass at the joiner's merge", func(t *testing.T) {
		wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	})
}

func TestAVerifiedCloseDoesNotWaitForAnIneligibleJoiner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, base, state string }{
		{"a closed joiner", "main", "closed"},
		{"a joiner on a side branch", "release/1", "open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, "VCLJI")
			seedJoinedPulls(t, rig.database, rig.issue, nil, true)
			seedExec(t, rig.database, "the ineligible joiner's state and base", `update pull_request_heads
				set base_ref = $1, state = case when number = 1360 then $2 else state end
				where repo = $3 and number in (1358, 1359, 1360)`, tc.base, tc.state, closeRepo)
			refusal := wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing)
			if strings.Contains(refusal.Reason, "waiting for the protected merge") {
				t.Fatalf("the refusal promises protected delivery from an ineligible joiner: %q", refusal.Reason)
			}
		})
	}
}

func TestAVerifiedCloseFollowsTheProtectedMergeThroughJoiners(t *testing.T) {
	t.Parallel()
	for _, tc := range joinedMergeChainCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, "VCLJC")
			commit := tc.seed(t, rig.database, rig.issue)
			plan := map[string]any{"tasks": []any{closeTask("input", map[string]any{"merges": true})}}
			wantStatus(t, "register the input task's plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
			rig.seedAttempt(t, "input", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":1358}`, closeRepo))
			workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue)
			if err != nil {
				t.Fatalf("read the input task's delivery evidence: %v", err)
			}
			pull := workflow.Pull(closeRepo, 1358)
			if pull == nil {
				t.Fatal("the workflow did not read the input pull request")
			}
			if tc.pending {
				commit = ""
			}
			if got := workflow.DeliveryMerge(pull); got != commit {
				t.Errorf("the input's delivery merge = %q, want %q", got, commit)
			}
			response := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
			if tc.pending {
				wantCloseRefused(t, response, apicode.CloseDeliveryMissing, "input", "waiting for the protected merge")
				return
			}
			wantClosed(t, response, closeOutcomeClosed)
		})
	}
}

func TestAVerifiedCloseCountsAMergeAtTheHeadOfAReleasePullRequest(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLR")
	plan := map[string]any{"tasks": []any{closeTask("work", map[string]any{"merges": true})}}
	wantStatus(t, "register the task plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
	rig.seedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, closeRepo))
	rig.protectedMerge(t, 70)
	writeHeadOnBase(t, rig.database, closeRepo, 71, mergeCommit, "open", "", "release/1")

	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
}

func TestAVerifiedCloseCountsAMergeWithAMatchingHead(t *testing.T) {
	t.Parallel()
	for _, tc := range matchingMergeHeadCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, "VCLH")
			plan := map[string]any{"tasks": []any{closeTask("work", map[string]any{"merges": true})}}
			wantStatus(t, "register the task plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
			rig.seedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, closeRepo))
			tc.seed(t, rig.database, closeRepo, rig.issue, 70)

			wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
		})
	}
}

func TestAVerifiedCloseRequiresThePlannedTasksOwnProtectedMerge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project         string
		finalHead, provedHead string
		otherTask, closes     bool
	}{
		{name: "missing final head", project: "VCLH0"},
		{name: "different final head", project: "VCLH1", finalHead: newHeadCommit, provedHead: newHeadCommit},
		{name: "unverified final head", project: "VCLH2", finalHead: headCommit},
		{name: "repository proof for a different head", project: "VCLH3", finalHead: headCommit, provedHead: newHeadCommit},
		{name: "another task's merge", project: "VCLH4", otherTask: true},
		{name: "confirmed owned merge", project: "VCLH5", finalHead: headCommit, provedHead: headCommit, closes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, test.project)
			tasks := []any{closeTask("work", map[string]any{"merges": true})}
			if test.otherTask {
				tasks = append(tasks, closeTask("other", map[string]any{"merges": true}))
			}
			wantStatus(t, "register the task plan", rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": tasks}), http.StatusOK)
			rig.seedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, closeRepo))
			if test.otherTask {
				rig.seedAttempt(t, "other", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":71}`, closeRepo))
				rig.protectedMerge(t, 71)
			} else {
				writeKnownMergeOnBase(t, rig.database, closeRepo, 70, test.finalHead, rig.issue, "main", mergeCommit)
				if test.provedHead != "" {
					seedExec(t, rig.database, "record repository evidence at the specified head", `
						update pull_request_heads set verified_head_repository = repo,
							verified_repository_head_sha = $3, verified_repository_event_at = event_at
						where repo = $1 and number = $2`, closeRepo, 70, test.provedHead)
				}
			}

			response := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
			if test.closes {
				wantClosed(t, response, closeOutcomeClosed)
				if status := rig.status(t); status != "done" {
					t.Fatalf("the verified close left %s in %s, want done", rig.issue, status)
				}
				return
			}
			refusal := wantCloseRefused(t, response, apicode.CloseDeliveryMissing, "work")
			if strings.Contains(refusal.Reason, "other") {
				t.Fatalf("the refusal also names the delivered task: %q", refusal.Reason)
			}
			if status := rig.status(t); status == "done" {
				t.Fatalf("the refused close closed %s", rig.issue)
			}
		})
	}
}

func TestAVerifiedCloseRequiresAProvenFinalHeadForAPositionalPlan(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project, finalHead              string
		proven, otherTask, otherIssue, closes bool
	}{
		{name: "missing final head", project: "VCLO0"},
		{name: "unverified final head", project: "VCLO1", finalHead: headCommit},
		{name: "different final head", project: "VCLO2", finalHead: newHeadCommit, proven: true},
		{name: "another task's merge", project: "VCLO3", otherTask: true},
		{name: "another issue's merge", project: "VCLO5", finalHead: headCommit, proven: true, otherIssue: true},
		{name: "confirmed owned merge", project: "VCLO4", finalHead: headCommit, proven: true, closes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, test.project)
			tasks := []any{map[string]any{"id": "work", "steps": []string{"implementer", "acceptance:owner"}}}
			if test.otherTask {
				tasks = append(tasks, map[string]any{"id": "other", "steps": []string{"implementer", "acceptance:owner"}})
			}
			wantStatus(t, "register the positional plan", rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": tasks}), http.StatusOK)
			rig.recordPositionalPass(t, "work", "acceptance", 2, 70, headCommit)
			if test.otherTask {
				rig.recordPositionalPass(t, "other", "acceptance", 2, 71, headCommit)
				rig.protectedMerge(t, 71)
			} else {
				owner := rig.issue
				if test.otherIssue {
					owner = rig.routeTour.issue(t).Key
				}
				writeKnownMergeOnBase(t, rig.database, closeRepo, 70, test.finalHead, owner, "main", mergeCommit)
				if test.proven {
					verifyFixturePullRepository(t, rig.database, closeRepo, 70)
				}
			}

			response := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
			if test.closes {
				wantClosed(t, response, closeOutcomeClosed)
				if status := rig.status(t); status != "done" {
					t.Fatalf("the verified close left %s in %s, want done", rig.issue, status)
				}
				return
			}
			refusal := wantCloseRefused(t, response, apicode.CloseDeliveryMissing, "work")
			if strings.Contains(refusal.Reason, "other") {
				t.Fatalf("the refusal also names the delivered task: %q", refusal.Reason)
			}
			if status := rig.status(t); status == "done" {
				t.Fatalf("the refused close closed %s", rig.issue)
			}
		})
	}
}

func TestAVerifiedCloseUsesTheAcceptanceAfterJoinedPositionalSteps(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project, finalHead string
		closes                   bool
	}{
		{name: "earlier implementation head", project: "VCLJ0", finalHead: headCommit},
		{name: "accepted head", project: "VCLJ1", finalHead: newHeadCommit, closes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, test.project)
			wantStatus(t, "register the joined positional plan", rig.putPlan(t, uuid.NewString(), map[string]any{
				"tasks": []any{map[string]any{"id": "work", "steps": []string{"implementer", "tester+reviewer", "acceptance:owner"}}},
			}), http.StatusOK)
			rig.recordPositionalPass(t, "work", "implementer", 1, 70, headCommit)
			rig.recordPositionalPass(t, "work", "acceptance", 4, 70, newHeadCommit)
			writeKnownMergeOnBase(t, rig.database, closeRepo, 70, test.finalHead, rig.issue, "main", mergeCommit)
			verifyFixturePullRepository(t, rig.database, closeRepo, 70)

			response := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
			if test.closes {
				wantClosed(t, response, closeOutcomeClosed)
			} else {
				wantCloseRefused(t, response, apicode.CloseDeliveryMissing, "work")
			}
		})
	}
}

func TestAVerifiedCloseUsesOnlyTheCurrentOccurrenceAcrossRepositorySpellings(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project, oldHead, currentHead string
		foreign, closes                     bool
	}{
		{name: "newer head differs", project: "VCLS0", oldHead: headCommit, currentHead: newHeadCommit},
		{name: "newer attribution names another issue", project: "VCLS1", oldHead: headCommit, currentHead: headCommit, foreign: true},
		{name: "newer head matches", project: "VCLS2", oldHead: newHeadCommit, currentHead: headCommit, closes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, test.project)
			wantStatus(t, "register the positional plan", rig.putPlan(t, uuid.NewString(), map[string]any{
				"tasks": []any{map[string]any{"id": "work", "steps": []string{"implementer", "acceptance:owner"}}},
			}), http.StatusOK)
			rig.recordPositionalPass(t, "work", "acceptance", 2, 70, headCommit)

			write := func(repo, head, issue string, observed time.Time) {
				t.Helper()
				writeKnownMergeOnBase(t, rig.database, repo, 70, head, issue, "main", mergeCommit)
				seedExec(t, rig.database, "prove the repository at the occurrence's recorded head", `
					update pull_request_heads set event_at = $2, verified_head_repository = repo,
						verified_repository_head_sha = head_sha, verified_repository_event_at = $2
					where repo = $1 and number = 70`, repo, observed)
			}
			owner := rig.issue
			if test.foreign {
				owner = rig.routeTour.issue(t).Key
			}
			var olderSpelling, currentSpelling string
			if err := rig.database.Pool.QueryRow(t.Context(), `select least($1::text, $2::text), greatest($1::text, $2::text)`,
				closeRepo, strings.ToUpper(closeRepo)).Scan(&olderSpelling, &currentSpelling); err != nil {
				t.Fatalf("order the repository spellings: %v", err)
			}
			if olderSpelling == currentSpelling {
				t.Fatalf("the repository spelling fixture needs two distinct spellings, got %q", olderSpelling)
			}
			write(olderSpelling, test.oldHead, rig.issue, at(5))
			write(currentSpelling, test.currentHead, owner, at(15))

			response := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
			if test.closes {
				wantClosed(t, response, closeOutcomeClosed)
			} else {
				wantCloseRefused(t, response, apicode.CloseDeliveryMissing, "work")
			}
		})
	}
}

func (rig closeRig) recordPositionalPass(t *testing.T, task, role string, place, number int, head string) {
	t.Helper()
	path := "/api/v2/issues/" + rig.issue + "/steps/" + uuid.NewString()
	put := func(path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(rig.daemon.Broker.presenting(t, http.MethodPut, path, rig.daemon.Token, body))
	}
	wantStatus(t, "record the passing step", put(path, map[string]any{
		"task": task, "step": place, "kind": "step", "role": role, "generation": 1,
		"started_at": at(5 * place), "ended_at": at(5*place + 1), "result": "passed", "repo": closeRepo, "pull_request": number,
	}), http.StatusOK)
	wantStatus(t, "record the passing step's commit", put(path+"/commit-set", map[string]any{"end_commit": head}), http.StatusOK)
}

func TestANoTaskCloseCreditsOnlyItsOwnAttributedProtectedMerge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project string
		foreign, none bool
	}{
		{name: "this issue", project: "VCLNA"},
		{name: "another issue", project: "VCLNB", foreign: true},
		{name: "no issue", project: "VCLNC", none: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, test.project)
			owner := rig.issue
			if test.foreign {
				owner = rig.routeTour.issue(t).Key
			}
			rig.protectedMerge(t, 70)
			if test.foreign || test.none {
				var attributed any = owner
				if test.none {
					attributed = nil
				}
				seedExec(t, rig.database, "record the merge's actual attribution",
					`update pull_request_heads set issue_key = $1 where repo = $2 and number = 70`, attributed, closeRepo)
			}
			steps, err := workflowstore.IssueSteps(t.Context(), rig.database.Pool, rig.issue)
			if err != nil {
				t.Fatal(err)
			}
			if len(steps) != 0 {
				t.Fatalf("the no-task fixture contains %d task steps", len(steps))
			}
			response := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
			if test.foreign || test.none {
				wantCloseRefused(t, response, apicode.CloseDeliveryMissing)
			} else {
				wantClosed(t, response, closeOutcomeClosed)
			}
		})
	}
}

func TestAVerifiedCloseRefusesAFailedCheck(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name            string
		project         string
		requireApproval bool
	}{
		{name: "approved check", project: "VCLF", requireApproval: true},
		{name: "live check on an ungated root", project: "VCLFL"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, test.project)
			content := checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully.")
			if test.requireApproval {
				publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})
				rig.approveVerification(t, content)
			} else {
				publishGatedSteps(t, rig.handler, rig.project, []string{})
				rig.verification(t, content)
			}
			rig.protectedMerge(t, 70)
			rig.record(t, "k1", "fail", headCommit)
			rig.passStands(t, "k1", model.PassStandsNo)
			if state := rig.closeState(t, rig.daemon); len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseCheckFailed.Name() {
				t.Errorf("GET close blockers = %+v, want one CLOSE_CHECK_FAILED", state.Blockers)
			}
			wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseCheckFailed, "k1")
		})
	}
}

func TestACheckThatNamesNoBranchIsReadAtItsOwnPullRequestAtClose(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/work-part", "legion/work-whole"
	rig := newCloseRig(t, "VCLBH")
	rig.approveVerification(t, ciCheckBlock("part", `branches="`+partBranch+`"`)+"\n"+ciCheckBlock("whole", ciCheckOrdinary))
	plan := map[string]any{"tasks": []any{
		closeTask("part", map[string]any{"merges": true}),
		closeTask("whole", map[string]any{"merges": true}),
	}}
	wantStatus(t, "select the two separately delivered tasks", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
	for _, row := range []struct {
		task, branch, head, merge string
		number                    int
	}{
		{task: "part", branch: partBranch, head: headCommit, merge: mergeCommit, number: 70},
		{task: "whole", branch: wholeBranch, head: nearHeadCommit, merge: strings.Repeat("7", 40), number: 71},
	} {
		receipt := uuid.NewString()
		rig.seedAttempt(t, row.task, uuid.NewString(), receipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, closeRepo, row.number))
		seedExec(t, rig.database, "record the task report's exact head", `update workflow_run_reports set commit_id = $2 where id = $1`, receipt, row.head)
		writeKnownMergeOnBase(t, rig.database, closeRepo, row.number, row.head, rig.issue, "main", row.merge)
		seedExec(t, rig.database, "name the merged pull's branch", `update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`, closeRepo, row.number, row.branch)
		verifyFixturePullRepository(t, rig.database, closeRepo, row.number)
	}
	rig.record(t, "part", "pass", headCommit)
	rig.record(t, "whole", "pass", headCommit)
	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseCheckPending, "whole")
	if state := rig.closeState(t, rig.daemon); len(state.Blockers) != 1 || !slices.Equal(state.Blockers[0].Keys, []string{"whole"}) {
		t.Fatalf("verified close blockers = %+v; want only whole at its own pull-request head", state.Blockers)
	}
	rig.record(t, "whole", "pass", nearHeadCommit)
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
}

func TestAVerifiedCloseRefusesACheckWithNoStandingPass(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLN")
	publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})
	rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
	rig.protectedMerge(t, 70)
	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseCheckPending, "k1")
}

const closeDocumentCheck = ":::check{#d1 when=\"default_branch\"}\nThe trunk carries the document.\n:::\n"

func TestAVerifiedCloseDeliversDocumentOnlyWorkByItsChecks(t *testing.T) {
	t.Parallel()
	t.Run("a newer draft adds no hold when the approved check passes", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t, "VCLO")
		publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})
		rig.approveVerification(t, closeDocumentCheck)
		rig.record(t, "d1", "pass", mergeCommit)
		rig.passStands(t, "d1", model.PassStandsYes)
		rig.verification(t, closeDocumentCheck+"\n:::check{#draft when=\"default_branch\"}\nThe draft adds another check.\n:::\n")
		if state := rig.closeState(t, rig.daemon); len(state.Blockers) != 0 {
			t.Fatalf("GET close blockers = %+v, want none after a passing approved check", state.Blockers)
		}
		wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	})
	t.Run("a newer draft cannot drop an approved check with no result", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t, "VCLQ")
		publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})
		rig.approveVerification(t, closeDocumentCheck+"\n:::check{#d2 when=\"default_branch\"}\nThe trunk renders the document.\n:::\n")
		rig.record(t, "d1", "pass", mergeCommit)
		rig.verification(t, closeDocumentCheck)
		if state := rig.closeState(t, rig.daemon); len(state.Blockers) != 1 ||
			state.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || !slices.Equal(state.Blockers[0].Keys, []string{"d2"}) {
			t.Fatalf("GET close blockers = %+v, want CLOSE_CHECK_PENDING for approved d2", state.Blockers)
		}
		wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseCheckPending, "d2")
	})
	t.Run("live checks deliver work on an ungated root", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t, "VCLDL")
		publishGatedSteps(t, rig.handler, rig.project, []string{})
		rig.verification(t, closeDocumentCheck)
		rig.record(t, "d1", "pass", mergeCommit)
		rig.passStands(t, "d1", model.PassStandsYes)
		if state := rig.closeState(t, rig.daemon); len(state.Blockers) != 0 {
			t.Errorf("GET close blockers = %+v, want none", state.Blockers)
		}
		wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	})
	t.Run("an unapproved standing pass does not deliver", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t, "VCLDA")
		publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})
		document := rig.verification(t, closeDocumentCheck)
		rig.record(t, "d1", "pass", mergeCommit)
		rig.passStands(t, "d1", model.PassStandsYes)
		if state := rig.closeState(t, rig.daemon); len(state.Blockers) != 1 || state.Blockers[0].Rule != "CLOSE_DELIVERY_MISSING" {
			t.Fatalf("GET close blockers = %+v, want missing delivery while the only pass is unapproved", state.Blockers)
		}
		wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing, "no Verification check")
		approveVersion(t, rig.handler, document, "alice", 1)
		wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	})
	t.Run("unapproved failed and pending checks do not block a protected merge", func(t *testing.T) {
		t.Parallel()
		rig := newCloseRig(t, "VCLDB")
		publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})
		rig.verification(t, checkStatesBlock("failed", ciCheckOrdinary, "The command prints a receipt.")+"\n"+
			checkStatesBlock("pending", ciCheckOrdinary, "The command exits successfully."))
		rig.protectedMerge(t, 70)
		rig.record(t, "failed", "fail", headCommit)
		rig.passStands(t, "failed", model.PassStandsNo)
		wantCloseError(t, closeCheckPatch(t, rig.handler, rig.issue, "done"), apicode.IssueChecksNotPassing)
		if state := rig.closeState(t, rig.daemon); len(state.Blockers) != 0 {
			t.Errorf("the close state has blockers %+v, want no blockers from unapproved checks", state.Blockers)
		}
		wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
		if mark := rig.closedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
			t.Fatalf("issue.closed mark = %+v, want verified delivery from the protected merge", mark)
		}
	})
}

func TestAVerifiedCloseRefusesAnOpenAsk(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLQA")
	rig.protectedMerge(t, 70)
	asked := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/asks", map[string]any{
		"question": "Which way does the close go?", "actor": map[string]any{"kind": "session", "id": tourSession},
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("open an ask: %d %s", asked.Code, asked.Body.String())
	}
	ask := decodeBody[struct {
		ID string `json:"id"`
	}](t, asked).ID
	answered := createIssueAsk(t, rig.handler, rig.issue, "Which way does the close go after the answer?")
	resolved := createChangeableAsk(t, rig.handler, rig.issue).ID
	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseAskOpen, ask, answered, resolved)
	if rig.status(t) == "done" {
		t.Fatalf("the refused close closed %s", rig.issue)
	}
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"text": "This way."}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: %d %s", answered, response.Code, response.Body.String())
	}
	if response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Settled in the thread.", "actor": sessionActor(),
	}); response.Code != http.StatusOK {
		t.Fatalf("resolve ask %s: %d %s", resolved, response.Code, response.Body.String())
	}
	refusal := wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseAskOpen, ask)
	if strings.Contains(refusal.Reason, answered) || strings.Contains(refusal.Reason, resolved) {
		t.Fatalf("the refusal %q names an ask that is answered or resolved", refusal.Reason)
	}
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "That way."}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: %d %s", ask, response.Code, response.Body.String())
	}
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
}

func (rig closeRig) putPlan(t *testing.T, id string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["source"], body["generation"] = "default", 1
	route := apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/v2/issues/" + rig.issue + "/plans/" + id}}
	return rig.serve(rig.request(t, route, tourRequest{As: rig.daemon, Body: body}, ""))
}

func closeTask(id string, fields map[string]any) map[string]any {
	task := map[string]any{"id": id, "role": "implementer"}
	for name, value := range fields {
		task[name] = value
	}
	return task
}

func (rig closeRig) seedAttempt(t *testing.T, task, attempt, receipt, pullRequest string) {
	t.Helper()
	var pull report.ResultPullRequest
	if err := json.Unmarshal([]byte(pullRequest), &pull); err != nil {
		t.Fatal(err)
	}
	repositoryID, pullID := testPullIDs(pull.Repository, pull.Number)
	key := "default/" + task
	for _, step := range []struct {
		what, query string
		args        []any
	}{
		{"the task's slot", `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $3) on conflict do nothing`,
			[]any{rig.issue, key, task}},
		{"the attempt", `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, $4, gen_random_uuid(), $5, 'plan', 1, jsonb_build_object('id', $4::text, 'role', 'implementer'))`,
			[]any{rig.issue, attempt, key, task, rig.project}},
		{"its launch", `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($1, $2, 1, $2::uuid::text, 'task', 0, 1, 'session-' || $2::uuid::text, gen_random_uuid())`, []any{rig.issue, attempt}},
		{"its report", `insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
			values ($3, $1, $2, 1, 'The work.', 'pass', $4, '{}', $5::jsonb, $6, $7)`,
			[]any{rig.issue, attempt, receipt, headCommit, pullRequest, repositoryID, pullID}},
		{"the slot's attempt", `update workflow_task_slots set attempt = $3 where issue_key = $1 and task_key = $2`, []any{rig.issue, key, attempt}},
	} {
		seedExec(t, rig.database, step.what, step.query, step.args...)
	}
}

func (rig closeRig) seedProductionCheck(t *testing.T, key, input, decision, commit string) {
	t.Helper()
	attempt := uuid.NewString()
	for _, step := range []struct {
		what, query string
		args        []any
	}{
		{"the production check's attempt", `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, $3, gen_random_uuid(), $4, 'plan', 1, jsonb_build_object('id', $3::text, 'role', 'tester', 'type', 'production'))`,
			[]any{rig.issue, attempt, key, rig.project}},
		{"its input", `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ($1, $2, $3, false)`,
			[]any{rig.issue, attempt, input}},
		{"its launch", `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($1, $2, 1, $3, 'task', 0, (select coalesce(max(start_no), 0) + 1 from workflow_run_launches where issue_key = $1 and task = $3),
			$4, gen_random_uuid())`, []any{rig.issue, attempt, key, "session-" + attempt}},
		{"its report", `insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision)
			values (gen_random_uuid(), $1, $2, 1, 'The production check.', $3, $4, '{}', $3)`, []any{rig.issue, attempt, decision, commit}},
		{"the slot's attempt", `update workflow_task_slots set attempt = $3 where issue_key = $1 and task_key = $2`, []any{rig.issue, key, attempt}},
	} {
		seedExec(t, rig.database, step.what, step.query, step.args...)
	}
}

func (rig closeRig) seedDefect(t *testing.T) string {
	t.Helper()
	wantStatus(t, "register a task plan", rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": []any{closeTask("work", nil)}}), http.StatusOK)
	attempt, receipt := uuid.NewString(), uuid.NewString()
	rig.seedAttempt(t, "work", attempt, receipt, `{"repository":"`+closeRepo+`","number":70}`)
	seedExec(t, rig.database, "the defect", `insert into workflow_task_defects (issue_key, attempt, receipt) values ($1, $2, $3)`, rig.issue, attempt, receipt)
	return receipt
}

func TestAVerifiedCloseRefusesARecordedDefect(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLE")
	rig.protectedMerge(t, 70)
	receipt := rig.seedDefect(t)
	wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDefectOpen, receipt)
}

func TestAPlanTaskFixesOnlyADefectRecordedOnItsIssue(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLU")
	rig.seedDefect(t)
	response := rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": []any{closeTask("work", nil),
		closeTask("fix", map[string]any{"fixes_defect": uuid.NewString()})}})
	if body := decodeBody[errorBody](t, response); response.Code != http.StatusBadRequest || body.Code != apicode.PlanInput.Name() ||
		!strings.Contains(body.Error, "no defect report recorded") {
		t.Fatalf("a plan task fixing an unknown defect answered %d %s, want 400 %s", response.Code, response.Body.String(), apicode.PlanInput.Name())
	}
}

func TestAVerifiedCloseTakesADefectAsAnsweredByItsDeliveredTask(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCLY")
	rig.protectedMerge(t, 70)
	receipt := rig.seedDefect(t)
	plan := uuid.NewString()
	fix := map[string]any{"tasks": []any{closeTask("work", nil), closeTask("fix", map[string]any{"fixes_defect": receipt}),
		closeTask("fix-more", map[string]any{"fixes_defect": receipt})}}
	wantStatus(t, "plan the fix", rig.putPlan(t, plan, fix), http.StatusOK)
	stored := decodeBody[model.PlanRecord](t, wantStatus(t, "read the stored plan back", rig.putPlan(t, plan, fix), http.StatusOK))
	if len(stored.Tasks) != 3 || stored.Tasks[1].ID != "fix" || stored.Tasks[1].FixesDefect != receipt ||
		stored.Tasks[2].ID != "fix-more" || stored.Tasks[2].FixesDefect != receipt || stored.Tasks[0].FixesDefect != "" {
		t.Fatalf("the stored plan holds tasks %+v, want both fixes naming fixes_defect %s and work naming none", stored.Tasks, receipt)
	}
	defectOpen := func(t *testing.T, undelivered string) {
		t.Helper()
		wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDeliveryMissing, undelivered)
		state := rig.closeState(t, rig.daemon)
		if !slices.ContainsFunc(state.Blockers, func(blocker issueCloseBlocker) bool {
			return blocker.Rule == apicode.CloseDefectOpen.Name() && slices.Equal(blocker.Keys, []string{receipt})
		}) {
			t.Fatalf("the close state has blockers %+v, want the defect %s open", state.Blockers, receipt)
		}
	}
	defectOpen(t, "fix")
	rig.seedAttempt(t, "fix", uuid.NewString(), uuid.NewString(), `{"repository":"`+closeRepo+`","number":70}`)
	defectOpen(t, "fix-more")
	rig.seedAttempt(t, "fix-more", uuid.NewString(), uuid.NewString(), `{"repository":"`+closeRepo+`","number":71}`)
	defectOpen(t, "fix-more")
	rig.protectedMerge(t, 71)
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
}

type closeSnapshotTasks struct {
	Tasks []struct {
		ID           string  `json:"id"`
		Cancelled    bool    `json:"cancelled"`
		CancelReason *string `json:"cancel_reason"`
	} `json:"tasks"`
}

func TestAVerifiedCloseTakesADefectAsAnsweredOnlyByAReasonedCancellation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, project, reason string
	}{{"with a reason", "VCLX", "The defect is outside this issue's scope."}, {"without a reason", "VCLZ", ""}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, test.project)
			rig.protectedMerge(t, 70)
			receipt := rig.seedDefect(t)
			wantStatus(t, "plan the fix", rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": []any{closeTask("work", nil),
				closeTask("fix", map[string]any{"fixes_defect": receipt})}}), http.StatusOK)
			refused := rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": []any{closeTask("work", nil), closeTask("fix", map[string]any{"fixes_defect": receipt})},
				"cancellations": []any{map[string]any{"task": "work", "reason": "Not removed."}}})
			if body := decodeBody[errorBody](t, refused); refused.Code != http.StatusBadRequest || body.Code != apicode.PlanInput.Name() {
				t.Fatalf("a cancellation of a kept task answered %d %s, want 400 %s", refused.Code, refused.Body.String(), apicode.PlanInput.Name())
			}
			removal := map[string]any{"tasks": []any{closeTask("work", nil)}}
			if test.reason != "" {
				removal["cancellations"] = []any{map[string]any{"task": "fix", "reason": test.reason}}
			}
			wantStatus(t, "cancel the fix", rig.putPlan(t, uuid.NewString(), removal), http.StatusOK)
			route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.issue + "/workflow"}}
			snapshot := decodeBody[closeSnapshotTasks](t, wantStatus(t, "read the workflow", rig.serve(rig.request(t, route, tourRequest{As: tourPerson("alice")}, "")), http.StatusOK))
			var stored *string
			for _, task := range snapshot.Tasks {
				if task.ID == "fix" && task.Cancelled {
					stored = task.CancelReason
				}
			}
			if (stored == nil) != (test.reason == "") || stored != nil && *stored != test.reason {
				t.Fatalf("the cancelled fix holds cancel_reason %v, want %q", stored, test.reason)
			}
			response := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
			if test.reason == "" {
				wantCloseRefused(t, response, apicode.CloseDefectOpen, receipt)
				return
			}
			wantClosed(t, response, closeOutcomeClosed)
		})
	}
}

func TestAVerifiedCloseWaitsForTheProductionCheckOfEachMerge(t *testing.T) {
	t.Parallel()
	type productionRig struct {
		closeRig
		work, extra, merge, extraMerge, other string
	}
	setup := func(t *testing.T, project string) productionRig {
		t.Helper()
		rig := productionRig{closeRig: newCloseRig(t, project), merge: uuid.NewString(), extraMerge: uuid.NewString(), other: uuid.NewString()}
		rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
		plan := map[string]any{"tasks": []any{closeTask("work", map[string]any{"merges": true}),
			closeTask("extra", map[string]any{"merges": true}), closeTask("notes", map[string]any{"merges": false})}}
		wantStatus(t, "register the task plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
		rig.seedAttempt(t, "notes", rig.other, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":69}`, closeRepo))
		rig.seedAttempt(t, "work", rig.merge, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, closeRepo))
		rig.seedAttempt(t, "extra", rig.extraMerge, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":71}`, closeRepo))
		rig.protectedMerge(t, 70)
		rig.record(t, "k1", "pass", headCommit)
		rig.passStands(t, "k1", model.PassStandsYes)
		workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue)
		if err != nil || workflow.Plan == nil {
			t.Fatalf("read the workflow of %s: %v", rig.issue, err)
		}
		rig.work = workflowstore.GeneratedProductionTaskKey(workflow.Plan.Generation, "default/work")
		rig.extra = workflowstore.GeneratedProductionTaskKey(workflow.Plan.Generation, "default/extra")
		for _, key := range []string{rig.work, rig.extra} {
			seedExec(t, rig.database, "the production check's slot",
				`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)`, rig.issue, key)
		}
		return rig
	}
	type blocked struct {
		code apicode.Code
		keys []string
	}
	wantBlocked := func(t *testing.T, rig productionRig, want ...blocked) {
		t.Helper()
		wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), want[0].code, want[0].keys...)
		state := rig.closeState(t, rig.daemon)
		matches := len(state.Blockers) == len(want)
		for i := 0; matches && i < len(want); i++ {
			matches = state.Blockers[i].Rule == want[i].code.Name() && slices.Equal(state.Blockers[i].Keys, want[i].keys)
		}
		if !matches {
			t.Fatalf("the close state has blockers %+v, want %+v", state.Blockers, want)
		}
	}
	t.Run("the check of each delivered merge holds the close", func(t *testing.T) {
		t.Parallel()
		rig := setup(t, "VCLPC")
		missingExtra := blocked{apicode.CloseDeliveryMissing, []string{"extra"}}
		wantBlocked(t, rig, missingExtra, blocked{apicode.CloseCheckPending, []string{rig.work}})
		rig.seedProductionCheck(t, rig.work, rig.other, "pass", mergeCommit)
		wantBlocked(t, rig, missingExtra, blocked{apicode.CloseCheckPending, []string{rig.work}})
		rig.seedProductionCheck(t, rig.work, rig.merge, "pass", headCommit)
		wantBlocked(t, rig, missingExtra, blocked{apicode.CloseCheckPending, []string{rig.work}})
		rig.seedProductionCheck(t, rig.work, rig.merge, "fail", mergeCommit)
		wantBlocked(t, rig, missingExtra, blocked{apicode.CloseCheckFailed, []string{rig.work}})
		rig.seedProductionCheck(t, rig.work, rig.merge, "pass", mergeCommit)
		wantBlocked(t, rig, missingExtra)
		rig.protectedMerge(t, 71)
		wantBlocked(t, rig, blocked{apicode.CloseCheckPending, []string{rig.extra}})
		rig.seedProductionCheck(t, rig.extra, rig.extraMerge, "pass", mergeCommit)
		wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	})
	t.Run("a cancelled production check holds nothing", func(t *testing.T) {
		t.Parallel()
		rig := setup(t, "VCLPD")
		rig.protectedMerge(t, 71)
		seedExec(t, rig.database, "cancel the production checks",
			`update workflow_task_slots set cancelled = true where issue_key = $1 and task_key = any($2)`, rig.issue, []string{rig.work, rig.extra})
		wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	})
}

func TestAVerifiedChildCloseUsesTheTerminalPullOfItsParentsJoinedMerge(t *testing.T) {
	t.Parallel()
	child := newCloseRig(t, "VCLCJ")
	parent := child
	parent.issue = issueOfProject(t, child.handler, child.project, "The parent delivering the child's work", closeDocumentCheck)
	terminalIssue := issueOfProject(t, child.handler, child.project, "The issue owning the protected pull", closeDocumentCheck)
	wantStatus(t, "attach the original child", dispatchRequest(t, child.handler, http.MethodPatch, "/api/v1/issues/"+child.issue,
		map[string]string{"parent": parent.issue}, "alice"), http.StatusOK)
	publishGatedSteps(t, child.handler, child.project, []string{model.GatedStepCriteria})
	child.approveVerification(t, ":::check{#d1 when=\"after_merge\"}\nThe protected merge contains the child's work.\n:::\n")
	wantStatus(t, "select the child's work without a separate pull", child.putPlan(t, uuid.NewString(), map[string]any{
		"tasks": []any{closeTask("work", map[string]any{"merges": false})},
	}), http.StatusOK)
	wantStatus(t, "select the parent's delegation and delivery", parent.putPlan(t, uuid.NewString(), map[string]any{
		"tasks": []any{closeTask("delegate", map[string]any{"child_issue": child.issue, "merges": false}), closeTask("deliver", map[string]any{"merges": true})},
	}), http.StatusOK)

	childCommit := strings.Repeat("8", 40)
	childAttempt, childReceipt := uuid.NewString(), uuid.NewString()
	child.seedAttempt(t, "work", childAttempt, childReceipt, "null")
	seedExec(t, child.database, "accept a child result with no pull", `update workflow_run_reports
		set commit_id = $2, task_decision = 'pass', result_pull_request = null, pull_repository_id = null, pull_request_id = null
		where id = $1`, childReceipt, childCommit)
	seedExec(t, child.database, "record the child's exact repository placement", `update workflow_run_launches
		set placement = $3 where issue_key = $1 and run_id = $2 and launch = 1`, child.issue, childAttempt,
		report.Placement{Repository: closeRepo, Revision: childCommit})
	const intermediatePull, terminalPull = 70, 72
	deliveryAttempt := uuid.NewString()
	parent.seedAttempt(t, "deliver", deliveryAttempt, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, closeRepo, intermediatePull))
	input := report.TaskDependencyResult{Issue: child.issue, TaskKey: "default/work", Attempt: childAttempt, Repository: closeRepo, Revision: childCommit}
	seedExec(t, child.database, "bind the parent's delivery to the accepted child revision", `update workflow_task_attempts
		set task = jsonb_set(task, '{dependency_inputs}', $3::jsonb) where issue_key = $1 and id = $2`,
		parent.issue, deliveryAttempt, []report.TaskDependencyResult{input})

	observe := func(issue string, number int, head, merge string) {
		t.Helper()
		at := time.Now().UTC()
		pull := delivery.PullRequestHead{Repo: closeRepo, Number: number, HeadSHA: head, HeadRef: "legion/" + issue,
			BaseRef: "main", State: "open", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
			VerifiedHeadRepository: closeRepo, EventAt: &at, CheckedAt: &at}
		if merge != "" {
			pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &at
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), child.database.Pool, child.served.deps.Events, withTestPullIDs(pull)); err != nil {
			t.Fatalf("record %s#%d for %s: %v", closeRepo, number, issue, err)
		}
	}
	observe(terminalIssue, terminalPull, integrationCommit, "")
	observe(parent.issue, intermediatePull, headCommit, integrationCommit)
	check := "dispatch://" + child.issue + "/artifact/verification-md#b-d1"
	recordAfterMerge(t, child.handler, child.issue, check, "tester", "pass", integrationCommit)
	wantCloseRefused(t, child.close(t, child.daemon, uuid.NewString(), child.revision(t)), apicode.CloseCheckPending, "d1")

	observe(terminalIssue, terminalPull, integrationCommit, mergeCommit)
	seedExec(t, child.database, "the protected merge contains the child's exact accepted commit", `insert into commit_holds
		(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())`, closeRepo, mergeCommit, childCommit)
	wantBases(t, "the child's check uses the terminal pull's protected merge", readAfterMerge(t, child.handler, child.issue)["d1"],
		branchBasis("main", mergeCommit))
	wantCloseRefused(t, child.close(t, child.daemon, uuid.NewString(), child.revision(t)), apicode.CloseCheckPending, "d1")
	recordAfterMerge(t, child.handler, child.issue, check, "tester", "pass", mergeCommit)
	request := uuid.NewString()
	wantClosed(t, child.close(t, child.daemon, request, child.revision(t)), closeOutcomeClosed)
	if mark := child.closedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request {
		t.Fatalf("the child's close mark = %+v, want verified for request %s", mark, request)
	}
}

func TestARequiredProductionCheckHoldsVerifiedChildClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, project string }{
		{"pending report keeps the tester live", "R22P"},
		{"pass and fail retain their check outcome", "R22F"},
		{"repeated close preserves the recorded check", "R22R"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, tc.project)
			parent := rig.routeTour.issue(t)
			wantStatus(t, "record the production check's parent",
				dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.issue,
					map[string]any{"parent": parent.Key}, "alice"), http.StatusOK)
			rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
			wantStatus(t, "register the merging task",
				rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": []any{closeTask("work", map[string]any{"merges": true})}}), http.StatusOK)
			mergeAttempt := uuid.NewString()
			rig.seedAttempt(t, "work", mergeAttempt, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, closeRepo))
			rig.protectedMerge(t, 70)
			rig.record(t, "k1", "pass", headCommit)
			rig.passStands(t, "k1", model.PassStandsYes)
			workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue)
			if err != nil || workflow.Plan == nil {
				t.Fatalf("read the child's selected plan: %v", err)
			}
			check := workflowstore.GeneratedProductionTaskKey(workflow.Plan.Generation, "default/work")
			seedExec(t, rig.database, "retain the required production check",
				`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)`, rig.issue, check)
			before := rig.events(t, "issue.closed")
			wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseCheckPending, check)
			rig.seedProductionCheck(t, check, mergeAttempt, "fail", mergeCommit)
			wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseCheckFailed, check)
			if closed := rig.events(t, "issue.closed"); closed != before {
				t.Fatalf("the pending or failed check emitted %d child closes, want %d", closed, before)
			}
			rig.seedProductionCheck(t, check, mergeAttempt, "pass", mergeCommit)
			request := uuid.NewString()
			revision := rig.revision(t)
			closed := rig.close(t, rig.daemon, request, revision)
			wantClosed(t, closed, closeOutcomeClosed)
			replay := rig.close(t, rig.daemon, request, revision)
			if !sameCloseRecord(closed, replay) || rig.events(t, "issue.closed") != before+1 {
				t.Fatalf("replaying verified child close changed the record or emitted another close")
			}
		})
	}
}
