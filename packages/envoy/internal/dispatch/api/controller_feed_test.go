package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newFeedRig(t *testing.T) *controllerAPIRig {
	t.Helper()
	return newControllerAPIRig(t, testServerOptions{settle: time.Hour, controllerFeedWrites: true})
}

func feedIssuePatch(t *testing.T, rig *controllerAPIRig, issue string, body map[string]any) {
	t.Helper()
	requireTaken(t, "patch "+issue, rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, body), http.StatusOK)
}

func feedPriority(t *testing.T, rig *controllerAPIRig, id, title string) {
	t.Helper()
	requireTaken(t, "create priority "+id, rig.asPerson(t, http.MethodPost, "/api/v1/priorities", map[string]any{"id": id, "title": title}), http.StatusCreated)
}

func feedPriorityPatch(t *testing.T, rig *controllerAPIRig, id string, body map[string]any) {
	t.Helper()
	r := rig.asPerson(t, http.MethodPatch, "/api/v1/priorities/"+id, body)
	requireTaken(t, "patch priority "+id, r, http.StatusOK)
}

func feedEvents(t *testing.T, database *store.Store, after int64) []model.ControllerFeedEventPayload {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select f.project_key, f.actor, f.notify, f.issue_key, f.artifact_id::text, f.payload,
		       source.type, source.actor, source.id
		from events f left join events source on source.id = (f.payload->'write'->>'event_id')::bigint and source.id < f.id
		where f.id > $1 and f.type = 'controller.feed' order by f.id`, after)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var feeds []model.ControllerFeedEventPayload
	for rows.Next() {
		var project string
		var actor model.Actor
		var notify bool
		var issue, artifact *string
		var payload model.ControllerFeedEventPayload
		var source model.ControllerFeedWrite
		if err := rows.Scan(&project, &actor, &notify, &issue, &artifact, &payload, &source.EventType, &source.Actor, &source.EventID); err != nil {
			t.Fatal(err)
		}
		if project != payload.Project || !reflect.DeepEqual(actor, model.Actor{Kind: "system", ID: "controller-feed"}) || !notify || issue != nil || artifact != nil {
			t.Fatalf("feed owner=%s actor=%+v notify=%t issue=%v artifact=%v, payload=%+v", project, actor, notify, issue, artifact, payload)
		}
		if payload.Write.EventID <= after || payload.Write.EventID != source.EventID || payload.Write.EventType != source.EventType ||
			payload.Write.Actor.ID != source.Actor.ID || payload.Write.Actor.Kind != source.Actor.Kind || payload.Write.Actor.Proven != source.Actor.Proven {
			t.Fatalf("feed write %+v does not identify its source %+v after event %d", payload.Write, source, after)
		}
		if len(payload.Changes) == 0 || payload.Text == "" || strings.Count(payload.Text, "\n")+1 != len(payload.Changes) {
			t.Fatalf("expected one line per change, got %+v", payload)
		}
		feeds = append(feeds, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return feeds
}

func requireFeedChanges(t *testing.T, database *store.Store, after int64, eventType string, want map[string][]model.ControllerFeedChange) []model.ControllerFeedEventPayload {
	t.Helper()
	feeds := feedEvents(t, database, after)
	if len(feeds) != len(want) {
		t.Fatalf("got %d feeds after event %d, want %d: %+v", len(feeds), after, len(want), feeds)
	}
	seen := make(map[string]bool, len(feeds))
	for _, feed := range feeds {
		if seen[feed.Project] || feed.Write.EventType != eventType || feed.Write.EventID != feeds[0].Write.EventID || !reflect.DeepEqual(feed.Changes, want[feed.Project]) {
			t.Fatalf("unexpected copy for %s: %+v; want %s changes %+v", feed.Project, feed, eventType, want[feed.Project])
		}
		lines := strings.Split(feed.Text, "\n")
		if len(lines) != len(feed.Changes) {
			t.Fatalf("%s feed has %d text lines for %d changes", feed.Project, len(lines), len(feed.Changes))
		}
		for i, change := range want[feed.Project] {
			line := lines[i]
			if change.Issue != "" && !strings.Contains(line, fmt.Sprintf("%s %q", change.Issue, change.Title)) {
				t.Errorf("%s feed line %d omits the issue key or title: %q", feed.Project, i+1, line)
			}
			if change.Priority != "" && !strings.Contains(line, fmt.Sprintf("%q", change.Priority)) {
				t.Errorf("%s feed line %d omits the priority id: %q", feed.Project, i+1, line)
			}
			if change.Kind == "priority" && !strings.Contains(line, fmt.Sprintf("%q", change.Title)) {
				t.Errorf("%s feed line %d omits the priority title: %q", feed.Project, i+1, line)
			}
		}
		seen[feed.Project] = true
	}
	return feeds
}

func feedMembership(issue model.Issue, priority string, joined bool) model.ControllerFeedChange {
	change := model.ControllerFeedChange{Kind: "membership", Issue: issue.Key, Title: issue.Title, Priority: priority, Before: new("not served"), After: new("served")}
	if !joined {
		change.Before, change.After = change.After, change.Before
	}
	return change
}

func feedLevel(issue model.Issue, field string, before, after *string) model.ControllerFeedChange {
	return model.ControllerFeedChange{Kind: "level", Issue: issue.Key, Title: issue.Title, Field: field, Before: before, After: after}
}

func TestAnIssueCreateSendsOneCreatedCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	feedPriority(t, rig, "parent-work", "Parent work")
	feedPriority(t, rig, "child-work", "Child work")
	parent := rig.issue(t, otherControllerProject, "Parent in the other project", map[string]any{"priority": 2, "advances": []string{"parent-work"}})
	from := lastEventID(t, rig.database)
	issue := rig.issue(t, brokerTestProject, "New child in this project", map[string]any{"parent": parent.Key, "advances": []string{"parent-work", "child-work"}})
	feeds := requireFeedChanges(t, rig.database, from, "issue.created", map[string][]model.ControllerFeedChange{
		brokerTestProject: {
			{Kind: "created", Issue: issue.Key, Title: issue.Title, After: new("triage")},
			feedMembership(issue, "child-work", true), feedMembership(issue, "parent-work", true),
		},
	})
	if !strings.Contains(feeds[0].Text, "P2") || strings.Contains(feeds[0].Text, parent.Key) || strings.Contains(feeds[0].Text, parent.Title) {
		t.Fatalf("creation text must give the inherited level without identifying the other project's parent: %q", feeds[0].Text)
	}
}

func TestACloseSendsOneClosedCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	parent := rig.issue(t, otherControllerProject, "Parent of the closed issue", nil)
	issue := rig.issue(t, brokerTestProject, "Close this child", map[string]any{"parent": parent.Key})
	from := lastEventID(t, rig.database)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "done"})
	requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		brokerTestProject: {{Kind: "closed", Issue: issue.Key, Title: issue.Title, Before: new("triage"), After: new("done")}},
	})
	from = lastEventID(t, rig.database)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "todo"})
	requireFeedChanges(t, rig.database, from, "", nil)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "done"})
	requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		brokerTestProject: {{Kind: "closed", Issue: issue.Key, Title: issue.Title, Before: new("todo"), After: new("done")}},
	})
}

func TestAVerifiedCloseRouteWritesOneControllerCopy(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "FEEDCLOSE")
	rig.served.deps.ControllerFeedWrites = true
	rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
	rig.protectedMerge(t, 70)
	rig.record(t, "k1", "pass", headCommit)
	request, revision := uuid.NewString(), rig.revision(t)
	from := lastEventID(t, rig.database)
	first := rig.close(t, rig.daemon, request, revision)
	wantClosed(t, first, closeOutcomeClosed)
	requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		rig.project: {{Kind: "closed", Issue: rig.issue, Title: "A verified close", Before: new("triage"), After: new("done")}},
	})
	if replay := rig.close(t, rig.daemon, request, revision); !sameCloseRecord(replay, first) {
		t.Fatalf("verified close replay answered %d %s, want %d %s", replay.Code, replay.Body, first.Code, first.Body)
	}
	requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		rig.project: {{Kind: "closed", Issue: rig.issue, Title: "A verified close", Before: new("triage"), After: new("done")}},
	})
}

func TestACancelledCloseRouteWritesOneControllerCopy(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	f.rig.served.deps.ControllerFeedWrites = true
	from := lastEventID(t, f.rig.database)
	wantCloseRefused(t, f.reasonedClose(t), apicode.CloseChildOpen, f.grandchild)
	requireFeedChanges(t, f.rig.database, from, "", nil)
	f.rig.moveAsPerson(t, f.grandchild, "done")
	title := newestEventPayload[model.IssueEventPayload](t, f.rig.database, "issue.updated", f.child).Title
	from = lastEventID(t, f.rig.database)
	body := map[string]any{"request_id": uuid.NewString(), "expected_revision": issueLastSeq(t, f.rig.database, f.child), "reason": "The parent cancels this work."}
	close := func() *httptest.ResponseRecorder {
		return f.owner.send(t, http.MethodPost, "/api/v2/issues/"+f.child+"/close", body)
	}
	first := close()
	wantClosed(t, first, closeOutcomeClosed)
	if replay := close(); !sameCloseRecord(replay, first) {
		t.Fatalf("cancelled close replay answered %d %s, want %d %s", replay.Code, replay.Body, first.Code, first.Body)
	}
	requireFeedChanges(t, f.rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		brokerTestProject: {{Kind: "closed", Issue: f.child, Title: title, Before: new("testing"), After: new("done")}},
	})
}

func TestAFoldWritesOneControllerCopyAcrossReplay(t *testing.T) {
	t.Parallel()
	f := newFoldRig(t)
	f.rig.served.deps.ControllerFeedWrites = true
	title := newestEventPayload[model.IssueEventPayload](t, f.rig.database, "issue.updated", f.child).Title
	from := lastEventID(t, f.rig.database)
	f.foldChild(t)
	f.foldChild(t)
	requireFeedChanges(t, f.rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		brokerTestProject: {{Kind: "closed", Issue: f.child, Title: title, Before: new("testing"), After: new("done")}},
	})
}

func TestTheControllerFeedWriterStartsDisabled(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	from := lastEventID(t, rig.database)
	issue := rig.issue(t, brokerTestProject, "Written before feed activation", nil)
	if number := countRows(t, rig.database, `select count(*) from events where id > $1 and issue_key = $2 and type = 'issue.created'`, from, issue.Key); number != 1 {
		t.Fatalf("the create wrote %d source events, want 1", number)
	}
	requireFeedChanges(t, rig.database, from, "", nil)
}

func TestDisabledControllerFeedWritesLeaveTheDependencyLockFree(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	feedPriority(t, rig, "first", "Already first")
	feedPriority(t, rig, "moved", "Old title")
	issue := rig.issue(t, brokerTestProject, "Existing member", map[string]any{"advances": []string{"moved"}})
	from := lastEventID(t, rig.database)
	for _, test := range []struct {
		name   string
		method string
		path   string
		body   any
		status int
	}{
		{"title", http.MethodPatch, "/api/v1/priorities/moved", map[string]any{"title": "New title"}, http.StatusOK},
		{"rank", http.MethodPatch, "/api/v1/priorities/moved", map[string]any{"rank": map[string]any{"before": "first"}}, http.StatusOK},
		{"create with advances", http.MethodPost, "/api/v1/issues", map[string]any{"project": brokerTestProject, "title": "New member", "advances": []string{"moved"}, "force": true}, http.StatusCreated},
		{"patch advances", http.MethodPatch, "/api/v1/issues/" + issue.Key, map[string]any{"advances": []string{"first", "moved"}}, http.StatusOK},
		{"delete", http.MethodDelete, "/api/v1/priorities/moved", nil, http.StatusNoContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := lockDeploymentIssueDependencies(ctx, holder); err != nil {
				t.Fatal(err)
			}
			request := withPerson(brokerRequest(t, test.method, test.path, test.body, "", ""), brokerTestPerson).WithContext(ctx)
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() { answer <- rig.serve(request) }()
			testwait.Until(t, "the write to answer behind the held deployment dependency lock", func() (int, bool) {
				select {
				case response := <-answer:
					requireTaken(t, test.name, response, test.status)
					return 0, true
				default:
				}
				waiters, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				if waiters > 0 {
					cancel()
					awaitResponse(t, answer)
					t.Fatalf("%s waited on the deployment dependency lock with feed writes off", test.name)
				}
				return waiters, false
			})
		})
	}
	requireFeedChanges(t, rig.database, from, "", nil)
}

func TestALevelChangeSendsOneCopyPerProjectForTheWholeCascade(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	ancestor := rig.issue(t, brokerTestProject, "Source of the priority level", map[string]any{"priority": 2})
	parent := rig.issue(t, brokerTestProject, "Root of the cascade", map[string]any{"parent": ancestor.Key})
	children := []model.Issue{
		rig.issue(t, brokerTestProject, "First inheritor", map[string]any{"parent": parent.Key}),
		rig.issue(t, brokerTestProject, "Second inheritor", map[string]any{"parent": parent.Key}),
		rig.issue(t, brokerTestProject, "Third inheritor", map[string]any{"parent": parent.Key}),
	}
	foreign := rig.issue(t, otherControllerProject, "Foreign inheritor", map[string]any{"parent": children[1].Key})
	rig.issue(t, otherControllerProject, "Not an inheritor", map[string]any{"parent": parent.Key, "priority": 3})
	from := lastEventID(t, rig.database)
	feedIssuePatch(t, rig, parent.Key, map[string]any{"parent": nil})
	want := []model.ControllerFeedChange{feedLevel(parent, "resolved_priority", new("2"), nil)}
	for _, child := range children {
		want = append(want, feedLevel(child, "resolved_priority", new("2"), nil))
	}
	requireFeedChanges(t, rig.database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		brokerTestProject: want, otherControllerProject: {feedLevel(foreign, "resolved_priority", new("2"), nil)},
	})
}

func TestATitleChangeReachesEachMemberProject(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	const id = "release"
	feedPriority(t, rig, id, "Release candidate")
	parent := rig.issue(t, brokerTestProject, "Select a candidate", map[string]any{"advances": []string{id}})
	rig.issue(t, otherControllerProject, "Package the candidate", map[string]any{"parent": parent.Key})
	rig.issue(t, brokerTestProject, "Publish the candidate", map[string]any{"parent": parent.Key})
	from := lastEventID(t, rig.database)
	feedPriorityPatch(t, rig, id, map[string]any{"title": "Stable release"})
	change := model.ControllerFeedChange{Kind: "priority", Priority: id, Title: "Stable release", Field: "title", Before: new("Release candidate"), After: new("Stable release")}
	requireFeedChanges(t, rig.database, from, "priority.updated", map[string][]model.ControllerFeedChange{brokerTestProject: {change}, otherControllerProject: {change}})
	var rawOwnerless, rawQuiet bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select project_key is null and issue_key is null, not notify from events where id > $1 and type = 'priority.updated'`, from).Scan(&rawOwnerless, &rawQuiet); err != nil || !rawOwnerless || !rawQuiet {
		t.Fatalf("raw priority.updated: ownerless=%t quiet=%t err=%v", rawOwnerless, rawQuiet, err)
	}
}

