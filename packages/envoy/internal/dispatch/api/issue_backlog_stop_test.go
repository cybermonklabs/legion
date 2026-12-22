package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// stopRig is a server with brokerTestProject and otherControllerProject, each with its own Legion
// daemon's broker token (daemon-<project>), and the tokens of the writers a stop is judged for.
type stopRig struct {
	*controllerAPIRig
	t *testing.T
}

func newStopRig(t *testing.T) stopRig {
	t.Helper()
	rig := stopRig{controllerAPIRig: newControllerAPIRig(t, testServerOptions{}), t: t}
	// A pod's broker session, an architect's among them: a named token of the project, no scope.
	rig.saySession("pod", brokerTestProject, "architect-session")
	// The project's controller session, and another project's.
	rig.saySession("controller", brokerTestProject, brokerTestSession)
	rig.saySession("other-controller", otherControllerProject, "other-controller-session")
	// A person signed in on the dispatch command of a dev box: the person scope, no project.
	rig.broker.Says("person-sign-in", personScopedTokenAnswer(rig.caller.jkt))
	return rig
}

// publishStopOnlyController publishes session as project's controller from its own daemon, with
// P0 not granted: the object form a daemon with controller_p0 off sends.
func (rig stopRig) publishStopOnlyController(project, session string) {
	rig.t.Helper()
	published := rig.send(rig.t, "daemon-"+project, http.MethodPut, controllerAPIPath(project), map[string]any{
		"session": map[string]any{"id": session, "p0_enabled": false}, "revision": 1,
	})
	requireTaken(rig.t, "publish the stop-only controller of "+project, published, http.StatusOK)
}

// stopWriter is one way a test sends a request: the token it presents, or a person's browser.
type stopWriter struct {
	name string
	send func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder
}

func (rig stopRig) token(name, token string) stopWriter {
	return stopWriter{name: name, send: func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.send(t, token, method, path, body)
	}}
}

func (rig stopRig) browser() stopWriter {
	return stopWriter{name: "a person's browser", send: rig.asPerson}
}

// personalToken is a person's own personal token holding the person scope, as the dispatch
// command sends it: the acting session in the body (personalTokenActorBody).
func (rig stopRig) personalToken(t *testing.T) stopWriter {
	token := personalTokenHolding(t, rig.database, model.ScopePerson)
	return stopWriter{name: "a personal token with the person scope", send: func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		if fields, ok := body.(map[string]any); ok {
			body = personalTokenActorBody(fields)
		}
		return rig.serve(brokerRequest(t, method, path, body, "Bearer "+token, ""))
	}}
}

// patch sends body as a PATCH of key.
func (w stopWriter) patch(t *testing.T, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return w.send(t, http.MethodPatch, "/api/v1/issues/"+key, body)
}

// stored is key's status, parent and labels as the database holds them.
func (rig stopRig) stored(key string) (string, *string, []string) {
	rig.t.Helper()
	var status string
	var parent *string
	var labels []string
	if err := rig.database.Pool.QueryRow(context.Background(), `select status, parent_key, labels from issues where key = $1`, key).
		Scan(&status, &parent, &labels); err != nil {
		rig.t.Fatalf("read %s: %v", key, err)
	}
	return status, parent, labels
}

// legionIssue files a todo issue of brokerTestProject carrying the legion label, under parent
// where it is not empty, as a person.
func (rig stopRig) legionIssue(title, parent string) string {
	rig.t.Helper()
	fields := map[string]any{"labels": []string{"legion"}}
	if parent != "" {
		fields["parent"] = parent
	}
	key := rig.issue(rig.t, brokerTestProject, title, fields).Key
	requireTaken(rig.t, "move "+key+" to todo", rig.asPerson(rig.t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "todo"}), http.StatusOK)
	return key
}

// requireStopRefused fails t unless answer is 403 LEGION_STOP_WRITER and key kept status and
// parent.
func (rig stopRig) requireStopRefused(t *testing.T, what string, answer *httptest.ResponseRecorder, key, status string, parent *string) {
	t.Helper()
	requireRefused(t, answer, http.StatusForbidden, apicode.LegionStopWriter.V1Name())
	if gotStatus, gotParent, _ := rig.stored(key); gotStatus != status || !stringPointersEqual(gotParent, parent) {
		t.Errorf("%s: %s is %s under %s after the refusal, want %s under %s", what, key, gotStatus, deref(gotParent), status, deref(parent))
	}
}

