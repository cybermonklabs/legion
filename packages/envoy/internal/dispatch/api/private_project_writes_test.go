// private_project_writes_test.go checks that a broker token naming one project writes no object
// of a private project that it does not name. Each write check that asks access.CredentialCovers
// has a case of its own. Each HTTP case
// makes the write to the private project's object and the same write to a target that does not
// exist, and holds the two answers equal in status, code and message. Each reads what the two
// writes could add before and after them, and finds nothing written. The same write with a token
// that names the private project is taken.
//
// Some checks run behind an earlier check that refuses the same key with the same answer. The
// HTTP case of such a check holds the answer and that nothing is written, and the check's own
// branch decides the case only where the earlier check passes the key:
//
//   - foreignDependencyTargets refuses a parent and a blocked_by target before the reads under
//     the locks. TestTheReadsUnderTheLocksAnswerAPrivateKeyAsAMissingKey calls each of those
//     reads directly, readCreateParent, validateIssueParent and writeBlockedBy, and so holds the
//     branch of each.
//   - resolveCheck leaves out a check of a private project before readResultRequest asks about
//     the check's issue (refuseUncoveredCheck). The project check of a retraction asks about the
//     check's issue before the keyed layer and the handler (secondProjectResolverFor), and
//     retractCheckResult asks again in its transaction (refuseRetractionOfUncoveredCheck).
//     TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne calls each of the two
//     second checks directly, and so holds the branch of each.
//   - withinProjectScope refuses a status change of a private project's issue before the
//     handler runs, and planStatusChangeUnderLocks asks about the issue the call names again
//     under its owner locks. TestAStatusChangeWhoseIssueTurnedPrivateAnswersAsAMissingOne
//     (private_project_cascade_test.go) calls the route's handler past the pre-handler check,
//     and so holds the branch of the second.
//
// A status change leaves the private issue out of its cascade, and the answers 409
// PARENT_STATUS_CONFLICT and 409 FOREIGN_CHILD_OPEN leave it out of their issues.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// privateTestProject is the project each test makes private.
	privateTestProject = "PRIV"
	// scopedToken names brokerTestProject alone, so it does not name privateTestProject.
	scopedToken = "a-token-naming-its-own-project"
	// namingToken names privateTestProject alone.
	namingToken = "a-token-naming-the-private-project"
	// missingIssue is an issue key that no issue holds.
	missingIssue = "NONE-1"
	// missingProject is a project key that no project holds.
	missingProject = "NONE"
	// missingResult is a result id that no result holds.
	missingResult = "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1d"
)

// privateProjectRig is the broker-token rig with the projects brokerTestProject and
// privateTestProject, both public until makePrivate, and the two broker tokens scopedToken and
// namingToken, both of one key and one session.
type privateProjectRig struct {
	*brokerTokenRig
	caller *brokerCaller
}

// newPrivateProjectRig builds the rig on a server built from serving.
func newPrivateProjectRig(t *testing.T, serving testServerOptions) *privateProjectRig {
	t.Helper()
	rig := &privateProjectRig{brokerTokenRig: newBrokerTokenRigOn(t, serving), caller: newBrokerCaller(t)}
	for token, project := range map[string]string{scopedToken: brokerTestProject, namingToken: privateTestProject} {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Projects = []string{project}
		rig.broker.Says(token, answer)
	}
	for _, project := range []string{brokerTestProject, privateTestProject} {
		if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	return rig
}

// issue is the key of an issue a person files in project with title and fields.
func (rig *privateProjectRig) issue(t *testing.T, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	for name, value := range fields {
		body[name] = value
	}
	return createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
}

// makePrivate makes privateTestProject private, with the test's person as its owner, in one
// transaction of the rig's database, writing no bucket (access.NoBucket).
func (rig *privateProjectRig) makePrivate(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if err := access.WriteWithBucket(ctx, rig.database.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		if _, _, err := access.SetOwner(ctx, tx, bucket, rig.deps.Events, privateTestProject, brokerTestPerson, by); err != nil {
			t.Fatalf("give %s to %s: %v", privateTestProject, brokerTestPerson, err)
		}
		_, _, err := access.SetVisibility(ctx, tx, bucket, rig.deps.Events, privateTestProject, model.ProjectPrivate, by)
		return err
	}); err != nil {
		t.Fatalf("make %s private: %v", privateTestProject, err)
	}
}

// send is the request of the rig's caller under token.
func (rig *privateProjectRig) send(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.serve(rig.caller.presenting(t, method, path, token, body))
}

