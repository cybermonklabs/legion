package api

import (
	"context"
	"encoding/json"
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
	code, text         string
	token              bool
}

func requireWithheldRefusal(t *testing.T, name string, response *httptest.ResponseRecorder, status int, code, changed string) {
	t.Helper()
	want, err := json.Marshal(withheldRefusal{Code: code, Error: keptRefusalWithheld, Changed: json.RawMessage(changed)})
	if err != nil {
		t.Fatal(err)
	}
	if response.Code != status || !replayed(response) || strings.TrimSpace(response.Body.String()) != string(want) {
		t.Errorf("%s replays %d %s; want %d %s", name, response.Code, response.Body, status, want)
	}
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
				('PUB-2', 'https://tracker.example/browse/PRIV-999', 'url'),
				('PUB-2', 'https://tracker.example/ferry', 'url')`)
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
			withheld := []keptIssueRefusal{
				{name: "import held elsewhere", method: http.MethodPost, body: map[string]any{"project": "PUB", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text: "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project PUB"},
				{name: "import into no project", method: http.MethodPost, body: map[string]any{"project": "bad", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text: "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project bad"},
				{name: "import into a lowercase project", method: http.MethodPost, body: map[string]any{"project": "pub", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text: "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project pub"},
				{name: "import into two lines", method: http.MethodPost, body: map[string]any{"project": "PUB\nPUB", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text: "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project PUB\nPUB"},
				{name: "import into a copied ending", method: http.MethodPost, body: map[string]any{
					"project": "x is already linked to PUB-1 of project PUB, so it cannot be imported into project PUB", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text: "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project " +
						"x is already linked to PUB-1 of project PUB, so it cannot be imported into project PUB"},
				{name: "ambiguous reference", method: http.MethodPost, body: map[string]any{"project": "PUB", "external": "example/held#2"},
					status: http.StatusBadRequest, code: "AMBIGUOUS_ISSUE_REF",
					text: `external issue reference "example/held#2" is linked to multiple Dispatch issues: PRIV-1, PUB-2`},
				{name: "link taken", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"external_links": []map[string]string{{"url": "https://github.com/example/held/issues/1"}}},
					status: http.StatusConflict, code: "EXTERNAL_LINK_TAKEN",
					text: "https://github.com/example/held/issues/1 is already linked from PRIV-1"},
				{name: "parent cycle", method: http.MethodPatch, path: "/PUB-3", body: map[string]any{"parent": "PUB-4"},
					status: http.StatusConflict, code: cycle,
					text: "would create a cycle: PUB-3 → PUB-4 → PRIV-3 → PUB-3"},
				{name: "cleared priority", method: http.MethodPatch, path: "/PUB-5", body: map[string]any{"priority": nil}, token: true,
					status: http.StatusForbidden, code: "OAUTH_SCOPE_REQUIRED",
					text: p0ClearRefusal("PUB-5", "PRIV-1")},
			}
			missing := []keptIssueRefusal{
				{name: "missing parent", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"parent": "PUB-999"},
					status: http.StatusBadRequest, code: "PARENT_INPUT", text: "parent issue PUB-999 not found"},
				{name: "missing blocker", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"blocked_by": []string{"PUB-999"}},
					status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "blocked_by issue PUB-999 not found"},
				{name: "link that itself reads as a key", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"external_links": []map[string]string{{"url": "https://tracker.example/browse/PRIV-999"}}},
					status: http.StatusConflict, code: "EXTERNAL_LINK_TAKEN", text: "https://tracker.example/browse/PRIV-999 is already linked from PUB-2"},
			}
			unchanged := []keptIssueRefusal{
				{name: "readable cycle", method: http.MethodPatch, path: "/PUB-2", body: map[string]any{"parent": "PUB-6"},
					status: http.StatusConflict, code: cycle, text: "would create a cycle: PUB-2 → PUB-6 → PUB-2"},
				{name: "readable link holder", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"external_links": []map[string]string{{"url": "https://tracker.example/ferry"}}},
					status: http.StatusConflict, code: "EXTERNAL_LINK_TAKEN", text: "https://tracker.example/ferry is already linked from PUB-2"},
			}
			first := map[string]string{}
			for _, refused := range slices.Concat(withheld, missing, unchanged) {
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
			for _, refused := range slices.Concat(withheld, unchanged) {
				if !refused.token {
					if full := send("alice", refused); full.Code != refused.status || !replayed(full) || full.Body.String() != first["alice"+refused.name] {
						t.Errorf("%s changed for a caller who still reads every issue: %d %s", refused.name, full.Code, full.Body)
					}
				}
			}
			for _, refused := range withheld {
				requireWithheldRefusal(t, refused.name, send("bob", refused), refused.status, refused.code, "")
			}
			for _, refused := range missing {
				for _, person := range []string{"alice", "bob"} {
					requireWithheldRefusal(t, person+": "+refused.name, send(person, refused), refused.status, refused.code, "")
				}
			}
			for _, refused := range unchanged {
				if limited := send("bob", refused); limited.Code != refused.status || !replayed(limited) || limited.Body.String() != first["bob"+refused.name] {
					t.Errorf("%s changed on replay: %d %s; first %s", refused.name, limited.Code, limited.Body, first["bob"+refused.name])
				}
			}
			seedExec(t, database, "free the external reference the first create named", `delete from issue_external_links where issue_key = 'PRIV-1'`)
			if again := send("bob", withheld[0]); again.Code != http.StatusBadRequest || !replayed(again) {
				t.Errorf("a saved refusal ran again once its reference was free: %d %s", again.Code, again.Body)
			}
			var targets [2]string
			for index, target := range []string{"PRIV-1", "PRIV-999"} {
				refused := keptIssueRefusal{name: "named " + target, method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"parent": target}}
				fresh, again := send("bob", refused), send("bob", refused)
				if fresh.Code != http.StatusBadRequest || replayed(fresh) {
					t.Errorf("a parent of %s answers %d %s; want a fresh 400", target, fresh.Code, fresh.Body)
				}
				requireWithheldRefusal(t, "a parent of "+target, again, http.StatusBadRequest, "PARENT_INPUT", "")
				targets[index] = again.Body.String()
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
	requireChildStatusRefusal(t, send(), "STATUS_WRITE_NOT_PERMITTED", strings.ToLower(child)+" stays triage: only a person")
	rig.makePrivate(t)
	requireWithheldRefusal(t, "a cascade the hidden child refused", send(), http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", "[]")
}

func TestKeptPartlyAppliedCascadeStillListsTheIssuesItsCallerReads(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject, privateTestProject}})
	parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
	sibling := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": parent})
	moved := rig.issue(t, privateTestProject, "Child that moves", map[string]any{"parent": parent})
	refused := rig.issue(t, privateTestProject, "Child that is refused", map[string]any{"parent": parent})
	rig.served.statusChangeAfterStep = func(_ context.Context, step int) {
		if step == 0 {
			seedExec(t, rig.database, "make the last child Legion's between two steps", `update issues set labels = '{legion}' where key = $1`, refused)
		}
	}
	send := func() *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change", scopedToken,
			map[string]any{"status": "in_progress", "include_children": true})
		request.Header.Set(contracts.IdempotencyKeyHeader, "cascade-that-stops-partway")
		return rig.serve(request)
	}
	visible := []string{parent + " in_progress under ", sibling + " in_progress under " + parent}
	first := send()
	requireChildStatusRefusal(t, first, "STATUS_WRITE_NOT_PERMITTED", strings.ToLower(refused)+" stays triage: only a person")
	if got, want := changedOf(t, first), append(slices.Clone(visible), moved+" in_progress under "+parent); !slices.Equal(got, want) {
		t.Fatalf("the refused cascade changed %v; want %v", got, want)
	}
	rig.served.statusChangeAfterStep = nil
	rig.makePrivate(t)
	again := send()
	code, text := refusalOf(t, again)
	if again.Code != http.StatusForbidden || code != "STATUS_WRITE_NOT_PERMITTED" || text != keptRefusalWithheld || !replayed(again) ||
		strings.Contains(again.Body.String(), privateTestProject+"-") {
		t.Errorf("the replayed refusal: %d %s", again.Code, again.Body)
	}
	if got := changedOf(t, again); !slices.Equal(got, visible) {
		t.Errorf("the replay lists the changes %v; want %v", got, visible)
	}
}

func TestAKeptRefusalIsReplayedOnlyWhereEachIssueInItIsReadable(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	visible := rig.issue(t, brokerTestProject, "Visible issue", nil)
	private := rig.issue(t, privateTestProject, "Private issue", nil)
	viewer := model.Viewer{Sees: []string{brokerTestProject}, Open: true, AnyPrivate: true}
	mounted := withHeldViewer(context.WithValue(t.Context(), mountKey{}, &mount{route: &apiRoute{}}), viewer)
	statusRoute := withHeldViewer(context.WithValue(t.Context(), mountKey{}, &mount{route: &apiRoute{routeRow: routeRow{Shape: routeShape{
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: statusChangeRefusal{}}},
	}}}}), viewer)
	stopped := func(ctx context.Context) context.Context {
		ctx, stop := context.WithCancel(ctx)
		stop()
		return ctx
	}
	contended := func(key string) string {
		return `{"code":"PARENT_CONTENDED","error":"` + key + ` was changed at the same time"}`
	}
	applied := func(reason string, keys ...string) string {
		entries := make([]string, len(keys))
		for index, key := range keys {
			entries[index] = `{"key":"` + key + `","status":"done","parent":null}`
		}
		return `{"code":"PARENT_CONTENDED","error":"` + reason + `","changed":[` + strings.Join(entries, ",") + `]}`
	}
	withheld := func(code string) string {
		return `{"code":"` + code + `","error":"` + keptRefusalWithheld + `"}`
	}
	for _, test := range []struct {
		name       string
		ctx        context.Context
		body, want string
	}{
		{"a readable issue", mounted, contended(visible), contended(visible)},
		{"no issue", mounted, `{"code":"INVALID_ISSUE","error":"title is required"}`, `{"code":"INVALID_ISSUE","error":"title is required"}`},
		{"a hidden issue", mounted, contended(private), withheld("PARENT_CONTENDED")},
		{"a missing issue", mounted, contended(brokerTestProject + "-9999"), withheld("PARENT_CONTENDED")},
		{"a hidden issue in another member", mounted, `{"code":"SPEC_FORM","error":"1 finding","findings":[{"issue":"` + private + `"}]}`, withheld("SPEC_FORM")},
		{"a hidden issue in no JSON", mounted, private + " was refused", withheld("")},
		{"a status change that applied steps before a hidden issue refused it", statusRoute,
			applied(private+" was changed at the same time", visible, private), applied(keptRefusalWithheld, visible)},
		{"a status change that applied a step to a hidden issue", statusRoute,
			applied(visible+" was changed at the same time", visible, private), applied(visible+" was changed at the same time", visible)},
		{"applied steps that cannot be checked", stopped(statusRoute),
			applied(visible+" was changed at the same time", visible), applied(keptRefusalWithheld)},
		{"an issue that cannot be checked", stopped(mounted), contended(visible), withheld("PARENT_CONTENDED")},
	} {
		for _, status := range []int{http.StatusConflict, http.StatusNotFound} {
			got, changed, withheld, err := projectKeptIssueKeys(test.ctx, rig.database.Pool, status, []byte(test.body))
			if err != nil || string(got) != test.want || changed != (test.want != test.body) || withheld != strings.Contains(test.want, keptRefusalWithheld) {
				t.Errorf("%s, %d: replays %s (changed %t, withheld %t, error %v); want %s", test.name, status, got, changed, withheld, err, test.want)
			}
		}
	}
}

func TestKeptCascadeCloseRefusalHidesAChildMadePrivateAndItsChecks(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject, privateTestProject}})
			parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
			child := rig.issue(t, privateTestProject, "Child with a failing check", map[string]any{"parent": parent})
			closeCheckDocument(t, rig.handler, child, ciCheckBlock("k1", ciCheckOrdinary))
			closeCheckStoredMerge(t, rig.database, child)
			send := func() *httptest.ResponseRecorder {
				method, path := http.MethodPost, "/api/v1/issues/"+parent+"/status-change"
				if version == "v2" {
					method, path = http.MethodPatch, "/api/v2/issues/"+parent
				}
				request := rig.caller.presenting(t, method, path, scopedToken, map[string]any{"status": "done", "include_children": true})
				request.Header.Set(contracts.IdempotencyKeyHeader, "close-before-the-child-is-hidden")
				return rig.serve(request)
			}
			first := send()
			closeCheckRefusal(t, first, http.StatusConflict, closeCheckNotPassing, "k1 (no, no_result)", "dispatch results --issue "+child)
			rig.makePrivate(t)
			requireWithheldRefusal(t, "a close the hidden child's check refused", send(), http.StatusConflict, closeCheckNotPassing, "[]")
		})
	}
}

func TestAWithheldRefusalSendsNothingThatWasSavedBesideIt(t *testing.T) {
	const hidden, document = "PRIV-1", "spec"
	imported := map[string]any{"project": "PUB", "external": "example/held#1"}
	headers := http.Header{"Location": {"/issues/" + hidden}, "Etag": {`"` + hidden + `"`}, "X-Saved": {hidden}}
	linked, link := maps.Clone(headers), maps.Clone(headers)
	linked[storedSuccessorValue+"id"] = []string{hidden}
	link["Link"] = []string{"</api/v2/artifacts/" + hidden + "/edits>" + successorRel}
	for _, row := range []struct {
		name, path  string
		body        map[string]any
		noted       []refusalItem
		saved, sent http.Header
	}{
		{"a refusal of v1 whose text names the issue", "/api/v1/issues", imported, nil, headers, headers},
		{"a refusal of v2 whose text names the issue", "/api/v2/issues", imported, nil, headers, headers},
		{"a refusal that noted the issue", "/api/v1/issues/PUB-1/artifacts/" + document + "/edits", map[string]any{"ops": []any{}},
			[]refusalItem{{Table: "issues", ID: hidden}}, linked, link},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			seedIssueWriteProjects(t, database)
			seedIssueWriteRow(t, database, hidden, "", "triage", "A", nil)
			seedIssueWriteRow(t, database, "PUB-1", "", "triage", "B", nil)
			seedExec(t, database, "link the external reference", `insert into issue_external_links(issue_key, url, kind)
				values ($1, 'https://github.com/example/held/issues/1', 'github_issue')`, hidden)
			seedExec(t, database, "give PUB-1 a document", `with doc as (
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('PUB-1', 'PUB', $1, 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}') returning id
			) insert into artifact_versions (artifact_id, number, markdown) select id, 1, $2 from doc`, document, storedMarkdown("Words.\n"))
			mounted := newRLSServer(t, database, true, testServerOptions{})
			const key = "a-refusal-with-saved-values"
			send := func() *httptest.ResponseRecorder {
				request := withPerson(brokerRequest(t, http.MethodPost, row.path, row.body, "", ""), "bob")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return mounted.serve(t, request)
			}
			first := send()
			code, _ := refusalOf(t, first)
			if first.Code < http.StatusBadRequest || first.Code >= http.StatusInternalServerError || code == "" {
				t.Fatalf("the request answers %d %s, want a refusal", first.Code, first.Body)
			}
			saved := maps.Clone(row.saved)
			if err := storeRefusalItems(saved, row.noted); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(saved)
			if err != nil {
				t.Fatal(err)
			}
			seedExec(t, database, "save what names the issue beside the refusal", `update request_keys
				set headers = coalesce(headers, '{}'::jsonb) || $2::jsonb where idempotency_key = $1`, key, string(encoded))

			public, want := send(), first.Header().Clone()
			maps.Copy(want, row.sent)
			want.Set(contracts.IdempotencyReplayedHeader, "?1")
			if public.Code != first.Code || public.Body.String() != first.Body.String() {
				t.Fatalf("while PRIV is public, the repeat answers %d %s; want %d %s", public.Code, public.Body, first.Code, first.Body)
			}
			for name := range want {
				if got, wanted := strings.Join(public.Header()[name], ", "), strings.Join(want[name], ", "); got != wanted {
					t.Errorf("while PRIV is public, the repeat sends %s %q, want %q", name, got, wanted)
				}
			}
			for name, values := range public.Header() {
				if _, wanted := want[name]; !wanted {
					t.Errorf("while PRIV is public, the repeat sends %s %q, which the first answer did not", name, values)
				}
			}

			takeProjectFromTheReader(t, database, mounted.served.deps.Events, "PRIV")
			withheld := send()
			requireWithheldRefusal(t, row.name, withheld, first.Code, code, "")
			for name, values := range withheld.Header() {
				if strings.Contains(strings.Join(values, " "), hidden) {
					t.Errorf("the withheld refusal sends %s %q, which names the hidden issue", name, values)
				}
			}
			for _, name := range []string{"Content-Type", contracts.IdempotencyKeyHeader} {
				if got, want := withheld.Header().Get(name), first.Header().Get(name); got == "" || got != want {
					t.Errorf("the withheld refusal sends %s %q, want %q", name, got, want)
				}
			}
		})
	}
}
