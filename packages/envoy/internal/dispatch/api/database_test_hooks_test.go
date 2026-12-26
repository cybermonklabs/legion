package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestForgetDropsTheAnswersKeptFromTheDatabase(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	_, comments, feed := listTargets(t, handler, "FORGT", 3)
	targets := []string{comments, feed}
	for _, target := range targets {
		listRead(t, handler, target, listReadOptions{trees: true})
	}
	readAgain := func(target string) uint64 {
		answered := served.listAnswers.answered()
		listRead(t, handler, target, listReadOptions{trees: true})
		return served.listAnswers.answered() - answered
	}
	keptLists := func() int {
		served.commentLists.mu.Lock()
		defer served.commentLists.mu.Unlock()
		return len(served.commentLists.items)
	}
	for _, target := range targets {
		if written := readAgain(target); written != 1 {
			t.Fatalf("before the hook, a second read of %s wrote %d kept answers, want 1", target, written)
		}
	}
	if kept := keptLists(); kept == 0 {
		t.Fatal("before the hook, the comment lists kept no list, so their forgetting shows nothing")
	}

	if status, body := served.runTestHook(t.Context(), testHookCall{Hook: hookForgetDatabase}); status != http.StatusOK {
		t.Fatalf("the forget hook answered %d %s, want 200", status, body)
	}

	if kept := keptLists(); kept != 0 {
		t.Errorf("after the hook, the comment lists keep %d lists from before it", kept)
	}
	for _, target := range targets {
		if written := readAgain(target); written != 0 {
			t.Errorf("after the hook, a read of %s wrote %d answers kept from before it, want 0", target, written)
		}
	}
}

func TestForgetReadsTheRestoredArtifactVersionText(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	ctx := t.Context()
	const old = "Text from the previous row."
	const restored = "Text from the seed."
	markdown := func(text string) string { return ":::requirement{#r1}\n" + text + "\n:::\n" }
	createReferenceAPIProject(t, handler, "FGT")
	issue := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "FGT", "title": "Document", "spec": markdown(old),
	}))
	read := func(want string) {
		t.Helper()
		text, held, err := served.owedBlockText(ctx, issue.PrimaryArtifactID, 1, "r1")
		if err != nil || !held || !strings.Contains(text, want) {
			t.Fatalf("version 1 block text = %q, held = %t, err = %v, want %q", text, held, err, want)
		}
	}
	read(old)
	tag, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`,
		issue.PrimaryArtifactID, markdown(restored))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("restore version 1 text: %d rows, %v", tag.RowsAffected(), err)
	}
	read(old)
	forget := dispatchRequest(t, handler, http.MethodPost, "/api/v1/database/_test/forget", nil, "alice")
	if forget.Code != http.StatusOK {
		t.Fatalf("forget answered %d %s", forget.Code, forget.Body)
	}
	read(restored)
}

func TestForgetRecordsTheSessionOwnerAgain(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	ctx := t.Context()
	caller := ciphertoken.Caller{Session: "ses_forget", Person: "alice@example.com"}
	record := func() {
		t.Helper()
		if err := served.recordSessionToken(ctx, caller); err != nil {
			t.Fatal(err)
		}
	}
	ownerExists := func(want bool) {
		t.Helper()
		var exists bool
		if err := database.Pool.QueryRow(ctx, `select exists (
			select 1 from session_owners where session_id = $1 and login = $2
		)`, caller.Session, caller.Person).Scan(&exists); err != nil || exists != want {
			t.Fatalf("owner row exists = %t, err = %v, want %t", exists, err, want)
		}
	}
	record()
	ownerExists(true)
	tag, err := database.Pool.Exec(ctx, `delete from session_owners where session_id = $1 and login = $2`, caller.Session, caller.Person)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("restore session owners: %d deleted, %v", tag.RowsAffected(), err)
	}
	record()
	ownerExists(false)
	forget := dispatchRequest(t, handler, http.MethodPost, "/api/v1/database/_test/forget", nil, "alice")
	if forget.Code != http.StatusOK {
		t.Fatalf("forget answered %d %s", forget.Code, forget.Body)
	}
	record()
	ownerExists(true)
}

func TestForgetFailsWhenARegisteredPeerLosesItsListener(t *testing.T) {
	t.Parallel()
	const first = "00000000-0000-4000-8000-000000000011"
	const second = "00000000-0000-4000-8000-000000000012"
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, testHookProcessID: func() string { return first },
	})
	peerHTTP, _, _, peer := newRegisteredTestServer(t, testServerOptions{
		store: database, testHookProcessID: func() string { return second },
	})
	ctx := testwait.Context(t)
	for _, id := range []string{first, second} {
		if _, err := database.Pool.Exec(ctx, `insert into server_processes (instance, signing_keys, owner_lock_protocol)
			values ($1, '{test}', $2)`, id, store.OwnerLockProtocol); err != nil {
			t.Fatalf("register process %s: %v", id, err)
		}
	}
	lifetime, stop := context.WithCancel(t.Context())
	listener := startTestHookFanout(peer, lifetime)
	t.Cleanup(func() { stop(); listener.wait() })
	testwait.Eventually(t, "both test-hook listeners to hold their locks", func() bool {
		keys, err := served.testHooks.heldKeys(ctx)
		return err == nil && len(keys) == 2
	})
	const path = "/api/v1/database/_test/forget"
	if ok := dispatchRequest(t, handler, http.MethodPost, path, nil, "alice"); ok.Code != http.StatusOK {
		t.Fatalf("with both listeners, forget answered %d %s", ok.Code, ok.Body)
	}
	stop()
	listener.wait()
	testwait.Eventually(t, "the peer's test-hook lock to disappear", func() bool {
		keys, err := served.testHooks.heldKeys(ctx)
		return err == nil && len(keys) == 1
	})
	if ok := dispatchRequest(t, peerHTTP, http.MethodGet, "/api/v1/whoami", nil, "alice"); ok.Code != http.StatusOK {
		t.Fatalf("the peer stopped serving HTTP with its listener: %d %s", ok.Code, ok.Body)
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, newDispatchRequest(t, http.MethodPost, path, nil, "alice").WithContext(call))
	if response.Code != http.StatusGatewayTimeout || !strings.Contains(response.Body.String(), second) {
		t.Fatalf("with a registered peer still serving HTTP without its listener, forget answered %d %s", response.Code, response.Body)
	}
}
