package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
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
	privateTestProject = "PRIV"
	scopedToken        = "a-token-naming-its-own-project"
	namingToken        = "a-token-naming-the-private-project"
	missingIssue       = "NONE-1"
	missingProject     = "NONE"
	missingResult      = "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1d"
)

type privateProjectRig struct {
	*brokerTokenRig
	caller *brokerCaller
}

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

func (rig *privateProjectRig) issue(t *testing.T, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	for name, value := range fields {
		body[name] = value
	}
	return createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
}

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

func (rig *privateProjectRig) send(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.serve(rig.caller.presenting(t, method, path, token, body))
}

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

func TestIssueAnswersNameNoPrivateUnmetBlocker(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	blocker := rig.issue(t, privateTestProject, "Open private blocker", nil)
	issue := rig.issue(t, brokerTestProject, "Visible issue the private blocker holds", map[string]any{"blocked_by": []string{blocker}})
	rename := func(key, title string) *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPatch, "/api/v1/issues/"+issue, scopedToken, map[string]string{"title": title})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.serve(request)
	}
	type eligibility struct {
		Key           string   `json:"key"`
		Eligible      *bool    `json:"eligible"`
		UnmetBlockers []string `json:"unmet_blockers"`
	}
	check := func(what string, got eligibility, unmet []string) {
		t.Helper()
		eligible := "absent"
		if got.Eligible != nil {
			eligible = strconv.FormatBool(*got.Eligible)
		}
		if got.Key != issue || eligible != "false" || !slices.Equal(got.UnmetBlockers, unmet) {
			t.Errorf("%s answers %q with eligible %s and unmet_blockers %#v, want %s with eligible false and unmet_blockers %#v",
				what, got.Key, eligible, got.UnmetBlockers, issue, unmet)
		}
	}

	const readableTitle, privateTitle = "Renamed while its blocker is readable", "Renamed once its blocker is private"
	readableKey, privateKey := uuid.NewString(), uuid.NewString()
	kept := rename(readableKey, readableTitle)
	requireTaken(t, "rename while the blocker's project is readable", kept, http.StatusOK)
	check("the write answer while the blocker is readable", decodeBody[eligibility](t, kept), []string{blocker})
	rig.makePrivate(t)

	written := rename(privateKey, privateTitle)
	requireTaken(t, "rename once the blocker is private", written, http.StatusOK)
	check("the write answer", decodeBody[eligibility](t, written), nil)
	for _, repeat := range []struct{ what, key, title string }{
		{"the repeat of the write made once the blocker is private", privateKey, privateTitle},
		{"the repeat of the write kept while the blocker was readable", readableKey, readableTitle},
	} {
		replayed := rename(repeat.key, repeat.title)
		requireTaken(t, repeat.what, replayed, http.StatusOK)
		if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
			t.Fatalf("%s did not replay its kept answer: %s", repeat.what, replayed.Body)
		}
		check(repeat.what, decodeBody[eligibility](t, replayed), nil)
	}

	dry := rig.send(t, scopedToken, http.MethodPost, "/api/v1/issues/"+issue+"/status-change", map[string]any{"status": "in_progress", "dry_run": true})
	requireTaken(t, "plan the visible issue's status change", dry, http.StatusOK)
	planned := decodeBody[struct {
		Issue   eligibility
		Changed []struct{ Issue *eligibility }
	}](t, dry)
	check("the status change's dry run", planned.Issue, nil)
	for _, entry := range planned.Changed {
		if entry.Issue != nil {
			check("the status change's dry run entry", *entry.Issue, nil)
		}
	}

	for _, endpoint := range []struct {
		path string
		rows func(*testing.T, *httptest.ResponseRecorder) []eligibility
	}{
		{"/api/v1/issues/" + issue, func(t *testing.T, r *httptest.ResponseRecorder) []eligibility {
			return []eligibility{decodeBody[eligibility](t, r)}
		}},
		{"/api/v2/issues/" + issue, func(t *testing.T, r *httptest.ResponseRecorder) []eligibility {
			return []eligibility{decodeBody[eligibility](t, r)}
		}},
		{"/api/v1/issues?project=" + brokerTestProject,
			func(t *testing.T, r *httptest.ResponseRecorder) []eligibility { return decodeBody[[]eligibility](t, r) }},
		{"/api/v1/issues?project=" + brokerTestProject + "&limit=20",
			func(t *testing.T, r *httptest.ResponseRecorder) []eligibility {
				return decodeBody[struct{ Issues []eligibility }](t, r).Issues
			}},
		{"/api/v2/issues?project=" + brokerTestProject,
			func(t *testing.T, r *httptest.ResponseRecorder) []eligibility {
				return decodeBody[struct{ Items []eligibility }](t, r).Items
			}},
		{"/api/v2/projects/" + brokerTestProject + "/issues",
			func(t *testing.T, r *httptest.ResponseRecorder) []eligibility {
				return decodeBody[struct{ Items []eligibility }](t, r).Items
			}},
	} {
		for _, authorized := range []bool{true, false} {
			var response *httptest.ResponseRecorder
			var unmet []string
			if authorized {
				response, unmet = rig.asPerson(t, http.MethodGet, endpoint.path, nil), []string{blocker}
			} else {
				response = rig.send(t, scopedToken, http.MethodGet, endpoint.path, nil)
			}
			what := fmt.Sprintf("%s (authorized=%t)", endpoint.path, authorized)
			requireTaken(t, what, response, http.StatusOK)
			rows := endpoint.rows(t, response)
			at := slices.IndexFunc(rows, func(row eligibility) bool { return row.Key == issue })
			if at < 0 {
				t.Fatalf("%s does not list %s: %s", what, issue, response.Body)
			}
			check(what, rows[at], unmet)
		}
	}
}

