package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const invalidProjectGroupName = "a@b.example"

// invalidGroupQueryFault fails a query that receives the invalid group name.
type invalidGroupQueryFault struct{}

func (invalidGroupQueryFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if slices.Contains(data.Args, any(invalidProjectGroupName)) {
		done, cancel := context.WithCancel(ctx)
		cancel()
		return done
	}
	return ctx
}

func (invalidGroupQueryFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestProjectAccessOwnerAndGroups(t *testing.T) {
	t.Parallel()
	const (
		owner   = "owner@example.com"
		other   = "other@example.com"
		limited = "limited@example.com"
		groups  = "/api/v1/access-groups"
	)
	handler, database, deps := newTestServer(t, testServerOptions{tracer: invalidGroupQueryFault{}})
	seedPeople(t, database, owner, other, limited)
	if _, err := database.Pool.Exec(t.Context(), `update people set member_kind = 'restricted' where email = $1`, limited); err != nil {
		t.Fatal(err)
	}
	call := func(t *testing.T, method, target string, body any, login string, status int, code string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, method, target, body, login)
		if got, _ := answerCode(response); response.Code != status || got != code {
			t.Fatalf("%s %s as %s = %d %s, want %d %s", method, target, login, response.Code, response.Body, status, code)
		}
		return response
	}
	project := func(t *testing.T, key string) string {
		t.Helper()
		call(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key, "default_assignee": owner}, owner, http.StatusCreated, "")
		return "/api/v1/projects/" + key + "/access"
	}
	readAccess := func(t *testing.T, path, login string) model.ProjectAccess {
		t.Helper()
		return decodeBody[model.ProjectAccess](t, call(t, http.MethodGet, path, nil, login, http.StatusOK, ""))
	}
	private := func(t *testing.T, key string) {
		t.Helper()
		ctx := t.Context()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, _, err := access.SetVisibility(ctx, tx, deps.Events, key, model.ProjectPrivate, model.Actor{Kind: "user", ID: owner}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	writeGroup := func(t *testing.T, name, login string, members []string, nextOwner string) model.AccessGroup {
		t.Helper()
		body := map[string]any{"members": members}
		if nextOwner != "" {
			body["owner"] = nextOwner
		}
		return decodeBody[model.AccessGroup](t, call(t, http.MethodPut, groups+"/"+name, body, login, http.StatusOK, ""))
	}
	pendingRevocation := func(t *testing.T, login string) bool {
		t.Helper()
		var owed bool
		if err := database.Pool.QueryRow(t.Context(), `select exists(select 1 from machine_login_revocations where email = $1 and done_at is null)`, login).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return owed
	}

	t.Run("project_creation_requires_a_full_default_assignee", func(t *testing.T) {
		const endpoint = "/api/v1/projects"
		input := map[string]string{"key": "CREATE", "name": "Create", "default_assignee": limited}
		refused := call(t, http.MethodPost, endpoint, input, owner, http.StatusBadRequest, "OWNER_NOT_ALLOWED")
		if message := decodeBody[refusalAnswer](t, refused).Error; !strings.Contains(message, "default assignee becomes the project's owner") {
			t.Fatalf("project creation refusal does not explain ownership: %q", message)
		}
		input["default_assignee"] = other
		call(t, http.MethodPost, endpoint, input, owner, http.StatusCreated, "")
		if got := readAccess(t, endpoint+"/CREATE/access", other); got.Owner != other {
			t.Fatalf("project owner = %q, want the default assignee %q", got.Owner, other)
		}
	})

	t.Run("project_creation_refuses_a_default_assignee_who_has_not_signed_in", func(t *testing.T) {
		const preregistered = "preregistered@example.com"
		if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind, signed_in_at) values ($1, 'full', null)`, preregistered); err != nil {
			t.Fatal(err)
		}
		for _, route := range []struct{ endpoint, key string }{
			{"/api/v1/projects", "UNSIGNEDV1"},
			{"/api/v2/projects", "UNSIGNEDV2"},
		} {
			input := map[string]string{"key": route.key, "name": route.key, "default_assignee": preregistered}
			call(t, http.MethodPost, route.endpoint, input, owner, http.StatusBadRequest, "ASSIGNEE_NOT_ALLOWED")
			var exists bool
			if err := database.Pool.QueryRow(t.Context(), `select exists(select 1 from projects where key = $1)`, route.key).Scan(&exists); err != nil {
				t.Fatal(err)
			}
			if exists {
				t.Fatalf("%s created %s despite refusing the default assignee", route.endpoint, route.key)
			}
		}
	})

	t.Run("owner_edits_access_and_person_removal_records_revocation", func(t *testing.T) {
		path := project(t, "EDIT")
		writeGroup(t, "crew", owner, []string{other}, "")
		if initial := readAccess(t, path, owner); initial.Project != "EDIT" || initial.Owner != owner || initial.Visibility != model.ProjectPublic || len(initial.People)+len(initial.Groups) != 0 {
			t.Fatalf("initial access = %+v", initial)
		}
		published, cancel := deps.Events.Subscribe()
		defer cancel()
		person, group := path+"/people/"+limited, path+"/groups/crew"
		for _, edit := range []struct {
			method, target string
			people, groups []string
		}{
			{http.MethodPut, person, []string{limited}, nil},
			{http.MethodPut, group, []string{limited}, []string{"crew"}},
			{http.MethodDelete, person, nil, []string{"crew"}},
			{http.MethodDelete, group, nil, nil},
		} {
			got := decodeBody[model.ProjectAccess](t, call(t, edit.method, edit.target, nil, owner, http.StatusOK, ""))
			if !slices.Equal(got.People, edit.people) || !slices.Equal(got.Groups, edit.groups) {
				t.Fatalf("%s %s access = %+v, want people %v and groups %v", edit.method, edit.target, got, edit.people, edit.groups)
			}
			event := testwait.Receive(t, "the committed project access event", published)
			var committed bool
			if err := database.Pool.QueryRow(t.Context(), `select exists(select 1 from events where id = $1 and project_key = 'EDIT' and type = 'project.access_changed')`, event.ID).Scan(&committed); err != nil || !committed {
				t.Fatalf("published event %d was not found in the store: %v", event.ID, err)
			}
		}
		if got := readAccess(t, path, owner); len(got.People)+len(got.Groups) != 0 {
			t.Fatalf("access after removal = %+v", got)
		}
		if !pendingRevocation(t, limited) {
			t.Fatal("person removal left no pending machine login revocation")
		}
		call(t, http.MethodDelete, groups+"/crew", nil, owner, http.StatusNoContent, "")
	})

	t.Run("invalid_group_removal_is_refused_before_reading_members", func(t *testing.T) {
		path := project(t, "BADGROUP")
		call(t, http.MethodDelete, path+"/groups/"+invalidProjectGroupName, nil, owner, http.StatusBadRequest, "PROJECT_ACCESS_INPUT")
	})

	t.Run("project_owner_transfer_requires_a_signed_in_full_member", func(t *testing.T) {
		path := project(t, "GIVE")
		for _, candidate := range []string{limited, "unsigned@example.com"} {
			call(t, http.MethodPatch, path, map[string]string{"owner": candidate}, owner, http.StatusBadRequest, "OWNER_NOT_ALLOWED")
			if got := readAccess(t, path, owner); got.Owner != owner {
				t.Fatalf("refused transfer to %s changed owner to %q", candidate, got.Owner)
			}
		}
		given := decodeBody[model.ProjectAccess](t, call(t, http.MethodPatch, path, map[string]string{"owner": other}, owner, http.StatusOK, ""))
		if given.Owner != other || readAccess(t, path, other).Owner != other {
			t.Fatalf("transfer did not persist the new owner: %+v", given)
		}
		call(t, http.MethodPatch, path, map[string]string{"owner": owner}, owner, http.StatusForbidden, "PROJECT_OWNER_REQUIRED")
	})

	t.Run("every_project_write_requires_ownership", func(t *testing.T) {
		path := project(t, "LOCKED")
		writeGroup(t, "keep", owner, []string{}, "")
		writeGroup(t, "not-listed", owner, []string{}, "")
		call(t, http.MethodPut, path+"/people/"+limited, nil, owner, http.StatusOK, "")
		call(t, http.MethodPut, path+"/groups/keep", nil, owner, http.StatusOK, "")
		before := readAccess(t, path, other)
		writes := []struct {
			method, target string
			body           any
		}{
			{http.MethodPatch, path, map[string]string{"owner": other}},
			{http.MethodPut, path + "/people/" + other, nil},
			{http.MethodDelete, path + "/people/" + limited, nil},
			{http.MethodPut, path + "/groups/not-listed", nil},
			{http.MethodDelete, path + "/groups/keep", nil},
		}
		for _, write := range writes {
			call(t, write.method, write.target, write.body, other, http.StatusForbidden, "PROJECT_OWNER_REQUIRED")
			if after := readAccess(t, path, owner); !reflect.DeepEqual(after, before) {
				t.Fatalf("refused %s %s changed access from %+v to %+v", write.method, write.target, before, after)
			}
		}
		private(t, "LOCKED")
		call(t, http.MethodGet, path, nil, other, http.StatusNotFound, "PROJECT_NOT_FOUND")
		for _, write := range writes {
			call(t, write.method, write.target, write.body, other, http.StatusNotFound, "PROJECT_NOT_FOUND")
		}
		call(t, http.MethodGet, "/api/v1/projects/MISSING/access", nil, other, http.StatusNotFound, "PROJECT_NOT_FOUND")
		call(t, http.MethodDelete, groups+"/keep", nil, owner, http.StatusNoContent, "")
		call(t, http.MethodDelete, groups+"/not-listed", nil, owner, http.StatusNoContent, "")
	})

	t.Run("visibility_switch_refuses_private_but_allows_public", func(t *testing.T) {
		path := project(t, "SWITCH")
		call(t, http.MethodPatch, path, map[string]string{}, owner, http.StatusBadRequest, "PROJECT_ACCESS_INPUT")
		call(t, http.MethodPatch, path, nil, owner, http.StatusBadRequest, "PROJECT_ACCESS_INPUT")
		call(t, http.MethodPatch, path, map[string]string{"visibility": "hidden"}, owner, http.StatusBadRequest, "PROJECT_ACCESS_INPUT")
		call(t, http.MethodPatch, path, map[string]string{"visibility": model.ProjectPrivate, "owner": other}, owner, http.StatusConflict, "PRIVATE_PROJECTS_OFF")
		if got := readAccess(t, path, owner); got.Visibility != model.ProjectPublic || got.Owner != owner {
			t.Fatalf("refused switch changed access: %+v", got)
		}
		private(t, "SWITCH")
		madePublic := decodeBody[model.ProjectAccess](t, call(t, http.MethodPatch, path, map[string]string{"visibility": model.ProjectPublic}, owner, http.StatusOK, ""))
		if madePublic.Visibility != model.ProjectPublic || readAccess(t, path, other).Visibility != model.ProjectPublic {
			t.Fatalf("switch to public did not persist: %+v", madePublic)
		}
	})

	t.Run("group_lifecycle_pagination_and_owner_checks", func(t *testing.T) {
		if got := writeGroup(t, "alpha", owner, []string{limited}, ""); got.Owner != owner || got.Name != "alpha" || !slices.Equal(got.Members, []string{limited}) {
			t.Fatalf("created group = %+v", got)
		}
		writeGroup(t, "beta", owner, []string{}, "")
		first := decodeBody[page[model.AccessGroup]](t, call(t, http.MethodGet, groups+"?limit=1", nil, owner, http.StatusOK, ""))
		if len(first.Items) != 1 || first.Items[0].Name != "alpha" || first.Total != 2 || first.Limit != 1 || first.Offset != 0 {
			t.Fatalf("first group page = %+v", first)
		}
		second := decodeBody[page[model.AccessGroup]](t, call(t, http.MethodGet, groups+"?limit=1&offset=1", nil, owner, http.StatusOK, ""))
		if len(second.Items) != 1 || second.Items[0].Name != "beta" || second.Total != 2 || second.Limit != 1 || second.Offset != 1 {
			t.Fatalf("second group page = %+v", second)
		}
		for _, query := range []string{"?limit=0", "?limit=101"} {
			call(t, http.MethodGet, groups+query, nil, owner, http.StatusBadRequest, "INVALID_LIMIT")
		}
		call(t, http.MethodGet, groups+"?after=!", nil, owner, http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
		empty := decodeBody[page[model.AccessGroup]](t, call(t, http.MethodGet, groups+"?limit=1&offset=2", nil, owner, http.StatusOK, ""))
		if empty.Items == nil || len(empty.Items) != 0 || empty.Total != 2 || empty.Offset != 2 {
			t.Fatalf("empty group page = %+v", empty)
		}
		call(t, http.MethodGet, groups, nil, limited, http.StatusForbidden, "FULL_MEMBER_REQUIRED")
		alpha := groups + "/alpha"
		call(t, http.MethodPut, alpha, map[string]any{"members": []string{other}}, other, http.StatusForbidden, "GROUP_OWNER_REQUIRED")
		call(t, http.MethodDelete, alpha, nil, other, http.StatusForbidden, "GROUP_OWNER_REQUIRED")
		unchanged := decodeBody[page[model.AccessGroup]](t, call(t, http.MethodGet, groups+"?limit=1", nil, owner, http.StatusOK, ""))
		if !reflect.DeepEqual(unchanged, first) {
			t.Fatalf("refused edits changed the first page from %+v to %+v", first, unchanged)
		}
		if got := writeGroup(t, "alpha", owner, []string{owner, limited}, other); got.Owner != other || !slices.Equal(got.Members, []string{limited, owner}) {
			t.Fatalf("rewritten group = %+v", got)
		}
		call(t, http.MethodDelete, alpha, nil, owner, http.StatusForbidden, "GROUP_OWNER_REQUIRED")
		call(t, http.MethodDelete, alpha, nil, other, http.StatusNoContent, "")
		call(t, http.MethodDelete, groups+"/beta", nil, owner, http.StatusNoContent, "")
		call(t, http.MethodDelete, alpha, nil, other, http.StatusNotFound, "GROUP_NOT_FOUND")
		if gone := decodeBody[page[model.AccessGroup]](t, call(t, http.MethodGet, groups, nil, owner, http.StatusOK, "")); len(gone.Items) != 0 || gone.Total != 0 {
			t.Fatalf("group list after deletes = %+v", gone)
		}
	})

	t.Run("limited_member_cannot_probe_group_names", func(t *testing.T) {
		writeGroup(t, "known", owner, []string{}, "")
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			for _, name := range []string{"known", "unknown"} {
				t.Run(method+"/"+name, func(t *testing.T) {
					var body any
					if method == http.MethodPut {
						body = map[string]any{"members": []string{}}
					}
					call(t, method, groups+"/"+name, body, limited, http.StatusForbidden, "FULL_MEMBER_REQUIRED")
				})
			}
		}
	})

	t.Run("group_removal_revokes_only_lost_access", func(t *testing.T) {
		for _, row := range []struct {
			key, name string
			change    func(t *testing.T, path, name string)
		}{
			{"UNLIST", "unlist_group", func(t *testing.T, path, name string) {
				call(t, http.MethodDelete, path+"/groups/"+name, nil, owner, http.StatusOK, "")
			}},
			{"REPLACE", "replace_members", func(t *testing.T, _, name string) {
				writeGroup(t, name, other, []string{}, "")
			}},
			{"DELETE", "delete_group", func(t *testing.T, _, name string) {
				call(t, http.MethodDelete, groups+"/"+name, nil, other, http.StatusNoContent, "")
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				lost := row.name + "-lost@example.com"
				keeps := row.name + "-keeps@example.com"
				seedPeople(t, database, lost, keeps)
				if _, err := database.Pool.Exec(t.Context(), `update people set member_kind = 'restricted' where email in ($1, $2)`, lost, keeps); err != nil {
					t.Fatal(err)
				}
				path := project(t, row.key)
				writeGroup(t, row.name, other, []string{lost, keeps}, "")
				call(t, http.MethodPut, path+"/groups/"+row.name, nil, owner, http.StatusOK, "")
				// Keep a direct grant in one case. In the others, keep a second group
				// grant to a different person than the one losing access.
				if row.key == "UNLIST" {
					call(t, http.MethodPut, path+"/people/"+keeps, nil, owner, http.StatusOK, "")
				} else {
					private(t, row.key)
					alternate := row.name + "-alternate"
					writeGroup(t, alternate, owner, []string{keeps}, "")
					call(t, http.MethodPut, path+"/groups/"+alternate, nil, owner, http.StatusOK, "")
					call(t, http.MethodGet, path, nil, other, http.StatusNotFound, "PROJECT_NOT_FOUND")
				}
				for _, login := range []string{lost, keeps} {
					readAccess(t, path, login)
					if pendingRevocation(t, login) {
						t.Fatalf("%s owed a machine-login revocation before the group change", login)
					}
				}
				row.change(t, path, row.name)
				call(t, http.MethodGet, path, nil, lost, http.StatusNotFound, "PROJECT_NOT_FOUND")
				readAccess(t, path, keeps)
				if !pendingRevocation(t, lost) {
					t.Errorf("%s lost %s without a pending machine-login revocation", lost, row.key)
				}
				if pendingRevocation(t, keeps) {
					t.Errorf("%s kept access to %s but owes a machine-login revocation", keeps, row.key)
				}
			})
		}
	})

	t.Run("person_removal_keeps_group_access_without_revocation", func(t *testing.T) {
		for _, row := range []struct {
			name, key string
			direct    bool
		}{
			{"listed_by_name_and_through_a_group", "BOTH", true},
			{"listed_through_a_group_only", "GROUPONLY", false},
		} {
			t.Run(row.name, func(t *testing.T) {
				login := row.name + "@example.com"
				seedPeople(t, database, login)
				if _, err := database.Pool.Exec(t.Context(), `update people set member_kind = 'restricted' where email = $1`, login); err != nil {
					t.Fatal(err)
				}
				path := project(t, row.key)
				private(t, row.key)
				writeGroup(t, row.name, owner, []string{login}, "")
				call(t, http.MethodPut, path+"/groups/"+row.name, nil, owner, http.StatusOK, "")
				person := path + "/people/" + login
				if row.direct {
					call(t, http.MethodPut, person, nil, owner, http.StatusOK, "")
				}
				published, cancel := deps.Events.Subscribe()
				defer cancel()
				answer := decodeBody[model.ProjectAccess](t, call(t, http.MethodDelete, person, nil, owner, http.StatusOK, ""))
				if len(answer.People) != 0 || !slices.Equal(answer.Groups, []string{row.name}) {
					t.Fatalf("access after person removal = %+v, want only group %s", answer, row.name)
				}
				if event := testwait.Receive(t, "the person removal event", published); event.Type != "project.access_changed" {
					t.Fatalf("person removal event type = %s, want project.access_changed", event.Type)
				}
				readAccess(t, path, login)
				if pendingRevocation(t, login) {
					t.Fatal("person removal recorded a machine-login revocation despite the remaining group grant")
				}
			})
		}
	})

	t.Run("group_membership_changes_reach_the_limited_members_event_log", func(t *testing.T) {
		const key, name = "GROUPLOG", "event-crew"
		path := project(t, key)
		private(t, key)
		writeGroup(t, name, other, []string{}, "")
		call(t, http.MethodPut, path+"/groups/"+name, nil, owner, http.StatusOK, "")
		call(t, http.MethodGet, path, nil, limited, http.StatusNotFound, "PROJECT_NOT_FOUND")

		type accessEvent struct {
			eventLogRow
			Payload model.ProjectAccessEventPayload `json:"payload"`
		}
		readProjectChanges := func() []accessEvent {
			t.Helper()
			response := call(t, http.MethodGet, "/api/v1/events/log", nil, limited, http.StatusOK, "")
			return slices.DeleteFunc(decodeBody[[]accessEvent](t, response), func(event accessEvent) bool {
				return event.Type != "project.access_changed" || event.Project != key
			})
		}
		writeGroup(t, name, other, []string{limited}, "")
		want := model.ProjectAccessEventPayload{Project: key, Change: "group_members"}
		changes := awaitHorizonRead(t, database, "the limited member's project log with group_members",
			readProjectChanges, func(events []accessEvent) bool {
				return len(events) > 0 && events[len(events)-1].Payload == want
			}, func(events []accessEvent) string { return fmt.Sprintf("%+v", events) })

		writeGroup(t, name, other, []string{limited}, "")
		var appended bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists(select 1 from events where project_key = $1 and type = 'project.access_changed' and id > $2)
		`, key, changes[len(changes)-1].ID).Scan(&appended); err != nil {
			t.Fatalf("read project access events after writing the same group members: %v", err)
		}
		if appended {
			t.Fatal("writing the same group members appended a project access event")
		}
	})

	t.Run("group_admits_a_limited_member_and_delete_sweeps_hidden_lists", func(t *testing.T) {
		path := project(t, "GROUPED")
		private(t, "GROUPED")
		writeGroup(t, "crew", other, []string{limited}, "")
		call(t, http.MethodGet, path, nil, limited, http.StatusNotFound, "PROJECT_NOT_FOUND")
		call(t, http.MethodPut, path+"/groups/crew", nil, owner, http.StatusOK, "")
		if got := readAccess(t, path, limited); !slices.Equal(got.Groups, []string{"crew"}) || len(got.People) != 0 {
			t.Fatalf("limited member's access via crew = %+v", got)
		}
		call(t, http.MethodGet, path, nil, other, http.StatusNotFound, "PROJECT_NOT_FOUND")
		call(t, http.MethodDelete, groups+"/crew", nil, other, http.StatusNoContent, "")
		var leftover int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from project_access where project_key = 'GROUPED' and principal_kind = 'group' and principal = 'crew'`).Scan(&leftover); err != nil || leftover != 0 {
			t.Fatalf("hidden access list retains %d crew entries: %v", leftover, err)
		}
		writeGroup(t, "crew", other, []string{limited}, "")
		call(t, http.MethodGet, path, nil, limited, http.StatusNotFound, "PROJECT_NOT_FOUND")
	})
}