// TestOnlyAPersonOrTheControllerStopsAnIssue: a move to backlog and a removal of the legion label
// are taken from a person on every client and from the project's controller with P0 not granted,
// and refused 403 LEGION_STOP_WRITER to a pod's broker session, another project's controller and
// the project's own daemon writing a plain PATCH.
func TestOnlyAPersonOrTheControllerStopsAnIssue(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t)
	rig.publishStopOnlyController(brokerTestProject, brokerTestSession)
	rig.publishRevision(t, otherControllerProject, new("other-controller-session"), 1)
	// The binding grants no P0: the controller's own write of priority 0 is refused, so what it
	// is allowed below comes from its binding alone.
	explicit := rig.legionIssue("Priority probe", "")
	requireP0Refusal(t, rig.token("controller", "controller").patch(t, explicit, map[string]any{"priority": 0}))

	allowed := []stopWriter{rig.browser(), rig.personalToken(t), rig.token("a person's sign-in on the dispatch command", "person-sign-in"),
		rig.token("the project's controller, P0 not granted", "controller")}
	for _, writer := range allowed {
		t.Run("allowed/"+writer.name, func(t *testing.T) {
			moved := rig.legionIssue("Moved to backlog by "+writer.name, "")
			requireTaken(t, "backlog by "+writer.name, writer.patch(t, moved, map[string]any{"status": "backlog"}), http.StatusOK)
			if status, _, _ := rig.stored(moved); status != "backlog" {
				t.Errorf("%s moved %s to %s, want backlog", writer.name, moved, status)
			}
			unlabelled := rig.legionIssue("Label removed by "+writer.name, "")
			requireTaken(t, "label removal by "+writer.name, writer.patch(t, unlabelled, map[string]any{"labels": []string{}}), http.StatusOK)
			if status, _, labels := rig.stored(unlabelled); status != "backlog" || len(labels) != 0 {
				t.Errorf("%s's label removal left %s %s with labels %q, want backlog with none", writer.name, unlabelled, status, labels)
			}
		})
	}
	refused := []stopWriter{rig.token("a pod's broker session", "pod"), rig.token("another project's controller", "other-controller"),
		rig.token("the project's daemon, unmarked", "daemon-"+brokerTestProject)}
	for _, writer := range refused {
		t.Run("refused/"+writer.name, func(t *testing.T) {
			kept := rig.legionIssue("Kept running against "+writer.name, "")
			rig.requireStopRefused(t, "backlog by "+writer.name, writer.patch(t, kept, map[string]any{"status": "backlog"}), kept, "todo", nil)
			rig.requireStopRefused(t, "label removal by "+writer.name, writer.patch(t, kept, map[string]any{"labels": []string{}}), kept, "todo", nil)
			if _, _, labels := rig.stored(kept); !slices.Equal(labels, []string{"legion"}) {
				t.Errorf("the refused label removal left %s with labels %q, want [legion]", kept, labels)
			}
		})
	}
}

// TestTheDaemonsMarkedWriteAloneCarriesAnOwnerStopToBacklog: the project's own daemon moves an issue
// to backlog only through the marked status write under its broker token, the way it carries an
// earlier release's owner stop once; its plain PATCH is refused (TestOnlyAPersonOrTheControllerStopsAnIssue),
// and another project's daemon's marked write is refused too.
func TestTheDaemonsMarkedWriteAloneCarriesAnOwnerStopToBacklog(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t)
	marked := func(token, key string) *httptest.ResponseRecorder {
		return rig.send(t, token, http.MethodPost, "/api/v2/issues/"+key+"/status-writes", map[string]any{
			"status": "backlog", "expected_sequence": issueLastSeq(t, rig.database, key), "write_id": uuid.NewString(),
		})
	}
	foreign := rig.legionIssue("Another daemon's conversion", "")
	rig.requireStopRefused(t, "another project's daemon's marked write", marked("daemon-"+otherControllerProject, foreign), foreign, "todo", nil)
	converted := rig.legionIssue("Old owner stop", "")
	requireTaken(t, "the own daemon's marked conversion", marked("daemon-"+brokerTestProject, converted), http.StatusOK)
	if status, _, _ := rig.stored(converted); status != "backlog" {
		t.Errorf("the marked conversion left %s %s, want backlog", converted, status)
	}
}

