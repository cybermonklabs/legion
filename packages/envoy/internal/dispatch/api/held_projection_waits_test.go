package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// The rows below hold, in another session, the lock a write of a priority's order takes
// (heldRankKey, prioritystore.RankAllocationKey), the lock of a root's list of terms a person's
// approval and an approval's carry take (specTermsKey), or the upload lock a project's or an
// agent's upload takes first (store.ProjectArtifactsKey, store.AgentArtifactsKey), and drive the
// route that takes it on a server of one connection of its own, so the route's backend is the one
// watched. A create and an upload hold their first lock before their transaction begins; a move,
// an approval and a carry try theirs in their place, roll back where another holds it, and wait
// for it with no transaction open before they are made again.

// heldWaitRoute is a route the rows drive under its lock, key: what it answers with no holder, the
// first table its transaction writes after the lock, and how to ready one call of it.
type heldWaitRoute struct {
	name    string
	key     store.AdvisoryKey
	table   string
	answers int
	ready   func(t *testing.T) heldWaitCall
}

// heldWaitCall is one readied call of a route: its server's dependencies and database, the request
// to serve under a context, what the route must have written once it answered, what a call that
// answered no success must have left as it was, and the owner whose lock its transaction takes
// first, whose row a writer of a build before owner locks holds (the legacy rows below).
// settlesPastTheRun is set where the fixture's server settles past the run, whose owed
// settlements never run (waitOutOwedSettlements). refusedBesideAnotherBuild is set for a person's
// rebuild alone, which no process of this build makes while a process of another build is live
// (docs' roomOtherBuild): it sends the call's request anew on a handler and fails t unless the
// handler refuses it so.
type heldWaitCall struct {
	deps                      Deps
	database                  *store.Store
	request                   func(context.Context) *http.Request
	wrote                     func(t *testing.T)
	untouched                 func(t *testing.T)
	owner                     store.Owner
	settlesPastTheRun         bool
	refusedBesideAnotherBuild func(t *testing.T, handler http.Handler)
}

func heldWaitRoutes() []heldWaitRoute {
	rank := heldRankKey()
	terms := specTermsKey("ACME-1")
	return []heldWaitRoute{
		{name: "priority-create/RankAt", key: rank, table: "priority_nodes", answers: http.StatusCreated, ready: readyHeldPriorityCreate},
		{name: "priority-move/Move", key: rank, table: "events", answers: http.StatusOK, ready: readyHeldPriorityMove},
		{name: "approval-review/lockSpecTerms", key: terms, table: "artifact_reviews", answers: http.StatusCreated, ready: readyHeldApprovalReview},
		{name: "approval-answer/lockSpecTerms", key: terms, table: "artifact_reviews", answers: http.StatusOK, ready: readyHeldApprovalAnswer},
		{name: "upload/carryBreaksForm", key: terms, table: "artifact_versions", answers: http.StatusCreated, ready: readyHeldUpload},
		{name: "named-version/carryBreaksForm", key: terms, table: "artifact_versions", answers: http.StatusCreated, ready: readyHeldNamedVersion},
		{name: "edit-version/carryBreaksForm", key: terms, table: "artifact_versions", answers: http.StatusOK, ready: readyHeldEditVersion},
		{name: "rebuild/carryBreaksForm", key: terms, table: "artifact_versions", answers: http.StatusOK, ready: readyHeldRebuild},
		{name: "comment-accept/carryBreaksForm", key: terms, table: "artifact_versions", answers: http.StatusOK, ready: readyHeldCommentAccept},
		{name: "comment-delete/carryBreaksForm", key: terms, table: "artifact_versions", answers: http.StatusOK, ready: readyHeldCommentDelete},
		{name: "project-upload/ProjectArtifactsKey", key: store.ProjectArtifactsKey("TEST"), table: "artifacts", answers: http.StatusCreated, ready: readyHeldProjectUpload},
		{name: "agent-upload/AgentArtifactsKey", key: store.AgentArtifactsKey(heldAgentSession), table: "artifacts", answers: http.StatusCreated, ready: readyHeldAgentUpload},
		{name: "project-rename/ProjectArtifactsKey", key: store.ProjectArtifactsKey("TEST"), table: "artifacts", answers: http.StatusOK, ready: readyHeldProjectRename},
	}
}

// heldAgentSession is the conversation the agent-upload row writes into.
const heldAgentSession = "session-held-projection-upload"

