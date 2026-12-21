package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

func TestContextGrantsNoRead(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	setVaultVisibility(t, f, "public")
	const privateTitle = "Unique secret project issue title"
	hidden := createdIssue(t, "create a second issue in VAULT", createIssueRequest(t, f.handler, map[string]any{
		"project": "VAULT", "title": privateTitle, "spec": "Selection source.", "force": true,
	}))
	assertPublicRun := func(t *testing.T, reply *httptest.ResponseRecorder, id, state string) {
		t.Helper()
		fields := decodeBody[map[string]json.RawMessage](t, reply)
		if got := string(fields["id"]); got != fmt.Sprintf("%q", id) {
			t.Errorf("public run ID = %s, want %q", got, id)
		}
		if got := string(fields["state"]); got != fmt.Sprintf("%q", state) {
			t.Errorf("public run state = %s, want %q", got, state)
		}
		if _, ok := fields["context"]; ok {
			t.Errorf("%s public run response exposed saved context", state)
		}
	}
	start := func(login string, context map[string]any) goingrun.Run {
		t.Helper()
		r := dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/going-runs", map[string]any{
			"words": "What does this require?", "context": context,
		}, login)
		if r.Code != http.StatusCreated {
			t.Fatalf("queue run: %d %s", r.Code, r.Body)
		}
		run := decodeBody[goingrun.Run](t, r)
		if run.ID == "" {
			t.Fatal("queue run returned no ID")
		}
		assertPublicRun(t, r, run.ID, "queued")
		return run
	}
	// Both model inputs must originate from the same server-owned read. Capture its
	// serialized result without giving the test an alternate path to the stored hints.
	modelInput := func(run goingrun.Run) string {
		t.Helper()
		resolved, err := f.served.goingRunContext(t.Context(), run.ID, time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(resolved)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const marker = "selection that must not reach either model after revocation"
	context := map[string]any{
		"path": "/issues/" + hidden.Key + "/spec", "project": "VAULT", "issue": hidden.Key, "document": "spec",
		"selection": map[string]any{"text": marker}, "issues": []string{"OPEN-1", hidden.Key},
	}
	run := start("bob", context)
	if got := modelInput(run); !strings.Contains(got, marker) || !strings.Contains(got, privateTitle) || !strings.Contains(got, hidden.Key) {
		t.Fatalf("positive control: context never reached the model input: %s", got)
	}
	setVaultVisibility(t, f, "private")
	if got := modelInput(start("alice", context)); !strings.Contains(got, marker) || !strings.Contains(got, privateTitle) {
		t.Fatalf("positive control: the signed-in private project owner lost access: %s", got)
	}
	for i, run := range []goingrun.Run{run, start("bob", context), start("bob", map[string]any{"path": context["path"], "selection": context["selection"]})} {
		got := modelInput(run)
		if strings.Contains(got, "VAULT") || strings.Contains(got, marker) || strings.Contains(got, privateTitle) {
			t.Errorf("restricted owner reached model input: %s", got)
		}
		if i < 2 && !strings.Contains(got, "OPEN-1") {
			t.Errorf("still readable selected issue was lost: %s", got)
		}
	}
	for _, tc := range []struct {
		method, suffix, state string
		body                  any
	}{
		{http.MethodGet, "", "queued", nil},
		{http.MethodPut, "/state", "stopped", map[string]string{"state": "stopped"}},
	} {
		t.Run(tc.method, func(t *testing.T) {
			reply := dispatchRequest(t, f.handler, tc.method, commandBarRuns+"/"+run.ID+tc.suffix, tc.body, "bob")
			if reply.Code != http.StatusOK {
				t.Fatalf("read run after access loss: %d %s", reply.Code, reply.Body)
			}
			assertPublicRun(t, reply, run.ID, tc.state)
		})
	}
}

func TestContextKeepsOnlyTheDocumentDrawnOnARoleTab(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "The issue's spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	notes := uploadDocument(t, handler, owner, "notes.md", "Not a role document.\n").Artifact
	for _, tab := range []string{"plan", "verification"} {
		t.Run(tab, func(t *testing.T) {
			path := "/issues/" + issue.Key + "/" + tab
			read := func(slug string) resolvedGoingContext {
				t.Helper()
				r := dispatchRequest(t, handler, http.MethodPost, commandBarRuns, map[string]any{
					"words": "What does this require?",
					"context": map[string]any{
						"path": path, "project": "CORE", "issue": issue.Key, "document": slug,
						"selection": map[string]string{"text": "The selected text."},
					},
				}, "alice")
				if r.Code != http.StatusCreated {
					t.Fatalf("queue run: %d %s", r.Code, r.Body)
				}
				run := decodeBody[goingrun.Run](t, r)
				resolved, err := served.goingRunContext(t.Context(), run.ID, time.Now().Add(time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				if resolved.Scope == nil || resolved.Scope.Issue != issue.Key {
					t.Fatalf("readable issue lost: %+v", resolved)
				}
				return resolved
			}
			reject := func() {
				t.Helper()
				got := read(notes.Slug)
				if got.Scope.Path != "" || got.Scope.Document != "" || got.Scope.Selection != nil || got.DocumentTitle != "" {
					t.Errorf("unrelated document reached model input on %s tab: %+v, title %q", tab, got.Scope, got.DocumentTitle)
				}
			}
			reject() // The issue does not yet have a document for this role.
			doc := uploadDocument(t, handler, owner, tab+".md", "The selected text.\n").Artifact
			if doc.Slug == tab {
				t.Fatalf("fixture must distinguish slug from tab: %q", tab)
			}
			got := read(doc.Slug)
			if got.Scope.Path != path || got.Scope.Document != doc.Slug ||
				got.Scope.Selection == nil || got.Scope.Selection.Text != "The selected text." ||
				got.DocumentTitle != doc.Name {
				t.Errorf("role path, exact document or selection was lost: %+v, title %q", got.Scope, got.DocumentTitle)
			}
			reject() // Merely readable is not enough even once the role exists.
		})
	}
}

func TestContextHoldsItsBounds(t *testing.T) {
	t.Parallel()
	keys := []string{" alfa-1 ", "ALFA-1", "", "invalid"}
	for i := 2; i <= 51; i++ {
		keys = append(keys, fmt.Sprintf("ALFA-%d", i))
	}
	context, err := goingContextFrom(&goingContextInput{
		Path: " /issues/ALFA-1/spec ", Project: " alfa ", Issue: " alfa-1 ", Document: " spec ",
		Selection: &goingrun.Selection{Text: " " + strings.Repeat("🦭", 4000) + "X "}, Issues: keys,
	})
	if err != nil {
		t.Fatal(err)
	}
	if context.Path != "/issues/ALFA-1/spec" || context.Project != "ALFA" || context.Issue != "ALFA-1" || context.Document != "spec" {
		t.Fatalf("noncanonical input: %+v", context)
	}
	if context.Selection == nil || !utf8.ValidString(context.Selection.Text) || context.Selection.Text != strings.Repeat("🦭", 4000) {
		t.Fatal("selection was not cut at the 4000th rune")
	}
	if len(context.Issues) != 50 || context.Issues[0] != "ALFA-1" || context.Issues[49] != "ALFA-50" {
		t.Fatalf("selection did not preserve the first 50 distinct valid keys: %v", context.Issues)
	}
}

func TestContextDropsASelectionFromADeletedBlock(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "Still present.\n\nSelected paragraph.\n")
	block := blockIDsByText(t, handler, issue.PrimaryArtifactID)["Selected paragraph."]
	if block == "" {
		t.Fatal("the fixture has no selectable block")
	}
	r := dispatchRequest(t, handler, http.MethodPost, "/api/v2/going-runs", map[string]any{
		"words": "What does this paragraph say?",
		"context": map[string]any{
			"path": "/issues/" + issue.Key + "/spec", "project": "CORE", "issue": issue.Key, "document": "spec",
			"selection": map[string]string{"text": "Selected paragraph.", "block": block},
		},
	}, "alice")
	if r.Code != http.StatusCreated {
		t.Fatalf("queue run: %d %s", r.Code, r.Body)
	}
	run := decodeBody[goingrun.Run](t, r)
	read := func() *goingrun.Context {
		t.Helper()
		resolved, err := served.goingRunContext(t.Context(), run.ID, time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Scope == nil || resolved.Scope.Document != "spec" {
			t.Fatalf("still readable document disappeared: %+v", resolved)
		}
		return resolved.Scope
	}
	if before := read(); before.Selection == nil || before.Selection.Block != block {
		t.Fatalf("positive control: stored block selection not read: %+v", before)
	}
	editSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "find": "Selected paragraph."}})
	if after := read(); after.Selection != nil {
		t.Fatalf("deleted block selection reached model input: %+v", after.Selection)
	}
}

