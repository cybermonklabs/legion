package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type feedMutationFixture struct {
	MountedRoute
	write func(*testing.T, *controllerAPIRig, MountedRoute)
}

func feedMutationFixtures() []feedMutationFixture {
	var fixtures []feedMutationFixture
	add := func(method, pattern string, write func(*testing.T, *controllerAPIRig, MountedRoute)) {
		fixtures = append(fixtures, feedMutationFixture{MountedRoute{Method: method, Pattern: pattern}, write})
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		add(http.MethodPost, prefix+"/issues", exerciseFeedIssueCreate)
		add(http.MethodPatch, prefix+"/issues/{key}", exerciseFeedIssuePatch)
		add(http.MethodPost, prefix+"/issues/{key}/status-writes", exerciseFeedMarkedClose)
		add(http.MethodPost, prefix+"/priorities", exerciseQuietPriorityCreate)
		add(http.MethodPatch, prefix+"/priorities/{id}", exerciseFeedPriorityPatch)
		add(http.MethodDelete, prefix+"/priorities/{id}", exerciseFeedPriorityDelete)
	}
	add(http.MethodPost, "/api/v1/issues/{key}/status-change", exerciseFeedStatusChange)
	add(http.MethodPost, "/api/v2/issues/{key}/close", exerciseFeedIssueClose)
	add(http.MethodPost, "/api/v2/projects/{key}/legion-outages", exerciseFeedOutage)
	add(http.MethodPut, "/api/v2/going-runs/{id}/reversal", exerciseFeedGoingReversal)
	return fixtures
}

func feedMutationInventory(routes []apiRoute) []string {
	var found []string
	for _, route := range routes {
		switch route.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			continue
		}
		shape := route.shape()
		switch shape.Request.(type) {
		case createIssueInput, updateIssueInput, patchIssueV2Input, statusChangeInput, issueStatusWriteInput,
			issueCloseInput, legionOutageInput, createPriorityInput, patchPriorityInput:
		case actorInput:
			if route.Method != http.MethodDelete || (route.Resource != "priorities" && route.Successor.Pattern != "/priorities/{id}") {
				continue
			}
		case nil:
			if _, reversal := shape.Response.(goingplan.Undo); !reversal {
				continue
			}
		default:
			continue
		}
		found = append(found, route.Method+" "+route.Pattern)
	}
	slices.Sort(found)
	return found
}

func TestControllerFeedMutationRouteCensus(t *testing.T) {
	t.Parallel()
	routes := (&server{}).routes()
	var fixtures []string
	for _, fixture := range feedMutationFixtures() {
		fixtures = append(fixtures, fixture.Method+" "+fixture.Pattern)
	}
	slices.Sort(fixtures)

	inventory := feedMutationInventory(routes)
	if len(inventory) < 3 {
		t.Fatalf("route census UNKNOWN: recognized only %d mounted routes: %v", len(inventory), inventory)
	}
	uncovered := func(list []string) []string {
		return slices.DeleteFunc(slices.Clone(list), func(route string) bool { return slices.Contains(fixtures, route) })
	}

	const marked = "/api/v2/issues/{key}/status-writes"
	index := slices.IndexFunc(routes, func(route apiRoute) bool {
		return route.Method == http.MethodPost && route.Pattern == marked
	})
	if index < 0 {
		t.Fatalf("route census UNKNOWN: the control could not find POST %s in the mounted registry", marked)
	}
	alias := routes[index]
	alias.Pattern += "-alias"
	withAlias := feedMutationInventory(append(slices.Clone(routes), alias))
	want := append(uncovered(inventory), "POST "+alias.Pattern)
	slices.Sort(want)
	if got := uncovered(withAlias); !slices.Equal(got, want) {
		t.Fatalf("census control missed an uncovered matching route: got %v, want %v", got, want)
	}
	t.Logf("census control detected uncovered POST %s", alias.Pattern)

	if !slices.Equal(inventory, fixtures) {
		t.Fatalf("mounted feed-related routes %v; HTTP fixtures %v; uncovered routes %v", inventory, fixtures, uncovered(inventory))
	}
	t.Logf("recognized %d mounted routes with HTTP fixtures: %v", len(inventory), inventory)
}

func TestControllerFeedMutationRoutes(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	for _, fixture := range feedMutationFixtures() {
		t.Run(fixture.Method+" "+fixture.Pattern, func(t *testing.T) {
			fixture.write(t, rig, fixture.MountedRoute)
		})
	}
}