// readyHeldArtifactWrite readies request on a fresh server and reads whether name stands as an
// artifact of owner (an owner column and its value) before and after the call.
func readyHeldArtifactWrite(t *testing.T, request func(t *testing.T, handler http.Handler) *http.Request, column, owner, name string) heldWaitCall {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{})
	served := request(t, handler)
	count := func(t *testing.T) int {
		t.Helper()
		var found int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from artifacts where `+column+` = $1 and name = $2`, owner, name).Scan(&found); err != nil {
			t.Fatalf("count artifact %q of %s: %v", name, owner, err)
		}
		return found
	}
	return heldWaitCall{
		deps: deps, database: database, request: served.WithContext,
		wrote: func(t *testing.T) {
			t.Helper()
			if got := count(t); got != 1 {
				t.Fatalf("the held write left %d artifacts named %q of %s, want 1", got, name, owner)
			}
		},
		untouched: func(t *testing.T) {
			t.Helper()
			if got := count(t); got != 0 {
				t.Fatalf("the cancelled write left %d artifacts named %q of %s, want none", got, name, owner)
			}
		},
	}
}

// readyHeldProjectUpload readies a first upload of a project document, whose transaction holds
// the project's upload lock (store.ProjectArtifactsKey) from before it begins.
func readyHeldProjectUpload(t *testing.T) heldWaitCall {
	return readyHeldArtifactWrite(t, func(t *testing.T, handler http.Handler) *http.Request {
		createHeldProject(t, handler)
		return newDispatchRequest(t, http.MethodPost, "/api/v1/projects/TEST/artifacts",
			map[string]any{"name": "held-notes.md", "content": "# Held notes\n"}, "alice")
	}, "project_key", "TEST", "held-notes.md")
}

// createHeldProject creates the project TEST, whose documents the project rows write.
func createHeldProject(t *testing.T, handler http.Handler) {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project TEST: status=%d body=%s", response.Code, response.Body.String())
	}
}

// readyHeldAgentUpload readies a first upload of a file to an agent's conversation, whose
// transaction holds the conversation's lock (store.AgentArtifactsKey) from before it begins.
func readyHeldAgentUpload(t *testing.T) heldWaitCall {
	return readyHeldArtifactWrite(t, func(t *testing.T, _ http.Handler) *http.Request {
		// A conversation holds files and images, so the upload is a file's, as a client sends it.
		body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "held-notes.txt"}, "held-notes.txt", "text/plain", []byte("Plain held notes."))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+heldAgentSession+"/artifacts", body)
		request.Header.Set("Content-Type", bodyType)
		request.Header.Set("X-Dispatch-User", "alice")
		return request
	}, "session_id", heldAgentSession, "held-notes.txt")
}

// readyHeldProjectRename readies the title correction of a project document no issue holds:
// beginArtifactWrite holds the project's upload lock, then the document's owner, before BEGIN.
func readyHeldProjectRename(t *testing.T) heldWaitCall {
	const corrected = "Held design notes"
	return readyHeldArtifactWrite(t, func(t *testing.T, handler http.Handler) *http.Request {
		createHeldProject(t, handler)
		document := createProjectDocument(t, handler, "TEST", "Design notes", "# Design notes\n")
		waitForArtifactVersion(t, handler, document.ID, 1)
		return newDispatchRequest(t, http.MethodPatch, "/api/v1/artifacts/"+document.ID,
			map[string]any{"name": corrected}, "alice")
	}, "project_key", "TEST", corrected)
}

func readyHeldUpload(t *testing.T) heldWaitCall {
	return readyHeldCarriedVersion(t, "upload")
}

func readyHeldNamedVersion(t *testing.T) heldWaitCall {
	return readyHeldCarriedVersion(t, "named-version")
}

func readyHeldEditVersion(t *testing.T) heldWaitCall {
	return readyHeldCarriedVersion(t, "edit-version")
}

func readyHeldRebuild(t *testing.T) heldWaitCall {
	return readyHeldCarriedVersion(t, "rebuild")
}

func readyHeldCommentAccept(t *testing.T) heldWaitCall {
	return readyHeldCarriedVersion(t, "comment-accept")
}

func readyHeldCommentDelete(t *testing.T) heldWaitCall {
	return readyHeldCarriedVersion(t, "comment-delete")
}

// readyHeldCarriedVersion readies a new version that must carry alice's approval of version 1.
// Upload and naming keep the approved text; edits, rebuilds, an accepted replace suggestion and
// a deleted pending insert restore it. The rebuild fixture corrupts durable history as docs'
// corruptStoredHistory does; no load or lock is mocked. Each path reaches the carry's original
// lock point in a build before this one.
func readyHeldCarriedVersion(t *testing.T, operation string) heldWaitCall {
	t.Helper()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", settle: time.Hour, documentSocket: operation == "comment-delete"})
	const approvedText = "# The Spec\n\nThe covered design.\n"
	const changedText = "# The Spec\n\nA different design.\n"
	issue := createFormIssue(t, tree.handler, tree.root, "A covered spec", approvedText)
	document := issue.PrimaryArtifactID
	approveFormDocument(t, tree.handler, document)
	owner := "/api/v1/issues/" + issue.Key + "/artifacts"
	path := "/api/v1/artifacts/" + document
	var body map[string]any
	login := ""
	method := http.MethodPost
	switch operation {
	case "upload":
		path = owner
		body = map[string]any{
			"name": "spec.md", "content": approvedText, "actor": sessionActor(),
			"precondition": uploadBaseNamed(t, tree.handler, owner, "spec.md"),
		}
	case "named-version":
		path += "/versions"
		body = map[string]any{"summary": "Keep the approved text", "actor": sessionActor()}
	case "comment-accept":
		uploadFormDocument(t, tree.handler, issue.Key, "spec.md", changedText)
		comment := createThreadComment(t, tree.handler, issue.Key, map[string]any{
			"body":       "Restore the approved design.",
			"anchor":     map[string]any{"artifact": "spec", "quote": "A different design."},
			"suggestion": map[string]string{"replace_with": "The covered design."},
		}, "alice")
		path, login, body = "/api/v1/comments/"+comment.ID+"/accept", "alice", map[string]any{}
	case "comment-delete":
		uploadFormDocument(t, tree.handler, issue.Key, "spec.md", "# The Spec\n\nThe covered different design.\n")
		service := tree.deps.Docs.(*docs.Service)
		writeBrowserMark(t, tree.database, service, document, docs.MarkSpec{
			Kind: docs.MarkSuggestion, ID: "held-insert",
			Attrs: browserSuggestionAttrs("held-insert", "user:alice", "insert"),
		}, "different ")
		comment := createThreadComment(t, tree.handler, issue.Key, map[string]any{
			"body":       "Keep the original approved text.",
			"anchor":     map[string]any{"artifact": "spec", "mark_id": "held-insert"},
			"suggestion": map[string]string{"replace_with": "different "},
		}, "alice")
		path, login, body = "/api/v1/comments/"+comment.ID, "alice", map[string]any{}
		method = http.MethodDelete
	case "edit-version", "rebuild":
		uploadFormDocument(t, tree.handler, issue.Key, "spec.md", changedText)
		if operation == "edit-version" {
			path += "/edits"
			body = map[string]any{
				"ops":     []map[string]string{{"op": "replace", "find": "A different design.", "with": "The covered design."}},
				"summary": "Restore the approved text", "actor": sessionActor(),
			}
		} else {
			path += "/rebuild"
			login = "alice"
			body = map[string]any{"markdown": approvedText}
			tx, err := tree.database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			for _, statement := range []string{
				`delete from doc_checkpoints where artifact_id = $1`,
				`delete from doc_updates where artifact_id = $1 and version < (select max(version) from doc_updates where artifact_id = $1)`,
				`update doc_updates set update = decode('deadbeef', 'hex') where artifact_id = $1`,
			} {
				if _, err := tx.Exec(context.Background(), statement, document); err != nil {
					t.Fatalf("corrupt the history: %v", err)
				}
			}
			if err := tx.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	default:
		t.Fatalf("unhandled carried-version operation %q", operation)
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	if login == "" {
		request.Header.Set("Authorization", "Bearer agent-token")
	} else {
		request = newDispatchRequest(t, method, path, body, login)
	}
	versions := func(t *testing.T) int {
		t.Helper()
		var count int
		if err := tree.database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, document).Scan(&count); err != nil {
			t.Fatalf("count the versions of %s: %v", document, err)
		}
		return count
	}
	before := versions(t)
	call := heldWaitCall{
		deps: tree.deps, database: tree.database, request: request.WithContext, owner: store.IssueOwner(issue.Key),
		settlesPastTheRun: true,
		wrote: func(t *testing.T) {
			t.Helper()
			if got := versions(t); got != before+1 {
				t.Fatalf("the held version write left %d versions, want %d", got, before+1)
			}
			approved := approvedVersions(t, tree, document)
			slices.Sort(approved)
			if !slices.Equal(approved, []int{1, before + 1}) {
				t.Fatalf("the version write left approvals of versions %v, want [1 %d]", approved, before+1)
			}
		},
		untouched: func(t *testing.T) {
			t.Helper()
			if got := versions(t); got != before {
				t.Fatalf("the cancelled version write left %d versions, want %d", got, before)
			}
			if approved := approvedVersions(t, tree, document); !slices.Equal(approved, []int{1}) {
				t.Fatalf("the cancelled version write left approvals of versions %v, want [1]", approved)
			}
		},
	}
	if operation == "rebuild" {
		call.refusedBesideAnotherBuild = func(t *testing.T, handler http.Handler) {
			t.Helper()
			refused := dispatchRequest(t, handler, method, path, body, login)
			if answer := refused.Body.String(); refused.Code != http.StatusConflict || !strings.Contains(answer, `"code":"DOCUMENT_LIVE"`) || !strings.Contains(answer, "Rebuild it again once the deploy has ended") {
				t.Fatalf("the rebuild beside a live process of another build answered %d (%s), want 409 DOCUMENT_LIVE naming the deploy's end", refused.Code, answer)
			}
		}
	}
	return call
}

// readyHeldPriorityCreate readies POST /api/v1/priorities, which writes the priority last in the
// order.
func readyHeldPriorityCreate(t *testing.T) heldWaitCall {
	t.Helper()
	_, database, deps := newTestServer(t, testServerOptions{})
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/priorities", map[string]any{"id": "held-create", "title": "Held create"}, "alice")
	created := func(t *testing.T) (prioritystore.Node, bool) {
		t.Helper()
		node, found, err := prioritystore.Read(context.Background(), database.Pool, "held-create")
		if err != nil {
			t.Fatalf("read the held create's priority: %v", err)
		}
		return node, found
	}
	return heldWaitCall{
		deps: deps, database: database, request: request.WithContext,
		wrote: func(t *testing.T) {
			t.Helper()
			if node, found := created(t); !found || node.Attributes.Rank == "" {
				t.Fatalf("the held create's priority = %+v, found %t; want it written with a rank", node, found)
			}
		},
		untouched: func(t *testing.T) {
			t.Helper()
			if node, found := created(t); found {
				t.Fatalf("the cancelled create wrote %+v", node)
			}
		},
	}
}

// readyHeldPriorityMove readies PATCH /api/v1/priorities/second naming a title and a rank above
// first, the order a patch writes its row and then takes the lock in.
func readyHeldPriorityMove(t *testing.T) heldWaitCall {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createHeldPriorities(t, handler, "first", "second")
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/priorities/second",
		map[string]any{"title": "Moved first", "rank": map[string]any{"before": "first"}}, "alice")
	return heldWaitCall{
		deps: deps, database: database, request: request.WithContext,
		wrote:     func(t *testing.T) { t.Helper(); requirePriorityOrder(t, database, "second", "first") },
		untouched: func(t *testing.T) { t.Helper(); requirePriorityOrder(t, database, "first", "second") },
	}
}

// readyHeldApprovalReview readies alice's approval of a covered spec under ACME-1 from its header
// (POST /api/v1/artifacts/{id}/reviews), which judges it against the root's list of terms.
func readyHeldApprovalReview(t *testing.T) heldWaitCall {
	t.Helper()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	issue := createFormIssue(t, tree.handler, tree.root, "A covered spec", "# The Spec\n\nThe covered design.\n")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews",
		map[string]any{"state": "approved"}, "alice")
	return heldApprovalCall(tree, issue.Key, issue.PrimaryArtifactID, request)
}

// readyHeldApprovalAnswer readies alice's answer Approve to the asking agent's approval request of a
// covered spec under ACME-1 (POST /api/v1/asks/{id}/answer), which reviews the spec.
func readyHeldApprovalAnswer(t *testing.T) heldWaitCall {
	t.Helper()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	issue := createFormIssue(t, tree.handler, tree.root, "A covered spec", "# The Spec\n\nThe covered design.\n")
	opened := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, nil))
	read := readBlockAsk(t, tree.handler, opened.Ask.ID)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+opened.Ask.ID+"/answer",
		map[string]any{"selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": read.EditedAt}, "alice")
	return heldApprovalCall(tree, issue.Key, issue.PrimaryArtifactID, request)
}

// heldApprovalCall is the call of request, an approval of document, a document of issueKey, which
// writes one approved review of it.
func heldApprovalCall(tree specFormTree, issueKey, document string, request *http.Request) heldWaitCall {
	reviews := func(t *testing.T, state string) int {
		t.Helper()
		var count int
		if err := tree.database.Pool.QueryRow(context.Background(), `
			select count(*) from artifact_reviews where artifact_id = $1 and ($2 = '' or state = $2)
		`, document, state).Scan(&count); err != nil {
			t.Fatalf("count the reviews of %s: %v", document, err)
		}
		return count
	}
	return heldWaitCall{
		deps: tree.deps, database: tree.database, request: request.WithContext, owner: store.IssueOwner(issueKey),
		wrote: func(t *testing.T) {
			t.Helper()
			if approved := reviews(t, "approved"); approved != 1 {
				t.Fatalf("the held approval wrote %d approved reviews of %s, want 1", approved, document)
			}
		},
		untouched: func(t *testing.T) {
			t.Helper()
			if written := reviews(t, ""); written != 0 {
				t.Fatalf("the cancelled approval wrote %d reviews of %s, want none", written, document)
			}
		},
	}
}

// TestPriorityAndApprovalWaitsStayOutsideTheirTransactions holds each route's lock for
// storetest.HeldWaitSpan once the route's backend queues behind it, requires every sample of that
// backend to show no transaction older than storetest.HeldWaitTransactionBound and its wait to be
// on the lock's hold statement, and the route, let in by the release, to answer as it does with no
// holder and to have written its row.
func TestPriorityAndApprovalWaitsStayOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over
	// a hold of 5.5 s.
	for _, route := range heldWaitRoutes() {
		t.Run(route.name, func(t *testing.T) {
			call := route.ready(t)
			handler, _, pid := heldWaitHandler(t, call.deps)
			served := call.request(context.Background())
			answer, samples := storetest.HoldPastTries(t, call.database, pid, storetest.HeldKey(route.key).Writing(route.table), func() *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, served)
				return response
			})
			samples.RequireOutside(t, route.key.Session)
			if answer.Code != route.answers {
				t.Fatalf("the route answered %d after the hold (%s), want %d", answer.Code, answer.Body.String(), route.answers)
			}
			call.wrote(t)
		})
	}
}

// TestPriorityAndApprovalWritesUnderContentionWaitOutsideTheirWritingTransaction drives each route
// once under contention (storetest.ContendedWrite): the lock is held until a sample of pg_locks
// sees the route's backend wait for it, and a SHARE lock on the first table the route then writes
// holds that write back until a sample sees it. The waiting request and the write run in different
// virtualtransactions, and the route answers as it does with no holder.
func TestPriorityAndApprovalWritesUnderContentionWaitOutsideTheirWritingTransaction(t *testing.T) {
	t.Parallel()
	for _, route := range heldWaitRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			call := route.ready(t)
			handler, _, _ := heldWaitHandler(t, call.deps)
			served := call.request(context.Background())
			answer, seen := storetest.ContendedWrite(t, call.database, storetest.HeldKey(route.key).Writing(route.table), func() *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, served)
				return response
			})
			seen.RequireSeparate(t)
			if answer.Code != route.answers {
				t.Fatalf("the route answered %d under contention (%s), want %d", answer.Code, answer.Body.String(), route.answers)
			}
			call.wrote(t)
		})
	}
}

// TestAPriorityOrApprovalWriteCancelledWhileItWaitsHoldsNothing cancels each route's request while
// its backend waits for the held lock, outside its transaction: the route answers no success,
// writes nothing, its backend holds no advisory lock once it has answered, its connection is back
// in its pool, and once the holder lets go no session anywhere holds the lock.
func TestAPriorityOrApprovalWriteCancelledWhileItWaitsHoldsNothing(t *testing.T) {
	t.Parallel()
	for _, route := range heldWaitRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			call := route.ready(t)
			handler, callStore, pid := heldWaitHandler(t, call.deps)
			holder := heldWaitHolder(t, call.database, route.key)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			served := call.request(ctx)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, served)
				answered <- response
			}()
			if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("the route answered %d (%s) before it queued behind the held lock", answer.Code, answer.Body.String())
			}
			cancel()
			answer := testwait.Receive(t, "the cancelled route to answer", answered)
			if answer.Code == route.answers {
				t.Fatalf("the cancelled route answered %d (%s), want a failure", answer.Code, answer.Body.String())
			}
			requireHoldsNothing(t, call.database, callStore, pid)
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatalf("release the held lock: %v", err)
			}
			requireKeyFree(t, call.database, route.key)
			call.untouched(t)
		})
	}
}

// The statements a held transaction's retry waits on outside it for an owner's row as a writer of
// a build before owner locks holds it (store.WaitForOwnerRows): one try per owner row, each the
// row lock of its kind alone.
const (
	issueOwnerRowWait    = `select key from issues where key = any($1::text[]) order by key collate "C" for no key update`
	artifactOwnerRowWait = `select id::text from artifacts where id = any($1::uuid[]) order by id for no key update`
	projectOwnerRowWait  = `select key from projects where key = any($1::text[]) order by key collate "C" for no key update`
)

// legacyOwnerRowWait is the statement the retry of a write of owner waits on outside its
// transaction for owner's row (issueOwnerRowWait, artifactOwnerRowWait).
func legacyOwnerRowWait(t *testing.T, owner store.Owner) string {
	t.Helper()
	switch owner.Kind {
	case store.OwnerIssue:
		return issueOwnerRowWait
	case store.OwnerArtifact:
		return artifactOwnerRowWait
	}
	t.Fatalf("owner %s has no row these rows hold", owner.LockKey())
	return ""
}

// legacyRoute is a route of this slice whose transaction takes an owner's lock, driven beside a
// build before owner locks: what it answers, the first table its writing transaction writes, and
// how to ready one call of it.
type legacyRoute struct {
	name    string
	table   string
	answers int
	ready   func(t *testing.T) heldWaitCall
}

// legacyRoutes are the routes of this slice that take an owner's lock in a held transaction: the
// version writes that may carry an approval, the two approvals, the replacing upload of a
// project's own document, whose owner is the document itself, a comment on an issue, and the title
// correction of a project's document (beginArtifactWrite, whose hold the removal of a document
// takes too). Each but the uploads reaches its retry through the request's replay
// (replayHeldAttempt, which serves the uploads too).
func legacyRoutes() []legacyRoute {
	return []legacyRoute{
		{name: "approval-review", table: "artifact_reviews", answers: http.StatusCreated, ready: readyHeldApprovalReview},
		{name: "approval-answer", table: "artifact_reviews", answers: http.StatusOK, ready: readyHeldApprovalAnswer},
		{name: "upload", table: "artifact_versions", answers: http.StatusCreated, ready: readyHeldUpload},
		{name: "named-version", table: "artifact_versions", answers: http.StatusCreated, ready: readyHeldNamedVersion},
		{name: "edit-version", table: "artifact_versions", answers: http.StatusOK, ready: readyHeldEditVersion},
		{name: "rebuild", table: "artifact_versions", answers: http.StatusOK, ready: readyHeldRebuild},
		{name: "comment-accept", table: "artifact_versions", answers: http.StatusOK, ready: readyHeldCommentAccept},
		{name: "comment-delete", table: "artifact_versions", answers: http.StatusOK, ready: readyHeldCommentDelete},
		{name: "project-replace", table: "artifact_versions", answers: http.StatusCreated, ready: readyHeldProjectReplace},
		{name: "comment-create", table: "comments", answers: http.StatusCreated, ready: readyHeldCommentCreate},
		{name: "project-rename", table: "artifacts", answers: http.StatusOK, ready: readyLegacyProjectRename},
	}
}

// heldCommentBody is the body of the comment the comment-create row writes.
const heldCommentBody = "A comment written past a held row."

// readyHeldCommentCreate readies a comment on an issue, whose transaction takes the issue's owner
// lock first (beginCommentWrite), the issue's row beside a build before owner locks.
func readyHeldCommentCreate(t *testing.T) heldWaitCall {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "HELD", "A held comment's issue", "# The Spec\n\nThe design.\n")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": heldCommentBody}, "alice")
	comments := func(t *testing.T) int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1 and body = $2`, issue.Key, heldCommentBody).Scan(&count); err != nil {
			t.Fatalf("count the comments of %s: %v", issue.Key, err)
		}
		return count
	}
	return heldWaitCall{
		deps: deps, database: database, request: request.WithContext, owner: store.IssueOwner(issue.Key),
		wrote: func(t *testing.T) {
			t.Helper()
			if got := comments(t); got != 1 {
				t.Fatalf("the held comment left %d comments on %s, want 1", got, issue.Key)
			}
		},
		untouched: func(t *testing.T) {
			t.Helper()
			if got := comments(t); got != 0 {
				t.Fatalf("the cancelled comment left %d comments on %s, want none", got, issue.Key)
			}
		},
	}
}