func TestContextRejectsWrongSession(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const visible = "1e1b4068-ddf7-4732-a9f0-f1ee1d157a8a"
	const other = "1e1b4068-ddf7-4732-a9f0-f1ee1d157a8b"
	_, err := database.Pool.Exec(t.Context(), `
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, $1::jsonb, now(), now() + interval '5 seconds')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
			sent_at = excluded.sent_at, expires_at = excluded.expires_at`,
		fmt.Sprintf(`[{"session_id":%q,"title":"Visible planner","state":"live"},{"session_id":%q,"title":"Other planner","state":"live"}]`, visible, other))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, page, requested, title string
	}{
		{"visible session", visible, visible, "Visible planner"},
		{"other session is itself readable", other, other, "Other planner"},
		{"not the session on this page", visible, other, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := dispatchRequest(t, handler, http.MethodPost, "/api/v2/going-runs", map[string]any{
				"words":   "What is this agent working on?",
				"context": map[string]any{"path": "/agents/" + tc.page + "/live", "session": tc.requested},
			}, "alice")
			if r.Code != http.StatusCreated {
				t.Fatalf("queue run: %d %s", r.Code, r.Body)
			}
			run := decodeBody[goingrun.Run](t, r)
			resolved, err := served.goingRunContext(t.Context(), run.ID, time.Now().Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if tc.title == "" {
				if resolved.Scope != nil || resolved.SessionTitle != nil {
					t.Errorf("wrong session reached model input: %+v", resolved)
				}
			} else if resolved.Scope == nil || resolved.Scope.Session != tc.requested ||
				resolved.SessionTitle == nil || *resolved.SessionTitle != tc.title {
				t.Errorf("valid session did not reach model input: %+v", resolved)
			}
		})
	}
}
