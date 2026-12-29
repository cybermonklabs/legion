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
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			const linkedRepo = "acme/tools"
			held := make(chan struct{})
			release := make(chan struct{})
			stop := t.Context().Done()
			options := resultsGitHubOptions(t, map[string]bool{repo: true, linkedRepo: tc.lookupRefusal == http.StatusBadGateway}, nil, "main",
				nil, gitHubRoute{
					pattern: "GET /repos/" + repo + "/commits/" + headCommit,
					handler: func(w http.ResponseWriter, _ *http.Request) {
						select {
						case <-release:
						default:
							if offerCheckRead(held, struct{}{}, stop) != nil || awaitCheckGate(release, stop) != nil {
								return
							}
						}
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
			var read *heldResultVersionRead
			unpinnedRetry := tc.unpinned && !tc.noEdit
			if tc.holdRefresh || unpinnedRetry {
				read = &heldResultVersionRead{held: make(chan struct{}), release: make(chan struct{})}
				if unpinnedRetry {
					read.contains = "rollback"
				}
				options.tracer = read
			}
			rig := newPrivateProjectRig(t, options)
			token := scopedToken
			if tc.personScope {
				token = "person-scoped-token"
				rig.broker.Says(token, personScopedTokenAnswer(rig.caller.jkt))
			}
			setDefaultRepository(t, rig.handler, privateTestProject, repo)
			parent := rig.issue(t, privateTestProject, "Holds the pinned check", map[string]any{"spec": "# Spec"})
			if tc.lookupRefusal == http.StatusBadGateway {
				linkPullRequests(t, rig.handler, parent, "https://github.com/"+linkedRepo+"/pull/7")
			}
			child := rig.issue(t, brokerTestProject, "Records a result on its parent's check", map[string]any{"parent": parent})
			owner := "/api/v1/issues/" + parent
			document := uploadDocument(t, rig.handler, owner, "verification.md", siblingChecks).Artifact.ID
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
				seedMember(t, rig.database, rig.deps, accessRestricted, string(model.MemberRestricted), brokerTestProject)
				seedMember(t, rig.database, rig.deps, accessRestricted, string(model.MemberRestricted), privateTestProject)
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
			done := startResultRequest(rig.handler, request)

			awaitResultStep(t, "look up the commit", held, done)
			if !tc.noEdit {
				edit := tc.edit
				if edit == "" {
					edit = siblingChecksReworded
				}
				uploadDocument(t, rig.handler, owner, "verification.md", edit)
				requireIndexedAt(t, rig.database, document, 2)
			}
			if tc.edit != "" {
				for _, stamp := range []struct {
					block   string
					version int
				}{{"k1", 1}, {"k3", 2}} {
					indexed, err := indexedCheckBlock(t.Context(), rig.database.Pool, checkBlockRef{ArtifactID: document, BlockID: stamp.block})
					if err != nil || indexed.Version != stamp.version {
						t.Fatalf("indexed %s at v%d, want v%d: %v", stamp.block, indexed.Version, stamp.version, err)
					}
				}
			}
			if tc.restore {
				uploadDocument(t, rig.handler, owner, "verification.md", siblingChecks)
				requireIndexedAt(t, rig.database, document, 3)
			}
			if read != nil {
				read.armed.Store(true)
				close(release)
				step := "read the newer document version"
				if unpinnedRetry {
					step = "roll back the stale first attempt"
				}
				awaitResultStep(t, step, read.held, done)
			}
			if tc.removeGrant {
				accessWrite(t, rig.database, "remove the restricted member's grant", func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson,
						accessRestricted, model.Actor{Kind: "user", ID: brokerTestPerson})
					return err
				})
			} else {
				rig.makePrivate(t)
			}
			unblock := release
			if read != nil {
				unblock = read.release
			}
			requireResultRefusedAfterAccessLoss(t, rig, parent, child, unblock, done, func() *httptest.ResponseRecorder {
				return rig.serve(present())
			})
			if tc.lookupRefusal != 0 {
				wantCode, wantRepo := "RESULT_COMMIT_UNKNOWN", repo
				if tc.lookupRefusal == http.StatusBadGateway {
					wantCode, wantRepo = "GITHUB_UNREADABLE", linkedRepo
				}
				visible := rig.asPerson(t, http.MethodPost, path, body)
				code, message := refusalOf(t, visible)
				if visible.Code != tc.lookupRefusal || code != wantCode || !strings.Contains(message, wantRepo) {
					t.Errorf("caller who still sees the check: status=%d body=%s, want %d %s naming %s",
						visible.Code, visible.Body, tc.lookupRefusal, wantCode, wantRepo)
				}
			}
			if checkReads != nil {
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
			}
		})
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