// TestAReparentAcrossBacklogNeedsAPersonOrTheController: a reparent that puts running work under an
// issue in backlog stops it, and one that takes it from under a person's backlog starts it, so
// both are refused to a pod's session (an architect's) and taken from a person.
func TestAReparentAcrossBacklogNeedsAPersonOrTheController(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t)
	architect, person := rig.token("an architect's session", "pod"), rig.browser()
	paused := rig.legionIssue("Paused by a person", "")
	requireTaken(t, "pause", person.patch(t, paused, map[string]any{"status": "backlog"}), http.StatusOK)

	running := rig.legionIssue("Running child", "")
	rig.requireStopRefused(t, "architect reparent under backlog", architect.patch(t, running, map[string]any{"parent": paused}), running, "todo", nil)
	held := rig.legionIssue("Held under the pause", paused)
	rig.requireStopRefused(t, "architect detach from backlog", architect.patch(t, held, map[string]any{"parent": nil}), held, "todo", &paused)

	requireTaken(t, "person reparent under backlog", person.patch(t, running, map[string]any{"parent": paused}), http.StatusOK)
	requireTaken(t, "person detach from backlog", person.patch(t, held, map[string]any{"parent": nil}), http.StatusOK)
	if _, parent, _ := rig.stored(running); !stringPointersEqual(parent, &paused) {
		t.Errorf("%s is under %s, want under %s", running, deref(parent), paused)
	}
	if _, parent, _ := rig.stored(held); parent != nil {
		t.Errorf("%s is under %s, want a root", held, *parent)
	}
	// A reparent between two parents that are not in backlog stops nothing, so any writer makes it.
	free, loose := rig.legionIssue("Free parent", ""), rig.legionIssue("Loose child", "")
	requireTaken(t, "architect reparent outside backlog", architect.patch(t, loose, map[string]any{"parent": free}), http.StatusOK)
}

// TestACreateUnderBacklogNeedsAPersonOrTheController: a create carries no status, so it cannot file
// an issue in backlog: a pod's create that names one files it in triage. A create under an issue
// in backlog is refused to that session and taken from a person.
func TestACreateUnderBacklogNeedsAPersonOrTheController(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t)
	pod := rig.token("a pod's session", "pod")
	filed := pod.send(t, http.MethodPost, "/api/v1/issues", controllerIssueBody(brokerTestProject, "Filed asking for backlog", map[string]any{"status": "backlog"}))
	requireTaken(t, "a pod's create naming a status", filed, http.StatusCreated)
	if status, _, _ := rig.stored(decodeBody[model.Issue](t, filed).Key); status != model.IssueStatusTriage {
		t.Errorf("a pod's create naming backlog filed the issue in %s, want triage", status)
	}
	paused := rig.legionIssue("Paused parent", "")
	requireTaken(t, "pause", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+paused, map[string]any{"status": "backlog"}), http.StatusOK)
	under := controllerIssueBody(brokerTestProject, "Filed under the pause", map[string]any{"parent": paused})
	requireRefused(t, pod.send(t, http.MethodPost, "/api/v1/issues", under), http.StatusForbidden, apicode.LegionStopWriter.V1Name())
	requireNoIssueTitled(t, rig.brokerTokenRig, "Filed under the pause")
	requireTaken(t, "a person's create under the pause", rig.asPerson(t, http.MethodPost, "/api/v1/issues", under), http.StatusCreated)
}