func TestAMembershipChangeReachesOnlyTheProjectWhoseMemberMoved(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	feedPriority(t, rig, "old-work", "Work before the move")
	feedPriority(t, rig, "new-work", "Work after the move")
	old := rig.issue(t, otherControllerProject, "Former parent", map[string]any{"advances": []string{"old-work"}})
	next := rig.issue(t, otherControllerProject, "New parent", map[string]any{"advances": []string{"new-work"}})
	child := rig.issue(t, brokerTestProject, "Moved child", map[string]any{"parent": old.Key})
	grandchild := rig.issue(t, brokerTestProject, "Grandchild stays with child", map[string]any{"parent": child.Key})
	from := lastEventID(t, rig.database)
	feedIssuePatch(t, rig, child.Key, map[string]any{"parent": next.Key})
	requireFeedChanges(t, rig.database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		brokerTestProject: {feedMembership(child, "new-work", true), feedMembership(child, "old-work", false), feedMembership(grandchild, "new-work", true), feedMembership(grandchild, "old-work", false)},
	})
	from = lastEventID(t, rig.database)
	feedIssuePatch(t, rig, child.Key, map[string]any{"advances": []string{"new-work"}})
	requireFeedChanges(t, rig.database, from, "", nil)
	feedIssuePatch(t, rig, child.Key, map[string]any{"advances": []string{"old-work", "new-work"}})
	requireFeedChanges(t, rig.database, from, "issue.updated", map[string][]model.ControllerFeedChange{
		brokerTestProject: {feedMembership(child, "old-work", true), feedMembership(grandchild, "old-work", true)},
	})
}

