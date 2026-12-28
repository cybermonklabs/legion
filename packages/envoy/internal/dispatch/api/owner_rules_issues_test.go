package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type ownerIssueRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
}

func newOwnerIssueRig(t *testing.T, rule bool) ownerIssueRig {
	t.Helper()
	options := testServerOptions{settle: time.Hour}
	if rule {
		options.parentStatusRuleProjects = []string{"PUB", "PRIV"}
	}
	handler, database, deps, _ := newRegisteredTestServer(t, options)
	for _, key := range []string{"PUB", "PRIV"} {
		seedExec(t, database, "seed project", `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, key)
	}
	seedMember(t, database, deps, "alice", "full", "")
	seedMember(t, database, deps, "bob", "full", "")
	return ownerIssueRig{handler: handler, database: database, deps: deps}
}

func (rig ownerIssueRig) issue(t *testing.T, key, parent, status string, priority *int) {
	t.Helper()
	project, _, _ := strings.Cut(key, "-")
	seedExec(t, rig.database, "seed issue", `insert into issues
		(key, project_key, number, title, parent_key, status, closed_at, priority, rank, created_by)
		values ($1, $2, substring($1 from '[0-9]+$')::integer, $1, nullif($3, ''), $4,
			case when $4 = 'done' then now() end, $5, $1, '{"kind":"user","id":"alice"}')`, key, project, parent, status, priority)
}

func (rig ownerIssueRig) hold(t *testing.T, hidden bool) {
	t.Helper()
	if hidden {
		accessWrite(t, rig.database, "hide PRIV from bob", func(tx pgx.Tx) error {
			ctx := context.Background()
			actor := model.Actor{Kind: "user", ID: "alice"}
			if _, _, err := access.SetOwner(ctx, tx, rig.deps.Events, "PRIV", "alice", actor); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, "PRIV", model.ProjectPrivate, actor, noWaitRestriction)
			return err
		})
	}
	holdToProjects(t, rig.database, map[string]string{
		"issues":                        "project_key",
		"events":                        "coalesce(project_key, " + projectOfKeySQL("issue_key") + ")",
		"issue_links":                   "case when " + projectOfKeySQL("target_key") + " = any((select dispatch_viewer_projects())::text[]) then " + projectOfKeySQL("issue_key") + " else '__hidden__' end",
		"issue_resolved":                projectOfKeySQL("issue_key"),
		"delivery_rank_issue_revisions": projectOfKeySQL("issue_key"),
	})
}

func (rig ownerIssueRig) send(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, rig.handler, method, path, body, "bob")
}

func (rig ownerIssueRig) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(), sql, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// requireNoAppendAsTheWriter shows that bob, from whom the issue is hidden, reads no rank revision of it and appends no
// event to it, so a stored event of the issue with its number was appended as the owner.
func (rig ownerIssueRig) requireNoAppendAsTheWriter(t *testing.T, key string, payload model.IssueEventPayload) {
	t.Helper()
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{"PUB"}, Open: true})
	tx, err := storetest.Request(t, rig.database).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var revision *int64
	if err := tx.QueryRow(ctx, `select `+store.IssueRankRevisionOf("$1"), key).Scan(&revision); err != nil || revision != nil {
		t.Errorf("the writer reads rank revision %s of the hidden %s (%v), want none", jsonOf(revision), key, err)
	}
	if event, err := rig.deps.Events.Append(ctx, tx, model.Event{
		IssueKey: &key, Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "bob"}, Payload: payload,
	}); err == nil {
		t.Errorf("the writer's own role appended event %+v to the hidden %s, want a refusal", event, key)
	}
}

func TestOwnerIssueChecksCountHiddenAncestorsAndChildren(t *testing.T) {
	for _, test := range []struct {
		name   string
		rule   bool
		seed   func(*testing.T, ownerIssueRig)
		body   map[string]any
		status int
		code   string
	}{
		{"parent cycle", false, func(t *testing.T, rig ownerIssueRig) {
			rig.issue(t, "PUB-1", "", "triage", nil)
			rig.issue(t, "PRIV-1", "PUB-1", "triage", nil)
			rig.issue(t, "PUB-2", "PRIV-1", "triage", nil)
		}, map[string]any{"parent": "PUB-2"}, http.StatusConflict, "PARENT_INPUT"},
		{"parent depth", false, func(t *testing.T, rig ownerIssueRig) {
			rig.issue(t, "PUB-1", "", "triage", nil)
			parent := ""
			for n := 1; n <= 32; n++ {
				key := fmt.Sprintf("PRIV-%d", n)
				rig.issue(t, key, parent, "triage", nil)
				parent = key
			}
			rig.issue(t, "PUB-2", parent, "triage", nil)
		}, map[string]any{"parent": "PUB-2"}, http.StatusConflict, "PARENT_INPUT"},
		{"wait cycle", false, func(t *testing.T, rig ownerIssueRig) {
			for _, key := range []string{"PUB-1", "PUB-2", "PRIV-1"} {
				rig.issue(t, key, "", "triage", nil)
			}
			seedExec(t, rig.database, "seed hidden wait path", `insert into issue_links (issue_key, kind, target_key) values ('PUB-2', 'blocked_by', 'PRIV-1'), ('PRIV-1', 'blocked_by', 'PUB-1')`)
		}, map[string]any{"blocked_by": []string{"PUB-2"}}, http.StatusConflict, "DEPENDENCY_CYCLE"},
		{"foreign open child", false, func(t *testing.T, rig ownerIssueRig) {
			rig.issue(t, "PUB-1", "", "triage", nil)
			rig.issue(t, "PRIV-1", "PUB-1", "in_progress", nil)
		}, map[string]any{"status": "done", "refuse_open_foreign_children": true}, http.StatusConflict, "FOREIGN_CHILD_OPEN"},
		{"parent status", true, func(t *testing.T, rig ownerIssueRig) {
			rig.issue(t, "PUB-1", "", "triage", nil)
			rig.issue(t, "PRIV-1", "PUB-1", "triage", nil)
		}, map[string]any{"status": "done"}, http.StatusConflict, "PARENT_STATUS_CONFLICT"},
	} {
		for _, hidden := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/hidden=%t", test.name, hidden), func(t *testing.T) {
				rig := newOwnerIssueRig(t, test.rule)
				test.seed(t, rig)
				rig.hold(t, hidden)
				before := rig.count(t, `select count(*) from events where issue_key = 'PUB-1'`)
				response := rig.send(t, http.MethodPatch, "/api/v1/issues/PUB-1", test.body)
				if response.Code != test.status || !strings.Contains(response.Body.String(), `"code":"`+test.code+`"`) {
					t.Fatalf("%d %s, want %d %s", response.Code, response.Body, test.status, test.code)
				}
				if hidden && strings.Contains(response.Body.String(), "PRIV-") {
					t.Errorf("refusal names a hidden issue: %s", response.Body)
				}
				if after := rig.count(t, `select count(*) from events where issue_key = 'PUB-1'`); after != before {
					t.Errorf("refused write appended %d events", after-before)
				}
			})
		}
	}
}

func TestOwnerIssueEventsReachHiddenParentsAndInheritingChildren(t *testing.T) {
	for _, test := range []struct {
		name          string
		parent, child string
		body          map[string]any
		owner, event  string
	}{
		{"child closes", "PRIV-1", "PUB-1", map[string]any{"status": "done"}, "PRIV-1", "child.status"},
		{"child detaches", "PRIV-1", "PUB-1", map[string]any{"parent": nil}, "PRIV-1", "child.removed"},
		{"priority descends", "PUB-1", "PRIV-1", map[string]any{"priority": 2}, "PRIV-1", "issue.updated"},
	} {
		for _, hidden := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/hidden=%t", test.name, hidden), func(t *testing.T) {
				rig := newOwnerIssueRig(t, false)
				rig.issue(t, test.parent, "", "triage", new(1))
				rig.issue(t, test.child, test.parent, "triage", nil)
				seedExec(t, rig.database, "give the hidden issue a rank revision", `insert into delivery_rank_issue_revisions (issue_key, revision)
					values ('PRIV-1', 97) on conflict (issue_key) do update set revision = excluded.revision`)
				rig.hold(t, hidden)
				response := rig.send(t, http.MethodPatch, "/api/v1/issues/PUB-1", test.body)
				requireTaken(t, test.name, response, http.StatusOK)
				if got := rig.count(t, `select count(*) from events where issue_key = $1 and type = $2`, test.owner, test.event); got != 1 {
					t.Fatalf("hidden owner's %s count = %d, want 1", test.event, got)
				}
				if hidden && strings.Contains(response.Body.String(), "PRIV-") {
					t.Errorf("answer names hidden owner: %s", response.Body)
				}
				if test.name == "priority descends" {
					var payload model.IssueEventPayload
					if err := rig.database.Pool.QueryRow(context.Background(), `select payload from events where issue_key = 'PRIV-1' and type = 'issue.updated'`).Scan(&payload); err != nil {
						t.Fatal(err)
					}
					if payload.ResolvedPriority == nil || *payload.ResolvedPriority != 2 || !slices.Contains(payload.Changed, "resolved_priority") {
						t.Errorf("inherited event = %+v, want priority 2 and resolved_priority changed", payload)
					}
					if payload.RankRevision == nil || *payload.RankRevision != 97 {
						t.Errorf("inherited event's rank revision = %s, want the issue's own 97", jsonOf(payload.RankRevision))
					}
					if hidden {
						rig.requireNoAppendAsTheWriter(t, "PRIV-1", payload)
					}
					if got := rig.count(t, `select count(*) from issue_resolved where issue_key = 'PRIV-1' and priority = 2`); got != 1 {
						t.Errorf("hidden stored priority not recomputed")
					}
				}
			})
		}
	}
}

// A writer who replaces the blockers of an issue leaves the ones that it cannot see, and reads no sign of them.
func TestOwnerIssueRecordKeepsHiddenEdges(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			rig := newOwnerIssueRig(t, false)
			rig.issue(t, "PRIV-1", "", "triage", new(1))
			rig.issue(t, "PUB-1", "PRIV-1", "triage", nil)
			seedExec(t, rig.database, "seed held blocker", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-1')`)
			rig.hold(t, hidden)
			response := rig.send(t, http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"title": "Renamed visible work"})
			requireTaken(t, "rename visible issue", response, http.StatusOK)
			var payload model.IssueEventPayload
			if err := rig.database.Pool.QueryRow(context.Background(), `select payload from events where issue_key = 'PUB-1' and type = 'issue.updated' order by id desc limit 1`).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(payload.BlockedBy, "PRIV-1") || payload.ResolvedPriority == nil || *payload.ResolvedPriority != 1 || !slices.ContainsFunc(payload.ReferencesChanged, func(ref model.ChangedReference) bool { return ref.Kind == "issue" && ref.ID == "PRIV-1" }) {
				t.Errorf("stored record lost its hidden edge or priority: %+v", payload)
			}
			response = rig.send(t, http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"blocked_by": []string{}})
			requireTaken(t, "replace the blockers with none", response, http.StatusOK)
			kept := 0
			if hidden {
				kept = 1
				if strings.Contains(response.Body.String(), "PRIV-") {
					t.Errorf("the answer names the hidden blocker: %s", response.Body)
				}
			}
			if got := rig.count(t, `select count(*) from issue_links where issue_key = 'PUB-1'`); got != kept {
				t.Errorf("%d blocker links remain, want %d", got, kept)
			}
		})
	}
}