func feedMutationPath(route MountedRoute, value string) string {
	return strings.NewReplacer("{key}", value, "{id}", value).Replace(route.Pattern)
}

func sendFeedMutation(t *testing.T, rig *controllerAPIRig, route MountedRoute, value string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.asPerson(t, route.Method, feedMutationPath(route, value), body)
}

func feedMutationVersion(route MountedRoute) string {
	version, _, _ := strings.Cut(strings.TrimPrefix(route.Pattern, "/api/"), "/")
	return version
}

func feedClosed(issue model.Issue, before string) model.ControllerFeedChange {
	return model.ControllerFeedChange{Kind: "closed", Issue: issue.Key, Title: issue.Title, Before: &before, After: new("done")}
}

func exerciseFeedIssueCreate(t *testing.T, rig *controllerAPIRig, route MountedRoute) {
	priority := "create-membership-" + feedMutationVersion(route)
	feedPriority(t, rig, priority, "The new issue serves this priority")
	parent := rig.issue(t, otherControllerProject, "Parent of the new issue", map[string]any{"advances": []string{priority}})
	for _, fields := range []map[string]any{{"parent": parent.Key}, {"external": "example/widgets-" + feedMutationVersion(route) + "#147"}} {
		const title = "Issue filed through the selected route"
		from := lastEventID(t, rig.database)
		body := controllerIssueBody(brokerTestProject, title, fields)
		created := createdIssue(t, "create the issue", sendFeedMutation(t, rig, route, "", body))
		changes := []model.ControllerFeedChange{{Kind: "created", Issue: created.Key, Title: title, After: new("triage")}}
		if fields["parent"] != nil {
			changes = append(changes, feedMembership(created, priority, true))
		} else {
			replay := sendFeedMutation(t, rig, route, "", body)
			requireTaken(t, "import the same GitHub issue again", replay, http.StatusOK)
			if again := decodeBody[model.Issue](t, replay); again.Key != created.Key {
				t.Fatalf("the repeated import returned %s, want %s", again.Key, created.Key)
			}
		}
		requireFeedChanges(t, rig.database, from, "issue.created", map[string][]model.ControllerFeedChange{brokerTestProject: changes})
	}
}

func exerciseFeedIssuePatch(t *testing.T, rig *controllerAPIRig, route MountedRoute) {
	const project = brokerTestProject
	version := feedMutationVersion(route)
	priority, added := "patch-membership-"+version, "explicit-membership-"+version
	feedPriority(t, rig, priority, "Priority inherited from a parent")
	feedPriority(t, rig, added, "Priority explicitly served by the child")
	parent := rig.issue(t, project, "Priority inherited here", map[string]any{"priority": 3, "advances": []string{priority}})
	child := rig.issue(t, project, "Issue changed through the selected PATCH", nil)
	from := lastEventID(t, rig.database)
	requireTaken(t, "gain the parent's level and membership", sendFeedMutation(t, rig, route, child.Key, map[string]any{"parent": parent.Key}), http.StatusOK)
	requireFeedChanges(t, rig.database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		project: {feedLevel(child, "resolved_priority", nil, new("3")), feedMembership(child, priority, true)},
	})
	from = lastEventID(t, rig.database)
	requireTaken(t, "add explicit priority membership", sendFeedMutation(t, rig, route, child.Key, map[string]any{"advances": []string{added}}), http.StatusOK)
	requireFeedChanges(t, rig.database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		project: {feedMembership(child, added, true)},
	})
	from = lastEventID(t, rig.database)
	requireTaken(t, "give the issue its own priority level", sendFeedMutation(t, rig, route, child.Key, map[string]any{"priority": 2}), http.StatusOK)
	requireFeedChanges(t, rig.database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		project: {feedLevel(child, "priority", nil, new("2")), feedLevel(child, "resolved_priority", new("3"), new("2"))},
	})
	from = lastEventID(t, rig.database)
	requireTaken(t, "close the issue", sendFeedMutation(t, rig, route, child.Key, map[string]any{"status": "done"}), http.StatusOK)
	requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{project: {feedClosed(child, "triage")}})

	t.Run("fold", func(t *testing.T) {
		f := newFoldRig(t)
		f.rig.served.deps.ControllerFeedWrites = true
		issue := newestEventPayload[model.IssueEventPayload](t, f.rig.database, "issue.updated", f.child).Issue
		from := lastEventID(t, f.rig.database)
		for range 2 {
			requireTaken(t, "fold the child", f.owner.send(t, route.Method, feedMutationPath(route, f.child), f.fold), http.StatusOK)
		}
		requireFeedChanges(t, f.rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{project: {feedClosed(issue, "testing")}})
	})
	if route.Pattern == "/api/v2/issues/{key}" {
		exerciseFeedStatusChange(t, rig, route)
	}
}