func TestAnEligibilityChangeNamesDispatchAndNotTheBlockersCloser(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	blocker := rig.issue(t, privateTestProject, "Private blocker its own project closes", nil)
	dependent := rig.issue(t, brokerTestProject, "Visible dependent of the private blocker", map[string]any{"blocked_by": []string{blocker}})
	rig.makePrivate(t)
	requireTaken(t, "close the private blocker as a member of its project",
		rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{"status": "done"}), http.StatusOK)
	type event struct {
		Type    string          `json:"type"`
		Actor   model.Actor     `json:"actor"`
		Payload json.RawMessage `json:"payload"`
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + dependent + "/events"
		response := rig.send(t, scopedToken, http.MethodGet, path, nil)
		requireTaken(t, "read the dependent's events", response, http.StatusOK)
		var rows []event
		if version == "v1" {
			rows = decodeBody[[]event](t, response)
		} else {
			rows = decodeBody[struct{ Items []event }](t, response).Items
		}
		at := slices.IndexFunc(rows, func(row event) bool { return row.Type == model.IssueEligibilityChangedEventType })
		if at < 0 {
			t.Fatalf("%s holds no %s after the close of %s: %s", path, model.IssueEligibilityChangedEventType, blocker, response.Body)
		}
		if got := rows[at].Actor; got.Kind != issueEligibilityActor.Kind || got.ID != issueEligibilityActor.ID {
			t.Errorf("%s shows its %s by %s %q, want Dispatch's own actor %s %q: the closer is a person of the hidden blocker's project",
				path, model.IssueEligibilityChangedEventType, got.Kind, got.ID, issueEligibilityActor.Kind, issueEligibilityActor.ID)
		}
	}
}