// written is what a refused write must leave as it was: the status, the parent and the last_seq
// of each issue of keys, the rows of issues, issue_links, check_results, check_result_retractions,
// going_requests and near_copy_checks, and the events, comments and asks of each issue of keys.
// It also fingerprints every row of graph_nodes and graph_tuples, read on the owner's store so
// row security hides nothing, including ownerless interaction nodes and their authored_by tuples.
// It must not wait: the private-turn test reads it while the real answerer is deliberately held.
func (rig *privateProjectRig) written(t *testing.T, keys ...string) string {
	t.Helper()
	var held string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce((select string_agg(key || ' ' || status || ' ' || coalesce(parent_key, '-') || ' ' || last_seq, ', ' order by key)
		                 from issues where key = any($1)), '')
		       || '; issues ' || (select count(*) from issues)
		       || '; issue_links ' || (select count(*) from issue_links)
		       || '; check_results ' || (select count(*) from check_results)
		       || '; check_result_retractions ' || (select count(*) from check_result_retractions)
		       || '; going_requests ' || (select count(*) from going_requests)
		       || '; near_copy_checks ' || (select count(*) from near_copy_checks)
		       || '; events ' || (select count(*) from events where issue_key = any($1))
		       || '; comments ' || (select count(*) from comments where issue_key = any($1))
		       || '; asks ' || (select count(*) from asks where issue_key = any($1))
		       || '; graph_nodes ' || (select count(*) || ':' || coalesce(md5(string_agg(n::text, ',' order by n::text)), '') from graph_nodes n)
		       || '; graph_tuples ' || (select count(*) || ':' || coalesce(md5(string_agg(t::text, ',' order by t::text)), '') from graph_tuples t)
	`, keys).Scan(&held); err != nil {
		t.Fatalf("read what the write could add: %v", err)
	}
	return held
}

// refusedAsMissing fails t unless private, the write to the private project's target, answers
// status and code, and answers exactly what missing, the same write to a target that does not
// exist, answers, once missingTarget is read as privateTarget in missing's body. Neither write may
// change what written reads of keys.
func (rig *privateProjectRig) refusedAsMissing(t *testing.T, keys []string, status int, code, privateTarget, missingTarget string, private, missing func() *httptest.ResponseRecorder) {
	t.Helper()
	// Earlier successful writes can leave Going frames changing interaction tuples. Finish
	// that work before the whole-graph baseline; written itself must remain nonwaiting.
	awaitQuietDatabase(t, rig.database, false)
	before := rig.written(t, keys...)
	refused := private()
	if after := rig.written(t, keys...); after != before {
		t.Errorf("the refused write changed %s to %s, want nothing written", before, after)
	}
	if got, _ := refusalOf(t, refused); refused.Code != status || got != code {
		t.Fatalf("the write to the private project: status=%d body=%s, want %d %s", refused.Code, refused.Body.String(), status, code)
	}
	absent := missing()
	if after := rig.written(t, keys...); after != before {
		t.Errorf("the write to a target that does not exist changed %s to %s, want nothing written", before, after)
	}
	want := strings.ReplaceAll(absent.Body.String(), missingTarget, privateTarget)
	if refused.Code != absent.Code || refused.Body.String() != want {
		t.Errorf("the write to the private project answers %d %s, and the write to a target that does not exist answers %d %s, want one answer",
			refused.Code, refused.Body.String(), absent.Code, absent.Body.String())
	}
}

// requireTaken fails t unless response answers status.
func requireTaken(t *testing.T, what string, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
	}
}

// TestAPrivateProjectsObjectAnswersAsAMissingObjectToAnotherProjectsToken: a token that names its
// own project writes no object of a private project that it does not name, and gets the answer of
// an object that does not exist. Three checks read the private project from the address or the
// body before the handler writes anything:
//
//   - withinProjectScope, for a comment on the private project's issue: 403 PROJECT_SCOPE, the
//     answer for an issue key that no issue holds.
//   - createIssue's check of the body's project, for an issue filed into the private project: 404
//     NOT_FOUND, the answer for a project that does not exist. The check runs before the body's
//     other fields are judged, so a create with no title gets the same 404 for both projects.
//   - createGoingRequest's scoped-token check answers 404 PROJECT_NOT_FOUND for a hidden or
//     missing project. A person's question answers 404 NOT_FOUND for both while any project
//     is private; with every project public, a missing project is still recorded.
//
// The same write with the token that names the private project is taken.
func TestAPrivateProjectsObjectAnswersAsAMissingObjectToAnotherProjectsToken(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	private := rig.issue(t, privateTestProject, "A private project's issue", nil)
	requireTaken(t, "create the public control project", rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": "PUBA", "name": "Public control"}), http.StatusCreated)
	rig.makePrivate(t)

	t.Run("withinProjectScope: a comment on the private project's issue", func(t *testing.T) {
		comment := func(token, issue string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A remark."})
			}
		}
		rig.refusedAsMissing(t, []string{private}, http.StatusForbidden, apicode.ProjectScope.V1Name(), private, missingIssue,
			comment(scopedToken, private), comment(scopedToken, missingIssue))
		requireTaken(t, "the comment of the token that names the private project", comment(namingToken, private)(), http.StatusCreated)
	})

	t.Run("createIssue: an issue filed into the private project", func(t *testing.T) {
		create := func(token, project, title string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": project, "title": title, "spec": "# Spec", "force": true,
				})
			}
		}
		for _, title := range []string{"Filed into another project", ""} {
			rig.refusedAsMissing(t, []string{private}, http.StatusNotFound, "NOT_FOUND", privateTestProject, missingProject,
				create(scopedToken, privateTestProject, title), create(scopedToken, missingProject, title))
		}
		created := create(namingToken, privateTestProject, "Filed into another project")()
		if issue := createdIssue(t, "the create of the token that names the private project", created); issue.Project != privateTestProject {
			t.Fatalf("the create made %s of project %s, want an issue of %s", issue.Key, issue.Project, privateTestProject)
		}
		for _, target := range []string{"/api/v1/issues", "/api/v2/issues"} {
			createPerson := func(project string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return dispatchRequest(t, rig.handler, http.MethodPost, target, map[string]any{
						"project": project, "title": "A person's issue", "force": true,
					}, "bob")
				}
			}
			rig.refusedAsMissing(t, []string{private}, http.StatusNotFound, "NOT_FOUND", privateTestProject, "NOPE",
				createPerson(privateTestProject), createPerson("NOPE"))
		}
	})

	t.Run("createGoingRequest: a question of the private project", func(t *testing.T) {
		ask := func(token, project string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/going/requests", map[string]any{
					"words": "What is going on there?", "project": project,
				})
			}
		}
		rig.refusedAsMissing(t, []string{private}, http.StatusNotFound, "PROJECT_NOT_FOUND", privateTestProject, missingProject,
			ask(scopedToken, privateTestProject), ask(scopedToken, missingProject))
		requireTaken(t, "the question of the token that names the private project", ask(namingToken, privateTestProject)(), http.StatusCreated)
		// While any project is private, a person's question of a missing or hidden project
		// gets the same refusal and stores nothing.
		for _, target := range []string{"/api/v1/going/requests", "/api/v2/going-requests"} {
			askPerson := func(login, project string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return dispatchRequest(t, rig.handler, http.MethodPost, target,
						map[string]any{"words": "What is going on there?", "project": project}, login)
				}
			}
			rig.refusedAsMissing(t, []string{private}, http.StatusNotFound, "NOT_FOUND", privateTestProject, "NOPE",
				askPerson("bob", privateTestProject), askPerson("bob", "NOPE"))
			before := rig.written(t, private)
			aliceMissing, bobMissing := askPerson("alice", "NOPE")(), askPerson("bob", "NOPE")()
			if aliceMissing.Code != http.StatusNotFound || aliceMissing.Code != bobMissing.Code || aliceMissing.Body.String() != bobMissing.Body.String() {
				t.Fatalf("%s: alice's missing project answers %d %s; bob's %d %s, want the same 404",
					target, aliceMissing.Code, aliceMissing.Body.String(), bobMissing.Code, bobMissing.Body.String())
			}
			if after := rig.written(t, private); after != before {
				t.Fatalf("%s: missing-project questions changed %s to %s", target, before, after)
			}
			requireTaken(t, "alice's question of visible PRIV", askPerson("alice", privateTestProject)(), http.StatusCreated)
			for _, login := range []string{"alice", "bob"} {
				for _, project := range []string{"PUBA", ""} {
					requireTaken(t, login+"'s public or every-project question on "+target, askPerson(login, project)(), http.StatusCreated)
				}
			}
		}
		requireTaken(t, "return PRIV to public", rig.asPerson(t, http.MethodPatch, "/api/v1/projects/"+privateTestProject+"/access",
			map[string]any{"visibility": "public"}), http.StatusOK)
		for _, target := range []string{"/api/v1/going/requests", "/api/v2/going-requests"} {
			for _, login := range []string{"alice", "bob"} {
				for _, project := range []string{"NOPE", privateTestProject, "PUBA", ""} {
					requireTaken(t, login+"'s all-public question on "+target, dispatchRequest(t, rig.handler, http.MethodPost, target,
						map[string]any{"words": "What is going on there?", "project": project}, login), http.StatusCreated)
				}
			}
		}
	})
}

// A NOPE run recorded on the all-public fast path becomes unreadable while PRIV is private.
// Its actual detached answerer must store no later frame, even though its POST's viewer
// predates the turn. After checking GoingRunWindow, the existing run-header fixture keeps the
// database's window ahead, so expiry cannot stand in for the privacy refusal.
func TestAGoingRunOfAMissingProjectStoresNoFrameAfterAPrivateTurn(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			answerer := &heldAnswerer{
				searches: "zarquonmissingproject",
				first:    going.Text("Before PRIV turned private."),
				rest:     []going.Event{going.Text("After PRIV turned private."), going.End(2, 0)},
				release:  make(chan struct{}),
				stored:   make(chan error, 1),
			}
			release := sync.OnceFunc(func() { close(answerer.release) })
			defer release()
			rig := newPrivateProjectRig(t, testServerOptions{answerer: answerer, clock: clocktest.Held()})
			requireTaken(t, "create PUBA", rig.asPerson(t, http.MethodPost, "/api/v1/projects",
				map[string]any{"key": "PUBA", "name": "Public control"}), http.StatusCreated)
			publicIssue := rig.issue(t, "PUBA", "The public control's write target", nil)
			controls, _, controlDeps := newTestServer(t, testServerOptions{
				store: rig.database, clock: clocktest.Held(), answerer: &fakeAnswerer{frames: []going.Event{going.End(0, 0)}},
			})
			ctx := context.Background()
			controlRig := goingRoutesRig{handler: controls, server: directServer(controlDeps), database: rig.database,
				asker: store.WithViewer(ctx, personViewer(t, rig.database, "bob"))}
			create := "/api/v1/going/requests"
			streamPrefix := "/api/v1/going/requests/"
			comments := "/api/v1/issues/" + publicIssue + "/comments"
			if version == "v2" {
				create, streamPrefix = "/api/v2/going-requests", "/api/v2/going-requests/"
				comments = "/api/v2/issues/" + publicIssue + "/comments"
			}
			ask := func(handler http.Handler, project string) askedRun {
				t.Helper()
				response := dispatchRequest(t, handler, http.MethodPost, create,
					map[string]any{"words": "What is going on?", "project": project}, "bob")
				requireTaken(t, "bob's all-public question of "+project, response, http.StatusCreated)
				run := decodeBody[askedRun](t, response)
				if window := run.EndsAt.Sub(run.CreatedAt); window != contracts.GoingRunWindow {
					t.Fatalf("the run's window is %s, want %s", window, contracts.GoingRunWindow)
				}
				runWindowAhead(t, rig.database, run.ID)
				return run
			}
			empty, public := ask(controls, ""), ask(controls, "PUBA")
			controlRig.awaitTerminal(t, empty.ID)
			controlRig.awaitTerminal(t, public.ID)
			run := ask(rig.handler, "NOPE")
			waitUntil(t, "the real answerer storing its first frame before the private turn", func() bool {
				var count int
				if err := rig.database.Pool.QueryRow(ctx, `select count(*) from going_events where request_id = $1::uuid`, run.ID).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count == 1
			})
			requireTaken(t, "bob's all-public header write", requestForRun(t, rig.handler, http.MethodPost, comments,
				map[string]any{"body": "Before PRIV turned private."}, "bob", run.ID), http.StatusCreated)
			snapshot := func() string {
				t.Helper()
				var stored string
				if err := rig.database.Pool.QueryRow(ctx, `
					select coalesce((select jsonb_agg(to_jsonb(e) order by e.sequence) from going_events e where e.request_id = $1::text::uuid), '[]'::jsonb)::text
						|| coalesce((select jsonb_agg(to_jsonb(t) order by to_jsonb(t)::text) from graph_tuples t
							where t.from_kind = 'interaction' and t.from_id = $1), '[]'::jsonb)::text
				`, run.ID).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				return stored
			}
			before := snapshot()
			rig.makePrivate(t)
			var live bool
			if err := rig.database.Pool.QueryRow(ctx, `select now() < ends_at from going_requests where id = $1::uuid`, run.ID).Scan(&live); err != nil || !live {
				t.Fatalf("the held run must still be live at the private turn: live=%t, %v", live, err)
			}
			missing := uuid.NewString()
			for _, login := range []string{"bob", "alice"} {
				hidden := dispatchRequest(t, rig.handler, http.MethodGet, streamPrefix+run.ID+"/stream", nil, login)
				absent := dispatchRequest(t, rig.handler, http.MethodGet, streamPrefix+missing+"/stream", nil, login)
				if hidden.Code != http.StatusNotFound || decodeBody[errorBody](t, hidden).Code != apicode.GoingRequestNotFound.Name() ||
					hidden.Code != absent.Code || hidden.Body.String() != absent.Body.String() {
					t.Fatalf("%s's hidden stream is %d %s; missing is %d %s", login, hidden.Code, hidden.Body.String(), absent.Code, absent.Body.String())
				}
				written := rig.written(t, publicIssue)
				body := map[string]any{"body": "A write for the hidden run."}
				hidden = requestForRun(t, rig.handler, http.MethodPost, comments, body, login, run.ID)
				absent = requestForRun(t, rig.handler, http.MethodPost, comments, body, login, missing)
				if hidden.Code != http.StatusNotFound || decodeBody[errorBody](t, hidden).Code != apicode.GoingRequestNotFound.Name() ||
					hidden.Code != absent.Code || hidden.Body.String() != absent.Body.String() {
					t.Fatalf("%s's hidden header write is %d %s; missing is %d %s", login, hidden.Code, hidden.Body.String(), absent.Code, absent.Body.String())
				}
				if after := rig.written(t, publicIssue); after != written {
					t.Fatalf("the refused header writes changed %s to %s", written, after)
				}
				viewed := store.WithViewer(ctx, personViewer(t, rig.database, login))
				if _, err := appendGoingEvent(viewed, rig.deps.Store.Pool, run.ID, going.Text("A refused direct frame.")); !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("%s's frame after the turn answered %v, want no row", login, err)
				}
			}
			release()
			if err := testwait.Receive(t, "the actual detached answerer trying its post-turn pieces", answerer.stored); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("the post-turn answer stored its pieces: %v, want no row", err)
			}
			if after := snapshot(); after != before {
				t.Fatalf("the private turn admitted a frame or tuple:\nbefore %s\nafter  %s", before, after)
			}
			for _, control := range []askedRun{empty, public} {
				requireTaken(t, "bob's visible control stream", dispatchRequest(t, controls, http.MethodGet,
					streamPrefix+control.ID+"/stream", nil, "bob"), http.StatusOK)
				requireTaken(t, "bob's visible control header write", requestForRun(t, controls, http.MethodPost, comments,
					map[string]any{"body": "A visible control's write."}, "bob", control.ID), http.StatusCreated)
			}
			requireTaken(t, "alice cannot read bob's empty-project run", dispatchRequest(t, controls, http.MethodGet,
				streamPrefix+empty.ID+"/stream", nil, "alice"), http.StatusNotFound)
			requireTaken(t, "alice cannot write for bob's empty-project run", requestForRun(t, controls, http.MethodPost, comments,
				map[string]any{"body": "Not alice's run."}, "alice", empty.ID), http.StatusNotFound)
			requireTaken(t, "return PRIV to public", rig.asPerson(t, http.MethodPatch, "/api/v1/projects/"+privateTestProject+"/access",
				map[string]any{"visibility": "public"}), http.StatusOK)
			viewed := store.WithViewer(ctx, personViewer(t, rig.database, "bob"))
			if _, err := endGoingRun(viewed, rig.deps.Store.Pool, run.ID, going.End(1, 0)); err != nil {
				t.Fatalf("end the readable run after returning to public: %v", err)
			}
			requireTaken(t, "bob's restored stream", dispatchRequest(t, rig.handler, http.MethodGet,
				streamPrefix+run.ID+"/stream", nil, "bob"), http.StatusOK)
			requireTaken(t, "bob's restored header write", requestForRun(t, rig.handler, http.MethodPost, comments,
				map[string]any{"body": "The run is readable again."}, "bob", run.ID), http.StatusCreated)
		})
	}
}

// TestAPrivateParentOrBlockedByTargetAnswersAsAMissingIssueToAnotherProjectsToken: a token that
// names its own project links no blocked_by target, and names no parent, of a private project that
// it does not name. It gets the answer of a key that no issue holds: 400 BLOCKED_BY_INPUT for a
// target and 400 PARENT_INPUT for a parent. foreignDependencyTargets refuses both keys first, on
// the pool, before the near-copy gate of a create and before a close settles the issue's
// documents, so both get one answer whatever else the body holds. Each case holds that answer and
// that neither write writes anything:
//
//   - foreignDependencyTargets, for a blocked_by target and for a parent: a close that also sets the
//     field. The issue's spec holds a decision block, whose settlement opens an ask. So a check
//     that let either key through would leave that ask and its events, even where the write under
//     the locks refuses the key after it. The same close with a stale expected_sequence, which the
//     write under the locks would refuse 409 ISSUE_CHANGED, gets the same 400 for both keys.
//   - A create that names the parent, a PATCH that sets the parent, and a create that names the
//     target, the writes whose reads under the locks are readCreateParent, validateIssueParent and
//     writeBlockedBy. foreignDependencyTargets refuses each key first, so these cases hold the
//     answer and that nothing is written. The create's cases also send no title, which the create
//     judges after foreignDependencyTargets.
//
// The same write with the token that names the private project is taken.
func TestAPrivateParentOrBlockedByTargetAnswersAsAMissingIssueToAnotherProjectsToken(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	private := rig.issue(t, privateTestProject, "A private project's issue", map[string]any{"spec": "# Spec"})
	// closer files an issue of the token's own project whose spec's decision block a close settles.
	closer := func(title string) string {
		return rig.issue(t, brokerTestProject, title, map[string]any{"spec": closeDecision})
	}
	closers := map[string][3]string{}
	for _, field := range []string{"blocked_by", "needs", "parent"} {
		closers[field] = [3]string{closer("Closed with a private " + field), closer("Closed with a missing " + field), closer("Closed by the naming token with a " + field)}
	}
	parents := [3]string{
		rig.issue(t, brokerTestProject, "Put under a private parent", nil),
		rig.issue(t, brokerTestProject, "Put under a missing parent", nil),
		rig.issue(t, brokerTestProject, "Put under a parent by the naming token", nil),
	}
	rig.makePrivate(t)
	// value is what a write sends in field to name key.
	value := func(field, key string) any {
		if field == "blocked_by" || field == "needs" {
			return []string{key}
		}
		return key
	}
	notFound := map[string]string{"blocked_by": "BLOCKED_BY_INPUT", "needs": "NEEDS_INPUT", "parent": "PARENT_INPUT"}

	for _, field := range []string{"blocked_by", "needs", "parent"} {
		t.Run("foreignDependencyTargets: a close that sets "+field, func(t *testing.T) {
			close := func(token, issue, target string, members map[string]any) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return rig.send(t, token, http.MethodPatch, "/api/v1/issues/"+issue,
						withMembers(map[string]any{"status": "done", field: value(field, target)}, members))
				}
			}
			issues := closers[field]
			for _, members := range []map[string]any{nil, {"expected_sequence": 0}} {
				rig.refusedAsMissing(t, []string{issues[0], issues[1], private}, http.StatusBadRequest, notFound[field], private, missingIssue,
					close(scopedToken, issues[0], private, members), close(scopedToken, issues[1], missingIssue, members))
			}
			closed := close(namingToken, issues[2], private, nil)()
			requireTaken(t, "the close of the token that names the private project", closed, http.StatusOK)
			if issue := decodeBody[model.Issue](t, closed); issue.Status != "done" {
				t.Fatalf("the close left %s %s, want done", issue.Key, issue.Status)
			}
		})
	}

	// readCreateParent, the create's read of its parent under the locks, is reached only where
	// foreignDependencyTargets passes the key. This HTTP case holds the answer and that nothing is
	// written, and TestTheReadsUnderTheLocksAnswerAPrivateKeyAsAMissingKey holds
	// readCreateParent's own branch.
	t.Run("the create's read of its parent: a create under the private issue", func(t *testing.T) {
		create := func(token, parent, title string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": brokerTestProject, "title": title, "parent": parent, "force": true,
				})
			}
		}
		for _, title := range []string{"Filed under another project's issue", ""} {
			rig.refusedAsMissing(t, []string{private}, http.StatusBadRequest, "PARENT_INPUT", private, missingIssue,
				create(scopedToken, private, title), create(scopedToken, missingIssue, title))
		}
		if issue := createdIssue(t, "the create of the token that names the private project", create(namingToken, private, "Filed under another project's issue")()); issue.Parent == nil || *issue.Parent != private {
			t.Fatalf("the create made %s under %v, want it under %s", issue.Key, issue.Parent, private)
		}
	})

	// validateIssueParent is reached only where foreignDependencyTargets passes the key. This
	// HTTP case holds the answer and that nothing is written, and
	// TestTheReadsUnderTheLocksAnswerAPrivateKeyAsAMissingKey holds validateIssueParent's own
	// branch.
	t.Run("validateIssueParent: a PATCH that puts an issue under the private issue", func(t *testing.T) {
		reparent := func(token, issue, parent string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"parent": parent})
			}
		}
		rig.refusedAsMissing(t, []string{parents[0], private}, http.StatusBadRequest, "PARENT_INPUT", private, missingIssue,
			reparent(scopedToken, parents[0], private), reparent(scopedToken, parents[1], missingIssue))
		moved := reparent(namingToken, parents[2], private)()
		requireTaken(t, "the PATCH of the token that names the private project", moved, http.StatusOK)
		if issue := decodeBody[model.Issue](t, moved); issue.Parent == nil || *issue.Parent != private {
			t.Fatalf("the PATCH left %s under %v, want it under %s", issue.Key, issue.Parent, private)
		}
	})

	// writeBlockedBy is reached only where foreignDependencyTargets passes the key. This HTTP case
	// holds the answer and that nothing is written, and
	// TestTheReadsUnderTheLocksAnswerAPrivateKeyAsAMissingKey holds writeBlockedBy's own branch.
	t.Run("writeBlockedBy: a create blocked by the private issue", func(t *testing.T) {
		create := func(token, target, title string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": brokerTestProject, "title": title, "blocked_by": []string{target}, "force": true,
				})
			}
		}
		for _, title := range []string{"Waits on another project's issue", ""} {
			rig.refusedAsMissing(t, []string{private}, http.StatusBadRequest, "BLOCKED_BY_INPUT", private, missingIssue,
				create(scopedToken, private, title), create(scopedToken, missingIssue, title))
		}
		if issue := createdIssue(t, "the create of the token that names the private project", create(namingToken, private, "Waits on another project's issue")()); !slices.Equal(issue.BlockedBy, []string{private}) {
			t.Fatalf("the create made %s blocked by %v, want %s", issue.Key, issue.BlockedBy, private)
		}
	})
}

// TestTheReadsUnderTheLocksAnswerAPrivateKeyAsAMissingKey: readCreateParent, validateIssueParent
// and writeBlockedBy, the reads under the locks of a create's parent, of a PATCH's parent and of a
// blocked_by target, each answer a parent or a target of a private project that the caller does
// not name with the error of a key that no issue holds, parentNotFound and issueWaitsInput.notFound, in
// status, code and message. Through HTTP, foreignDependencyTargets refuses such a key before each
// read, so this test calls each one directly, in a transaction of the test database that it rolls
// back, and so holds the branch of each. With a caller that names the private project, each takes
// the key.
func TestTheReadsUnderTheLocksAnswerAPrivateKeyAsAMissingKey(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	private := rig.issue(t, privateTestProject, "A private project's issue", nil)
	own := rig.issue(t, brokerTestProject, "An issue of the caller's own project", nil)
	rig.makePrivate(t)
	ctx := context.Background()
	for _, site := range []struct {
		name, code string
		// read runs the site for a caller that names the project caller, with key as the parent
		// or the blocked_by target of the issue own, or as the parent of the issue a create files.
		read func(tx pgx.Tx, caller, key string) error
	}{
		{"readCreateParent", "PARENT_INPUT", func(tx pgx.Tx, caller, key string) error {
			_, _, err := readCreateParent(ctx, tx, caller, key)
			return err
		}},
		{"validateIssueParent", "PARENT_INPUT", func(tx pgx.Tx, caller, key string) error {
			return validateIssueParent(ctx, tx, own, caller, key)
		}},
		{"writeBlockedBy", "BLOCKED_BY_INPUT", func(tx pgx.Tx, caller, key string) error {
			return writeBlockedBy(ctx, tx, own, brokerTestProject, caller, issueWaitsInput{
				targets: []string{key}, provided: true, field: blockedByMember,
			})
		}},
		{"writeBlockedBy through needs", "NEEDS_INPUT", func(tx pgx.Tx, caller, key string) error {
			return writeBlockedBy(ctx, tx, own, brokerTestProject, caller, issueWaitsInput{
				targets: []string{key}, provided: true, field: needsMember,
			})
		}},
	} {
		t.Run(site.name, func(t *testing.T) {
			// answer is what the site answers, in a transaction that it rolls back.
			answer := func(caller, key string) error {
				t.Helper()
				tx, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the transaction of %s: %v", site.name, err)
				}
				defer tx.Rollback(ctx)
				return site.read(tx, caller, key)
			}
			var refused, missing *apiError
			if err := answer(brokerTestProject, private); !errors.As(err, &refused) {
				t.Fatalf("%s of the private key %s answered %v, want the error of a key that no issue holds", site.name, private, err)
			}
			if err := answer(brokerTestProject, missingIssue); !errors.As(err, &missing) {
				t.Fatalf("%s of the missing key %s answered %v, want its 400 %s", site.name, missingIssue, err, site.code)
			}
			want := strings.ReplaceAll(missing.message, missingIssue, private)
			if refused.code.Status() != http.StatusBadRequest || refused.code.V1Name() != site.code ||
				refused.code != missing.code || refused.message != want {
				t.Errorf("%s answers %d %s %q for the private key and %d %s %q for a missing key, want one 400 %s",
					site.name, refused.code.Status(), refused.code.V1Name(), refused.message, missing.code.Status(), missing.code.V1Name(), missing.message, site.code)
			}
			if err := answer(privateTestProject, private); err != nil {
				t.Errorf("%s for a caller that names %s answered %v, want the key taken", site.name, privateTestProject, err)
			}
		})
	}
}

// TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne: refuseUncoveredCheck and
// refuseRetractionOfUncoveredCheck, the checks of a check's issue's project that readResultRequest
// and retractCheckResult make after their route's first check, each answer a check of a private
// project that the caller does not name as their route answers a target that does not exist, in
// status, code and message: 400 UNKNOWN_CHECK, a result's answer for a check that no Verification
// document above its issue holds, and 403 PROJECT_SCOPE, a retraction's answer for a result id
// that no result holds. Through HTTP, resolveCheck and withinProjectScope refuse such a check
// before either, so this test calls each one directly, in a transaction of the test database that
// it rolls back, and so holds the branch of each. With a caller that names the private project,
// each takes the check.
func TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "A private project's approved issue", map[string]any{"spec": "# Spec"})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", twoChecks)
	own := rig.issue(t, brokerTestProject, "Records on a private project's check", map[string]any{"parent": parent})
	rig.makePrivate(t)
	ctx := context.Background()
	for _, site := range []struct {
		name, code string
		status     int
		// check runs the site for a caller that names the project caller, on the check k1 of the
		// private issue parent.
		check func(tx pgx.Tx, caller string) error
		// missing is the status and the body that the route answers the scoped token for a target
		// that does not exist, as they read for the check k1.
		missing func(t *testing.T) (int, string)
	}{
		{
			name: "refuseUncoveredCheck", code: "UNKNOWN_CHECK", status: http.StatusBadRequest,
			check: func(tx pgx.Tx, caller string) error {
				return refuseUncoveredCheck(ctx, tx, caller, parent, "k1")
			},
			// A result on own against k9, which no Verification document above own holds.
			missing: func(t *testing.T) (int, string) {
				absent := rig.send(t, scopedToken, http.MethodPost, "/api/v1/issues/"+own+"/results", resultBody("k9", "pass", newHeadCommit, nil))
				return absent.Code, strings.ReplaceAll(absent.Body.String(), "k9", "k1")
			},
		},
		{
			name: "refuseRetractionOfUncoveredCheck", code: apicode.ProjectScope.V1Name(), status: http.StatusForbidden,
			check: func(tx pgx.Tx, caller string) error {
				return refuseRetractionOfUncoveredCheck(ctx, tx, caller, parent)
			},
			// A retraction of a result id that no result holds, whose answer names no result.
			missing: func(t *testing.T) (int, string) {
				absent := rig.send(t, scopedToken, http.MethodPost, "/api/v1/results/"+missingResult+"/retract",
					map[string]any{"reason": "The run was against the wrong commit."})
				return absent.Code, absent.Body.String()
			},
		},
	} {
		t.Run(site.name, func(t *testing.T) {
			// answer is what the site answers, in a transaction that it rolls back.
			answer := func(caller string) error {
				t.Helper()
				tx, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the transaction of %s: %v", site.name, err)
				}
				defer tx.Rollback(ctx)
				return site.check(tx, caller)
			}
			err := answer(brokerTestProject)
			if err == nil {
				t.Fatalf("%s took the private project's check k1, want the answer of a target that does not exist", site.name)
			}
			refused := httptest.NewRecorder()
			rig.served.writeHandlerError(refused, httptest.NewRequest(http.MethodGet, "/api/v1/issues", nil), err)
			if code, _ := refusalOf(t, refused); refused.Code != site.status || code != site.code {
				t.Fatalf("%s of the private project's check k1: status=%d body=%s, want %d %s",
					site.name, refused.Code, refused.Body.String(), site.status, site.code)
			}
			if status, body := site.missing(t); refused.Code != status || refused.Body.String() != body {
				t.Errorf("%s answers %d %s for the private project's check, and its route answers %d %s for a target that does not exist, want one answer",
					site.name, refused.Code, refused.Body.String(), status, body)
			}
			if err := answer(privateTestProject); err != nil {
				t.Errorf("%s for a caller that names %s answered %v, want the check taken", site.name, privateTestProject, err)
			}
		})
	}
}

// TestAResultOnAPrivateProjectsCheckAnswersAsAMissingCheckToAnotherProjectsToken: an issue of the
// token's own project stands under an issue of the private project, whose Verification document
// holds the check k1. The path names the issue of the token's own project, so each write passes
// withinProjectScope and reaches the results route's own check of the check's issue.
//
//   - resolveCheck and readResultRequest: a result recorded against k1, and its dry run, answer
//     400 UNKNOWN_CHECK, the answer for a check that no Verification document above the issue
//     holds.
//   - resolveCheck: a second issue of the token's own project under the private issue holds k1
//     in its own Verification document too. The token's result against k1 and its dry run are
//     taken on that issue's check, and name no issue of the private project. The token that
//     names the private project gets 409 CHECK_AMBIGUOUS, which names both issues.
//   - retractCheckResult: the retraction of a result recorded against k1 before the project was
//     made private answers 403 PROJECT_SCOPE, the answer for a result id that no result holds,
//     also for a body with a blank reason, and also under an Idempotency-Key: the project check
//     asks about the check's issue before the keyed layer, so neither answer echoes the key, a
//     second body under the key is refused as the first was, and a malformed key changes nothing.
//
// resolveCheck and the retraction's project check refuse k1 before the second checks of
// readResultRequest and retractCheckResult, so these cases hold the answer and that nothing is
// written, and TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne holds the branch of
// each second check. The same writes with the token that names the private project are taken.
func TestAResultOnAPrivateProjectsCheckAnswersAsAMissingCheckToAnotherProjectsToken(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "A private project's approved issue", map[string]any{"spec": "# Spec"})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", twoChecks)
	own := rig.issue(t, brokerTestProject, "Records on a private project's check", map[string]any{"parent": parent})
	recorded := rig.send(t, scopedToken, http.MethodPost, "/api/v1/issues/"+own+"/results", resultBody("k1", "pass", newHeadCommit, nil))
	requireTaken(t, "the result recorded before the project is private", recorded, http.StatusCreated)
	result := decodeBody[recordedResult](t, recorded).Result.ID
	ambiguous := rig.issue(t, brokerTestProject, "Holds a check of the private parent's id", map[string]any{"parent": parent})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+ambiguous, "verification.md", twoChecks)
	rig.makePrivate(t)

	for _, route := range []struct{ name, path string }{
		{"readResultRequest: a result", "/api/v1/issues/" + own + "/results"},
		{"readResultRequest: a result's dry run", "/api/v1/issues/" + own + "/results/dry-run"},
	} {
		t.Run(route.name+" on the private project's check", func(t *testing.T) {
			record := func(token, check string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return rig.send(t, token, http.MethodPost, route.path, resultBody(check, "pass", newHeadCommit, nil))
				}
			}
			rig.refusedAsMissing(t, []string{own, parent}, http.StatusBadRequest, "UNKNOWN_CHECK", "k1", "k9",
				record(scopedToken, "k1"), record(scopedToken, "k9"))
			want := http.StatusCreated
			if strings.HasSuffix(route.path, "/dry-run") {
				want = http.StatusOK
			}
			requireTaken(t, "the same write of the token that names the private project", record(namingToken, "k1")(), want)
		})
	}

	t.Run("resolveCheck: a check id that the private parent's Verification document holds too", func(t *testing.T) {
		record := func(token, path string) *httptest.ResponseRecorder {
			return rig.send(t, token, http.MethodPost, "/api/v1/issues/"+ambiguous+path, resultBody("k1", "pass", newHeadCommit, nil))
		}
		for _, route := range []struct {
			path string
			want int
		}{{"/results/dry-run", http.StatusOK}, {"/results", http.StatusCreated}} {
			taken := record(scopedToken, route.path)
			requireTaken(t, "the scoped token's write to "+route.path, taken, route.want)
			if strings.Contains(taken.Body.String(), parent) {
				t.Errorf("the scoped token's write to %s names the private issue %s: %s", route.path, parent, taken.Body.String())
			}
			if route.path == "/results" {
				if check := decodeBody[recordedResult](t, taken).Result.CheckIssueKey; check != ambiguous {
					t.Errorf("the scoped token's result is on the check of %s, want the check of %s", check, ambiguous)
				}
			}
		}
		for _, path := range []string{"/results/dry-run", "/results"} {
			refused := record(namingToken, path)
			if code, message := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "CHECK_AMBIGUOUS" ||
				!strings.Contains(message, parent) || !strings.Contains(message, ambiguous) {
				t.Errorf("the write to %s of the token that names the private project: status=%d body=%s, want 409 CHECK_AMBIGUOUS naming %s and %s",
					path, refused.Code, refused.Body.String(), parent, ambiguous)
			}
		}
	})

	t.Run("retractCheckResult: a retraction of a result on the private project's check", func(t *testing.T) {
		retract := func(token, id, reason string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/results/"+id+"/retract", map[string]any{"reason": reason})
			}
		}
		for _, reason := range []string{"The run was against the wrong commit.", " "} {
			rig.refusedAsMissing(t, []string{own, parent}, http.StatusForbidden, apicode.ProjectScope.V1Name(), result, missingResult,
				retract(scopedToken, result, reason), retract(scopedToken, missingResult, reason))
		}
		keyed := func(id, key, reason string) *httptest.ResponseRecorder {
			request := rig.caller.presenting(t, http.MethodPost, "/api/v1/results/"+id+"/retract", scopedToken, map[string]any{"reason": reason})
			request.Header.Set("Idempotency-Key", key)
			return rig.serve(request)
		}
		for _, key := range []string{uuid.NewString(), "not a key"} {
			for _, reason := range []string{"The run was against the wrong commit.", "Another reason under the same key."} {
				before := rig.written(t, own, parent)
				private, missing := keyed(result, key, reason), keyed(missingResult, key, reason)
				if after := rig.written(t, own, parent); after != before {
					t.Errorf("the keyed retractions under %q changed %s to %s, want nothing written", key, before, after)
				}
				want := strings.ReplaceAll(missing.Body.String(), missingResult, result)
				if private.Code != http.StatusForbidden || private.Code != missing.Code || private.Body.String() != want ||
					private.Header().Get("Idempotency-Key") != missing.Header().Get("Idempotency-Key") {
					t.Errorf("under the key %q the private check's retraction answers %d %s (key %q), and a missing result's %d %s (key %q), want one 403",
						key, private.Code, private.Body.String(), private.Header().Get("Idempotency-Key"),
						missing.Code, missing.Body.String(), missing.Header().Get("Idempotency-Key"))
				}
			}
		}
		requireTaken(t, "the retraction of the token that names the private project", retract(namingToken, result, "The run was against the wrong commit.")(), http.StatusCreated)
	})
}

// TestAStatusChangeLeavesOutAPrivateProjectsIssue: planStatusChangeUnderLocks leaves out of a
// status change of an issue of the token's own project each issue of a private project that the
// token does not name. The call does not move or unlink that issue, and its answer and its dry run
// name it as no step and hold its title nowhere. The rest of the cascade runs. Each case starts
// from issues of its own:
//
//   - include_parent over a private parent: the issue moves into work and its parent stays where
//     it is. The rule judges that pair, so the dry run, which answers as the rule does whatever
//     the setting, answers 409 PARENT_STATUS_CONFLICT, and its issues leave the parent out. The
//     issue's own parent field still holds the parent's key, as it did before the call. The parent
//     hears the issue's child.status event, as the parent of every child whose status moves does.
//   - include_children into work over a private child: the parent moves and the child stays in
//     triage.
//   - unlink_children over a private child: the parent moves and the child stays under it.
//
// The token that names the private project moves or unlinks that issue in the same call.
//
// Three rows check the events a permitted write appends on a parent the caller does not see.
// A token's status change of an issue under a private parent appends child.status on that parent.
// Reparenting such an issue out from under it appends child.removed on it. Both writes succeed,
// store the event as the owner with only what the write puts there, and neither answer nor publish
// it, and only the parent's viewers read it; a person at a browser who does not see a private
// issue cannot put an issue under it, and is answered as for a parent no issue holds.
func TestAStatusChangeLeavesOutAPrivateProjectsIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	type family struct{ own, private, privateTitle string }
	// above files a private parent and an issue of the token's own project under it.
	above := func(title string) family {
		privateTitle := title + ", the private parent"
		private := rig.issue(t, privateTestProject, privateTitle, nil)
		return family{own: rig.issue(t, brokerTestProject, title+", the issue", map[string]any{"parent": private}), private: private, privateTitle: privateTitle}
	}
	// below files a parent of the token's own project and a private child under it.
	below := func(title string) family {
		own := rig.issue(t, brokerTestProject, title+", the parent", nil)
		privateTitle := title + ", the private child"
		return family{own: own, private: rig.issue(t, privateTestProject, privateTitle, map[string]any{"parent": own}), privateTitle: privateTitle}
	}
	cases := []struct {
		name string
		body map[string]any
		// scoped and named are the token's family and the naming token's.
		scoped, named family
		// dryRun is the status of the scoped token's dry run.
		dryRun int
		// own and private are the status and the parent ("" for none) of the own issue and of the
		// private issue after the scoped token's call; moved is the private issue's after the
		// naming token's.
		own, private, moved [2]string
	}{
		{
			name: "include_parent over a private parent", body: map[string]any{"status": "in_progress", "include_parent": true},
			scoped: above("Started under a private parent"), named: above("Started by the naming token"),
			dryRun: http.StatusConflict,
		},
		{
			name: "include_children into work over a private child", body: map[string]any{"status": "todo", "include_children": true},
			scoped: below("Picked up over a private child"), named: below("Picked up by the naming token"),
			dryRun: http.StatusOK,
		},
		{
			name: "unlink_children over a private child", body: map[string]any{"status": "backlog", "unlink_children": true},
			scoped: below("Put back over a private child"), named: below("Put back by the naming token"),
			dryRun: http.StatusOK,
		},
	}
	// heard is an issue of the token's own project under a private parent, for the row of the
	// child.status event the parent hears; left is another, for the row of the child.removed event
	// its parent hears when the token moves it under home, an issue of the token's own project.
	heard := above("Started under a private parent that hears it")
	left := above("Moved out from under a private parent")
	home := rig.issue(t, brokerTestProject, "The new parent of an issue moved out from under a private parent", nil)
	// stray and strayToo are issues of the token's own project that a person who does not see the
	// private project puts under the private issue hidden and under a key no issue holds.
	stray := rig.issue(t, brokerTestProject, "Put under a private parent by a person who does not see it", nil)
	strayToo := rig.issue(t, brokerTestProject, "Put under a missing parent by the same person", nil)
	hidden := rig.issue(t, privateTestProject, "A private parent a person does not see", nil)
	// inherited is a parent of the token's own project with no priority of its own and a private
	// child under it with none either, so the child takes its priority from the parent: the row of
	// the issue.updated a priority move of the parent appends on the child.
	inherited := below("Prioritised over a private child")
	rig.makePrivate(t)
	cases[0].own, cases[0].private, cases[0].moved = [2]string{"in_progress", cases[0].scoped.private}, [2]string{model.IssueStatusTriage, ""}, [2]string{"in_progress", ""}
	cases[1].own, cases[1].private, cases[1].moved = [2]string{"todo", ""}, [2]string{model.IssueStatusTriage, cases[1].scoped.own}, [2]string{"todo", cases[1].named.own}
	cases[2].own, cases[2].private, cases[2].moved = [2]string{"backlog", ""}, [2]string{model.IssueStatusTriage, cases[2].scoped.own}, [2]string{model.IssueStatusTriage, ""}
	checker := ruleRig{database: rig.database}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			scoped := test.scoped
			path := "/api/v1/issues/" + scoped.own + "/status-change"
			// leftOut fails t unless response names the private issue as no entry of changed and
			// of issues, holds its title nowhere, and names its key nowhere but in the own issue's
			// parent field.
			leftOut := func(t *testing.T, what string, response *httptest.ResponseRecorder) {
				t.Helper()
				answer := decodeBody[struct {
					Issue struct {
						Parent *string `json:"parent"`
					} `json:"issue"`
					Changed []struct {
						Key    string  `json:"key"`
						Parent *string `json:"parent"`
					} `json:"changed"`
					Issues []struct {
						Key string `json:"key"`
					} `json:"issues"`
					Error string `json:"error"`
				}](t, response)
				body := response.Body.String()
				for _, entry := range answer.Changed {
					if entry.Key == scoped.private {
						t.Errorf("%s names %s in changed: %s", what, scoped.private, body)
					}
				}
				for _, issue := range answer.Issues {
					if issue.Key == scoped.private {
						t.Errorf("%s names %s in issues: %s", what, scoped.private, body)
					}
				}
				if strings.Contains(body, scoped.privateTitle) || strings.Contains(answer.Error, scoped.private) {
					t.Errorf("%s names %s or its title: %s", what, scoped.private, body)
				}
				if test.own[1] != scoped.private && strings.Contains(body, scoped.private) {
					t.Errorf("%s names %s: %s", what, scoped.private, body)
				}
			}
			before := rig.written(t, scoped.own, scoped.private)
			planned := rig.send(t, scopedToken, http.MethodPost, path, withMembers(test.body, map[string]any{"dry_run": true}))
			if planned.Code != test.dryRun {
				t.Fatalf("the dry run: status=%d body=%s, want %d", planned.Code, planned.Body.String(), test.dryRun)
			}
			leftOut(t, "the dry run", planned)
			if after := rig.written(t, scoped.own, scoped.private); after != before {
				t.Fatalf("the dry run changed %s to %s, want nothing written", before, after)
			}

			privateBefore := rig.written(t, scoped.private)
			moved := rig.send(t, scopedToken, http.MethodPost, path, test.body)
			requireTaken(t, "the status change", moved, http.StatusOK)
			leftOut(t, "the status change", moved)
			checker.requireIssue(t, scoped.own, test.own[0], test.own[1])
			checker.requireIssue(t, scoped.private, test.private[0], test.private[1])
			// The private issue's row, events, comments and asks stay as they were: the call wrote
			// no step of it. The issues count and the own issue's events moved with the call's own
			// writes. A private parent hears the child.status event of its own project's child,
			// which every status write of a child appends on its parent, so its status and parent
			// are what stays.
			if test.own[1] != scoped.private {
				if after := rig.written(t, scoped.private); privateRow(after) != privateRow(privateBefore) {
					t.Errorf("the status change changed %s to %s, want the private issue as it was", privateBefore, after)
				}
			}

			named := test.named
			requireTaken(t, "the status change of the token that names the private project",
				rig.send(t, namingToken, http.MethodPost, "/api/v1/issues/"+named.own+"/status-change", test.body), http.StatusOK)
			checker.requireIssue(t, named.private, test.moved[0], test.moved[1])
		})
	}
	// lastEvent is the id of the newest event of the log, read as the owner.
	lastEvent := func(t *testing.T) int64 {
		t.Helper()
		var id int64
		if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
			t.Fatalf("read the newest event: %v", err)
		}
		return id
	}
	// statusOf is the status of the issue key, read as the owner.
	statusOf := func(t *testing.T, key string) string {
		t.Helper()
		var status string
		if err := rig.database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, key).Scan(&status); err != nil {
			t.Fatalf("read the status of %s: %v", key, err)
		}
		return status
	}
	// parentHears holds the three conditions for the event eventType that write, the token's write
	// of child, appends on parent, a private issue the token does not see. (1) The one event the
	// write stores on parent, read as the owner, is eventType with exactly payload, and its actor
	// is the caller, the token's session, as the actor of the write's own event of child is; and no
	// event the request publishes is parent's. (2) The answer holds neither parent's title nor an
	// event of it, and names its key only in child's own parent field; the token's read of parent's
	// events answers what a missing issue's answers; and the token's read of the event log since
	// the write holds child's events and none of parent's. (3) The write succeeds, and the person,
	// who sees the private project, reads the event among parent's events.
	parentHears := func(t *testing.T, child, parent, parentTitle, eventType string, payload map[string]any, write func() *httptest.ResponseRecorder) {
		t.Helper()
		ctx := context.Background()
		before := lastEvent(t)
		published, unsubscribe := rig.deps.Events.Subscribe()
		defer unsubscribe()
		answer := write()
		requireTaken(t, "the token's write of "+child, answer, http.StatusOK)

		wanted, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encode the payload %v: %v", payload, err)
		}
		var stored, exact int
		var actor []byte
		if err := rig.database.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where p.type = $3 and p.payload = $4::jsonb and p.actor = (
				select c.actor from events c where c.issue_key = $5 and c.id > $2 order by c.id limit 1)),
				coalesce((select c.actor from events c where c.issue_key = $5 and c.id > $2 order by c.id limit 1), 'null')::text
			from events p where p.issue_key = $1 and p.id > $2
		`, parent, before, eventType, string(wanted), child).Scan(&stored, &exact, &actor); err != nil {
			t.Fatalf("read the events the write stored on %s: %v", parent, err)
		}
		if stored != 1 || exact != 1 {
			t.Errorf("the write stored %d events on %s, %d of them %s with exactly %s and the actor of its own event of %s, want one",
				stored, parent, exact, eventType, wanted, child)
		}
		var caller model.Actor
		if err := json.Unmarshal(actor, &caller); err != nil || caller.Kind != "session" || caller.ID != brokerTestSession {
			t.Errorf("the write's own event of %s carries the actor %s (%v), want the token's session %s", child, actor, err, brokerTestSession)
		}
		ownPublished := false
		for drained := false; !drained; {
			select {
			case event, open := <-published:
				if !open || event.Type == "" {
					drained = true
					continue
				}
				if event.IssueKey != nil && *event.IssueKey == parent {
					t.Errorf("the request published %s of %s, an issue the token does not see", event.Type, parent)
				}
				if event.IssueKey != nil && *event.IssueKey == child {
					ownPublished = true
				}
			default:
				drained = true
			}
		}
		if !ownPublished {
			t.Errorf("the request published no event of %s, so what it published proves nothing", child)
		}

		body := answer.Body.String()
		if strings.Contains(body, parentTitle) || strings.Contains(body, eventType) {
			t.Errorf("the answer names %s's title or its %s event: %s", parent, eventType, body)
		}
		named := len(regexp.MustCompile(regexp.QuoteMeta(parent)+`(?:[^0-9]|$)`).FindAllStringIndex(body, -1))
		if inParentField := strings.Count(body, `"parent":"`+parent+`"`); named != inParentField {
			t.Errorf("the answer names %s %d times, %d of them in %s's own parent field, want it nowhere else: %s", parent, named, inParentField, child, body)
		}
		answeredAsMissing(t, "the token's read of the private parent's events",
			rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent+"/events", nil),
			rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+missingIssue+"/events", nil), parent, missingIssue)
		log := rig.send(t, scopedToken, http.MethodGet, "/api/v1/events/log?after="+strconv.FormatInt(before, 10), nil)
		if log.Code != http.StatusOK {
			t.Fatalf("the token's read of the event log: status=%d body=%s", log.Code, log.Body.String())
		}
		if !strings.Contains(log.Body.String(), `"issue_key":"`+child+`"`) {
			t.Errorf("the token's event log since the write holds no event of %s, so it proves nothing: %s", child, cutBody(log.Body.String()))
		}
		if strings.Contains(log.Body.String(), `"issue_key":"`+parent+`"`) || strings.Contains(log.Body.String(), parentTitle) {
			t.Errorf("the token's event log holds an event of the private parent %s: %s", parent, cutBody(log.Body.String()))
		}

		parentEvents := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+parent+"/events", nil)
		if parentEvents.Code != http.StatusOK {
			t.Fatalf("the person's read of %s's events: status=%d body=%s", parent, parentEvents.Code, parentEvents.Body.String())
		}
		heardIt := false
		for _, event := range decodeBody[[]model.Event](t, parentEvents) {
			if eventPayload, ok := event.Payload.(map[string]any); ok && event.Type == eventType && eventPayload["child_key"] == child {
				heardIt = true
			}
		}
		if !heardIt {
			t.Errorf("the person reads no %s event of %s among the private parent %s's events: %s", eventType, child, parent, parentEvents.Body.String())
		}
	}
	t.Run("a_childs_status_change_under_a_hidden_parent_succeeds_and_only_the_parents_viewers_read_its_event", func(t *testing.T) {
		from := statusOf(t, heard.own)
		parentHears(t, heard.own, heard.private, heard.privateTitle, "child.status",
			map[string]any{"child_key": heard.own, "from": from, "to": "in_progress"}, func() *httptest.ResponseRecorder {
				return rig.send(t, scopedToken, http.MethodPost, "/api/v1/issues/"+heard.own+"/status-change", map[string]any{"status": "in_progress"})
			})
		checker.requireIssue(t, heard.own, "in_progress", heard.private)
	})
	t.Run("a_reparent_out_of_a_hidden_parent_succeeds_and_only_the_parents_viewers_read_child_removed", func(t *testing.T) {
		status := statusOf(t, left.own)
		parentHears(t, left.own, left.private, left.privateTitle, "child.removed",
			map[string]any{"child_key": left.own}, func() *httptest.ResponseRecorder {
				return rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+left.own, map[string]any{"parent": home})
			})
		checker.requireIssue(t, left.own, status, home)
	})
	t.Run("a_reparent_into_a_hidden_parent_answers_as_a_missing_parent", func(t *testing.T) {
		// bob, a person at a browser whom no access list names, does not see the private project:
		// his PATCH that puts stray under hidden is answered 400 PARENT_INPUT with the body his PATCH
		// that puts strayToo under a key no issue holds gets, and neither writes a row or an event.
		// The person, who sees hidden, puts stray under it.
		reparent := func(login, issue, parent string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.serve(withPerson(brokerRequest(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"parent": parent}, "", ""), login))
			}
		}
		rig.refusedAsMissing(t, []string{stray, strayToo, hidden}, http.StatusBadRequest, "PARENT_INPUT", hidden, missingIssue,
			reparent("bob", stray, hidden), reparent("bob", strayToo, missingIssue))
		moved := reparent(brokerTestPerson, stray, hidden)()
		requireTaken(t, "the PATCH of the person who sees the private parent", moved, http.StatusOK)
		if issue := decodeBody[model.Issue](t, moved); issue.Parent == nil || *issue.Parent != hidden {
			t.Fatalf("the person's PATCH left %s under %v, want it under %s", issue.Key, issue.Parent, hidden)
		}
	})
	// A token's write of its own issue's priority moves the priority of the private child under
	// it, which inherits that priority. The write succeeds; the child takes one issue.updated,
	// stored as the owner,
	// that names the resolved fields alone, with the child resolving to the parent's new priority
	// from the parent and the actor of the write's own event; the request publishes no event of the
	// child, its answer names the child nowhere, the token reads the child's events as a missing
	// issue's and finds none of them in the event log; and the person, who sees the private
	// project, reads the event among the child's events and the child at its new priority.
	t.Run("a_priority_move_over_a_hidden_descendant_succeeds_and_only_its_projects_viewers_read_its_event", func(t *testing.T) {
		ctx := context.Background()
		before := lastEvent(t)
		published, unsubscribe := rig.deps.Events.Subscribe()
		defer unsubscribe()
		answer := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+inherited.own, map[string]any{"priority": 2})
		requireTaken(t, "the token's priority move of "+inherited.own, answer, http.StatusOK)

		type storedEvent struct {
			ID      int64
			Type    string
			Payload resolvedEventPayload
			Actor   string
		}
		rows, err := rig.database.Pool.Query(ctx, `
			select id, type, payload, actor::text from events where issue_key = $1 and id > $2 order by id`, inherited.private, before)
		if err != nil {
			t.Fatalf("read the events the write stored on %s: %v", inherited.private, err)
		}
		stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedEvent, error) {
			var event storedEvent
			var payload []byte
			if err := row.Scan(&event.ID, &event.Type, &payload, &event.Actor); err != nil {
				return event, err
			}
			return event, json.Unmarshal(payload, &event.Payload)
		})
		if err != nil {
			t.Fatalf("read the events the write stored on %s: %v", inherited.private, err)
		}
		var ownActor string
		if err := rig.database.Pool.QueryRow(ctx, `select actor::text from events where issue_key = $1 and id > $2 order by id limit 1`,
			inherited.own, before).Scan(&ownActor); err != nil {
			t.Fatalf("read the actor of the write's own event of %s: %v", inherited.own, err)
		}
		if len(stored) != 1 {
			t.Fatalf("the write stored %d events on the private child %s, want one issue.updated: %+v", len(stored), inherited.private, stored)
		}
		event := stored[0]
		if event.Type != "issue.updated" || !namesOnlyResolvedFields(event.Payload.Changed) ||
			priorityName(event.Payload.ResolvedPriority) != "2" || deref(event.Payload.PriorityFrom) != inherited.own || event.Actor != ownActor {
			t.Errorf("the write stored on %s %s changing %v, resolved_priority %s from %q, actor %s; want issue.updated naming only the resolved fields, 2 from %s, with the actor %s of the write's own event",
				inherited.private, event.Type, event.Payload.Changed, priorityName(event.Payload.ResolvedPriority), deref(event.Payload.PriorityFrom), event.Actor, inherited.own, ownActor)
		}

		for drained := false; !drained; {
			select {
			case sent, open := <-published:
				if !open || sent.Type == "" {
					drained = true
					continue
				}
				if sent.IssueKey != nil && *sent.IssueKey == inherited.private {
					t.Errorf("the request published %s of %s, an issue the token does not see", sent.Type, inherited.private)
				}
			default:
				drained = true
			}
		}
		if body := answer.Body.String(); strings.Contains(body, inherited.private) || strings.Contains(body, inherited.privateTitle) {
			t.Errorf("the token's priority move names the private child %s or its title: %s", inherited.private, body)
		}
		answeredAsMissing(t, "the token's read of the private child's events",
			rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+inherited.private+"/events", nil),
			rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+missingIssue+"/events", nil), inherited.private, missingIssue)
		log := rig.send(t, scopedToken, http.MethodGet, "/api/v1/events/log?after="+strconv.FormatInt(before, 10), nil)
		if log.Code != http.StatusOK {
			t.Fatalf("the token's read of the event log: status=%d body=%s", log.Code, log.Body.String())
		}
		if !strings.Contains(log.Body.String(), `"issue_key":"`+inherited.own+`"`) {
			t.Errorf("the token's event log since the write holds no event of %s, so it proves nothing: %s", inherited.own, cutBody(log.Body.String()))
		}
		if strings.Contains(log.Body.String(), inherited.private) || strings.Contains(log.Body.String(), inherited.privateTitle) {
			t.Errorf("the token's event log names the private child %s: %s", inherited.private, cutBody(log.Body.String()))
		}

		childEvents := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+inherited.private+"/events", nil)
		if childEvents.Code != http.StatusOK {
			t.Fatalf("the person's read of %s's events: status=%d body=%s", inherited.private, childEvents.Code, childEvents.Body.String())
		}
		readIt := false
		for _, read := range decodeBody[[]model.Event](t, childEvents) {
			if read.Type == "issue.updated" && read.ID == event.ID {
				readIt = true
			}
		}
		if !readIt {
			t.Errorf("the person reads no issue.updated of the priority move (event %d) among the private child %s's events: %s", event.ID, inherited.private, childEvents.Body.String())
		}
		child := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+inherited.private, nil)
		if child.Code != http.StatusOK {
			t.Fatalf("the person's read of %s: status=%d body=%s", inherited.private, child.Code, child.Body.String())
		}
		if read := decodeBody[model.Issue](t, child); priorityName(read.ResolvedPriority) != "2" || deref(read.PriorityFrom) != inherited.own {
			t.Errorf("the person reads %s at resolved_priority %s from %q, want 2 from %s", inherited.private, priorityName(read.ResolvedPriority), deref(read.PriorityFrom), inherited.own)
		}
	})
}