func exerciseFeedStatusChange(t *testing.T, rig *controllerAPIRig, route MountedRoute) {
	if route.Method == http.MethodPost {
		issue := rig.issue(t, brokerTestProject, "Close one issue through the status change form", nil)
		from := lastEventID(t, rig.database)
		requireTaken(t, "apply the status change without options", sendFeedMutation(t, rig, route, issue.Key, map[string]any{"status": "done"}), http.StatusOK)
		requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{brokerTestProject: {feedClosed(issue, "triage")}})
	}
	for _, option := range []string{"include_children", "unlink_children"} {
		t.Run(option, func(t *testing.T) {
			const project = brokerTestProject
			parent := rig.issue(t, project, "Close the parent through the status change form", map[string]any{"priority": 3})
			child := rig.issue(t, project, "Apply the selected option to the child", map[string]any{"parent": parent.Key})
			from := lastEventID(t, rig.database)
			body := map[string]any{"status": "done", option: true, "dry_run": true}
			requireTaken(t, "preview the status change", sendFeedMutation(t, rig, route, parent.Key, body), http.StatusOK)
			requireFeedChanges(t, rig.database, from, "", nil)
			delete(body, "dry_run")
			requireTaken(t, "apply the status change", sendFeedMutation(t, rig, route, parent.Key, body), http.StatusOK)
			wantChild, childEvent := feedClosed(child, "triage"), "issue.closed"
			if option == "unlink_children" {
				wantChild, childEvent = feedLevel(child, "resolved_priority", new("3"), nil), "issue.updated"
			}
			requireFeedMutationWrites(t, project, feedEvents(t, rig.database, from),
				feedMutationWrite{childEvent, wantChild},
				feedMutationWrite{"issue.closed", feedClosed(parent, "triage")},
			)
		})
	}
}

type feedMutationWrite struct {
	event  string
	change model.ControllerFeedChange
}

func requireFeedMutationWrites(t *testing.T, project string, feeds []model.ControllerFeedEventPayload, writes ...feedMutationWrite) {
	t.Helper()
	if len(feeds) != len(writes) {
		t.Fatalf("got %d feeds, want one per source write (%d): %+v", len(feeds), len(writes), feeds)
	}
	var previous int64
	for i, write := range writes {
		feed := feeds[i]
		if feed.Project != project || feed.Write.EventType != write.event || !reflect.DeepEqual(feed.Changes, []model.ControllerFeedChange{write.change}) {
			t.Fatalf("feed %d = %+v, want one %s copy in %s for %+v", i, feed, write.event, project, write.change)
		}
		if feed.Write.EventID <= previous {
			t.Fatalf("feed %d claims source event %d after source event %d, want a later source event", i, feed.Write.EventID, previous)
		}
		previous = feed.Write.EventID
	}
}

func exerciseFeedMarkedClose(t *testing.T, rig *controllerAPIRig, route MountedRoute) {
	issue := rig.issue(t, brokerTestProject, "Close through a marked status write", nil)
	from := lastEventID(t, rig.database)
	writeID := uuid.NewString()
	body := map[string]any{"status": "done", "expected_sequence": issueLastSeq(t, rig.database, issue.Key), "write_id": writeID}
	requireTaken(t, "close with the current sequence and a write ID", sendFeedMutation(t, rig, route, issue.Key, body), http.StatusOK)
	if source := newestEventPayload[model.IssueEventPayload](t, rig.database, "issue.closed", issue.Key); source.WriteID != writeID {
		t.Fatalf("source close carried write_id %q, want %q", source.WriteID, writeID)
	}
	requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{brokerTestProject: {feedClosed(issue, "triage")}})
}