// readyLegacyProjectRename readies the title correction of a project document no issue holds
// (readyHeldProjectRename), whose owner is the document itself (store.ArtifactOwner):
// beginArtifactWrite holds it after the project's upload lock, before the transaction begins.
func readyLegacyProjectRename(t *testing.T) heldWaitCall {
	t.Helper()
	call := readyHeldProjectRename(t)
	var id string
	if err := call.database.Pool.QueryRow(context.Background(),
		`select id::text from artifacts where project_key = 'TEST' and name = 'Design notes'`).Scan(&id); err != nil {
		t.Fatalf("read the id of TEST's document: %v", err)
	}
	call.owner = store.ArtifactOwner(id)
	return call
}

// readyHeldProjectReplace readies a second upload of a project document no issue holds, whose
// transaction takes the project's upload lock and then the document's own owner lock
// (store.ArtifactOwner), the document's row beside a build before owner locks.
func readyHeldProjectReplace(t *testing.T) heldWaitCall {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createHeldProject(t, handler)
	document := createProjectDocument(t, handler, "TEST", "Held notes", "# Held notes\n")
	waitForArtifactVersion(t, handler, document.ID, 1)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/projects/TEST/artifacts",
		map[string]any{"name": "Held notes", "content": "# Held notes\n\nReplaced.\n"}, "alice")
	versions := func(t *testing.T) int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, document.ID).Scan(&count); err != nil {
			t.Fatalf("count the versions of %s: %v", document.ID, err)
		}
		return count
	}
	before := versions(t)
	return heldWaitCall{
		deps: deps, database: database, request: request.WithContext, owner: store.ArtifactOwner(document.ID),
		wrote: func(t *testing.T) {
			t.Helper()
			if got := versions(t); got != before+1 {
				t.Fatalf("the replacing upload left %d versions, want %d", got, before+1)
			}
		},
		untouched: func(t *testing.T) {
			t.Helper()
			if got := versions(t); got != before {
				t.Fatalf("the cancelled upload left %d versions, want %d", got, before)
			}
		},
	}
}