func TestADeleteReachesThePreDeleteMemberProjects(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	const id = "retire"
	feedPriority(t, rig, id, "Retire this priority")
	parent := rig.issue(t, brokerTestProject, "Own member", map[string]any{"advances": []string{id}})
	child := rig.issue(t, otherControllerProject, "Inherited member", map[string]any{"parent": parent.Key})
	feedIssuePatch(t, rig, child.Key, map[string]any{"status": "done"})
	from := lastEventID(t, rig.database)
	requireTaken(t, "delete a priority", rig.asPerson(t, http.MethodDelete, "/api/v1/priorities/"+id, nil), http.StatusNoContent)
	change := model.ControllerFeedChange{Kind: "priority", Priority: id, Title: "Retire this priority", Field: "deleted", Before: new("live"), After: new("gone")}
	requireFeedChanges(t, rig.database, from, "priority.updated", map[string][]model.ControllerFeedChange{brokerTestProject: {change}, otherControllerProject: {change}})
	if got := countRows(t, rig.database, `select count(*) from priority_members where priority_id = $1`, id); got != 2 {
		t.Fatalf("the deleted priority's retained member pairs = %d, want 2", got)
	}
}

func TestAPriorityCreateSendsNothing(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	from := lastEventID(t, rig.database)
	feedPriority(t, rig, "new-priority", "A priority without members")
	if n := countRows(t, rig.database, `select count(*) from events where id > $1 and type = 'priority.updated'`, from); n != 1 {
		t.Fatalf("raw create events = %d, want one", n)
	}
	requireFeedChanges(t, rig.database, from, "", nil)
}