// TestALabelRemovalMovesTheIssueToBacklogAndNoOtherStatus: the removal of the legion label moves an
// open issue to backlog from any status, icebox included, so the issues under it stand stopped;
// beside another status in the same write it is refused 400 INVALID_STATUS and writes nothing.
func TestALabelRemovalMovesTheIssueToBacklogAndNoOtherStatus(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t)
	person := rig.browser()
	issue := rig.legionIssue("Label removed beside a status", "")
	requireRefused(t, person.patch(t, issue, map[string]any{"labels": []string{}, "status": "todo"}), http.StatusBadRequest, apicode.InvalidStatus.V1Name())
	if status, _, labels := rig.stored(issue); status != "todo" || !slices.Equal(labels, []string{"legion"}) {
		t.Errorf("the refused write left %s %s with labels %q, want todo with [legion]", issue, status, labels)
	}
	requireTaken(t, "label removal beside backlog", person.patch(t, issue, map[string]any{"labels": []string{}, "status": "backlog"}), http.StatusOK)

	iced := rig.legionIssue("Iceboxed parent", "")
	child := rig.legionIssue("Child of the iceboxed parent", iced)
	requireTaken(t, "icebox", person.patch(t, iced, map[string]any{"status": "icebox"}), http.StatusOK)
	requireTaken(t, "label removal of the icebox issue", person.patch(t, iced, map[string]any{"labels": []string{}}), http.StatusOK)
	if status, _, _ := rig.stored(iced); status != "backlog" {
		t.Errorf("the label removal left %s %s, want backlog", iced, status)
	}
	if read := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+child, nil)); read.AncestorInBacklog == nil || !*read.AncestorInBacklog {
		t.Errorf("%s reads ancestor_in_backlog %v after its parent's label removal, want true", child, read.AncestorInBacklog)
	}
}