// TestProjectionWritesWaitForALegacyOwnerRowOutsideTheirTransactions: beside a build before owner
// locks (registerEarlierBuildProcess), a writer of that build holds the row of each route's owner
// (storetest.HeldOwnerRow) for storetest.HeldWaitSpan. The route's owner call only tries the row,
// finds it held, and its whole attempt unwinds, a reserved writer slot and the lock of a root's list
// of terms included; the request waits for the row with no transaction open, one try of
// store.SessionLockTry after another (store.WaitForOwnerRows), and once the row is let go it is made
// again and answers as it does with no holder. Every sample of the route's backend shows no
// transaction older than storetest.HeldWaitTransactionBound and a wait on the row statement, and
// the waiting request and the write the owner's lock protects ran in different
// virtualtransactions. The routes that write documents do so under docs.Service.WithPrepared,
// which waits for a busy legacy row on its document service's pool, so the route's handler shares
// its one connection with its document service (oneConnectionHandlerAndDocs). A person's rebuild
// is refused while the earlier build's process is live, and waits for the row once that process
// has gone (besideAnEarlierBuild).
func TestProjectionWritesWaitForALegacyOwnerRowOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over
	// a hold of 5.5 s.
	for _, route := range legacyRoutes() {
		t.Run(route.name, func(t *testing.T) {
			call := route.ready(t)
			handler, _, pid := oneConnectionHandlerAndDocs(t, call.deps)
			besideAnEarlierBuild(t, call, handler)
			statement := legacyOwnerRowWait(t, call.owner)
			if !call.settlesPastTheRun {
				waitOutOwedSettlements(t, call.database)
			}
			served := call.request(context.Background())
			answer, samples := storetest.HoldPastTries(t, call.database, pid, storetest.HeldOwnerRow(t, call.database, call.owner, statement).Writing(route.table), func() *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, served)
				return response
			})
			samples.RequireOutside(t, statement)
			if answer.Code != route.answers {
				t.Fatalf("the route answered %d after the legacy row's hold (%s), want %d", answer.Code, answer.Body.String(), route.answers)
			}
			call.wrote(t)
		})
	}
}