func TestStatusCommentPlanAndOwnerEditsSendNothing(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	const id = "quiet"
	feedPriority(t, rig, id, "Quiet priority")
	issue := rig.issue(t, brokerTestProject, "Ordinary issue updates", map[string]any{"advances": []string{id}, "priority": 1})
	neighbour := rig.issue(t, brokerTestProject, "The next issue on the board", nil)
	from := lastEventID(t, rig.database)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "in_progress", "priority": 1})
	feedIssuePatch(t, rig, issue.Key, map[string]any{"rank": map[string]string{"after": neighbour.Key}})
	requireTaken(t, "comment", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Work continues."}), http.StatusCreated)
	requireTaken(t, "write the plan", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "plan.md", "content": "# Plan\n"}), http.StatusCreated)
	feedPriorityPatch(t, rig, id, map[string]any{"title": "Quiet priority", "owner": "bob", "description": "Just details."})
	requireFeedChanges(t, rig.database, from, "", nil)
}

func TestAProjectWithoutAControllerPublicationQueuesItsFeed(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{controllerFeedWrites: true})
	rig.publishRevision(t, brokerTestProject, nil, 0)
	const id = "shared-priority"
	feedPriority(t, rig, id, "Before the edit")
	parent := rig.issue(t, brokerTestProject, "Parent serving the priority", map[string]any{"advances": []string{id}})
	from := lastEventID(t, rig.database)
	child := rig.issue(t, otherControllerProject, "Child inherits the priority membership", map[string]any{"parent": parent.Key})
	requireFeedChanges(t, rig.database, from, "issue.created", map[string][]model.ControllerFeedChange{
		otherControllerProject: {
			{Kind: "created", Issue: child.Key, Title: child.Title, After: new("triage")},
			{Kind: "membership", Issue: child.Key, Title: child.Title, Priority: id, Before: new("not served"), After: new("served")},
		},
	})
	from = lastEventID(t, rig.database)
	feedIssuePatch(t, rig, child.Key, map[string]any{"status": "done"})
	requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		otherControllerProject: {{Kind: "closed", Issue: child.Key, Title: child.Title, Before: new("triage"), After: new("done")}},
	})
	from = lastEventID(t, rig.database)
	feedPriorityPatch(t, rig, id, map[string]any{"title": "After the edit"})
	change := model.ControllerFeedChange{Kind: "priority", Priority: id, Title: "After the edit", Field: "title", Before: new("Before the edit"), After: new("After the edit")}
	requireFeedChanges(t, rig.database, from, "priority.updated", map[string][]model.ControllerFeedChange{
		brokerTestProject: {change}, otherControllerProject: {change},
	})
}

func TestACloseWithALevelEditIsOneCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	issue := rig.issue(t, brokerTestProject, "Close and reprioritize", map[string]any{"priority": 3})
	from := lastEventID(t, rig.database)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "done", "priority": 1})
	requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		brokerTestProject: {
			{Kind: "closed", Issue: issue.Key, Title: issue.Title, Before: new("triage"), After: new("done")},
			feedLevel(issue, "priority", new("3"), new("1")), feedLevel(issue, "resolved_priority", new("3"), new("1")),
		},
	})
}

func TestAFailedWriteLeavesNoCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	issue := rig.issue(t, brokerTestProject, "Refuse this close at commit", nil)
	from := lastEventID(t, rig.database)
	seedExec(t, rig.database, "deferred feed refusal", `
		create function refuse_feed_commit() returns trigger language plpgsql as $$
		begin raise exception 'test refuses the feed at commit'; end; $$`)
	seedExec(t, rig.database, "a deferred constraint on the new copy", `
		create constraint trigger refuse_feed_commit after insert on events
		deferrable initially deferred for each row when (new.type = 'controller.feed')
		execute function refuse_feed_commit()`)
	response := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"})
	requireTaken(t, "refuse at commit", response, http.StatusInternalServerError)
	var status string
	if err := rig.database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue.Key).Scan(&status); err != nil || status != "triage" {
		t.Fatalf("issue status after refusal = %q, err=%v", status, err)
	}
	if got := countRows(t, rig.database, `select count(*) from events where id > $1 and issue_key = $2`, from, issue.Key); got != 0 {
		t.Fatalf("refused write left %d issue events", got)
	}
	requireFeedChanges(t, rig.database, from, "", nil)
	seedExec(t, rig.database, "remove the deferred refusal", `drop trigger refuse_feed_commit on events`)
	feedIssuePatch(t, rig, issue.Key, map[string]any{"status": "done"})
	requireFeedChanges(t, rig.database, from, "issue.closed", map[string][]model.ControllerFeedChange{
		brokerTestProject: {{Kind: "closed", Issue: issue.Key, Title: issue.Title, Before: new("triage"), After: new("done")}},
	})
}

func TestAnIssueImportReplaySendsNoSecondCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	from := lastEventID(t, rig.database)
	body := controllerIssueBody(brokerTestProject, "Import this issue once", map[string]any{"external": "example/widgets#147"})
	for _, status := range []int{http.StatusCreated, http.StatusOK} {
		requireTaken(t, "import the same external issue", rig.asPerson(t, http.MethodPost, "/api/v2/issues", body), status)
	}
	feeds := feedEvents(t, rig.database, from)
	if len(feeds) != 1 || feeds[0].Write.EventType != "issue.created" || feeds[0].Project != brokerTestProject {
		t.Fatalf("replayed creation feeds = %+v, want one issue.created copy", feeds)
	}
}

func TestAPriorityTitleAndRankEditGivesOneCopyWithBothValues(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	feedPriority(t, rig, "first", "Already first")
	feedPriority(t, rig, "moved", "Old title")
	rig.issue(t, brokerTestProject, "Member of moved only", map[string]any{"advances": []string{"moved"}})
	rig.issue(t, otherControllerProject, "Member of first only", map[string]any{"advances": []string{"first"}})
	var before, after string
	rank := func(dest *string) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `select attributes->>'rank' from priority_nodes where id = 'moved' and kind = 'priority'`).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	rank(&before)
	from := lastEventID(t, rig.database)
	logs, logger := serverLog()
	rig.served.deps.Logger = logger
	ctx := t.Context()
	competing, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer competing.Rollback(ctx)
	project := store.ProjectOwner(brokerTestProject)
	if err := store.LockOwner(ctx, competing, project); err != nil {
		t.Fatal(err)
	}
	request := withPerson(brokerRequest(t, http.MethodPatch, "/api/v1/priorities/moved", map[string]any{
		"title": "New title", "rank": map[string]any{"before": "first"},
	}, "", ""), brokerTestPerson).WithContext(ctx)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- rig.serve(request) }()
	waitForFeedWriterOwner(t, competing, project, answer)
	t.Logf("PostgreSQL reported the priority PATCH waiting on the competing %s lock", project.LockKey())
	_, rankErr := competing.Exec(ctx, `select pg_advisory_xact_lock(hashtext('priority-rank'))`)
	if rankErr != nil {
		if err := competing.Rollback(ctx); err != nil {
			t.Fatalf("release the competing transaction after %v: %v", rankErr, err)
		}
		response := awaitResponse(t, answer)
		t.Fatalf("competing priority-rank lock: %v. The PATCH answered %d: %s", rankErr, response.Code, response.Body)
	}
	if err := competing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	response := awaitResponse(t, answer)
	if response.Code != http.StatusOK {
		t.Fatalf("priority PATCH answered %d: %s\nDispatch log: %s", response.Code, response.Body, logs.String())
	}
	rank(&after)
	if after >= before || after == "" {
		t.Fatalf("priority did not move up: %q then %q", before, after)
	}
	requireFeedChanges(t, rig.database, from, "priority.updated", map[string][]model.ControllerFeedChange{
		brokerTestProject: {
			{Kind: "priority", Priority: "moved", Title: "New title", Field: "title", Before: new("Old title"), After: new("New title")},
			{Kind: "priority", Priority: "moved", Title: "New title", Field: "rank", Before: &before, After: &after},
		},
	})
}