func requireResultRefusedAfterAccessLoss(t *testing.T, rig *privateProjectRig, parent, child string, release chan struct{}, done <-chan *httptest.ResponseRecorder, fresh func() *httptest.ResponseRecorder) {
	t.Helper()
	before := rig.written(t, parent, child)
	close(release)
	response := testwait.Receive(t, "the result after the caller lost project access", done)
	if after := rig.written(t, parent, child); after != before {
		t.Errorf("the request changed %s to %s, want nothing written", before, after)
	}
	missing := fresh()
	if code, message := refusalOf(t, missing); missing.Code != http.StatusBadRequest ||
		code != "UNKNOWN_CHECK" || strings.Contains(message, "current document version") {
		t.Fatalf("fresh request: status=%d body=%s, want the missing-check refusal without a version", missing.Code, missing.Body)
	}
	if response.Code != missing.Code || response.Body.String() != missing.Body.String() {
		t.Errorf("request after access loss: status=%d body=%s, want the fresh refusal: status=%d body=%s",
			response.Code, response.Body, missing.Code, missing.Body)
	}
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

func TestCapabilityDefersAnOwedResultIndexUntilTheWriteRetries(t *testing.T) {
	t.Parallel()
	for _, carry := range []bool{false, true} {
		name, route := "record", "/api/v2/issues/{key}/results"
		if carry {
			name, route = "carry", "/api/v2/issues/{key}/result-carries"
		}
		t.Run(name, func(t *testing.T) {
			const blockBound = 20
			clock := newResultRetryClock()
			rig := newCapabilityRig(t, testServerOptions{clock: clock, deferBlockIndexBlocks: blockBound})
			caller := rig.class(t, "browser")
			owner := "/api/v1/issues/" + capabilityTitled
			documents := make(map[*brokerTokenRig]string)
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				uploads := resultIndexUploadHandler(t, twin, caller)
				document := uploadDocument(t, uploads, owner, "verification.md", siblingChecksReworded).Artifact.ID
				documents[twin] = document
				requireIndexedAt(t, twin.database, document, 1)
				if carry {
					writeHeadOf(t, twin.database, "acme/result-index", 701, capabilityTitled, prEventOf("opened", formerA, 0))
					source := twin.serve(caller.request(t, http.MethodPost, "/api/v2/issues/"+capabilityTitled+"/results",
						resultBody("k1", "pass", formerA, nil)))
					requireTaken(t, "record the carry's source pass", source, http.StatusCreated)
					writeHeadOf(t, twin.database, "acme/result-index", 701, capabilityTitled, pushOf(formerA, newHeadCommit, 10))
				}
				uploadDocument(t, uploads, owner, "verification.md", siblingChecks)
				requireIndexedAt(t, twin.database, document, 2)
				uploadDocument(t, uploads, owner, "verification.md",
					siblingChecksReworded+"\n"+strings.Repeat("- A list item.\n", blockBound))
				if indexed := blockIndexVersion(t, twin.database, document); indexed != nil {
					t.Fatalf("block index stands at v%d, want it owed", *indexed)
				}
			}
			ref := "dispatch://" + capabilityTitled + "/artifact/verification-md#b-k1@v3"
			body := resultBody(ref, "pass", newHeadCommit, nil)
			if carry {
				body = map[string]any{
					"check": ref, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason,
				}
			}
			path := strings.ReplaceAll(route, "{key}", capabilityTitled)
			answer := rig.ask(t, caller, "dispatch_result", map[string]string{"issue": capabilityTitled}, body).answer
			step := oneStep(t, name, answer)
			if answer.Decision != "at-call" || len(answer.Gaps) != 0 ||
				step.Method != http.MethodPost || step.Route != route || step.Path != path ||
				step.Verdict != "at-call" || step.Reason != "RULE_AT_CALL" || step.Code != "BLOCK_INDEX_OWED" {
				t.Errorf("capability while the index is owed: %+v, want %s %s at-call RULE_AT_CALL BLOCK_INDEX_OWED",
					answer, http.MethodPost, route)
			}
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				if indexed := blockIndexVersion(t, twin.database, documents[twin]); indexed != nil {
					t.Fatalf("block index after capability stands at v%d, want it still owed", *indexed)
				}
			}
			request := caller.request(t, http.MethodPost, path, body).
				WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
			done := startResultRequest(rig.call.handler, request)
			retryAt := clock.awaitWait(t, done)
			reconcileBlockIndexPass(t, rig.call.deps)
			requireIndexedAt(t, rig.call.database, documents[rig.call], 3)
			clock.Set(retryAt)
			response := testwait.Receive(t, "the result after its index retry", done)
			requireTaken(t, "write the result after its index catches up", response, http.StatusCreated)
			result := decodeBody[recordedResult](t, response).Result
			if result.CheckVersion != 3 || result.CommitSHA != newHeadCommit || result.Verdict != "pass" {
				t.Errorf("result after its index retry: %+v, want a pass at v3 and %s", result, newHeadCommit)
			}
			if carry && !strings.Contains(response.Body.String(), `"carried_from":"`+formerA+`"`) {
				t.Errorf("the carry lost its source commit after its index retry: %s", response.Body)
			}
			var rows int
			if err := rig.call.database.Pool.QueryRow(t.Context(), `select count(*) from check_results
				where issue_key = $1 and check_artifact_id = $2 and commit_sha = $3`,
				capabilityTitled, documents[rig.call], newHeadCommit).Scan(&rows); err != nil || rows != 1 {
				t.Errorf("the retried write stored %d result rows at the new commit (%v), want one", rows, err)
			}
		})
	}
}