// privateRow is the part of written's answer that holds the issues' rows and their events,
// comments and asks, which a status change of other issues leaves as they were.
func privateRow(written string) string {
	parts := strings.Split(written, "; ")
	kept := []string{parts[0]}
	for _, part := range parts[1:] {
		if strings.HasPrefix(part, "events ") || strings.HasPrefix(part, "comments ") || strings.HasPrefix(part, "asks ") {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "; ")
}

// TestAParentStatusConflictLeavesOutAPrivateProjectsIssue: with the parent status rule on, a
// parent of the token's own project has an open child in the private project. The rule judges
// every pair, the private child included, so each call below that would leave the parent out of
// line is refused and changes nothing, and its answer names the child nowhere:
//
//   - a status change to done with include_children, and its dry run: 409 PARENT_STATUS_CONFLICT
//     with no issue listed, since the call leaves the child out.
//   - a status change to done, and its dry run: 409 PARENT_STATUS_CONFLICT with no issue listed.
//   - a status change to backlog with include_children over a child in work, and its dry run: 409
//     PARENT_STATUS_CONFLICT with no issue listed, since the call leaves the child out.
//   - a PATCH of the status to done: 409 PARENT_STATUS_CONFLICT with no issue listed.
//
// With the token that names the private project, the status change to done and the PATCH list the
// child, and each status change with include_children moves the child and is taken. The
// rule refuses an acceptance write over such a child before its open-child check, so
// TestAnAcceptanceWriteLeavesOutAPrivateProjectsOpenChild holds its 409 FOREIGN_CHILD_OPEN with the
// rule off.
func TestAParentStatusConflictLeavesOutAPrivateProjectsIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{parentStatusRule: true})
	type family struct{ parent, child, title string }
	// family files a parent of the token's own project and an open private child under it. With
	// started, a person moves the child, and so the parent, into work.
	newFamily := func(title string, started bool) family {
		parent := rig.issue(t, brokerTestProject, title+", the parent", nil)
		childTitle := title + ", the private child"
		child := rig.issue(t, privateTestProject, childTitle, map[string]any{"parent": parent})
		if started {
			requireTaken(t, "move the private child into work", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+child+"/status-change", map[string]any{
				"status": "in_progress", "include_parent": true,
			}), http.StatusOK)
		}
		return family{parent: parent, child: child, title: childTitle}
	}
	closeWithChildren := newFamily("Closed with its children", false)
	closed := newFamily("Closed alone", false)
	putBack := newFamily("Put back with its children", true)
	patched := newFamily("Closed by a PATCH", false)
	rig.makePrivate(t)

	// conflict is the whole of a refusal as these cases read it.
	type conflict struct {
		Code   string `json:"code"`
		Error  string `json:"error"`
		Issues []struct {
			Key string `json:"key"`
		} `json:"issues"`
	}
	// refused fails t unless send answers status and code, changes neither issue of f, and lists
	// want as its issues; its answer names the child nowhere unless want lists it.
	refused := func(t *testing.T, what string, f family, status int, code string, want []string, send func() *httptest.ResponseRecorder) {
		t.Helper()
		before := rig.written(t, f.parent, f.child)
		response := send()
		if after := rig.written(t, f.parent, f.child); after != before {
			t.Errorf("%s changed %s to %s, want nothing written", what, before, after)
		}
		answer := decodeBody[conflict](t, response)
		if response.Code != status || answer.Code != code {
			t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
		}
		listed := []string{}
		for _, issue := range answer.Issues {
			listed = append(listed, issue.Key)
		}
		if code == "PARENT_STATUS_CONFLICT" && !slices.Equal(listed, want) {
			t.Errorf("%s lists %v, want %v: %s", what, listed, want, response.Body.String())
		}
		if len(want) == 0 && (strings.Contains(response.Body.String(), f.child) || strings.Contains(response.Body.String(), f.title)) {
			t.Errorf("%s names the private child %s: %s", what, f.child, response.Body.String())
		}
	}
	statusChange := func(token string, f family, body map[string]any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return rig.send(t, token, http.MethodPost, "/api/v1/issues/"+f.parent+"/status-change", body)
		}
	}
	dryRun := func(body map[string]any) map[string]any { return withMembers(body, map[string]any{"dry_run": true}) }

	t.Run("a status change to done with include_children", func(t *testing.T) {
		body := map[string]any{"status": "done", "include_children": true}
		refused(t, "the call", closeWithChildren, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(scopedToken, closeWithChildren, body))
		refused(t, "the dry run", closeWithChildren, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(scopedToken, closeWithChildren, dryRun(body)))
		requireTaken(t, "the call of the token that names the private project", statusChange(namingToken, closeWithChildren, body)(), http.StatusOK)
		ruleRig{database: rig.database}.requireIssue(t, closeWithChildren.child, "done", closeWithChildren.parent)
	})

	t.Run("a status change to done", func(t *testing.T) {
		body := map[string]any{"status": "done"}
		refused(t, "the call", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(scopedToken, closed, body))
		refused(t, "the dry run", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(scopedToken, closed, dryRun(body)))
		refused(t, "the call of the token that names the private project", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT",
			[]string{closed.child}, statusChange(namingToken, closed, body))
		refused(t, "the dry run of the token that names the private project", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT",
			[]string{closed.child}, statusChange(namingToken, closed, dryRun(body)))
	})

	t.Run("a status change to backlog with include_children over a child in work", func(t *testing.T) {
		body := map[string]any{"status": "backlog", "include_children": true}
		refused(t, "the call", putBack, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(scopedToken, putBack, body))
		refused(t, "the dry run", putBack, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(scopedToken, putBack, dryRun(body)))
		requireTaken(t, "the call of the token that names the private project", statusChange(namingToken, putBack, body)(), http.StatusOK)
		ruleRig{database: rig.database}.requireIssue(t, putBack.child, "backlog", putBack.parent)
	})

	t.Run("a PATCH of the status to done", func(t *testing.T) {
		patch := func(token string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPatch, "/api/v1/issues/"+patched.parent, map[string]any{"status": "done"})
			}
		}
		refused(t, "the PATCH", patched, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, patch(scopedToken))
		refused(t, "the PATCH of the token that names the private project", patched, http.StatusConflict, "PARENT_STATUS_CONFLICT",
			[]string{patched.child}, patch(namingToken))
	})
}