func TestAFeedWriteAndAProjectWriteDoNotDeadlock(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	parent := rig.issue(t, brokerTestProject, "Root that changes level", map[string]any{"priority": 1})
	rig.issue(t, otherControllerProject, "Child taking the new level", map[string]any{"parent": parent.Key})
	from := lastEventID(t, rig.database)
	for i := range 100 {
		patch := make(chan *httptest.ResponseRecorder, 1)
		publish := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			patch <- rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]any{"priority": 2 - i%2})
		}()
		go func() {
			publish <- rig.publish(t, brokerTestProject, new(fmt.Sprintf("controller-%d", i)), int64(i+1))
		}()
		requireTaken(t, "move the issue level", awaitResponse(t, patch), http.StatusOK)
		requireTaken(t, "publish during the issue write", awaitResponse(t, publish), http.StatusOK)
	}
	if n := len(feedEvents(t, rig.database, from)); n != 200 {
		t.Fatalf("200 project copies owed after 100 changes, got %d", n)
	}
}

func seedIssueNumberWithLargerOwnerHash(t *testing.T, database *store.Store, project store.Owner) {
	t.Helper()
	var number int
	keyPattern := store.IssueOwner(project.Key + "-__number__").LockKey()
	if err := database.Pool.QueryRow(t.Context(), `
		select n from generate_series(1, 10000) n
		where hashtext(replace($1, '__number__', n::text)) > hashtext($2) order by n limit 1
	`, keyPattern, project.LockKey()).Scan(&number); err != nil {
		t.Fatalf("choose an issue whose lock hash sorts after the project: %v", err)
	}
	seedExec(t, database, "select the adverse issue number", `update projects set next_number = $2 where key = $1`, project.Key, number)
}

func TestAFeedPatchAndAMovingThreadReadDoNotDeadlock(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	project := store.ProjectOwner(brokerTestProject)
	seedIssueNumberWithLargerOwnerHash(t, rig.database, project)
	issue := rig.issue(t, brokerTestProject, "Close during an Inbox mark", nil)
	comment := createThreadComment(t, rig.handler, issue.Key, map[string]any{"body": "Ready?"}, "alice")
	reply := sessionComment(t, rig.handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Yes.", "reply_to": comment.ID})
	ctx := t.Context()
	mark, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer mark.Rollback(ctx)
	if err := store.LockOwner(ctx, mark, store.IssueOwner(issue.Key)); err != nil {
		t.Fatal(err)
	}
	changed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		changed <- rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"priority": 2})
	}()
	testwait.Until(t, "the priority patch to wait on the thread's issue owner", func() (int, bool) {
		select {
		case response := <-changed:
			t.Fatalf("patch returned %d before the mark released the issue: %s", response.Code, response.Body.String())
		default:
		}
		waiters, err := storetest.LockWaiters(ctx, mark)
		if err != nil {
			t.Fatal(err)
		}
		return waiters, waiters >= 1
	})
	if _, err := mark.Exec(ctx, `set local lock_timeout = '150ms'`); err != nil {
		t.Fatal(err)
	}
	event, err := rig.served.moveThreadReadIn(ctx, mark, model.Actor{Kind: "user", ID: "alice"}, comment.ID, reply.CreatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("move the read mark while the feed writer waits: %v", err)
	}
	if event == nil || event.Type != "user_thread_state.updated" {
		t.Fatalf("the test thread's read mark did not move: %+v", event)
	}
	if _, err := rig.served.appendEvent(ctx, mark, *event); err != nil {
		t.Fatal(err)
	}
	if err := mark.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "move the priority after the mark commits", awaitResponse(t, changed), http.StatusOK)
}