func TestOwnerIssueP0CheckReadsThroughAHiddenAncestor(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			rig := newOwnerIssueRig(t, false)
			rig.issue(t, "PRIV-1", "", "triage", new(0))
			rig.issue(t, "PUB-2", "PRIV-1", "triage", nil)
			rig.issue(t, "PUB-1", "PUB-2", "triage", new(2))
			token := personalTokenOwnedBy(t, rig.database, "bob", model.ScopePerson)
			rig.hold(t, hidden)
			response := agentRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"priority": nil, "actor": map[string]any{"kind": "session", "id": "owner-rule-test"}}, token)
			requireP0Refusal(t, response)
			if hidden && strings.Contains(response.Body.String(), "PRIV-1") {
				t.Errorf("P0 refusal names hidden ancestor: %s", response.Body)
			}
			if got := rig.count(t, `select count(*) from issues where key = 'PUB-1' and priority = 2`); got != 1 {
				t.Errorf("refused clear changed the priority")
			}
		})
	}
}

func TestOwnerIssueReopenRepairsAHiddenAncestor(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			rig := newOwnerIssueRig(t, true)
			rig.issue(t, "PRIV-1", "", "done", nil)
			rig.issue(t, "PUB-1", "PRIV-1", "done", nil)
			seedExec(t, rig.database, "seed the ancestor's withdrawn ask", `
				insert into asks (id, issue_key, author, question, state, resolution)
				values ('a165999a-f01a-4bcd-a3f3-2f1d96d0eaaa', 'PRIV-1', '{"kind":"user","id":"alice"}',
					'Continue the hidden work?', 'resolved',
					'{"kind":"withdrawn","reason":"Closed with the issue.","actor":{"kind":"user","id":"alice"}}')`)
			seedAskOpenedEvent(t, rig.database, "PRIV-1", "a165999a-f01a-4bcd-a3f3-2f1d96d0eaaa")
			previousLastSeq := issueLastSeq(t, rig.database, "PRIV-1")
			rig.hold(t, hidden)
			holdToProjects(t, rig.database, map[string]string{
				"asks":     projectOfKeySQL("issue_key"),
				"comments": projectOfKeySQL("issue_key"),
			})
			response := rig.send(t, http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"status": "in_progress"})
			requireTaken(t, "reopen the visible child", response, http.StatusOK)
			if hidden && strings.Contains(response.Body.String(), "PRIV-1") {
				t.Errorf("answer names the hidden ancestor: %s", response.Body)
			}
			audience := decodeBody[writeRecipientFields](t, response).Recipients
			if audience == nil {
				t.Fatalf("reopen answer carries no recipients: %s", response.Body)
			}
			if got := rig.count(t, `select count(*) from events where id = any($1::bigint[]) and issue_key = 'PUB-1' and type = 'issue.updated'`, audience.EventIDs); got != 1 {
				t.Errorf("%d visible issue updates captured, want 1", got)
			}
			if hidden {
				if got := rig.count(t, `select count(*) from events where id = any($1::bigint[]) and issue_key = 'PRIV-1'`, audience.EventIDs); got != 0 {
					t.Errorf("%d hidden ancestor events captured, want none", got)
				}
			}
			if got := rig.count(t, `select count(*) from issues where key in ('PUB-1', 'PRIV-1') and status = 'in_progress' and closed_at is null`); got != 2 {
				t.Errorf("%d issues reopened, want both", got)
			}
			if got := rig.count(t, `select count(*) from asks where issue_key = 'PRIV-1' and state = 'open'`); got != 1 {
				t.Errorf("%d hidden asks restored, want 1", got)
			}
			for _, kind := range []string{"issue.updated", "comment.created", "ask.opened"} {
				if got := rig.count(t, `select count(*) from events where issue_key = 'PRIV-1' and type = $1 and seq > $2`, kind, previousLastSeq); got != 1 {
					t.Errorf("%s count on hidden ancestor after sequence %d = %d, want 1", kind, previousLastSeq, got)
				}
			}
		})
	}
}

