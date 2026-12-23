package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestIssueActivityRespectsTheChildsProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Public parent", nil)
	child := rig.issue(t, privateTestProject, "Child in another project", nil)
	patch := func(fields map[string]any) *httptest.ResponseRecorder {
		return rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, fields)
	}
	requireTaken(t, "link the child", patch(map[string]any{"parent": parent}), http.StatusOK)
	requireTaken(t, "change the child's status", patch(map[string]any{"status": "in_progress"}), http.StatusOK)
	requireTaken(t, "unlink the child", patch(map[string]any{"parent": nil}), http.StatusOK)

	paths := []string{
		"/api/v1/issues/" + parent + "/events",
		"/api/v2/issues/" + parent + "/events",
	}
	tags := make([]string, len(paths))
	assertChild := func(t *testing.T, response *httptest.ResponseRecorder) {
		t.Helper()
		requireTaken(t, "read the visible child's events", response, http.StatusOK)
		for _, text := range []string{child, `"in_progress"`, `"child.added"`, `"child.removed"`, `"child.status"`} {
			if !strings.Contains(response.Body.String(), text) {
				t.Fatalf("visible child activity lacks %q: %s", text, response.Body)
			}
		}
	}
	for i, path := range paths {
		open := rig.send(t, scopedToken, http.MethodGet, path, nil)
		assertChild(t, open)
		tags[i] = open.Header().Get("ETag")
		if tags[i] == "" {
			t.Fatalf("public activity feed %s has no validator", path)
		}
	}
	rig.makePrivate(t)
	requireTaken(t, "read the private child without access",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+child, nil), http.StatusNotFound)
	for i, path := range paths {
		t.Run(path, func(t *testing.T) {
			assertChild(t, rig.asPerson(t, http.MethodGet, path, nil))
			// Losing access does not advance the parent's sequence. A 304 here would
			// tell the client to reuse the formerly public payload.
			request := rig.caller.presenting(t, http.MethodGet, path, scopedToken, nil)
			request.Header.Set("If-None-Match", tags[i])
			conditional := rig.serve(request)
			if conditional.Code != http.StatusOK || conditional.Header().Get("ETag") == tags[i] {
				t.Errorf("after closing the child's project, %s answered %d with ETag %q; want a fresh page",
					path, conditional.Code, conditional.Header().Get("ETag"))
			}
			v2 := strings.HasPrefix(path, "/api/v2/")
			assertParentOnly := func(response *httptest.ResponseRecorder) {
				t.Helper()
				requireTaken(t, "read the parent's visible activity", response, http.StatusOK)
				var items []model.Event
				if v2 {
					page := decodeBody[page[model.Event]](t, response)
					items = page.Items
					if page.Total != 1 {
						t.Errorf("parent-only activity total = %d; want 1", page.Total)
					}
				} else {
					items = decodeBody[[]model.Event](t, response)
				}
				if len(items) != 1 || items[0].Type != "issue.created" ||
					strings.Contains(response.Body.String(), child) || strings.Contains(response.Body.String(), `"in_progress"`) {
					t.Errorf("parent-only activity reader got %s; want only the parent's creation", response.Body)
				}
			}
			assertParentOnly(rig.send(t, scopedToken, http.MethodGet, path, nil))
			assertParentOnly(conditional)
			sort := "?order=desc"
			if v2 {
				sort = "?sort=-seq"
			}
			assertParentOnly(rig.send(t, scopedToken, http.MethodGet, path+sort+"&limit=1", nil))
		})
	}
	batch := "/api/v2/events/pages?issue=" + parent + "&events_limit=1"
	inside := rig.asPerson(t, http.MethodGet, batch, nil)
	if inside.Code != http.StatusOK || !strings.Contains(inside.Body.String(), `"child.removed"`) {
		t.Fatalf("latest activity of the parent for the authorized reader: %d %s", inside.Code, inside.Body)
	}
	outside := rig.send(t, scopedToken, http.MethodGet, batch, nil)
	if outside.Code != http.StatusOK || !strings.Contains(outside.Body.String(), `"issue.created"`) {
		t.Errorf("latest activity in the projected page: got %d %s, want the parent's creation",
			outside.Code, outside.Body)
	}
}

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

