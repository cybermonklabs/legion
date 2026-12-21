package api

import (
	"encoding/json"
	"fmt"
	"net/http"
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
	start := func(login string, context map[string]any) goingrun.Run {
		t.Helper()
		r := dispatchRequest(t, f.handler, http.MethodPost, "/api/v2/going-runs", map[string]any{
			"words": "What does this require?", "context": context,
		}, login)
		if r.Code != http.StatusCreated {
			t.Fatalf("queue run: %d %s", r.Code, r.Body)
		}
		return decodeBody[goingrun.Run](t, r)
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
	for _, run := range []goingrun.Run{run, start("bob", context), start("bob", map[string]any{"path": context["path"], "selection": context["selection"]})} {
		got := modelInput(run)
		if strings.Contains(got, "VAULT") || strings.Contains(got, marker) || strings.Contains(got, privateTitle) {
			t.Errorf("restricted owner reached model input: %s", got)
		}
		if run.Context != nil && len(run.Context.Issues) > 0 && !strings.Contains(got, "OPEN-1") {
			t.Errorf("still readable selected issue was lost: %s", got)
		}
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