func exerciseFeedIssueClose(t *testing.T, _ *controllerAPIRig, route MountedRoute) {
	t.Run("verified", func(t *testing.T) {
		rig := newCloseRig(t, "FEEDCLOSE")
		rig.served.deps.ControllerFeedWrites = true
		rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
		rig.protectedMerge(t, 70)
		rig.record(t, "k1", "pass", headCommit)
		from := lastEventID(t, rig.database)
		endpoint := apiRoute{routeRow: routeRow{Method: route.Method, Pattern: feedMutationPath(route, rig.issue)}}
		body := map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.revision(t)}
		request := tourRequest{As: rig.daemon, Body: body}
		first := rig.serve(rig.request(t, endpoint, request, ""))
		wantClosed(t, first, closeOutcomeClosed)
		if again := rig.serve(rig.request(t, endpoint, request, "")); !sameCloseRecord(again, first) {
			t.Fatalf("verified close replay answered %d %s, want %d %s", again.Code, again.Body, first.Code, first.Body)
		}
		issue := model.Issue{Key: rig.issue, Title: "A verified close"}
		requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{rig.project: {feedClosed(issue, "triage")}})
	})
	t.Run("cancelled", func(t *testing.T) {
		f := newFoldRig(t)
		f.rig.served.deps.ControllerFeedWrites = true
		f.rig.moveAsPerson(t, f.grandchild, "done")
		issue := newestEventPayload[model.IssueEventPayload](t, f.rig.database, "issue.updated", f.child).Issue
		from := lastEventID(t, f.rig.database)
		body := map[string]any{"request_id": uuid.NewString(), "expected_revision": issueLastSeq(t, f.rig.database, f.child), "reason": "The parent cancels this work."}
		first := f.owner.send(t, route.Method, feedMutationPath(route, f.child), body)
		wantClosed(t, first, closeOutcomeClosed)
		if again := f.owner.send(t, route.Method, feedMutationPath(route, f.child), body); !sameCloseRecord(again, first) {
			t.Fatalf("cancelled close replay answered %d %s, want %d %s", again.Code, again.Body, first.Code, first.Body)
		}
		requireFeedChanges(t, f.rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{brokerTestProject: {feedClosed(issue, "testing")}})
	})
}

func exerciseFeedOutage(t *testing.T, _ *controllerAPIRig, route MountedRoute) {
	rig := newOutageRig(t)
	rig.path = feedMutationPath(route, brokerTestProject)
	rig.served.deps.ControllerFeedWrites = true
	from := lastEventID(t, rig.database)
	opened := rig.send(t, "open", outageJoin(1, 11, "first", "Cannot start the first worker"))
	requireTaken(t, "open a new outage issue", opened, http.StatusOK)
	issue := model.Issue{Key: decodeBody[legionOutageRecord](t, opened).Issue, Title: "Legion outage 1"}
	requireFeedChanges(t, rig.database, from, "issue.created", map[string][]model.ControllerFeedChange{
		brokerTestProject: {{Kind: "created", Issue: issue.Key, Title: issue.Title, After: new("triage")}},
	})
	from = lastEventID(t, rig.database)
	requireTaken(t, "join the existing outage", rig.send(t, "join", outageJoin(1, 12, "second", "Cannot start the second worker")), http.StatusOK)
	requireFeedChanges(t, rig.database, from, "", nil)
	end := map[string]any{"action": "end", "item": 1, "effect": 13}
	requireTaken(t, "end the outage", rig.send(t, "end", end), http.StatusOK)
	requireTaken(t, "replay the ended effect under a new key", rig.send(t, "repeat-end", end), http.StatusOK)
	requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{brokerTestProject: {feedClosed(issue, "triage")}})
}

func exerciseFeedGoingReversal(t *testing.T, _ *controllerAPIRig, route MountedRoute) {
	w := newCommandWitness(t)
	w.server.deps.ControllerFeedWrites = true
	const project = commandWitnessProject
	parent := createTestIssue(t, w.alice, project, "Tide forecast")
	requireCommandStatus(t, "give the parent a priority", dispatchRequest(t, w.alice, http.MethodPatch,
		"/api/v2/issues/"+parent, map[string]any{"priority": 3}, ""), http.StatusOK)
	const childTitle, createdTitle = "Check pier depth", "Publish the sailing timetable"
	child := model.Issue{Key: w.newChild(t, childTitle, parent), Title: childTitle}
	path, client := w.propose(t, "File timetable work and detach the pier check",
		agentwire.PlanChange{Tool: "dispatch_issue", Arguments: commandJSON(t, map[string]string{"project": project, "title": createdTitle})},
		agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]any{"issue": child.Key, "parent": nil})},
	)
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve both writes", w.review(t, path, plan, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0, 1})
	issues := w.issues(t)
	index := slices.IndexFunc(issues, func(issue commandIssue) bool { return issue.title == createdTitle && issue.status == "triage" })
	if index < 0 {
		t.Fatalf("the finished Going run did not create an open issue called %q: %+v", createdTitle, issues)
	}
	created := model.Issue{Key: issues[index].key, Title: createdTitle}
	from := lastEventID(t, w.db)
	for range 2 {
		answer := httptest.NewRecorder()
		w.alice.ServeHTTP(answer, httptest.NewRequest(route.Method, feedMutationPath(route, plan.Run), nil))
		requireCommandStatus(t, "reverse both landed issue writes", answer, http.StatusOK)
		undo := decodeBody[goingplan.Undo](t, answer)
		if undo.Run != plan.Run || len(undo.Lines) != 2 {
			t.Fatalf("reversal did not return both rows: %s", answer.Body)
		}
	}
	requireFeedMutationWrites(t, project, feedEvents(t, w.db, from),
		feedMutationWrite{"issue.updated", feedLevel(child, "resolved_priority", nil, new("3"))},
		feedMutationWrite{"issue.closed", feedClosed(created, "triage")},
	)
}