// newPrivateProjectRig builds the rig on a server built from serving, each option applied to its
// broker-token verifier's options.
func newPrivateProjectRig(t *testing.T, serving testServerOptions, options ...func(*ciphertoken.Options)) *privateProjectRig {
	t.Helper()
	rig := &privateProjectRig{brokerTokenRig: newBrokerTokenRigOn(t, serving, options...), caller: newBrokerCaller(t)}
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
// transaction of the rig's database.
func (rig *privateProjectRig) makePrivate(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(ctx, tx, rig.deps.Events, privateTestProject, brokerTestPerson, by); err != nil {
		t.Fatalf("give %s to %s: %v", privateTestProject, brokerTestPerson, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, privateTestProject, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", privateTestProject, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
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

func TestIssueChildrenRespectProjectVisibility(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const title = "A private child's own title"
	parent := rig.issue(t, brokerTestProject, "Public parent", nil)
	public := rig.issue(t, brokerTestProject, "Public child", map[string]any{"parent": parent})
	child := rig.issue(t, privateTestProject, title, map[string]any{"parent": parent})
	requireTaken(t, "change the private child's status",
		rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}), http.StatusOK)
	rig.makePrivate(t)

	requireTaken(t, "read the private child without access",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+child, nil), http.StatusNotFound)
	for _, path := range []string{
		"/api/v1/issues/" + parent,
		"/api/v2/issues/" + parent + "?include=children",
		"/api/v2/issues?parent=" + parent,
	} {
		t.Run(path, func(t *testing.T) {
			inside := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "authorized read", inside, http.StatusOK)
			for _, value := range []string{child, title, `"in_progress"`, public} {
				if !strings.Contains(inside.Body.String(), value) {
					t.Fatalf("authorized read lacks %q: %s", value, inside.Body)
				}
			}
			outside := rig.send(t, scopedToken, http.MethodGet, path, nil)
			requireTaken(t, "parent-only read", outside, http.StatusOK)
			for _, value := range []string{child, title, `"in_progress"`} {
				if strings.Contains(outside.Body.String(), value) {
					t.Errorf("parent-only read disclosed %q: %s", value, outside.Body)
				}
			}
			if !strings.Contains(outside.Body.String(), public) {
				t.Errorf("parent-only read lacks the public child: %s", outside.Body)
			}
		})
	}
}

func TestIssueEventsConcealPrivateIssueReferences(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	root := rig.issue(t, privateTestProject, "Private ancestor", nil)
	parent := rig.issue(t, privateTestProject, "Private parent", map[string]any{"parent": root})
	blocker := rig.issue(t, privateTestProject, "Private dependency", nil)
	cited := rig.issue(t, privateTestProject, "Private citation", nil)
	public := rig.issue(t, brokerTestProject, "Public citation and dependency", nil)
	issue := rig.issue(t, brokerTestProject, "Issue with relationships", map[string]any{
		"parent": parent, "blocked_by": []string{blocker, public},
		"spec": fmt.Sprintf("See %s and %s.\n", cited, public),
	})
	rig.makePrivate(t)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/issues/" + issue + "/events"
			read := func(response *httptest.ResponseRecorder) model.IssueEventPayload {
				t.Helper()
				requireTaken(t, "issue events", response, http.StatusOK)
				var rows []feedEvent
				if version == "v1" {
					rows = decodeBody[[]feedEvent](t, response)
				} else {
					rows = decodeBody[struct{ Items []feedEvent }](t, response).Items
				}
				for _, row := range rows {
					if row.Type == "issue.created" {
						var payload model.IssueEventPayload
						if err := json.Unmarshal(row.Payload, &payload); err != nil || payload.Key != issue {
							t.Fatalf("decode issue.created for %s: %s (%v)", issue, row.Payload, err)
						}
						return payload
					}
				}
				t.Fatalf("issue.created for %s missing: %s", issue, response.Body)
				return model.IssueEventPayload{}
			}
			check := func(payload model.IssueEventPayload, authorized bool) {
				t.Helper()
				for _, row := range []struct {
					field string
					found bool
				}{
					{"parent", payload.Parent != nil && *payload.Parent == parent},
					{"ancestors (parent)", slices.Contains(payload.Ancestors, parent)},
					{"ancestors (root)", slices.Contains(payload.Ancestors, root)},
					{"blocked_by", slices.Contains(payload.BlockedBy, blocker)},
					{"needs", slices.Contains(payload.Needs, blocker)},
					{"references_changed", namesReference(payload.ReferencesChanged, "issue", cited)},
				} {
					if row.found != authorized {
						t.Errorf("%s contains a private issue: %t, want %t", row.field, row.found, authorized)
					}
				}
				if !slices.Contains(payload.BlockedBy, public) || !slices.Contains(payload.Needs, public) ||
					!namesReference(payload.ReferencesChanged, "issue", public) {
					t.Errorf("public relationships missing: %+v", payload)
				}
			}
			check(read(rig.asPerson(t, http.MethodGet, path, nil)), true)
			outside := rig.send(t, scopedToken, http.MethodGet, path, nil)
			check(read(outside), false)
			for _, key := range []string{root, parent, blocker, cited} {
				if strings.Contains(outside.Body.String(), key) {
					t.Errorf("issue events disclosed %q", key)
				}
			}
		})
	}
}