func TestARankOrderChangeNamesDispatchAndNotTheHiddenWriter(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	blocker := rig.issue(t, privateTestProject, "Private blocker its own project closes", nil)
	waiting := rig.issue(t, brokerTestProject, "Visible issue in todo", nil)
	active := rig.issue(t, brokerTestProject, "Visible active issue the private blocker holds", map[string]any{"blocked_by": []string{blocker}})
	setBoardRank(t, rig.database, waiting, "m")
	setBoardRank(t, rig.database, active, "m")
	seedExec(t, rig.database, "the visible pair to todo and in_progress",
		`update issues set status = case when key = $1 then 'todo' else 'in_progress' end where key = any($2)`, waiting, []string{waiting, active})
	rig.makePrivate(t)
	requireTaken(t, "close the private blocker as a member of its project",
		rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{"status": "done"}), http.StatusOK)

	response := rig.send(t, scopedToken, http.MethodGet, "/api/v1/events/log", nil)
	requireTaken(t, "read the event log", response, http.StatusOK)
	type event struct {
		Type    string      `json:"type"`
		Project string      `json:"project"`
		Actor   model.Actor `json:"actor"`
		Payload struct {
			RankOrder *model.ProjectRankOrder `json:"rank_order"`
		} `json:"payload"`
	}
	var published *event
	for _, row := range decodeBody[[]event](t, response) {
		if row.Type == "project.updated" && row.Project == brokerTestProject && row.Payload.RankOrder != nil {
			published = &row
		}
	}
	if published == nil || !slices.Equal(published.Payload.RankOrder.Keys, []string{active, waiting}) {
		t.Fatalf("the visible reader's log holds the order publication %+v of %s, want the order [%s %s] the close of %s left: %s",
			published, brokerTestProject, active, waiting, blocker, response.Body)
	}
	if dispatch := (model.Actor{Kind: "system", ID: "dispatch"}); published.Actor.Kind != dispatch.Kind || published.Actor.ID != dispatch.ID {
		t.Errorf("the order publication of %s is by %s %q, want Dispatch's own actor %s %q: the writer is a person of the hidden blocker's project",
			brokerTestProject, published.Actor.Kind, published.Actor.ID, dispatch.Kind, dispatch.ID)
	}
	if slices.ContainsFunc(published.Payload.RankOrder.Keys, func(key string) bool { return !strings.HasPrefix(key, brokerTestProject+"-") }) {
		t.Errorf("the order publication of %s names %v, want only its own issues", brokerTestProject, published.Payload.RankOrder.Keys)
	}
}

func TestIssueWriteAnswersConcealPrivateParentAndPriority(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "Private parent with priority", map[string]any{"priority": 1})
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		for _, authorized := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/authorized=%t", version, authorized), func(t *testing.T) {
				child := rig.issue(t, brokerTestProject, "Public child "+t.Name(), map[string]any{"parent": parent})
				path := "/api/" + version + "/issues/" + child
				send := func(method, path string, body any) *httptest.ResponseRecorder {
					if authorized {
						return rig.asPerson(t, method, path, body)
					}
					return rig.send(t, scopedToken, method, path, body)
				}
				check := func(what string, issue model.Issue) {
					t.Helper()
					if issue.Key != child || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 {
						t.Errorf("%s lost the visible child or its inherited priority: %+v", what, issue)
					}
					if authorized {
						if issue.Parent == nil || *issue.Parent != parent || issue.PriorityFrom == nil || *issue.PriorityFrom != parent {
							t.Errorf("%s lost the authorized parent or priority source: %+v", what, issue)
						}
					} else if issue.Parent != nil || issue.PriorityFrom != nil {
						t.Errorf("%s disclosed the private parent or priority source: %+v", what, issue)
					}
				}
				patched := send(http.MethodPatch, path, map[string]any{"title": "Visible renamed child " + t.Name()})
				requireTaken(t, "patch the visible issue", patched, http.StatusOK)
				check("patch", decodeBody[model.Issue](t, patched))

				method := http.MethodPost
				if version == "v2" {
					method = http.MethodPut
				}
				claimed := send(method, path+"/claim", map[string]any{})
				requireTaken(t, "claim the visible issue", claimed, http.StatusOK)
				check("claim", decodeBody[model.Issue](t, claimed))

				method, statusPath := http.MethodPost, path+"/status-change"
				if version == "v2" {
					method, statusPath = http.MethodPatch, path
				}
				dry := send(method, statusPath, map[string]any{"status": "in_progress", "dry_run": true})
				requireTaken(t, "plan the visible issue's status change", dry, http.StatusOK)
				checkStatus := func(what string, response *httptest.ResponseRecorder) {
					t.Helper()
					got := decodeBody[statusChangeAnswer](t, response)
					check(what, got.Issue)
					if len(got.Changed) != 1 || got.Changed[0].Key != child {
						t.Errorf("%s lost the visible status-change entry: %s", what, response.Body)
						return
					}
					entry := got.Changed[0]
					if authorized && (entry.Parent == nil || *entry.Parent != parent) || !authorized && entry.Parent != nil {
						t.Errorf("%s has the wrong parent in the status-change entry: %s", what, response.Body)
					}
					if entry.Issue != nil {
						check(what+" changed issue", *entry.Issue)
					}
				}
				checkStatus("dry run", dry)
				body := map[string]any{"status": "in_progress", "include_children": true}
				if authorized {
					changed := send(method, statusPath, body)
					requireTaken(t, "change the visible issue's status", changed, http.StatusOK)
					checkStatus("status change", changed)
					return
				}
				key := uuid.NewString()
				for _, repeat := range []bool{false, true} {
					request := rig.caller.presenting(t, method, statusPath, scopedToken, body)
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
					changed := rig.serve(request)
					requireTaken(t, "change the visible issue's status", changed, http.StatusOK)
					if replayed := changed.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"; replayed != repeat {
						t.Errorf("status change replayed = %t, want %t", replayed, repeat)
					}
					checkStatus(fmt.Sprintf("status change (replay=%t)", repeat), changed)
				}
			})
		}
	}
}