func exerciseQuietPriorityCreate(t *testing.T, rig *controllerAPIRig, route MountedRoute) {
	id := "quiet-create-" + feedMutationVersion(route)
	from := lastEventID(t, rig.database)
	requireTaken(t, "create a named priority with no members", sendFeedMutation(t, rig, route, "", map[string]any{"id": id, "title": "New priority"}), http.StatusCreated)
	if n := countRows(t, rig.database, `select count(*) from events where id > $1 and type = 'priority.updated' and payload->>'id' = $2 and payload->>'change' = 'created'`, from, id); n != 1 {
		t.Fatalf("priority create wrote %d ordinary events, want one", n)
	}
	requireFeedChanges(t, rig.database, from, "", nil)
}

func exerciseFeedPriorityPatch(t *testing.T, rig *controllerAPIRig, route MountedRoute) {
	id, anchor := "edit-"+feedMutationVersion(route), "first-"+feedMutationVersion(route)
	feedPriority(t, rig, anchor, "Earlier priority")
	feedPriority(t, rig, id, "Old name")
	for _, project := range []string{brokerTestProject, otherControllerProject} {
		rig.issue(t, project, "Issue serving the edited priority", map[string]any{"advances": []string{id}})
	}
	from := lastEventID(t, rig.database)
	requireTaken(t, "edit only the owner and description", sendFeedMutation(t, rig, route, id, map[string]any{"owner": "bob", "description": "New details."}), http.StatusOK)
	requireFeedChanges(t, rig.database, from, "", nil)

	from = lastEventID(t, rig.database)
	requireTaken(t, "rename the priority", sendFeedMutation(t, rig, route, id, map[string]any{"title": "New name"}), http.StatusOK)
	title := model.ControllerFeedChange{Kind: "priority", Priority: id, Title: "New name", Field: "title", Before: new("Old name"), After: new("New name")}
	requireFeedChanges(t, rig.database, from, "priority.updated", map[string][]model.ControllerFeedChange{brokerTestProject: {title}, otherControllerProject: {title}})

	rank := func() string {
		t.Helper()
		var result string
		if err := rig.database.Pool.QueryRow(t.Context(), `select attributes->>'rank' from priority_nodes where id = $1 and kind = 'priority'`, id).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := rank()
	body := map[string]any{"rank": map[string]any{"before": anchor}}
	from = lastEventID(t, rig.database)
	requireTaken(t, "reorder the priority without renaming it", sendFeedMutation(t, rig, route, id, body), http.StatusOK)
	after := rank()
	if after == "" || after >= before {
		t.Fatalf("priority order moved from %q to %q, want an earlier rank", before, after)
	}
	change := model.ControllerFeedChange{Kind: "priority", Priority: id, Title: "New name", Field: "rank", Before: &before, After: &after}
	requireFeedChanges(t, rig.database, from, "priority.updated", map[string][]model.ControllerFeedChange{brokerTestProject: {change}, otherControllerProject: {change}})
}

func exerciseFeedPriorityDelete(t *testing.T, rig *controllerAPIRig, route MountedRoute) {
	id := "delete-" + feedMutationVersion(route)
	const title = "Priority to be deleted"
	feedPriority(t, rig, id, title)
	rig.issue(t, brokerTestProject, "Issue serving the deleted priority", map[string]any{"advances": []string{id}})
	from := lastEventID(t, rig.database)
	requireTaken(t, "delete a priority with a member", sendFeedMutation(t, rig, route, id, nil), http.StatusNoContent)
	requireFeedChanges(t, rig.database, from, "priority.updated", map[string][]model.ControllerFeedChange{
		brokerTestProject: {{Kind: "priority", Priority: id, Title: title, Field: "deleted", Before: new("live"), After: new("gone")}},
	})
}