// stopEvent is the newest issue.updated event of key, as the event broker classifies it.
func (rig stopRig) newestEvent(key string) (model.Event, map[string]any) {
	rig.t.Helper()
	var event model.Event
	var payload map[string]any
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select type, issue_key, artifact_id, actor, payload, notify from events
		where issue_key = $1 and type = 'issue.updated' order by id desc limit 1
	`, key).Scan(&event.Type, &event.IssueKey, &event.ArtifactID, &event.Actor, &payload, &event.Notify); err != nil {
		rig.t.Fatalf("read the newest issue.updated of %s: %v", key, err)
	}
	event.Payload = payload
	return event, payload
}

// eventCount is how many events key holds.
func (rig stopRig) eventCount(key string) int64 {
	rig.t.Helper()
	return countRows(rig.t, rig.database, `select count(*) from events where issue_key = $1`, key)
}

// TestAStopTellsEachIssueItStopsAndNoOther: a move to backlog appends one quiet issue.updated
// naming ancestor_in_backlog alone on each issue in the workflow under the moved one whose stop it
// moves, an issue under an iceboxed one included, with its whole chain of ancestors; and none on
// an issue in backlog or icebox, which wants no agent whatever stands above it, nor on an issue
// under one in backlog, which that one already stops. The return to todo appends the same, with
// the bit false.
func TestAStopTellsEachIssueItStopsAndNoOther(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t)
	person := rig.browser()
	root := rig.legionIssue("Root", "")
	child := rig.legionIssue("Child", root)
	inner := rig.legionIssue("Child paused already", child)
	requireTaken(t, "pause the inner child", person.patch(t, inner, map[string]any{"status": "backlog"}), http.StatusOK)
	below := rig.legionIssue("Under the inner pause", inner)
	iced := rig.legionIssue("Child in icebox", root)
	underIce := rig.legionIssue("Under the icebox", iced)
	requireTaken(t, "icebox the child", person.patch(t, iced, map[string]any{"status": "icebox"}), http.StatusOK)
	untold := map[string]int64{inner: rig.eventCount(inner), below: rig.eventCount(below), iced: rig.eventCount(iced)}

	for _, step := range []struct {
		status string
		bit    bool
	}{{"backlog", true}, {"todo", false}} {
		requireTaken(t, "move the root to "+step.status, person.patch(t, root, map[string]any{"status": step.status}), http.StatusOK)
		for key, ancestors := range map[string][]any{child: {root}, underIce: {iced, root}} {
			event, payload := rig.newestEvent(key)
			changed, _ := payload["changed"].([]any)
			if len(changed) != 1 || changed[0] != "ancestor_in_backlog" || payload["ancestor_in_backlog"] != step.bit {
				t.Errorf("after the root's %s, %s's newest event changed %v with ancestor_in_backlog %v, want [ancestor_in_backlog] and %t",
					step.status, key, changed, payload["ancestor_in_backlog"], step.bit)
			}
			if got, _ := payload["ancestors"].([]any); !slices.Equal(got, ancestors) {
				t.Errorf("after the root's %s, %s's event names the ancestors %v, want %v", step.status, key, got, ancestors)
			}
			if !events.Quiet(event) || event.Notify {
				t.Errorf("after the root's %s, %s's ancestor_in_backlog event is quiet=%t notify=%t, want quiet and no notice", step.status, key, events.Quiet(event), event.Notify)
			}
		}
		for key, want := range untold {
			if got := rig.eventCount(key); got != want {
				t.Errorf("after the root's %s, %s holds %d events, want %d: the stop moved no agent of it", step.status, key, got, want)
			}
		}
	}
}

// TestTheListingAnswersTheBacklogBitOnlyWhenAsked: ?ancestor_in_backlog=true answers the bit on each
// row, read in the listing's own statement, and a listing without it leaves the member out.
func TestTheListingAnswersTheBacklogBitOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t)
	root := rig.legionIssue("Listed root", "")
	child := rig.legionIssue("Listed child", root)
	requireTaken(t, "pause the root", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "backlog"}), http.StatusOK)
	list := func(query string) map[string]map[string]any {
		t.Helper()
		answer := rig.asPerson(t, http.MethodGet, "/api/v1/issues?project="+brokerTestProject+query, nil)
		requireTaken(t, "list"+query, answer, http.StatusOK)
		var rows []map[string]any
		if err := json.Unmarshal(answer.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode the listing%s: %v: %s", query, err, answer.Body.String())
		}
		byKey := map[string]map[string]any{}
		for _, row := range rows {
			byKey[row["key"].(string)] = row
		}
		return byKey
	}
	asked := list("&ancestor_in_backlog=true")
	if asked[child]["ancestor_in_backlog"] != true || asked[root]["ancestor_in_backlog"] != false {
		t.Errorf("the listing asked for the bit answers %v for %s and %v for %s, want true and false",
			asked[child]["ancestor_in_backlog"], child, asked[root]["ancestor_in_backlog"], root)
	}
	for key, row := range list("") {
		if value, present := row["ancestor_in_backlog"]; present {
			t.Errorf("the listing not asked for the bit answers %v for %s, want the member left out", value, key)
		}
	}
}

// TestABacklogBoundaryWriteTakesTheDependencyLock: a status write into backlog or out of it, and a
// removal of the legion label, wait for the deployment dependency lock, so what they stop is read
// with no parent or backlog status moving; a plain status write and a label write that keeps the
// label answer while the lock is held.
func TestABacklogBoundaryWriteTakesTheDependencyLock(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createTestProject(t, handler, "CORE")
	file := func(title, status string, labels []string) string {
		t.Helper()
		created := createIssueUnder(t, handler, "CORE", title, "", map[string]any{"labels": labels})
		requireTaken(t, "file "+title, created, http.StatusCreated)
		key := decodeBody[model.Issue](t, created).Key
		setIssueStatus(t, handler, key, status)
		return key
	}
	entering := file("Enters backlog", "todo", nil)
	leaving := file("Leaves backlog", "backlog", nil)
	unlabelled := file("Loses its label", "todo", []string{"legion"})
	plain := file("Plain status write", "todo", []string{"legion"})

	gate, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := lockDeploymentIssueDependencies(context.Background(), gate); err != nil {
		t.Fatal(err)
	}
	for _, write := range []struct {
		key  string
		body map[string]any
	}{{plain, map[string]any{"status": "in_progress"}}, {plain, map[string]any{"labels": []string{"legion", "other"}}}} {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+write.key, write.body, "alice")
		}()
		if response := awaitResponse(t, answered); response.Code != http.StatusOK {
			t.Fatalf("%v while the dependency lock is held: status=%d body=%s, want 200", write.body, response.Code, response.Body.String())
		}
	}
	waiting := make(chan *httptest.ResponseRecorder, 3)
	for _, write := range []struct {
		key  string
		body map[string]any
	}{{entering, map[string]any{"status": "backlog"}}, {leaving, map[string]any{"status": "todo"}}, {unlabelled, map[string]any{"labels": []string{}}}} {
		request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+write.key, write.body, "alice")
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			waiting <- response
		}()
	}
	waitForDatabaseLocks(t, gate, 3)
	select {
	case response := <-waiting:
		t.Fatalf("a backlog boundary write was answered while the dependency lock was held: status=%d body=%s", response.Code, response.Body.String())
	default:
	}
	if err := gate.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if response := awaitResponse(t, waiting); response.Code != http.StatusOK {
			t.Errorf("a backlog boundary write after the lock's release: status=%d body=%s", response.Code, response.Body.String())
		}
	}
}

// TestAStatusWriteThatFindsItsIssueMovedIntoBacklogRunsAgain: a plain status write reads, with no
// lock, that its issue is not in backlog, so it takes no dependency lock; when the issue is in
// backlog by the time the write holds its owner lock, the write starts over across the backlog
// boundary, and its move out of backlog starts the issue under it again.
func TestAStatusWriteThatFindsItsIssueMovedIntoBacklogRunsAgain(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createTestProject(t, handler, "CORE")
	parentAnswer := createIssueUnder(t, handler, "CORE", "Moved under the write", "", nil)
	requireTaken(t, "file the parent", parentAnswer, http.StatusCreated)
	parent := decodeBody[model.Issue](t, parentAnswer).Key
	setIssueStatus(t, handler, parent, "todo")
	childAnswer := createIssueUnder(t, handler, "CORE", "Under the parent", parent, nil)
	requireTaken(t, "file the child", childAnswer, http.StatusCreated)
	child := decodeBody[model.Issue](t, childAnswer).Key
	// The child is in the workflow, so the parent's stop and return move its agents.
	setIssueStatus(t, handler, child, "todo")

	ctx := context.Background()
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if _, err := lockIssueOwners(ctx, gate, parent); err != nil {
		t.Fatal(err)
	}
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"status": "in_progress"}, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	waitForDatabaseLocks(t, gate, 1)
	// A move to backlog that committed after the write's first read: the child now stands stopped.
	if _, err := gate.Exec(ctx, `update issues set status = 'backlog' where key = $1`, parent); err != nil {
		t.Fatal(err)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "the plain status write", awaitResponse(t, answered), http.StatusOK)
	var changed []string
	var bit *bool
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(array(select jsonb_array_elements_text(payload -> 'changed')), '{}'), (payload ->> 'ancestor_in_backlog')::boolean
		from events where issue_key = $1 and type = 'issue.updated' order by id desc limit 1
	`, child).Scan(&changed, &bit); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	if !slices.Equal(changed, []string{"ancestor_in_backlog"}) || bit == nil || *bit {
		t.Errorf("%s's newest issue.updated changed %q with ancestor_in_backlog %v, want [ancestor_in_backlog] and false: the write out of backlog did not start it again",
			child, changed, bit)
	}
}