// TestAProjectionWriteCancelledWhileItWaitsForALegacyOwnerRowHoldsNothing cancels each route's
// request while it waits, outside its transaction, for its owner's row that a writer of a build
// before owner locks holds: the route answers no success, writes nothing, its backend holds no lock
// of any kind once it has answered and its connection is back in its pool, and the row is free for
// another session once the holder lets go. Its handler shares its one connection with its
// document service, as TestProjectionWritesWaitForALegacyOwnerRowOutsideTheirTransactions's does,
// and a person's rebuild waits once the earlier build's process has gone (besideAnEarlierBuild).
func TestAProjectionWriteCancelledWhileItWaitsForALegacyOwnerRowHoldsNothing(t *testing.T) {
	t.Parallel()
	for _, route := range legacyRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			call := route.ready(t)
			handler, callStore, pid := oneConnectionHandlerAndDocs(t, call.deps)
			besideAnEarlierBuild(t, call, handler)
			lock := storetest.HeldOwnerRow(t, call.database, call.owner, legacyOwnerRowWait(t, call.owner))
			holder, _ := earlierPriorityPatch(t, call.database)
			if err := lock.Take(ctx, holder); err != nil {
				t.Fatalf("hold the owner's row: %v", err)
			}
			waiting, cancel := context.WithCancel(ctx)
			defer cancel()
			served := call.request(waiting)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, served)
				answered <- response
			}()
			if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("the route answered %d (%s) before it queued behind the held row", answer.Code, answer.Body.String())
			}
			cancel()
			answer := testwait.Receive(t, "the cancelled route to answer", answered)
			if answer.Code == route.answers {
				t.Fatalf("the cancelled route answered %d (%s), want a failure", answer.Code, answer.Body.String())
			}
			testwait.Until(t, fmt.Sprintf("backend %d to hold no lock and the call's connection to be back", pid), func() (string, bool) {
				var locks int
				if err := call.database.Pool.QueryRow(ctx, `select count(*) from pg_locks where pid = $1`, pid).Scan(&locks); err != nil {
					t.Fatalf("count the locks of backend %d: %v", pid, err)
				}
				acquired := callStore.Pool.Stat().AcquiredConns()
				return fmt.Sprintf("%d locks of backend %d, %d connections of the call's pool out", locks, pid, acquired), locks == 0 && acquired == 0
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release the held row: %v", err)
			}
			probe, err := call.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Rollback(ctx)
			if _, err := probe.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
				t.Fatal(err)
			}
			if err := lock.Take(ctx, probe); err != nil {
				t.Fatalf("the owner's row is held once the holder let go (%v): the cancelled call kept it", err)
			}
			call.untouched(t)
		})
	}
}