func TestOwnerIssueCascadeStopsAtAHiddenChild(t *testing.T) {
	rig := newOwnerIssueRig(t, false)
	rig.issue(t, "PUB-1", "", "triage", nil)
	rig.issue(t, "PRIV-1", "PUB-1", "triage", nil)
	rig.issue(t, "PUB-2", "PRIV-1", "triage", nil)
	rig.hold(t, true)
	response := rig.send(t, http.MethodPost, "/api/v1/issues/PUB-1/status-change",
		map[string]any{"status": "todo", "include_children": true})
	requireTaken(t, "change status above a hidden child", response, http.StatusOK)
	if strings.Contains(response.Body.String(), "PRIV-1") || strings.Contains(response.Body.String(), "PUB-2") {
		t.Errorf("cascade answer names a skipped branch: %s", response.Body)
	}
	if got := rig.count(t, `select count(*) from issues where key in ('PRIV-1', 'PUB-2') and status = 'triage'`); got != 2 {
		t.Errorf("cascade left %d skipped issues unchanged, want 2", got)
	}
}

func TestOwnerIssueRankRecordKeepsAHiddenAncestor(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			rig := newOwnerIssueRig(t, false)
			rig.issue(t, "PRIV-1", "", "triage", new(1))
			rig.issue(t, "PUB-1", "", "triage", nil)
			rig.issue(t, "PUB-2", "", "triage", nil)
			rig.issue(t, "PUB-3", "PRIV-1", "triage", nil)
			seedExec(t, rig.database, "seed an equal-rank run", `
				update issues set rank = case when key = 'PUB-1' then 'z' else 'M' end
				where project_key = 'PUB'`)
			rig.hold(t, hidden)
			response := rig.send(t, http.MethodPatch, "/api/v1/issues/PUB-1",
				map[string]any{"rank": map[string]string{"after": "PUB-2", "before": "PUB-3"}})
			requireTaken(t, "move between equal neighbours", response, http.StatusOK)
			var payload model.IssueEventPayload
			if err := rig.database.Pool.QueryRow(context.Background(), `
				select payload from events where issue_key = 'PUB-3' and type = 'issue.updated'
			`).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(payload.Ancestors, []string{"PRIV-1"}) ||
				payload.ResolvedPriority == nil || *payload.ResolvedPriority != 1 ||
				payload.PriorityFrom == nil || *payload.PriorityFrom != "PRIV-1" {
				t.Errorf("rank rewrite record lost its hidden ancestor: %+v", payload)
			}
		})
	}
}

