package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type keptIssueRefusal struct {
	name, method, path string
	body               map[string]any
	status             int
	code, text, hidden string
	token              bool
}

func readKeptRefusalState(t *testing.T, database *store.Store) (issues string, events int64) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select md5(string_agg(to_jsonb(i)::text, '' order by i.key)),
		(select count(*) from events where issue_key is not null) from issues i`).Scan(&issues, &events); err != nil {
		t.Fatal(err)
	}
	return issues, events
}

func TestKeptIssueRefusalsHideTheNamesOfIssuesMadePrivate(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			for index, row := range []struct {
				key, parent string
				priority    *int
			}{
				{"PRIV-1", "", new(0)},
				{"PUB-1", "", nil},
				{"PUB-2", "", nil},
				{"PUB-3", "", nil},
				{"PRIV-3", "PUB-3", nil},
				{"PUB-4", "PRIV-3", nil},
				{"PUB-5", "PRIV-1", new(1)},
				{"PUB-6", "PUB-2", nil},
			} {
				seedIssueWriteRow(t, database, row.key, row.parent, "triage", string(rune('A'+index)), row.priority)
			}
			seedExec(t, database, "link the external references", `insert into issue_external_links(issue_key, url, kind) values
				('PRIV-1', 'https://github.com/example/held/issues/1', 'github_issue'),
				('PRIV-1', 'https://github.com/example/held/issues/2', 'github_issue'),
				('PUB-2', 'https://github.com/example/held/pull/2', 'url'),
				('PUB-2', 'https://tracker.example/browse/PRIV-999', 'url')`)
			mounted := newRLSServer(t, database, true, testServerOptions{})
			token := "Bearer " + personalTokenOwnedBy(t, database, "bob", model.ScopePerson)
			send := func(person string, refused keptIssueRefusal) *httptest.ResponseRecorder {
				body := maps.Clone(refused.body)
				path := "/api/" + version + "/issues" + refused.path
				request := withPerson(brokerRequest(t, refused.method, path, body, "", ""), person)
				if refused.token {
					body["actor"] = sessionActor()
					request = brokerRequest(t, refused.method, path, body, token, "")
				}
				request.Header.Set(contracts.IdempotencyKeyHeader, person+"-"+strings.ReplaceAll(refused.name, " ", "-"))
				return mounted.serve(t, request)
			}
			cycle := "ISSUE_CYCLE"
			if version == "v1" {
				cycle = "PARENT_INPUT"
			}
			redacted := []keptIssueRefusal{
				{name: "import held elsewhere", method: http.MethodPost, body: map[string]any{"project": "PUB", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text:   "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project PUB",
					hidden: "example/held#1 is already linked to an issue of another project, so it cannot be imported into project PUB"},
				{name: "ambiguous reference", method: http.MethodPost, body: map[string]any{"project": "PUB", "external": "example/held#2"},
					status: http.StatusBadRequest, code: "AMBIGUOUS_ISSUE_REF",
					text:   `external issue reference "example/held#2" is linked to multiple Dispatch issues: PRIV-1, PUB-2`,
					hidden: `external issue reference "example/held#2" is linked to multiple Dispatch issues: an issue of another project, PUB-2`},
				{name: "link taken", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"external_links": []map[string]string{{"url": "https://github.com/example/held/issues/1"}}},
					status: http.StatusConflict, code: "EXTERNAL_LINK_TAKEN",
					text:   "https://github.com/example/held/issues/1 is already linked from PRIV-1",
					hidden: "https://github.com/example/held/issues/1 is already linked from an issue of another project"},
				{name: "parent cycle", method: http.MethodPatch, path: "/PUB-3", body: map[string]any{"parent": "PUB-4"},
					status: http.StatusConflict, code: cycle,
					text:   "would create a cycle: PUB-3 → PUB-4 → PRIV-3 → PUB-3",
					hidden: "would create a cycle: PUB-3 → PUB-4 → PUB-3"},
				{name: "cleared priority", method: http.MethodPatch, path: "/PUB-5", body: map[string]any{"priority": nil}, token: true,
					status: http.StatusForbidden, code: "OAUTH_SCOPE_REQUIRED",
					text: p0ClearRefusal("PUB-5", "PRIV-1"), hidden: p0ClearRefusal("PUB-5", "an ancestor")},
			}
			unchanged := []keptIssueRefusal{
				{name: "missing parent", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"parent": "PUB-999"},
					status: http.StatusBadRequest, code: "PARENT_INPUT", text: "parent issue PUB-999 not found"},
				{name: "missing blocker", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"blocked_by": []string{"PUB-999"}},
					status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "blocked_by issue PUB-999 not found"},
				{name: "readable cycle", method: http.MethodPatch, path: "/PUB-2", body: map[string]any{"parent": "PUB-6"},
					status: http.StatusConflict, code: cycle, text: "would create a cycle: PUB-2 → PUB-6 → PUB-2"},
				{name: "link that itself reads as a key", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"external_links": []map[string]string{{"url": "https://tracker.example/browse/PRIV-999"}}},
					status: http.StatusConflict, code: "EXTERNAL_LINK_TAKEN", text: "https://tracker.example/browse/PRIV-999 is already linked from PUB-2"},
			}
			first := map[string]string{}
			for _, refused := range slices.Concat(redacted, unchanged) {
				for _, person := range []string{"alice", "bob"} {
					if refused.token && person == "alice" {
						continue
					}
					response := send(person, refused)
					if code, text := refusalOf(t, response); response.Code != refused.status || code != refused.code || text != refused.text || replayed(response) {
						t.Fatalf("%s: %s first answers %d %s; want %d %s %q", person, refused.name, response.Code, response.Body, refused.status, refused.code, refused.text)
					}
					first[person+refused.name] = response.Body.String()
				}
			}
			issues, events := readKeptRefusalState(t, database)
			takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			mounted.awaitWork(t)
			for _, refused := range slices.Concat(redacted, unchanged) {
				if !refused.token {
					if full := send("alice", refused); full.Code != refused.status || !replayed(full) || full.Body.String() != first["alice"+refused.name] {
						t.Errorf("%s changed for a caller who still reads every issue: %d %s", refused.name, full.Code, full.Body)
					}
				}
				limited := send("bob", refused)
				want := refused.text
				if refused.hidden != "" {
					want = refused.hidden
				}
				if code, text := refusalOf(t, limited); limited.Code != refused.status || code != refused.code || text != want || !replayed(limited) {
					t.Errorf("%s replays %d %s; want %d %s %q", refused.name, limited.Code, limited.Body, refused.status, refused.code, want)
				}
				if refused.hidden == "" && limited.Body.String() != first["bob"+refused.name] {
					t.Errorf("%s changed on replay: %s; first %s", refused.name, limited.Body, first["bob"+refused.name])
				}
			}
			seedExec(t, database, "free the external reference the first create named", `delete from issue_external_links where issue_key = 'PRIV-1'`)
			if again := send("bob", redacted[0]); again.Code != http.StatusBadRequest || !replayed(again) {
				t.Errorf("a saved refusal ran again once its reference was free: %d %s", again.Code, again.Body)
			}
			var targets [2]string
			for index, target := range []string{"PRIV-1", "PRIV-999"} {
				refused := keptIssueRefusal{name: "named " + target, method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"parent": target}}
				fresh, again := send("bob", refused), send("bob", refused)
				if fresh.Code != http.StatusBadRequest || !replayed(again) || again.Code != fresh.Code || again.Body.String() != fresh.Body.String() {
					t.Errorf("a refusal of %s changed on replay: %d %s then %d %s", target, fresh.Code, fresh.Body, again.Code, again.Body)
				}
				targets[index] = fmt.Sprintf("%d %s", again.Code, strings.ReplaceAll(again.Body.String(), target, "TARGET"))
			}
			if targets[0] != targets[1] {
				t.Errorf("replays tell a hidden target %s from a missing one %s", targets[0], targets[1])
			}
			if issuesNow, eventsNow := readKeptRefusalState(t, database); issuesNow != issues || eventsNow != events {
				t.Error("a refusal or its replay changed an issue or appended an issue event")
			}
		})
	}
}

func TestKeptChildStatusRefusalsHideIssuesMadePrivate(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject, privateTestProject}})
	parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
	child := rig.issue(t, privateTestProject, "Child that Legion runs", map[string]any{"parent": parent, "labels": []string{"legion"}})
	send := func() *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change", scopedToken,
			map[string]any{"status": "in_progress", "include_children": true})
		request.Header.Set(contracts.IdempotencyKeyHeader, "cascade-before-the-child-is-hidden")
		return rig.serve(request)
	}
	first := send()
	requireChildStatusRefusal(t, first, "STATUS_WRITE_NOT_PERMITTED", strings.ToLower(child)+" stays triage: only a person")
	_, named := refusalOf(t, first)
	rig.makePrivate(t)
	again := send()
	if code, text := refusalOf(t, again); again.Code != http.StatusForbidden || code != "STATUS_WRITE_NOT_PERMITTED" || !replayed(again) ||
		text != strings.Replace(named, child, "an issue of another project", 1) || strings.Contains(again.Body.String(), child) {
		t.Errorf("the replayed cascade refusal: %d %s; first %s", again.Code, again.Body, first.Body)
	}

	kept, err := json.Marshal(errorBody{Code: "STATUS_WRITE_NOT_PERMITTED", Error: child + " stays triage: " + unprovenRoleHolderNotice(child, "architect", "session-1")})
	if err != nil {
		t.Fatal(err)
	}
	mounted := context.WithValue(t.Context(), mountKey{}, &mount{route: &apiRoute{}})
	for _, sees := range [][]string{{brokerTestProject}, {brokerTestProject, privateTestProject}} {
		ctx := withHeldViewer(mounted, model.Viewer{Sees: sees, Open: true, AnyPrivate: true})
		got, changed, err := projectKeptIssueKeys(ctx, rig.database.Pool, http.StatusForbidden, kept)
		if err != nil {
			t.Fatal(err)
		}
		want := string(kept)
		if len(sees) == 1 {
			notice, err := json.Marshal(errorBody{Code: "STATUS_WRITE_NOT_PERMITTED", Error: "an issue of another project stays triage: " + unprovenRoleHolderNotice("an ancestor", "architect", "session-1")})
			if err != nil {
				t.Fatal(err)
			}
			want = string(notice)
		}
		if string(got) != want || changed != (len(sees) == 1) {
			t.Errorf("a viewer of %v replays %s (changed %t), want %s", sees, got, changed, want)
		}
	}
}
