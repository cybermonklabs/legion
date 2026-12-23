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

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func TestIssueEventsConcealPrivateIssueReferences(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	root := rig.issue(t, privateTestProject, "Private ancestor", nil)
	parent := rig.issue(t, privateTestProject, "Private parent", map[string]any{"parent": root})
	blocker := rig.issue(t, privateTestProject, "Private dependency", nil)
	cited := rig.issue(t, privateTestProject, "Private citation", map[string]any{"spec": "A private document.\n"})
	public := rig.issue(t, brokerTestProject, "Public citation and dependency", map[string]any{"spec": "A public document.\n"})
	issue := rig.issue(t, brokerTestProject, "Issue with relationships", map[string]any{
		"parent": parent, "blocked_by": []string{blocker, public},
		"spec": fmt.Sprintf("See %s and %s. Read dispatch://%s/spec and dispatch://%s/spec.\n", cited, public, cited, public),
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
					{"references_changed artifact", slices.ContainsFunc(payload.ReferencesChanged, func(ref model.ChangedReference) bool {
						return ref.Kind == "artifact" && ref.Ref == "dispatch://"+cited+"/spec"
					})},
				} {
					if row.found != authorized {
						t.Errorf("%s contains a private issue: %t, want %t", row.field, row.found, authorized)
					}
				}
				if !slices.Contains(payload.BlockedBy, public) || !slices.Contains(payload.Needs, public) ||
					!namesReference(payload.ReferencesChanged, "issue", public) ||
					!slices.ContainsFunc(payload.ReferencesChanged, func(ref model.ChangedReference) bool {
						return ref.Kind == "artifact" && ref.Ref == "dispatch://"+public+"/spec"
					}) {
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

func TestIssueReadsConcealPrivateParentAndPriority(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "Parent with priority", map[string]any{"priority": 1})
	const title = "Visible child of the parent"
	child := rig.issue(t, brokerTestProject, title, map[string]any{"parent": parent})
	visibleParent := rig.issue(t, brokerTestProject, "Visible parent with priority", map[string]any{"priority": 2})
	const controlTitle = "Child of the visible parent"
	control := rig.issue(t, brokerTestProject, controlTitle, map[string]any{"parent": visibleParent})
	rig.makePrivate(t)

	type row struct {
		Key              string  `json:"key"`
		Title            string  `json:"title"`
		Priority         *int    `json:"priority"`
		Parent           *string `json:"parent"`
		PriorityFrom     *string `json:"priority_from"`
		ResolvedPriority *int    `json:"resolved_priority"`
	}
	for _, endpoint := range []struct {
		path string
		rows func(*testing.T, *httptest.ResponseRecorder) []row
	}{
		{"/api/v1/issues/" + child, func(t *testing.T, r *httptest.ResponseRecorder) []row { return []row{decodeBody[row](t, r)} }},
		{"/api/v2/issues/" + child, func(t *testing.T, r *httptest.ResponseRecorder) []row { return []row{decodeBody[row](t, r)} }},
		{"/api/v1/issues?project=" + brokerTestProject,
			func(t *testing.T, r *httptest.ResponseRecorder) []row { return decodeBody[[]row](t, r) }},
		{"/api/v1/issues?project=" + brokerTestProject + "&limit=20",
			func(t *testing.T, r *httptest.ResponseRecorder) []row {
				return decodeBody[struct{ Issues []row }](t, r).Issues
			}},
		{"/api/v2/issues?project=" + brokerTestProject,
			func(t *testing.T, r *httptest.ResponseRecorder) []row {
				return decodeBody[struct{ Items []row }](t, r).Items
			}},
		{"/api/v2/projects/" + brokerTestProject + "/issues",
			func(t *testing.T, r *httptest.ResponseRecorder) []row {
				return decodeBody[struct{ Items []row }](t, r).Items
			}},
	} {
		t.Run(endpoint.path, func(t *testing.T) {
			for _, authorized := range []bool{true, false} {
				var response *httptest.ResponseRecorder
				if authorized {
					response = rig.asPerson(t, http.MethodGet, endpoint.path, nil)
				} else {
					response = rig.send(t, scopedToken, http.MethodGet, endpoint.path, nil)
				}
				requireTaken(t, "read the visible child", response, http.StatusOK)
				rows := endpoint.rows(t, response)
				check := func(key, title, parent string, priority int, visible bool) {
					t.Helper()
					at := slices.IndexFunc(rows, func(r row) bool { return r.Key == key })
					if at < 0 || rows[at].Title != title || rows[at].Priority != nil {
						t.Fatalf("missing visible child or its original data (authorized=%t): %s", authorized, response.Body)
					}
					got := rows[at]
					if got.ResolvedPriority == nil || *got.ResolvedPriority != priority {
						t.Errorf("inherited priority changed (authorized=%t): %s", authorized, response.Body)
					}
					if visible {
						if got.Parent == nil || *got.Parent != parent || got.PriorityFrom == nil || *got.PriorityFrom != parent {
							t.Errorf("visible parent or priority source missing (authorized=%t): %s", authorized, response.Body)
						}
					} else if got.Parent != nil || got.PriorityFrom != nil {
						t.Errorf("private parent or priority source disclosed: %s", response.Body)
					}
				}
				check(child, title, parent, 1, authorized)
				if strings.Contains(endpoint.path, "?project=") || strings.Contains(endpoint.path, "/projects/") {
					check(control, controlTitle, visibleParent, 2, true)
				}
			}
		})
	}
}

func TestNearCopyCheckReadsConcealPrivateParent(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "Private parent", nil)
	child := rig.issue(t, brokerTestProject, "Public child", map[string]any{"parent": parent})
	localParent := rig.issue(t, brokerTestProject, "Public parent", nil)
	localChild := rig.issue(t, brokerTestProject, "Another public child", map[string]any{"parent": localParent})
	rig.makePrivate(t)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/v1/near-copy-checks?project=" + brokerTestProject
			if version == "v2" {
				path = "/api/v2/projects/" + brokerTestProject + "/near-copy-checks"
			}
			read := func(path string, authorized bool) *httptest.ResponseRecorder {
				t.Helper()
				var response *httptest.ResponseRecorder
				if authorized {
					response = rig.asPerson(t, http.MethodGet, path, nil)
				} else {
					response = rig.send(t, scopedToken, http.MethodGet, path, nil)
				}
				requireTaken(t, path, response, http.StatusOK)
				return response
			}
			for _, authorized := range []bool{true, false} {
				response := read(path, authorized)
				var rows []model.NearCopyCheck
				if version == "v1" {
					rows = decodeBody[model.NearCopyChecksPage](t, response).Checks
				} else {
					rows = decodeBody[page[model.NearCopyCheck]](t, response).Items
				}
				for _, want := range []struct {
					issue, parent string
					visible       bool
				}{
					{child, parent, authorized},
					{localChild, localParent, true},
				} {
					at := slices.IndexFunc(rows, func(row model.NearCopyCheck) bool { return row.Issue != nil && *row.Issue == want.issue })
					if at < 0 {
						t.Fatalf("missing the visible issue's check for %s: %s", want.issue, response.Body)
					}
					item := read("/api/"+version+"/near-copy-checks/"+rows[at].ID, authorized)
					for _, row := range []model.NearCopyCheck{rows[at], decodeBody[model.NearCopyCheck](t, item)} {
						if row.Issue == nil || *row.Issue != want.issue ||
							want.visible && (row.Parent == nil || *row.Parent != want.parent) ||
							!want.visible && row.Parent != nil {
							t.Errorf("wrong check for %s (authorized=%t): issue=%v parent=%v",
								want.issue, authorized, row.Issue, row.Parent)
						}
					}
				}
			}
		})
	}
}