func TestAFeedPatchLocksIssueBeforeItsProjectRegardlessOfHashOrder(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	project := store.ProjectOwner(brokerTestProject)
	seedIssueNumberWithLargerOwnerHash(t, rig.database, project)
	issue := rig.issue(t, brokerTestProject, "Issue whose owner locks after its project", nil)
	issueOwner := store.IssueOwner(issue.Key)
	blocked := make(chan *httptest.ResponseRecorder, 1)
	start := func() <-chan *httptest.ResponseRecorder {
		go func() {
			blocked <- rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"priority": 2})
		}()
		return blocked
	}
	proveFeedWriterLockOrder(t, rig.database, issueOwner, project, start)
	requireTaken(t, "move priority after issue owner unlocks", awaitResponse(t, blocked), http.StatusOK)
}

func proveFeedWriterLockOrder(t *testing.T, database *store.Store, first, later store.Owner, start func() <-chan *httptest.ResponseRecorder) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), tx, first); err != nil {
		t.Fatal(err)
	}
	try := func(q store.OwnerLocker, owner store.Owner) []store.Owner {
		t.Helper()
		held, err := store.TryLockOwners(t.Context(), q, owner)
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	if held := try(database.Pool, first); len(held) != 0 {
		t.Fatalf("control expected another transaction not to be able to lock %s", first.LockKey())
	}
	waitForFeedWriterOwner(t, tx, first, start())
	if held := try(tx, later); len(held) != 1 {
		t.Fatalf("the waiting writer already holds %s ahead of %s", later.LockKey(), first.LockKey())
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func waitForFeedWriterOwner(t *testing.T, holder pgx.Tx, owner store.Owner, answer <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, "the writer to wait on "+owner.LockKey(), func() (int, bool) {
		select {
		case response := <-answer:
			t.Fatalf("writer answered %d before acquiring %s: %s", response.Code, owner.LockKey(), response.Body.String())
		default:
		}
		waiters, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiters, waiters >= 1
	})
}

func TestAPriorityFeedLocksEveryMemberBeforeRecordingTheEdit(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	feedPriority(t, rig, "shared-order", "Shared priority")
	rig.issue(t, brokerTestProject, "First project's member", map[string]any{"advances": []string{"shared-order"}})
	rig.issue(t, otherControllerProject, "Second project's member", map[string]any{"advances": []string{"shared-order"}})
	eventID := func(t *testing.T) int64 {
		t.Helper()
		var id int64
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select pg_sequence_last_value(pg_get_serial_sequence('events', 'id')::regclass)
		`).Scan(&id); err != nil {
			t.Fatalf("read the last allocated event ID: %v", err)
		}
		return id
	}
	for _, project := range []string{brokerTestProject, otherControllerProject} {
		t.Run(project, func(t *testing.T) {
			ctx := t.Context()
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			owner := store.ProjectOwner(project)
			if err := store.LockOwner(ctx, holder, owner); err != nil {
				t.Fatal(err)
			}
			before := eventID(t)
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answer <- rig.asPerson(t, http.MethodPatch, "/api/v1/priorities/shared-order", map[string]any{"title": "Shared priority after " + project})
			}()
			waitForFeedWriterOwner(t, holder, owner, answer)
			if allocated := eventID(t); allocated != before {
				t.Errorf("the edit allocated event ID %d while waiting on %s; the last ID before the edit was %d", allocated, project, before)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireTaken(t, "edit the priority after the project unlocks", awaitResponse(t, answer), http.StatusOK)
			if allocated := eventID(t); allocated <= before {
				t.Errorf("the edit allocated no event after %s unlocked", project)
			}
		})
	}
}

type controllerFeedClaims struct{ claimedRole }

func (controllerFeedClaims) RoleClaim(_ context.Context, role string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{HolderSessionID: role + "-holder"}, nil
}

func TestAWriteAnswerDoesNotReportTheControllerCopy(t *testing.T) {
	t.Parallel()
	rig := newFeedRig(t)
	source := rig.issue(t, brokerTestProject, "Issue with a controller feed", map[string]any{"priority": 1})
	claims := controllerFeedClaims{}
	for _, attempt := range []struct {
		name    string
		resolve func(context.Context, []int64) ([]model.WriteEventDestinations, error)
		level   int
	}{
		{"resolved", func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
			return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: rig.database, RoleClaims: claims, Sessions: claims}, ids)
		}, 2},
		{"unknown", func(context.Context, []int64) ([]model.WriteEventDestinations, error) {
			return nil, fmt.Errorf("recipient lookup failed")
		}, 3},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			rig.served.deps.ResolveWriteDestinations = attempt.resolve
			from := lastEventID(t, rig.database)
			written := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+source.Key, map[string]any{"priority": attempt.level})
			requireTaken(t, "change the priority", written, http.StatusOK)
			var ordinaryID, feedID int64
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select (select id from events where id > $1 and issue_key = $2 and type = 'issue.updated'),
				       (select id from events where id > $1 and project_key = $3 and type = 'controller.feed')
			`, from, source.Key, brokerTestProject).Scan(&ordinaryID, &feedID); err != nil {
				t.Fatalf("read the priority edit and its controller copy: %v", err)
			}
			recipients := decodeBody[writeRecipientFields](t, written).Recipients
			if recipients == nil || !slices.Contains(recipients.EventIDs, ordinaryID) {
				t.Fatalf("write answer lost priority event %d: %s", ordinaryID, written.Body.String())
			}
			if slices.Contains(recipients.EventIDs, feedID) {
				t.Errorf("write answer exposed controller copy %d: %s", feedID, written.Body.String())
			}
			for _, item := range recipients.Items {
				if item.Kind == "role" && item.ID == "legion-brk-controller" {
					t.Errorf("write answer exposed the controller role: %s", written.Body.String())
				}
			}
		})
	}
}