func TestCommittedIssueReplyOmitsUnverifiedRelationships(t *testing.T) {
	t.Parallel()
	lost := &failingStatement{marker: "select k.key from unnest($1::text[]) with ordinality"}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: lost})
	parent := rig.issue(t, privateTestProject, "Parent with priority", map[string]any{"priority": 1})
	patched := rig.issue(t, brokerTestProject, "Child to rename", map[string]any{"parent": parent})
	moved := rig.issue(t, brokerTestProject, "Child to start", map[string]any{"parent": parent})
	rig.makePrivate(t)
	for _, tc := range []struct {
		name, issue, method, path string
		body                      map[string]any
		wantTitle, wantStatus     string
	}{
		{"patch", patched, http.MethodPatch, "/api/v1/issues/" + patched,
			map[string]any{"title": "Renamed child"}, "Renamed child", "triage"},
		{"status change", moved, http.MethodPost, "/api/v1/issues/" + moved + "/status-change",
			map[string]any{"status": "in_progress"}, "Child to start", "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := lost.failed.Load()
			answer := rig.send(t, scopedToken, tc.method, tc.path, tc.body)
			if lost.failed.Load() == before {
				t.Fatal("the relationship visibility query did not encounter the injected failure")
			}
			stored := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+tc.issue, nil)
			requireTaken(t, "read the committed change", stored, http.StatusOK)
			if got := decodeBody[model.Issue](t, stored); got.Title != tc.wantTitle || got.Status != tc.wantStatus {
				t.Fatalf("the write did not commit before the query failure: %s", stored.Body)
			}
			requireTaken(t, "answer the committed write", answer, http.StatusOK)
			if strings.Contains(answer.Body.String(), parent) {
				t.Errorf("the reply disclosed an unverified relationship: %s", answer.Body)
			}
			issue := decodeBody[model.Issue](t, answer)
			if tc.method == http.MethodPost {
				issue = decodeBody[statusChangeAnswer](t, answer).Issue
			}
			if issue.Key != tc.issue || issue.Title != tc.wantTitle || issue.Status != tc.wantStatus ||
				issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 || issue.Parent != nil || issue.PriorityFrom != nil {
				t.Errorf("the reply did not keep the committed issue and inherited priority: %s", answer.Body)
			}
		})
	}
}