// besideAnEarlierBuild registers a process of a build before owner locks for call
// (registerEarlierBuildProcess). A person's rebuild is refused while a process of another build is
// live, so for it the refusal is asserted on handler and the process deregistered: the mark its
// registration stamped keeps that build in the owner lock's fleet (store.OwnerLockMarkWindow), so
// the rebuild then takes the owner's row as it does beside a live one.
func besideAnEarlierBuild(t *testing.T, call heldWaitCall, handler http.Handler) {
	t.Helper()
	registerEarlierBuildProcess(t, call.database)
	if call.refusedBesideAnotherBuild != nil {
		call.refusedBesideAnotherBuild(t, handler)
		deregisterEarlierBuildProcess(t, call.database)
	}
}

// TestAClosedIssuesSweepWaitsForALegacyOwnerRowOutsideItsTransaction: a closed issue's final sweep
// runs after the close has committed, outside the request's replay, so it waits for a busy legacy
// owner row itself (store.RetryHeld in sweepClosedIssueAsksTx). Beside a build before owner locks,
// a writer of that build holds the issue's row for storetest.HeldWaitSpan; the sweep's attempt only
// tries the row, unwinds its reservations and transaction, and waits for the row with no
// transaction open; every sample of its backend shows no transaction older than
// storetest.HeldWaitTransactionBound and a wait on the row statement, its wait and its write ran
// in different virtualtransactions, and once the row is let go it writes the issue's ask block
// resolved. The sweep's attempt runs under docs.Service.WithPrepared, which waits for the busy row
// on its document service's pool, so the sweep's server shares its one connection with its
// document service (oneConnectionServerAndDocs), which the stored block is read back through.
func TestAClosedIssuesSweepWaitsForALegacyOwnerRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold
	// of 5.5 s.
	fixture := newItemRowFixture(t, testServerOptions{}, "A closed issue's sweep", closeDecision)
	registerTwoBuilds(t, fixture.database)
	awaitIndexedAskBlock(t, fixture.handler, fixture.artifactID, "close-decision", "Ship it?")
	awaitSettled(t, fixture.database, fixture.artifactID)
	id := requireBlockAsk(t, fixture.handler, fixture.issueKey, fixture.artifactID, "close-decision")
	// A request's context, which the pool tracks, as the close hands its sweep one that outlives
	// the client (outlivingTheClient).
	ctx := poolguard.WithTransactionTracking(context.Background())
	// A close by an older build withdrew the row but left its document's block open.
	resolution, err := encodeJSON(model.AskResolution{Kind: model.AskResolutionWithdrawn, Reason: "Issue closed.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.Pool.Exec(ctx, `update asks set state = 'resolved', resolution = $2 where id = $1`, id, resolution); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, fixture.issueKey); err != nil {
		t.Fatal(err)
	}
	call, pid := oneConnectionServerAndDocs(t, fixture.deps)
	registerEarlierBuildProcess(t, fixture.database)
	owner := store.IssueOwner(fixture.issueKey)
	got, samples := storetest.HoldPastTries(t, fixture.database, pid, storetest.HeldOwnerRow(t, fixture.database, owner, issueOwnerRowWait), func() error {
		return call.sweepClosedIssueAsksTx(ctx, fixture.issueKey, nil, model.Actor{Kind: "user", ID: "alice"})
	})
	samples.RequireOutside(t, issueOwnerRowWait)
	if got != nil {
		t.Fatalf("the sweep after the legacy row's hold: %v", got)
	}
	markdown, _, err := call.deps.Docs.TextWithToken(context.Background(), fixture.artifactID)
	if err != nil || !strings.Contains(markdown, `state="resolved"`) {
		t.Fatalf("the sweep's stored block state = %q, %v, want resolved", markdown, err)
	}
}