func TestGlobalEventReadsRespectProjectVisibility(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	parent := rig.issue(t, brokerTestProject, "Public parent", nil)
	const childTitle = "A private issue title"
	child := rig.issue(t, privateTestProject, childTitle, map[string]any{"parent": parent})
	requireTaken(t, "one-project token can read the child before the project closes",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+child, nil), http.StatusOK)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, authorized bool) *socketClient {
		t.Helper()
		header := asUser(brokerTestPerson)
		if !authorized {
			header = rig.caller.presenting(t, http.MethodGet, "/ws/live", scopedToken, nil).Header
		}
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", header).
			servedBy(rig.database).read()
	}
	after := eventHead(t, rig.database)
	inside, outside := dial(t, true), dial(t, false)
	subscribeEvents(t, inside, "events", nil)
	subscribeEvents(t, outside, "events", nil)
	rig.makePrivate(t)
	requireTaken(t, "read the private child without access",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+child, nil), http.StatusNotFound)
	requireTaken(t, "change the private child's status",
		rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}), http.StatusOK)
	related := rig.issue(t, brokerTestProject, "Visible issue with private dependency", map[string]any{"blocked_by": []string{child}})
	const marker = "Last visible event"
	last := rig.issue(t, brokerTestProject, marker, nil)
	assert := func(t *testing.T, body string, authorized bool) {
		t.Helper()
		for _, value := range []string{child, childTitle, `"in_progress"`, `"child.status"`} {
			if strings.Contains(body, value) != authorized {
				t.Errorf("contains %q = %t, want %t: %s", value, strings.Contains(body, value), authorized, body)
			}
		}
		if !strings.Contains(body, related) || !strings.Contains(body, marker) {
			t.Errorf("visible issue events missing: %s", body)
		}
	}
	readSocket := func(t *testing.T, client *socketClient) string {
		t.Helper()
		var body strings.Builder
		for {
			frame, event := nextEvent(t, client, "events")
			body.Write(frame.Event)
			if event.IssueKey != nil && *event.IssueKey == last && event.Type == "issue.created" {
				return body.String()
			}
		}
	}
	t.Run("live", func(t *testing.T) {
		assert(t, readSocket(t, inside), true)
		assert(t, readSocket(t, outside), false)
	})
	t.Run("replay", func(t *testing.T) {
		for _, authorized := range []bool{true, false} {
			client := dial(t, authorized)
			start := subscribeEventsStart(t, client, "events", &after)
			if !start.ReplayComplete {
				t.Fatalf("resume skipped the backlog: %+v", start)
			}
			assert(t, readSocket(t, client), authorized)
		}
	})
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(base, func(t *testing.T) {
			path := fmt.Sprintf("%s?after=%d", base, after)
			for _, authorized := range []bool{true, false} {
				body := awaitHorizonRead(t, rig.database, path, func() string {
					var response *httptest.ResponseRecorder
					if authorized {
						response = rig.asPerson(t, http.MethodGet, path, nil)
					} else {
						response = rig.send(t, scopedToken, http.MethodGet, path, nil)
					}
					requireTaken(t, path, response, http.StatusOK)
					return response.Body.String()
				}, func(body string) bool { return strings.Contains(body, marker) }, func(body string) string { return body })
				assert(t, body, authorized)
			}
		})
	}
	t.Run("events/pages", func(t *testing.T) {
		path := "/api/v2/events/pages?issue=" + parent + "&issue=" + child + "&issue=" + last
		inside := rig.asPerson(t, http.MethodGet, path, nil)
		requireTaken(t, "authorized event pages", inside, http.StatusOK)
		pages := decodeBody[eventPagesV2](t, inside).Pages
		if len(pages) != 3 || len(pages[0].Events) == 0 || pages[0].Events[0].Type != "child.status" ||
			len(pages[1].Events) == 0 || pages[1].Error != nil || len(pages[2].Events) == 0 {
			t.Fatalf("authorized event pages lack the child's activity: %s", inside.Body)
		}
		outside := rig.send(t, scopedToken, http.MethodGet, path, nil)
		requireTaken(t, "parent-only event pages", outside, http.StatusOK)
		pages = decodeBody[eventPagesV2](t, outside).Pages
		if len(pages) != 3 || len(pages[0].Events) == 0 || len(pages[2].Events) == 0 {
			t.Fatalf("parent-only event pages lack the visible controls: %s", outside.Body)
		}
		if slices.ContainsFunc(pages[0].Events, func(e projectedIssueEventV2) bool { return strings.HasPrefix(e.Type, "child.") }) ||
			len(pages[1].Events) != 0 || pages[1].Error == nil || pages[1].Error.Code != "ISSUE_NOT_FOUND" {
			t.Errorf("parent-only event pages disclosed the child's activity: %s", outside.Body)
		}
	})
}