func TestOwnerSpecFormJudgesHiddenDefinitionsAndWithholdsTheirSource(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{specRoots: "PRIV-1", settle: time.Hour})
			rig := ownerIssueRig{handler: handler, database: database, deps: deps}
			for _, key := range []string{"PUB", "PRIV"} {
				seedExec(t, database, "seed project", `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, key)
			}
			seedMember(t, database, deps, "alice", "full", "")
			seedMember(t, database, deps, "bob", "full", "")
			rig.issue(t, "PRIV-1", "", "triage", nil)
			rig.issue(t, "PRIV-2", "PRIV-1", "triage", nil)
			rig.issue(t, "PUB-1", "PRIV-1", "triage", nil)
			defined := uploadFormDocument(t, handler, "PRIV-2", "spec.md", specWithTerms(termLine("session", sessionDefinition)))
			seedExec(t, database, "mark governing spec", `update artifacts set is_primary = true where id = $1`, defined.ID)
			approveFormDocument(t, handler, defined.ID)
			proposed := uploadFormDocument(t, handler, "PUB-1", "spec.md", specWithTerms(termLine("session", otherSession)))
			seedExec(t, database, "mark proposed spec", `update artifacts set is_primary = true where id = $1`, proposed.ID)
			rig.hold(t, hidden)
			holdToProjects(t, database, map[string]string{
				"projects":          "key",
				"artifacts":         "project_key",
				"artifact_versions": "coalesce((select a.project_key from artifacts a where a.id = artifact_id), '__hidden__')",
				"artifact_reviews":  "coalesce((select a.project_key from artifacts a where a.id = artifact_id), '__hidden__')",
			})
			read := rig.send(t, http.MethodGet, "/api/v1/artifacts/"+proposed.ID+"/spec-form?version=1", nil)
			requireTaken(t, "judge visible spec", read, http.StatusOK)
			form := decodeBody[specFormRead](t, read)
			if !form.RefusesApproval || len(form.Findings) != 1 || form.Findings[0].Rule != "term-second-definition" {
				t.Fatalf("hidden definition did not govern the visible spec: %s", read.Body)
			}
			approved := rig.send(t, http.MethodPost, "/api/v1/artifacts/"+proposed.ID+"/reviews", map[string]any{"state": "approved"})
			requireTaken(t, "refuse conflicting visible definition", approved, http.StatusConflict)
			if got := rig.count(t, `select count(*) from artifact_reviews where artifact_id = $1`, proposed.ID); got != 0 {
				t.Errorf("refused approval stored %d reviews", got)
			}
			if hidden {
				if form.Root != nil || len(form.Terms) != 0 {
					t.Errorf("form exposes a hidden root or definition: %s", read.Body)
				}
				for _, response := range []*httptest.ResponseRecorder{read, approved} {
					for _, secret := range []string{"PRIV-1", "PRIV-2", defined.ID, sessionDefinition} {
						if strings.Contains(response.Body.String(), secret) {
							t.Errorf("form exposes %q: %s", secret, response.Body)
						}
					}
				}
			} else if form.Root == nil || *form.Root != "PRIV-1" || len(form.Terms) != 1 || form.Terms[0].Definition != sessionDefinition {
				t.Errorf("public control lost its governing definition: %s", read.Body)
			}
		})
	}
}

func TestOwnerIssueKeyFilterWithholdsHiddenRelationships(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			rig := newOwnerIssueRig(t, false)
			rig.issue(t, "PRIV-1", "", "triage", new(1))
			rig.issue(t, "PUB-1", "PRIV-1", "triage", nil)
			rig.hold(t, hidden)
			holdToProjects(t, rig.database, map[string]string{"projects": "key"})
			response := rig.send(t, http.MethodPatch, "/api/v1/issues/PUB-1", map[string]any{"title": "Visible renamed work"})
			requireTaken(t, "rename visible child", response, http.StatusOK)
			written := decodeBody[model.Issue](t, response)
			if hidden {
				if written.Parent != nil || written.PriorityFrom != nil || strings.Contains(response.Body.String(), "PRIV-1") {
					t.Errorf("write answer exposes a hidden relationship: %s", response.Body)
				}
			} else if written.Parent == nil || *written.Parent != "PRIV-1" || written.PriorityFrom == nil || *written.PriorityFrom != "PRIV-1" {
				t.Errorf("public control lost its relationship: %s", response.Body)
			}
		})
	}
}