func TestAForeignControllerCopyOmitsPrivateWriterProvenance(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour, controllerFeedWrites: true})
	rig.makePrivate(t)
	const title = "Private source plan"
	const cwd = "/workspace/private-plan"
	source := rig.issue(t, privateTestProject, title, map[string]any{"priority": 1})
	child := rig.issue(t, brokerTestProject, "Public inheritor", map[string]any{"parent": source})
	from := lastEventID(t, rig.database)
	response := rig.send(t, namingToken, http.MethodPatch, "/api/v1/issues/"+source, map[string]any{
		"priority": 2,
		"actor": map[string]any{
			"kind": "session", "id": brokerTestSession,
			"origin": map[string]any{"cwd": cwd, "session_title": title},
		},
	})
	requireTaken(t, "change the private issue level", response, http.StatusOK)
	feeds := feedEvents(t, rig.database, from)
	if len(feeds) != 2 {
		t.Fatalf("expected a copy in each project, got %+v", feeds)
	}
	seenPublic, seenPrivate := false, false
	for _, feed := range feeds {
		switch feed.Project {
		case brokerTestProject:
			seenPublic = true
			if len(feed.Changes) != 1 || feed.Changes[0].Issue != child || feed.Write.Actor.Kind != "session" || feed.Write.Actor.ID != brokerTestSession || !feed.Write.Actor.Proven {
				t.Fatalf("public payload has the wrong issue or writer identity: %+v", feed)
			}
			encoded, err := json.Marshal(feed)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{source, title, cwd, privateTestProject} {
				if strings.Contains(string(encoded), secret) {
					t.Fatalf("the public payload includes %q: %s", secret, encoded)
				}
			}
		case privateTestProject:
			seenPrivate = true
			if feed.Write.Actor.Origin == nil || feed.Write.Actor.Origin.Cwd != cwd || feed.Write.Actor.Project == nil || *feed.Write.Actor.Project != privateTestProject {
				t.Fatalf("the same-project feed lost its writer provenance: %+v", feed.Write.Actor)
			}
		}
	}
	if !seenPublic || !seenPrivate {
		t.Fatalf("expected one copy in each of the public and private projects, got %+v", feeds)
	}
}

func TestAnExistingOutageWriteLocksItsIssueBeforeItsProject(t *testing.T) {
	t.Parallel()
	rig := newOutageRig(t)
	rig.served.deps.ControllerFeedWrites = true
	const project = brokerTestProject
	seedIssueNumberWithLargerOwnerHash(t, rig.database, store.ProjectOwner(project))
	from := lastEventID(t, rig.database)
	opened := rig.send(t, "open", outageJoin(1, 11, "first", "Can not start the first worker"))
	requireTaken(t, "open the outage", opened, http.StatusOK)
	key := decodeBody[legionOutageRecord](t, opened).Issue
	for _, c := range []struct {
		key  string
		body map[string]any
	}{
		{"join", outageJoin(1, 12, "second", "Can not start the second worker")},
		{"end", map[string]any{"action": "end", "item": 1, "effect": 13}},
	} {
		t.Run(c.key, func(t *testing.T) {
			answer := make(chan *httptest.ResponseRecorder, 1)
			start := func() <-chan *httptest.ResponseRecorder {
				go func() { answer <- rig.send(t, c.key, c.body) }()
				return answer
			}
			if c.key == "end" {
				ready := make(chan struct{})
				resume := make(chan struct{})
				release := sync.OnceFunc(func() { close(resume) })
				defer release()
				rig.served.beforeCloseOwnerLocks = func(ctx context.Context, _ string) {
					close(ready)
					select {
					case <-resume:
					case <-ctx.Done():
					}
				}
				defer func() { rig.served.beforeCloseOwnerLocks = nil }()
				start()
				testwait.Receive(t, "the outage close to settle its documents", ready)
				start = func() <-chan *httptest.ResponseRecorder {
					release()
					return answer
				}
			}
			proveFeedWriterLockOrder(t, rig.database, store.IssueOwner(key), store.ProjectOwner(project), start)
			requireTaken(t, "write outage "+c.key, awaitResponse(t, answer), http.StatusOK)
		})
	}
	requireTaken(t, "replay outage end", rig.send(t, "repeat-end", map[string]any{"action": "end", "item": 1, "effect": 13}), http.StatusOK)
	feeds := feedEvents(t, rig.database, from)
	if len(feeds) != 2 || feeds[0].Write.EventType != "issue.created" || feeds[1].Write.EventType != "issue.closed" {
		t.Fatalf("outage create, join, end and replay produced %+v, want one creation and one close", feeds)
	}
}