func TestKeptIssueWriteAnswersMaskAParentMadePrivate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, version string
		body          map[string]any
	}{
		{"patch", "v1", map[string]any{"title": "Renamed visible child"}},
		{"status dry run", "v2", map[string]any{"status": "in_progress", "dry_run": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			parent := rig.issue(t, privateTestProject, "Parent with priority", map[string]any{"priority": 1})
			child := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": parent})
			path := "/api/" + tc.version + "/issues/" + child
			insideKey, outsideKey := uuid.NewString(), uuid.NewString()
			inside := func() *httptest.ResponseRecorder {
				body, err := json.Marshal(tc.body)
				if err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(string(body)))
				request.Header = asUser(brokerTestPerson)
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, insideKey)
				return rig.serve(request)
			}
			outside := func() *httptest.ResponseRecorder {
				request := rig.caller.presenting(t, http.MethodPatch, path, scopedToken, tc.body)
				request.Header.Set(contracts.IdempotencyKeyHeader, outsideKey)
				return rig.serve(request)
			}
			full, public := inside(), outside()
			requireTaken(t, "keep the authorized answer", full, http.StatusOK)
			requireTaken(t, "keep the answer while the parent is public", public, http.StatusOK)
			if !strings.Contains(public.Body.String(), parent) {
				t.Fatalf("the first scoped answer did not carry the public parent: %s", public.Body)
			}

			rig.makePrivate(t)
			requireTaken(t, "the parent is now inaccessible",
				rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
			replayedFull, replayedScoped := inside(), outside()
			for _, response := range []*httptest.ResponseRecorder{replayedFull, replayedScoped} {
				requireTaken(t, "replay the kept write answer", response, http.StatusOK)
				if response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Fatalf("the request did not replay its kept answer: %s", response.Body)
				}
			}
			if replayedFull.Body.String() != full.Body.String() {
				t.Errorf("the authorized replay changed: %s", replayedFull.Body)
			}
			if strings.Contains(replayedScoped.Body.String(), parent) {
				t.Errorf("the kept answer names the now-private parent: %s", replayedScoped.Body)
			}
			issue := decodeBody[model.Issue](t, replayedScoped)
			if tc.version == "v2" {
				answer := decodeBody[statusChangeAnswer](t, replayedScoped)
				issue = answer.Issue
				if len(answer.Changed) != 1 || answer.Changed[0].Key != child || answer.Changed[0].Parent != nil {
					t.Errorf("the scoped replay lost or failed to project the visible plan entry: %s", replayedScoped.Body)
				}
			}
			if issue.Key != child || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 ||
				issue.Parent != nil || issue.PriorityFrom != nil {
				t.Errorf("the scoped replay changed the visible issue or exposed its priority source: %s", replayedScoped.Body)
			}
		})
	}
}

func TestKeptIssueReplyOmitsUnverifiedRelationships(t *testing.T) {
	t.Parallel()
	lost := &failingStatement{marker: "select k.key from unnest($1::text[]) with ordinality"}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: lost})
	parent := rig.issue(t, privateTestProject, "Public parent at the original write", map[string]any{"priority": 1})
	child := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": parent})
	path := "/api/v1/issues/" + child
	key := uuid.NewString()
	send := func() *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPatch, path, scopedToken, map[string]string{"title": "Renamed child"})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.serve(request)
	}
	initial := send()
	requireTaken(t, "keep the original issue answer", initial, http.StatusOK)
	if !strings.Contains(initial.Body.String(), parent) {
		t.Fatalf("the original answer did not hold the public parent: %s", initial.Body)
	}
	rig.makePrivate(t)
	before := lost.failed.Load()
	replayed := send()
	if lost.failed.Load() != before+1 {
		t.Fatalf("injected visibility lookup failures during replay: %d, want 1", lost.failed.Load()-before)
	}
	if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("the request did not replay its kept answer: %s", replayed.Body)
	}
	requireTaken(t, "replay the committed issue answer", replayed, http.StatusOK)
	issue := decodeBody[model.Issue](t, replayed)
	if issue.Key != child || issue.Title != "Renamed child" || issue.ResolvedPriority == nil ||
		*issue.ResolvedPriority != 1 || issue.Parent != nil || issue.PriorityFrom != nil {
		t.Errorf("the kept reply lost the committed issue or named its unverified priority source or parent: %s", replayed.Body)
	}
}