// TestAnAcceptanceWriteLeavesOutAPrivateProjectsOpenChild: an acceptance write, a PATCH of an
// issue's status to done that carries refuse_open_foreign_children, on an issue of the token's own
// project whose open child is in the private project, answers 409 FOREIGN_CHILD_OPEN with the
// child absent from issues and from the message, and changes nothing: the child is open, so the
// write is refused with no child listed. The token that names the private project, and a person,
// get the same 409 with the child listed. The parent status rule is off, since with it on R24
// refuses a close over an open child first
// (TestTheParentStatusRuleDecidesBeforeTheOpenForeignChildCheck).
func TestAnAcceptanceWriteLeavesOutAPrivateProjectsOpenChild(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	parent := rig.issue(t, brokerTestProject, "Accepted over a private child", nil)
	childTitle := "The open private child of an accepted issue"
	child := rig.issue(t, privateTestProject, childTitle, map[string]any{"parent": parent})
	rig.makePrivate(t)
	body := map[string]any{"status": "done", "refuse_open_foreign_children": true}
	listed := []string{child + " " + privateTestProject + " " + model.IssueStatusTriage}
	for _, write := range []struct {
		name string
		send func(t *testing.T) *httptest.ResponseRecorder
		want []string
	}{
		{"the token that names another project", func(t *testing.T) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+parent, body)
		}, []string{}},
		{"the token that names the private project", func(t *testing.T) *httptest.ResponseRecorder {
			return rig.send(t, namingToken, http.MethodPatch, "/api/v1/issues/"+parent, body)
		}, listed},
		{"a person", func(t *testing.T) *httptest.ResponseRecorder {
			return rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+parent, body)
		}, listed},
	} {
		t.Run(write.name, func(t *testing.T) {
			before := rig.written(t, parent, child)
			response := write.send(t)
			if after := rig.written(t, parent, child); after != before {
				t.Errorf("the refused write changed %s to %s, want nothing written", before, after)
			}
			if response.Code != http.StatusConflict {
				t.Fatalf("status=%d body=%s, want 409 FOREIGN_CHILD_OPEN", response.Code, response.Body.String())
			}
			refusal := decodeBody[foreignChildOpenAnswer](t, response)
			got := []string{}
			for _, issue := range refusal.Issues {
				got = append(got, issue.Key+" "+issue.Project+" "+issue.Status)
			}
			if refusal.Code != "FOREIGN_CHILD_OPEN" || !slices.Equal(got, write.want) {
				t.Errorf("the refusal lists %v, want FOREIGN_CHILD_OPEN listing %v: %s", got, write.want, response.Body.String())
			}
			names := strings.Contains(response.Body.String(), child) || strings.Contains(response.Body.String(), childTitle)
			if len(write.want) == 0 && names {
				t.Errorf("the refusal names the private child %s: %s", child, response.Body.String())
			}
			if len(write.want) > 0 && !strings.Contains(refusal.Error, child) {
				t.Errorf("the refusal's message %q does not name the child %s", refusal.Error, child)
			}
		})
	}
}
