package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAResultPinMustNameTheChecksCurrentWords(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESP", "Pinned result", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
	uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded+"\nOnly the document changed here.\n")
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1"

	readRows := func(t *testing.T) (count, version int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*), coalesce(max(check_version), 0) from check_results where issue_key = $1
		`, issue.Key).Scan(&count, &version); err != nil {
			t.Fatalf("read result rows: %v", err)
		}
		return count, version
	}
	for _, row := range []struct {
		name, suffix string
		accepted     bool
	}{
		{"old words", "@v1", false},
		{"missing version", "@v2147483647", false},
		{"unpinned", "", true},
		{"version that wrote current words", "@v2", true},
		{"current version with unchanged words", "@v3", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := ref + row.suffix
			body := resultBody(check, "pass", headCommit, nil)
			before, _ := readRows(t)
			preview := dispatchRequest(t, handler, http.MethodPost, owner+"/results/dry-run", body, "alice")
			if row.accepted {
				if preview.Code != http.StatusOK {
					t.Errorf("preview %s: status=%d body=%s, want 200", check, preview.Code, preview.Body)
				}
			} else if code, message := refusalOf(t, preview); preview.Code != http.StatusBadRequest ||
				code != "UNKNOWN_CHECK" || !strings.Contains(message, "the current document version is v3") {
				t.Errorf("preview %s: status=%d body=%s, want 400 UNKNOWN_CHECK naming current version v3", check, preview.Code, preview.Body)
			}
			if count, _ := readRows(t); count != before {
				t.Errorf("preview %s changed the row count from %d to %d", check, before, count)
			}

			written := dispatchRequest(t, handler, http.MethodPost, owner+"/results", body, "alice")
			count, version := readRows(t)
			if !row.accepted {
				if code, message := refusalOf(t, written); written.Code != http.StatusBadRequest ||
					code != "UNKNOWN_CHECK" || !strings.Contains(message, "the current document version is v3") || count != before {
					t.Errorf("write %s: status=%d code=%q text=%q, added %d rows (highest check_version=%d), want 400 UNKNOWN_CHECK naming v3 and no new rows",
						check, written.Code, code, message, count-before, version)
				}
				return
			}
			if written.Code != http.StatusCreated || count != before+1 || version != 2 {
				t.Fatalf("write %s: status=%d body=%s, added %d result rows (highest check_version=%d), want 201 and one new row at v2",
					check, written.Code, written.Body, count-before, version)
			}
			if got := decodeBody[recordedResult](t, written).Result.CheckVersion; got != 2 {
				t.Errorf("result of %s: check_version=%d, want 2", check, got)
			}
		})
	}
}

func TestAResultRequestRefusesAProjectAfterAccessLoss(t *testing.T) {
	t.Parallel()
	parentStarted := time.Now()
	var observations []*apiBoundPhases
	t.Cleanup(func() {
		parentCleanups := time.Now()
		for _, phases := range observations {
			phases.markAt("parent_original_outcome_and_cleanups_complete", parentCleanups)
			phases.publish(t)
		}
	})
	rewordedSibling := strings.Replace(siblingChecks, "A sibling check nobody reworded.", "A sibling check somebody reworded.", 1)
	for _, tc := range []struct {
		name, route, edit                  string
		v2, unpinned, restore, personScope bool
		removeGrant, holdRefresh, noEdit   bool
		lookupRefusal                      int
	}{
		{name: "preview of stale pin", route: "/results/dry-run"},
		{name: "preview with a current pin", route: "/results/dry-run", noEdit: true},
		{name: "preview without a pin", route: "/results/dry-run", unpinned: true, noEdit: true},
		{name: "preview with a missing commit", route: "/results/dry-run", noEdit: true, lookupRefusal: http.StatusBadRequest},
		{name: "v2 write with a missing commit after grant removal", route: "/results", v2: true, removeGrant: true, noEdit: true, lookupRefusal: http.StatusBadRequest},
		{name: "v2 preview with an unreadable linked repository", route: "/results/dry-run", v2: true, noEdit: true, lookupRefusal: http.StatusBadGateway},
		{name: "write with stale pin", route: "/results"},
		{name: "write with restored words", route: "/results", restore: true},
		{name: "v2 write with restored words", route: "/results", v2: true, restore: true},
		{name: "v2 preview after grant removal", route: "/results/dry-run", v2: true, removeGrant: true},
		{name: "v2 write loses grant during refresh", route: "/results", v2: true, removeGrant: true, holdRefresh: true},
		{name: "unpinned write with reworded check", route: "/results", unpinned: true},
		{name: "unpinned retry after grant removal", route: "/results", unpinned: true, removeGrant: true},
		{name: "first write with unchanged pinned words", route: "/results", edit: rewordedSibling},
		{name: "first write after grant removal with unchanged pinned words", route: "/results", edit: rewordedSibling, removeGrant: true},
		{name: "write loses person sight during refresh", route: "/results", personScope: true, holdRefresh: true},
	} {
		phases := &apiBoundPhases{started: parentStarted}
		observations = append(observations, phases)
		phases.mark("scenario_start:" + tc.name)
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() { phases.mark("scenario_cleanups_complete:" + tc.name) })
			defer phases.mark("scenario_body_return:" + tc.name)
			const repo = "acme/widgets"
			const linkedRepo = "acme/tools"
			held := make(chan struct{})
			release := make(chan struct{})
			stop := t.Context().Done()
			phases.mark("github_fixture_start")
			options := resultsGitHubOptions(t, map[string]bool{repo: true, linkedRepo: tc.lookupRefusal == http.StatusBadGateway}, nil, "main",
				nil, gitHubRoute{
					pattern: "GET /repos/" + repo + "/commits/" + headCommit,
					handler: func(w http.ResponseWriter, _ *http.Request) {
						phases.mark("commit_lookup_enter")
						defer phases.mark("commit_lookup_return")
						select {
						case <-release:
						default:
							if offerCheckRead(held, struct{}{}, stop) != nil || awaitCheckGate(release, stop) != nil {
								return
							}
						}
						phases.mark("commit_gate_passed")
						if tc.lookupRefusal != 0 {
							w.WriteHeader(http.StatusUnprocessableEntity)
							fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, headCommit)
							return
						}
						fmt.Fprintf(w, `{"sha":%q}`, headCommit)
					},
				}, gitHubRoute{
					pattern: "GET /repos/" + linkedRepo + "/pulls/7",
					handler: func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusInternalServerError)
						fmt.Fprint(w, `{"message":"Server Error"}`)
					},
				})
			phases.mark("github_fixture_end")
			options.boundPhases = phases
			var read *heldResultVersionRead
			unpinnedRetry := tc.unpinned && !tc.noEdit
			if tc.holdRefresh || unpinnedRetry {
				read = &heldResultVersionRead{held: make(chan struct{}), release: make(chan struct{})}
				if unpinnedRetry {
					read.contains = "rollback"
				}
				options.tracer = read
			}
			phases.mark("private_rig_start")
			rig := newPrivateProjectRig(t, options)
			phases.mark("private_rig_end")
			rig.handler = phases.handler(rig.handler)
			token := scopedToken
			if tc.personScope {
				token = "person-scoped-token"
				rig.broker.Says(token, personScopedTokenAnswer(rig.caller.jkt))
			}
			phases.mark("repository_setup_start")
			setDefaultRepository(t, rig.handler, privateTestProject, repo)
			phases.mark("repository_setup_end")
			phases.mark("parent_issue_start")
			parent := rig.issue(t, privateTestProject, "Holds the pinned check", map[string]any{"spec": "# Spec"})
			phases.mark("parent_issue_end")
			if tc.lookupRefusal == http.StatusBadGateway {
				phases.mark("linked_pull_setup_start")
				linkPullRequests(t, rig.handler, parent, "https://github.com/"+linkedRepo+"/pull/7")
				phases.mark("linked_pull_setup_end")
			}
			phases.mark("child_issue_start")
			child := rig.issue(t, brokerTestProject, "Records a result on its parent's check", map[string]any{"parent": parent})
			phases.mark("child_issue_end")
			owner := "/api/v1/issues/" + parent
			phases.mark("initial_document_start")
			document := uploadDocument(t, rig.handler, owner, "verification.md", siblingChecks).Artifact.ID
			phases.mark("initial_document_end")
			var checkReads *heldCheckReads
			if unpinnedRetry {
				unblocked := make(chan struct{})
				close(unblocked)
				checkReads = &heldCheckReads{
					API: rig.served.deps.Docs, artifactID: document, stop: stop,
					resolved: make(chan struct{}), release: unblocked,
					reading: make(chan struct{}), reread: unblocked,
				}
				rig.served.deps.Docs = checkReads
			}
			if tc.removeGrant {
				phases.mark("grant_setup_start")
				seedMember(t, rig.database, rig.deps, accessRestricted, string(model.MemberRestricted), brokerTestProject)
				seedMember(t, rig.database, rig.deps, accessRestricted, string(model.MemberRestricted), privateTestProject)
				phases.mark("grant_setup_end")
			}
			api := "/api/v1"
			if tc.v2 {
				api = "/api/v2"
			}
			path := api + "/issues/" + child + tc.route
			ref := "k1"
			if !tc.unpinned {
				ref = "dispatch://" + parent + "/artifact/verification-md#b-k1@v1"
			}
			body := resultBody(ref, "pass", headCommit, nil)
			present := func() *http.Request {
				if tc.removeGrant {
					return newDispatchRequest(t, http.MethodPost, path, body, accessRestricted)
				}
				return rig.caller.presenting(t, http.MethodPost, path, token, body)
			}
			request := present().WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
			phases.mark("initial_request_start")
			done := startResultRequest(rig.handler, request, phases)
			t.Cleanup(func() {
				storetest.AwaitStopped(t, "the original access-loss result request goroutine to return", phases.joined)
				phases.mark("initial_request_joined")
			})

			awaitResultStep(t, "look up the commit", held, done)
			phases.mark("commit_hold_observed")
			if !tc.noEdit {
				edit := tc.edit
				if edit == "" {
					edit = siblingChecksReworded
				}
				phases.mark("edit_upload_start")
				uploadDocument(t, rig.handler, owner, "verification.md", edit)
				phases.mark("edit_upload_end")
				phases.mark("edit_index_assertion_start")
				requireIndexedAt(t, rig.database, document, 2)
				phases.mark("edit_index_assertion_end")
			}
			if tc.edit != "" {
				phases.mark("unchanged_words_assertions_start")
				for _, stamp := range []struct {
					block   string
					version int
				}{{"k1", 1}, {"k3", 2}} {
					indexed, err := indexedCheckBlock(t.Context(), rig.database.Pool, checkBlockRef{ArtifactID: document, BlockID: stamp.block})
					if err != nil || indexed.Version != stamp.version {
						t.Fatalf("indexed %s at v%d, want v%d: %v", stamp.block, indexed.Version, stamp.version, err)
					}
				}
				phases.mark("unchanged_words_assertions_end")
			}
			if tc.restore {
				phases.mark("restore_upload_start")
				uploadDocument(t, rig.handler, owner, "verification.md", siblingChecks)
				phases.mark("restore_upload_end")
				phases.mark("restore_index_assertion_start")
				requireIndexedAt(t, rig.database, document, 3)
				phases.mark("restore_index_assertion_end")
			}
			if read != nil {
				phases.mark("refresh_or_rollback_arm")
				read.armed.Store(true)
				phases.mark("commit_release_call")
				close(release)
				phases.mark("commit_release_return")
				step := "read the newer document version"
				if unpinnedRetry {
					step = "roll back the stale first attempt"
				}
				awaitResultStep(t, step, read.held, done)
				phases.mark("refresh_or_rollback_hold_observed")
			}
			phases.mark("access_loss_start")
			if tc.removeGrant {
				accessWrite(t, rig.database, "remove the restricted member's grant", func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson,
						accessRestricted, model.Actor{Kind: "user", ID: brokerTestPerson})
					return err
				})
			} else {
				rig.makePrivate(t)
			}
			phases.mark("access_loss_end")
			unblock := release
			if read != nil {
				unblock = read.release
			}
			requireResultRefusedAfterAccessLoss(t, rig, parent, child, unblock, done, func() *httptest.ResponseRecorder {
				return rig.serve(present())
			}, phases)
			if tc.lookupRefusal != 0 {
				wantCode, wantRepo := "RESULT_COMMIT_UNKNOWN", repo
				if tc.lookupRefusal == http.StatusBadGateway {
					wantCode, wantRepo = "GITHUB_UNREADABLE", linkedRepo
				}
				phases.mark("authorized_negative_control_start")
				visible := rig.asPerson(t, http.MethodPost, path, body)
				code, message := refusalOf(t, visible)
				if visible.Code != tc.lookupRefusal || code != wantCode || !strings.Contains(message, wantRepo) {
					t.Errorf("caller who still sees the check: status=%d body=%s, want %d %s naming %s",
						visible.Code, visible.Body, tc.lookupRefusal, wantCode, wantRepo)
				}
				phases.mark("authorized_negative_control_end")
			}
			if checkReads != nil {
				phases.mark("unpinned_read_assertions_start")
				select {
				case <-checkReads.resolved:
				default:
					t.Error("the unpinned request did not read the check before the edit")
				}
				select {
				case <-checkReads.reading:
					t.Error("the unpinned retry read the live check after access was lost")
				default:
				}
				phases.mark("unpinned_read_assertions_end")
			}
		})
		phases.mark("scenario_run_return:" + tc.name)
	}
}

func TestAResultWriteRechecksProjectAccessUnderOwnerLocks(t *testing.T) {
	t.Parallel()
	read := &heldResultVersionRead{
		held: make(chan struct{}), release: make(chan struct{}),
		contains: "select max(number) from artifact_versions where artifact_id = $1",
	}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: read})
	parent := rig.issue(t, privateTestProject, "Holds the check", nil)
	child := rig.issue(t, brokerTestProject, "Records a result on its parent's check", map[string]any{"parent": parent})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", siblingChecks)
	path := "/api/v1/issues/" + child + "/results"
	body := resultBody("dispatch://"+parent+"/artifact/verification-md#b-k1@v1", "pass", headCommit, nil)
	request := rig.caller.presenting(t, http.MethodPost, path, scopedToken, body).
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	read.armed.Store(true)
	done := startResultRequest(rig.handler, request)
	awaitResultStep(t, "read the saved version under the owner locks", read.held, done)

	rig.makePrivate(t)
	requireResultRefusedAfterAccessLoss(t, rig, parent, child, read.release, done, func() *httptest.ResponseRecorder {
		return rig.send(t, scopedToken, http.MethodPost, path, body)
	})
}

func TestAnUnpinnedResultDoesNotReportContentionAfterAccessLoss(t *testing.T) {
	t.Parallel()
	locks := &heldResultStatements{
		stop: t.Context().Done(), held: make(chan struct{}), release: make(chan struct{}),
	}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: locks})
	parent := rig.issue(t, privateTestProject, "Holds the changing check", nil)
	child := rig.issue(t, brokerTestProject, "Records a result on its parent's check", map[string]any{"parent": parent})
	owner := "/api/v1/issues/" + parent
	document := uploadDocument(t, rig.handler, owner, "verification.md", siblingChecks).Artifact.ID
	path := "/api/v1/issues/" + child + "/results"
	body := resultBody("k1", "pass", headCommit, nil)
	request := rig.caller.presenting(t, http.MethodPost, path, scopedToken, body).
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	done := startResultRequest(rig.handler, request)

	awaitResultStep(t, "lock the issues on the first attempt", locks.held, done)
	uploadDocument(t, rig.handler, owner, "verification.md", siblingChecksReworded)
	requireIndexedAt(t, rig.database, document, 2)
	locks.release <- struct{}{}
	awaitResultStep(t, "lock the issues on the retry", locks.held, done)
	uploadDocument(t, rig.handler, owner, "verification.md", siblingChecksRewordedAgain)
	requireIndexedAt(t, rig.database, document, 3)
	rig.makePrivate(t)
	requireResultRefusedAfterAccessLoss(t, rig, parent, child, locks.release, done, func() *httptest.ResponseRecorder {
		return rig.send(t, scopedToken, http.MethodPost, path, body)
	})
}

func TestAResultPinUsesFreshProjectGrantsOnInitialRead(t *testing.T) {
	t.Parallel()
	read := &heldResultVersionRead{held: make(chan struct{}), release: make(chan struct{})}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: read})
	seedSnapshotReader(t, rig.database)
	parent := rig.issue(t, privateTestProject, "Holds the check", nil)
	child := rig.issue(t, brokerTestProject, "Records a result on its parent's check", map[string]any{"parent": parent})
	owner := "/api/v1/issues/" + parent
	document := uploadDocument(t, rig.handler, owner, "verification.md", siblingChecks).Artifact.ID
	rig.makePrivate(t)
	grantPath := "/api/v1/projects/" + privateTestProject + "/access/persons/" + snapshotReader
	requireTaken(t, "grant access to the check's project", rig.asPerson(t, http.MethodPut, grantPath, nil), http.StatusOK)

	path := "/api/v1/issues/" + child + "/results/dry-run"
	body := resultBody("dispatch://"+parent+"/artifact/verification-md#b-k1@v1", "pass", headCommit, nil)
	requireTaken(t, "read the check while the grant exists", dispatchRequest(t, rig.handler, http.MethodPost, path, body, snapshotReader), http.StatusOK)
	request := newDispatchRequest(t, http.MethodPost, path, body, snapshotReader).
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	read.armed.Store(true)
	done := startResultRequest(rig.handler, request)
	awaitResultStep(t, "read the initial document version", read.held, done)

	requireTaken(t, "remove the grant", rig.asPerson(t, http.MethodDelete, grantPath, nil), http.StatusOK)
	uploadDocument(t, rig.handler, owner, "verification.md", siblingChecksReworded)
	requireIndexedAt(t, rig.database, document, 2)
	requireResultRefusedAfterAccessLoss(t, rig, parent, child, read.release, done, func() *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, path, body, snapshotReader)
	})
}

func awaitResultStep(t *testing.T, step string, held <-chan struct{}, done <-chan *httptest.ResponseRecorder) {
	t.Helper()
	select {
	case <-held:
	case response := <-done:
		t.Fatalf("result answered before it could %s: status=%d body=%s", step, response.Code, response.Body)
	case <-testwait.Context(t).Done():
		t.Fatalf("the result neither answered nor reached the step to %s", step)
	}
}

func requireResultRefusedAfterAccessLoss(t *testing.T, rig *privateProjectRig, parent, child string, release chan struct{}, done <-chan *httptest.ResponseRecorder, fresh func() *httptest.ResponseRecorder, observation ...*apiBoundPhases) {
	t.Helper()
	var phases *apiBoundPhases
	if len(observation) != 0 {
		phases = observation[0]
	}
	phases.mark("before_rows_start")
	before := rig.written(t, parent, child)
	phases.mark("before_rows_end")
	phases.mark("result_release_call")
	close(release)
	phases.mark("result_release_return")
	response := testwait.Receive(t, "the result after the caller lost project access", done)
	phases.mark("initial_response_received")
	phases.mark("after_rows_start")
	if after := rig.written(t, parent, child); after != before {
		t.Errorf("the request changed %s to %s, want nothing written", before, after)
	}
	phases.mark("after_rows_end")
	phases.mark("fresh_refusal_start")
	missing := fresh()
	phases.mark("fresh_refusal_end")
	if code, message := refusalOf(t, missing); missing.Code != http.StatusBadRequest ||
		code != "UNKNOWN_CHECK" || strings.Contains(message, "current document version") {
		t.Fatalf("fresh request: status=%d body=%s, want the missing-check refusal without a version", missing.Code, missing.Body)
	}
	if response.Code != missing.Code || response.Body.String() != missing.Body.String() {
		t.Errorf("request after access loss: status=%d body=%s, want the fresh refusal: status=%d body=%s",
			response.Code, response.Body, missing.Code, missing.Body)
	}
	phases.mark("refusal_assertions_complete")
}

func TestAResultPinWritesAfterTheBlockIndexCatchesUp(t *testing.T) {
	t.Parallel()
	t.Run("reworded check", func(t *testing.T) { resultPinWaitsForIndex(t, "k1", false) })
	t.Run("new check", func(t *testing.T) { resultPinWaitsForIndex(t, "k9", false) })
	t.Run("save races with the post-wait read", func(t *testing.T) { resultPinWaitsForIndex(t, "k1", true) })
}

func resultPinWaitsForIndex(t *testing.T, blockID string, saveDuringRead bool) {
	t.Helper()
	const blockBound = 20
	clock := newResultRetryClock()
	options := testServerOptions{clock: clock, deferBlockIndexBlocks: blockBound}
	var read *heldResultVersionRead
	if saveDuringRead {
		read = &heldResultVersionRead{held: make(chan struct{}), release: make(chan struct{})}
		options.tracer = read
	}
	handler, database, deps := newTestServer(t, options)
	issue := createInteractionIssue(t, handler, "RESP", "Pinned result waits for the index", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	uploadDocument(t, handler, owner, "verification.md",
		siblingChecksReworded+"\n:::check{#k9}\nThe new check runs.\n:::\n\n"+strings.Repeat("- A list item.\n", blockBound))
	if indexed := blockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-" + blockID + "@v2"
	request := newDispatchRequest(t, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	recorded := startResultRequest(handler, request)
	retryAt := clock.awaitWait(t, recorded)
	wantVersion := 2
	if read == nil {
		reconcileBlockIndexPass(t, deps)
		requireIndexedAt(t, database, document, 2)
		clock.Set(retryAt)
	} else {
		uploadDocument(t, handler, owner, "verification.md", siblingChecks)
		requireIndexedAt(t, database, document, 3)
		read.armed.Store(true)
		clock.Set(retryAt)
		testwait.Receive(t, "the retry to read the current document version", read.held)
		uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
		requireIndexedAt(t, database, document, 4)
		wantVersion = 4
		close(read.release)
	}
	response := testwait.Receive(t, "the result after reconciliation", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s after the index caught up: status=%d body=%s, want 201", ref, response.Code, response.Body)
	}
	if got := decodeBody[recordedResult](t, response).Result.CheckVersion; got != wantVersion {
		t.Errorf("result of %s: check_version=%d, want %d", ref, got, wantVersion)
	}
}

func startResultRequest(handler http.Handler, request *http.Request, observation ...*apiBoundPhases) <-chan *httptest.ResponseRecorder {
	var phases *apiBoundPhases
	if len(observation) != 0 {
		phases = observation[0]
		phases.joined = make(chan struct{})
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		if phases != nil {
			defer close(phases.joined)
		}
		phases.mark("initial_request_goroutine_enter")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		phases.mark("initial_request_serve_return")
		phases.mark("initial_response_send_call")
		done <- response
		phases.mark("initial_response_send_return")
	}()
	return done
}

type resultRetryClock struct {
	*clocktest.Fake
	waits chan time.Duration
}

func newResultRetryClock() *resultRetryClock {
	return &resultRetryClock{Fake: clocktest.New(time.Time{}), waits: make(chan time.Duration)}
}

func (c *resultRetryClock) Sleep(ctx context.Context, delay time.Duration) error {
	if ctx.Value(heldCheckReadKey{}) != nil {
		select {
		case c.waits <- delay:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return c.Fake.Sleep(ctx, delay)
}

func (c *resultRetryClock) awaitWait(t *testing.T, done <-chan *httptest.ResponseRecorder) time.Time {
	t.Helper()
	select {
	case duration := <-c.waits:
		if duration != time.Second {
			t.Fatalf("the request waited %s, want one second", duration)
		}
		at := c.Now().Add(time.Second)
		c.AwaitArmedAt(t, "the result's index retry", at)
		return at
	case response := <-done:
		t.Fatalf("the result answered without waiting for its index: status=%d body=%s", response.Code, response.Body)
	case <-testwait.Context(t).Done():
		t.Fatal("the result neither waited for its index nor answered")
	}
	return time.Time{}
}

type heldResultVersionRead struct {
	armed    atomic.Bool
	held     chan struct{}
	release  chan struct{}
	contains string
}

func (h *heldResultVersionRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	matches := strings.Contains(data.SQL, "from artifact_versions") && strings.Contains(data.SQL, "max(")
	if h.contains != "" {
		matches = strings.Contains(data.SQL, h.contains)
	}
	if ctx.Value(heldCheckReadKey{}) != nil && matches && h.armed.CompareAndSwap(true, false) {
		close(h.held)
		_ = awaitCheckGate(h.release, ctx.Done())
	}
	return ctx
}

func (*heldResultVersionRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAResultPinCanNameCurrentWordsAcrossADeferredIndexPass(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	handler, database, deps := newTestServer(t, testServerOptions{clock: clock, deferBlockIndexBlocks: blockBound})
	issue := createInteractionIssue(t, handler, "RESP", "Check words indexed in one pass", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	large := siblingChecksReworded + "\n" + strings.Repeat("- A list item.\n", blockBound)
	uploadDocument(t, handler, owner, "verification.md", large)
	uploadDocument(t, handler, owner, "verification.md", large+"\nOnly the document changed here.\n")
	uploadDocument(t, handler, owner, "verification.md", large+"\nAnother edit outside the check.\n")
	if indexed := blockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	stale := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	for _, path := range []string{owner + "/results/dry-run", owner + "/results"} {
		response := dispatchRequest(t, handler, http.MethodPost, path, resultBody(stale, "pass", headCommit, nil), "alice")
		if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
			t.Errorf("%s before reconciliation: status=%d body=%s, want 400 UNKNOWN_CHECK", path, response.Code, response.Body)
		}
	}
	current := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v4"
	for _, path := range []string{owner + "/results/dry-run", owner + "/results"} {
		request := newDispatchRequest(t, http.MethodPost, path, resultBody(current, "pass", headCommit, nil), "alice").
			WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
		done := startResultRequest(handler, request)
		clock.Set(clock.awaitWait(t, done))
		response := testwait.Receive(t, "the refused result with an owed index", done)
		if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != "BLOCK_INDEX_OWED" {
			t.Errorf("%s with the current pin before reconciliation: status=%d body=%s, want 409 BLOCK_INDEX_OWED", path, response.Code, response.Body)
		}
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("pins before reconciliation: %d result rows (%v), want none", rows, err)
	}
	reconcileBlockIndexPass(t, deps)
	requireIndexedAt(t, database, document, 4)

	for _, pin := range []int{2, 3, 4} {
		ref := fmt.Sprintf("dispatch://%s/artifact/verification-md#b-k1@v%d", issue.Key, pin)
		response := dispatchRequest(t, handler, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice")
		if response.Code != http.StatusCreated {
			t.Errorf("write %s: status=%d body=%s, want 201", ref, response.Code, response.Body)
			continue
		}
		if got := decodeBody[recordedResult](t, response).Result.CheckVersion; got != 2 {
			t.Errorf("result of %s: check_version=%d, want 2", ref, got)
		}
	}
	retyped := ":::requirement{#k1}\nA requirement now holds this ID.\n:::\n\n" + strings.Repeat("- A list item.\n", blockBound)
	uploadDocument(t, handler, owner, "verification.md", retyped)
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v5"
	response := dispatchRequest(t, handler, http.MethodPost, owner+"/results/dry-run", resultBody(ref, "pass", headCommit, nil), "alice")
	if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
		t.Errorf("preview a requirement before the index catches up: status=%d body=%s, want 400 UNKNOWN_CHECK", response.Code, response.Body)
	}
}

func TestAResultPinStillMatchesAfterOnlyTheChecksBranchesChange(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESP", "Branches changed", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	uploadDocument(t, handler, owner, "verification.md",
		strings.Replace(siblingChecks, `surface="cli"`, `surface="cli"`+wordsMovedBranch, 1))
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	response := dispatchRequest(t, handler, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("write %s after a branch-only edit: status=%d body=%s, want 201", ref, response.Code, response.Body)
	}
}