// TestAMoveGivesWayToAnEarlierPatchHoldingItsRowOutsideItsTransaction: a patch of a build before
// this one that names a title and a rank writes the priority's node row and then waits for the
// order's lock inside its transaction. Here a third session holds the lock, so that earlier patch
// holds the row past storetest.HeldWaitSpan. A move of this build of the same priority takes the
// row without waiting (prioritystore.LockNodeNowait), finds it held, rolls back and waits for the
// row outside any transaction (prioritystore.AwaitNode): every sample of its backend over the span
// shows no transaction older than storetest.HeldWaitTransactionBound. Once the lock is let go the
// earlier patch takes it and commits, and the move then commits too: nothing deadlocks, and the
// move answers 200.
func TestAMoveGivesWayToAnEarlierPatchHoldingItsRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold
	// of 5.5 s.
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createHeldPriorities(t, handler, "first", "second")
	held, _, pid := heldWaitHandler(t, deps)
	key := heldRankKey()
	holder := heldWaitHolder(t, database, key)
	// The earlier build's patch of the priority: its row first, then the lock, which it waits for
	// behind the holder.
	earlier, earlierPID := earlierPriorityPatch(t, database)
	if _, err := earlier.Exec(ctx, `update priority_nodes set attributes = attributes where kind = 'priority' and id = 'second'`); err != nil {
		t.Fatalf("the earlier build's write of the row: %v", err)
	}
	earlierDone := make(chan error, 1)
	go func() {
		if _, err := earlier.Exec(ctx, key.Xact, key.Args...); err != nil {
			earlierDone <- err
			return
		}
		earlierDone <- earlier.Commit(ctx)
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, earlierPID, earlierDone); early {
		t.Fatalf("the earlier patch ended (%v) before it waited for the order's lock", err)
	}
	served := newDispatchRequest(t, http.MethodPatch, "/api/v1/priorities/second",
		map[string]any{"title": "Moved first", "rank": map[string]any{"before": "first"}}, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		held.ServeHTTP(response, served)
		answered <- response
	}()
	requireBlockedBy(t, database, pid, earlierPID, answered)
	stop := storetest.SampleHeldWait(t, database, pid)
	testwait.Span(t, storetest.HeldWaitSpan, "the earlier build's patch keeps the order's lock this long, past a transaction's bound, while the sampler reads the move's transactions; nothing of the move shows the hold has lasted it")
	samples := stop()
	// RequireOutside fails on a failed read of the sampler, on fewer than two samples of the move
	// waiting across a whole try, and on a transaction as old as the bound: a move that waited for
	// the row inside its transaction.
	samples.RequireOutside(t, "")
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the earlier patch to commit", earlierDone); err != nil {
		t.Fatalf("the earlier patch: %v", err)
	}
	if answer := testwait.Receive(t, "the move to answer", answered); answer.Code != http.StatusOK {
		t.Fatalf("the move answered %d (%s), want 200", answer.Code, answer.Body.String())
	}
	requirePriorityOrder(t, database, "second", "first")
}