func TestCapabilityKeepsAnOwedHiddenCheckUnreadable(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	rig := newCapabilityRig(t, testServerOptions{deferBlockIndexBlocks: blockBound})
	browser := rig.class(t, "browser")
	for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
		seedMember(t, twin.database, twin.deps, unlistedPerson, string(model.MemberFull), "")
		accessWrite(t, twin.database, "hold the recording project to its owner", func(tx pgx.Tx) error {
			by := model.Actor{Kind: "user", ID: brokerTestPerson}
			if _, _, err := access.SetOwner(t.Context(), tx, twin.deps.Events, brokerTestProject, brokerTestPerson, by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(t.Context(), tx, twin.deps.Events, brokerTestProject, model.ProjectPrivate, by)
			return err
		})
		seedExec(t, twin.database, "the recording issue's private parent",
			`update issues set parent_key = $2 where key = $1`, capabilityTitled, capabilityPrivateIssue)
		owner := "/api/v1/issues/" + capabilityPrivateIssue
		uploads := resultIndexUploadHandler(t, twin, browser)
		document := uploadDocument(t, uploads, owner, "verification.md", siblingChecks).Artifact.ID
		requireIndexedAt(t, twin.database, document, 1)
		uploadDocument(t, uploads, owner, "verification.md",
			siblingChecksReworded+"\n"+strings.Repeat("- A list item.\n", blockBound))
		if indexed := blockIndexVersion(t, twin.database, document); indexed != nil {
			t.Fatalf("private block index stands at v%d, want it owed", *indexed)
		}
	}
	hidden := unseenCredentialClass(t, brokerTestProject, rig.check, rig.call)
	limited := rig.class(t, "project-scoped")
	ref := "dispatch://" + capabilityPrivateIssue + "/artifact/verification-md#b-k1@v2"
	for _, row := range []struct {
		name, route string
		body        map[string]any
	}{
		{"record", "/api/v2/issues/{key}/results", resultBody(ref, "pass", newHeadCommit, nil)},
		{"carry", "/api/v2/issues/{key}/result-carries", map[string]any{
			"check": ref, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			targets := map[string]string{"issue": capabilityTitled}
			visible := rig.ask(t, browser, "dispatch_result", targets, row.body).answer
			step := oneStep(t, row.name, visible)
			if visible.Decision != "at-call" || len(visible.Gaps) != 0 ||
				step.Method != http.MethodPost || step.Route != row.route ||
				step.Path != strings.ReplaceAll(row.route, "{key}", capabilityTitled) ||
				step.Verdict != "at-call" || step.Reason != "RULE_AT_CALL" || step.Code != "BLOCK_INDEX_OWED" {
				t.Errorf("readable parent's owed index: %+v, want at-call RULE_AT_CALL BLOCK_INDEX_OWED", visible)
			}
			answer := rig.ask(t, hidden, "dispatch_result", targets, row.body).answer
			requireUnreadableStep(t, row.name, answer, http.MethodPost, row.route)
			limitedAnswer := rig.ask(t, limited, "dispatch_result", targets, row.body).answer
			call := rig.call.serve(limited.request(t, http.MethodPost,
				strings.ReplaceAll(row.route, "{key}", capabilityTitled), row.body))
			if code, _ := refusalOf(t, call); call.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
				t.Errorf("the project-scoped call of a hidden check: status=%d body=%s, want 400 UNKNOWN_CHECK",
					call.Code, call.Body)
			}
			requireDeniedAsItsCall(t, row.name, limitedAnswer, http.MethodPost, row.route, call)
		})
	}
}

func resultIndexUploadHandler(t *testing.T, twin *brokerTokenRig, caller credentialClass) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signed := caller.request(t, r.Method, r.URL.RequestURI(), nil)
		for _, cookie := range signed.Cookies() {
			r.AddCookie(cookie)
		}
		r.Header.Set("Origin", testServerURL)
		twin.handler.ServeHTTP(w, r)
	})
}

func startResultRequest(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		done <- response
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