func TestKeptConflictOmitsUnverifiedBlockers(t *testing.T) {
	t.Parallel()
	lost := &failingStatement{marker: "select k.key from unnest($1::text[]) with ordinality"}
	rig := newPrivateProjectRig(t, testServerOptions{
		tracer: lost, parentStatusRuleProjects: []string{brokerTestProject, privateTestProject},
	})
	parent := rig.issue(t, brokerTestProject, "Parent to close", nil)
	const title = "Open child whose access must be checked"
	child := rig.issue(t, privateTestProject, title, map[string]any{"parent": parent})
	key := uuid.NewString()
	send := func() *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPatch, "/api/v1/issues/"+parent, scopedToken, map[string]string{"status": "done"})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.serve(request)
	}
	initial := send()
	requireParentStatusConflict(t, "keep the original conflict", initial, child)
	rig.makePrivate(t)
	before := lost.failed.Load()
	replayed := send()
	if lost.failed.Load() != before+1 {
		t.Fatalf("injected visibility lookup failures during replay: %d, want 1", lost.failed.Load()-before)
	}
	if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("the request did not replay its kept refusal: %s", replayed.Body)
	}
	requireTaken(t, "replay the kept conflict without unverified blockers", replayed, http.StatusConflict)
	got := decodeBody[parentStatusConflictBody](t, replayed)
	if got.Code != "PARENT_STATUS_CONFLICT" || len(got.Issues) != 0 ||
		strings.Contains(replayed.Body.String(), child) || strings.Contains(replayed.Body.String(), title) {
		t.Errorf("the kept refusal lost its code or included unverified details: %s", replayed.Body)
	}
}