// TestTheParentStatusRepairUnlinksFromUnderABacklog: Dispatch's own repair of the parent status rule
// unlinks an open issue from its done parent also where an issue above that parent stands in
// backlog: it is no writer an R36 stop is held against, and a refusal would fail the boot.
func TestTheParentStatusRepairUnlinksFromUnderABacklog(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, false)
	batch := `
		insert into issues (key, project_key, number, title, status, parent_key, labels, created_by, rank, closed_at) values
			('ACME-1', 'ACME', 1, 'Paused', 'backlog', null, '{}', '{"kind":"user","id":"alice"}', 'U000001', null),
			('ACME-2', 'ACME', 2, 'Done under the pause', 'done', 'ACME-1', '{}', '{"kind":"user","id":"alice"}', 'U000002', now()),
			('ACME-3', 'ACME', 3, 'Open under the done one', 'in_progress', 'ACME-2', '{}', '{"kind":"user","id":"alice"}', 'U000003', null);
		update projects set next_number = 4 where key = 'ACME'`
	if _, err := rig.database.Pool.Exec(context.Background(), batch); err != nil {
		t.Fatalf("load the broken chain: %v", err)
	}
	if _, err := RunParentStatusFixAtBoot(t.Context(), rig.deps, storetest.Leases(t, rig.database.Pool), true); err != nil {
		t.Fatalf("the repair under a backlog answered %v, want it to unlink ACME-3", err)
	}
	if _, parent := rig.issue(t, "ACME-3"); parent != nil {
		t.Errorf("ACME-3 is under %s after the repair, want a root", *parent)
	}
}