// TestAMoveOfAnEarlierBuildAndAPatchOfThisOneNeverDeadlock: a patch naming a rank alone, as a build
// before this one makes it, takes the order's lock and then writes the priority's node row; one
// naming a title too writes the row and then takes the lock. Two such patches of one priority at
// once each held what the other waited for, and Postgres ended one with a deadlock (40P01). Here
// the earlier build's move holds the lock when this build's patch of a title and a rank of the same
// priority begins: the patch takes the row without waiting, writes the title, tries the lock, finds
// it held, rolls back and waits for the lock before it begins again. The earlier move then writes
// the row, which nothing holds, and commits, and the patch commits after it. Neither ends in a
// deadlock, and the patch answers 200.
func TestAMoveOfAnEarlierBuildAndAPatchOfThisOneNeverDeadlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createHeldPriorities(t, handler, "first", "second")
	held, _, pid := heldWaitHandler(t, deps)
	key := heldRankKey()
	earlier, _ := earlierPriorityPatch(t, database)
	if _, err := earlier.Exec(ctx, key.Xact, key.Args...); err != nil {
		t.Fatalf("the earlier move's lock: %v", err)
	}
	served := newDispatchRequest(t, http.MethodPatch, "/api/v1/priorities/second",
		map[string]any{"title": "Moved first", "rank": map[string]any{"before": "first"}}, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		held.ServeHTTP(response, served)
		answered <- response
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, earlier, pid, answered); early {
		t.Fatalf("the patch answered %d (%s) before it waited for the order's lock", answer.Code, answer.Body.String())
	}
	if _, err := earlier.Exec(ctx, `update priority_nodes set attributes = attributes || '{"rank":"a00"}' where kind = 'priority' and id = 'second'`); err != nil {
		t.Fatalf("the earlier move's write of the row: %v", err)
	}
	if err := earlier.Commit(ctx); err != nil {
		t.Fatalf("commit the earlier move: %v", err)
	}
	if answer := testwait.Receive(t, "the patch to answer", answered); answer.Code != http.StatusOK {
		t.Fatalf("the patch answered %d (%s), want 200", answer.Code, answer.Body.String())
	}
	var title string
	if err := database.Pool.QueryRow(ctx, `select attributes->>'title' from priority_nodes where kind = 'priority' and id = 'second'`).Scan(&title); err != nil || title != "Moved first" {
		t.Fatalf("second's title is %q (%v), want the patch's", title, err)
	}
}

// earlierPriorityPatch begins, on a connection of its own, the transaction of a patch as a build
// before this one makes it, and answers it with its backend.
func earlierPriorityPatch(t *testing.T, database *store.Store) (pgx.Tx, uint32) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	var pid uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

// requireBlockedBy waits until backend pid waits on a lock blocker holds, and fails t where the
// call answers first.
func requireBlockedBy(t *testing.T, database *store.Store, pid, blocker uint32, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("backend %d to wait on a lock backend %d holds", pid, blocker), func() (string, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the call answered %d (%s) before it waited on backend %d", answer.Code, answer.Body.String(), blocker)
		default:
		}
		var blockers []uint32
		if err := database.Pool.QueryRow(context.Background(), `select pg_blocking_pids($1)`, pid).Scan(&blockers); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("blocked by %v", blockers), slices.Contains(blockers, blocker)
	})
}

// createHeldPriorities creates each priority, in order, so the first is ranked first.
func createHeldPriorities(t *testing.T, handler http.Handler, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": id, "title": "Priority " + id}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create priority %s: status=%d body=%s", id, response.Code, response.Body.String())
		}
	}
}

// requirePriorityOrder fails t unless above's rank sorts before below's, as the order reads its
// keys (bytes).
func requirePriorityOrder(t *testing.T, database *store.Store, above, below string) {
	t.Helper()
	var ordered bool
	if err := database.Pool.QueryRow(context.Background(), `
		select (select attributes->>'rank' from priority_nodes where kind = 'priority' and id = $1) collate "C"
			< (select attributes->>'rank' from priority_nodes where kind = 'priority' and id = $2) collate "C"
	`, above, below).Scan(&ordered); err != nil || !ordered {
		t.Fatalf("%s is not ranked above %s (%v)", above, below, err)
	}
}

// heldWaitHandler is oneConnectionHandler with the store of its one connection, whose pool a row
// reads back.
func heldWaitHandler(t *testing.T, deps Deps) (http.Handler, *store.Store, uint32) {
	t.Helper()
	callStore, pid := oneConnectionStore(t, deps)
	callDeps := deps
	callDeps.Store = callStore
	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), callDeps).Wait)
	return mux, callStore, pid
}

// heldWaitHolder takes key's transaction-level lock on a connection of its own; the row releases it
// by rolling the transaction back, and the cleanup does where the row did not.
func heldWaitHolder(t *testing.T, database *store.Store, key store.AdvisoryKey) pgx.Tx {
	t.Helper()
	conn, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the holder's connection: %v", err)
	}
	testcleanup.Add(t, conn.Release)
	holder, err := conn.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(context.Background(), key.Xact, key.Args...); err != nil {
		t.Fatalf("hold %s: %v", key.What, err)
	}
	return holder
}

// requireHoldsNothing waits until the call's backend, pid, holds no advisory lock, at session or
// transaction level, and the call's one-connection pool has its connection back.
func requireHoldsNothing(t *testing.T, database *store.Store, callStore *store.Store, pid uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("backend %d to hold no advisory lock and the call's connection to be back", pid), func() (string, bool) {
		var locks int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and pid = $1
				and database = (select oid from pg_database where datname = current_database())
		`, pid).Scan(&locks); err != nil {
			t.Fatalf("count the advisory locks of backend %d: %v", pid, err)
		}
		acquired := callStore.Pool.Stat().AcquiredConns()
		return fmt.Sprintf("%d advisory locks of backend %d, %d connections of the call's pool out", locks, pid, acquired), locks == 0 && acquired == 0
	})
}

// requireKeyFree fails t unless key can be taken at once in a transaction of another session: no
// session holds it, the cancelled call's session hold among them.
func requireKeyFree(t *testing.T, database *store.Store, key store.AdvisoryKey) {
	t.Helper()
	ctx := context.Background()
	probe, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe of %s: %v", key.What, err)
	}
	defer probe.Rollback(ctx)
	try := strings.Replace(key.Xact, "pg_advisory_xact_lock(", "pg_try_advisory_xact_lock(", 1)
	var free bool
	if err := probe.QueryRow(ctx, try, key.Args...).Scan(&free); err != nil || !free {
		t.Fatalf("%s is held once the holder let go (taken %t, %v): the cancelled call kept it", key.What, free, err)
	}
}