func TestKeptParentStatusConflictDoesNotNameAPrivateChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, suffix, body, code string
	}{
		{"patch", http.MethodPatch, "", `{"status":"done"}`, "PARENT_STATUS_CONFLICT"},
		{"status change", http.MethodPost, "/status-change", `{"status":"done","dry_run":true}`, "PARENT_STATUS_CONFLICT"},
		{"foreign child", http.MethodPatch, "", `{"status":"done","refuse_open_foreign_children":true}`, "FOREIGN_CHILD_OPEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testServerOptions{}
			if tc.code == "PARENT_STATUS_CONFLICT" {
				opts.parentStatusRuleProjects = []string{brokerTestProject, privateTestProject}
			}
			rig := newPrivateProjectRig(t, opts)
			visibleProject := brokerTestProject
			if tc.code == "FOREIGN_CHILD_OPEN" {
				visibleProject = "OPEN"
				requireTaken(t, "create the other public project",
					rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": visibleProject, "name": visibleProject}), http.StatusCreated)
			}
			parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
			visible := rig.issue(t, visibleProject, "Visible open child", map[string]any{"parent": parent})
			const hiddenTitle = "Open child whose project closes"
			hidden := rig.issue(t, privateTestProject, hiddenTitle, map[string]any{"parent": parent})
			setIssueStatus(t, rig.handler, hidden, "in_progress")
			path := "/api/v1/issues/" + parent + tc.suffix
			insideKey, outsideKey := uuid.NewString(), uuid.NewString()
			inside := func() *httptest.ResponseRecorder {
				request := httptest.NewRequest(tc.method, path, strings.NewReader(tc.body))
				request.Header = asUser(brokerTestPerson)
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, insideKey)
				return rig.serve(request)
			}
			outside := func() *httptest.ResponseRecorder {
				request := rig.caller.presenting(t, tc.method, path, scopedToken, json.RawMessage(tc.body))
				request.Header.Set(contracts.IdempotencyKeyHeader, outsideKey)
				return rig.serve(request)
			}
			checkConflict := func(response *httptest.ResponseRecorder, keys ...string) {
				t.Helper()
				requireTaken(t, "parent status conflict", response, http.StatusConflict)
				answer := decodeBody[parentStatusConflictBody](t, response)
				if answer.Code != tc.code || len(answer.Issues) != len(keys) {
					t.Errorf("wrong conflict shape: %s", response.Body)
				}
				for _, key := range keys {
					if !slices.ContainsFunc(answer.Issues, func(issue parentStatusConflictIssue) bool { return issue.Key == key }) ||
						!strings.Contains(answer.Error, key) {
						t.Errorf("conflict lost the visible issue %s: %s", key, response.Body)
					}
				}
			}
			authorized, public := inside(), outside()
			checkConflict(authorized, hidden, visible)
			checkConflict(public, hidden, visible)
			if answer := decodeBody[parentStatusConflictBody](t, public); !strings.Contains(answer.Error, "in_progress") {
				t.Fatalf("the first scoped conflict did not carry the private-to-be detail: %s", public.Body)
			}
			rig.makePrivate(t)
			requireTaken(t, "read the hidden child after revocation",
				rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+hidden, nil), http.StatusNotFound)
			fullReplay, scopedReplay := inside(), outside()
			for _, response := range []*httptest.ResponseRecorder{fullReplay, scopedReplay} {
				if response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Fatalf("the request did not replay its kept conflict: %s", response.Body)
				}
			}
			if fullReplay.Body.String() != authorized.Body.String() {
				t.Errorf("the authorized conflict changed on replay: %s", fullReplay.Body)
			}
			checkConflict(scopedReplay, visible)
			if strings.Contains(scopedReplay.Body.String(), hidden) || strings.Contains(scopedReplay.Body.String(), hiddenTitle) ||
				strings.Contains(decodeBody[parentStatusConflictBody](t, scopedReplay).Error, "in_progress") {
				t.Errorf("the replay disclosed the hidden child's key, title or status: %s", scopedReplay.Body)
			}
		})
	}
}

func TestKeptConflictMasksAnIssueNamedOnlyInItsReason(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	visible := rig.issue(t, brokerTestProject, "Visible blocker", nil)
	hidden := rig.issue(t, privateTestProject, "Private change subject", nil)
	rig.makePrivate(t)
	conflict := (&parentStatusConflict{issues: []parentStatusConflictIssue{{
		Key: visible, Title: "Visible blocker", Status: "done", Relation: relationParent, of: hidden, reason: "is done",
	}}}).body("PARENT_STATUS_CONFLICT")
	original, err := json.Marshal(conflict)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conflict.Error, hidden) || conflict.Issues[0].Key == hidden {
		t.Fatal("the generated fixture must carry the hidden address only in its reason")
	}
	route := &mount{route: &apiRoute{routeRow: routeRow{Shape: routeShape{
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: parentStatusConflictBody{}}},
	}}}}
	ctx := context.WithValue(t.Context(), mountKey{}, route)
	for _, authorized := range []bool{true, false} {
		sees := []string{brokerTestProject}
		if authorized {
			sees = append(sees, privateTestProject)
		}
		ctx := withHeldViewer(ctx, model.Viewer{Sees: sees, Open: true, AnyPrivate: true})
		got, changed, err := projectKeptIssueKeys(ctx, rig.database.Pool, http.StatusConflict, original)
		if err != nil {
			t.Fatal(err)
		}
		if authorized {
			if changed || string(got) != string(original) {
				t.Errorf("authorized replay changed: %s", got)
			}
		} else if !changed || strings.Contains(string(got), hidden) || !strings.Contains(string(got), visible) {
			t.Errorf("replay kept a hidden address in the reason or lost the visible blocker: %s", got)
		}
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
