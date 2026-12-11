package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Red patch: remove getMergeWindowTail's dispatch_repo_visible gate. Row security still hides
// the queue, but the handler answers 200 with the configured cap, disclosing the hidden repo.
func TestMergeWindowTailKeepsAHiddenRepositoryMissing(t *testing.T) {
	t.Parallel()
	const repo = "acme/private"
	w := newActorSightWorldWith(t, rlsServerConfig{mergeWindowRepos: []string{repo}})
	now := time.Now().UTC().Truncate(time.Microsecond)
	w.served.deps.Clock = clocktest.New(now)
	w.served.deps.MergeWindowQueueCaps = mergewindow.QueueCaps{repo: 1}
	for _, statement := range []string{
		`update projects set default_repo = 'acme/private' where key = 'HUSH'`,
		// The recorded base-branch required checks include the exact name merge-window
		// (mergewindow.CheckRunName), so the configured cap applies (mergewindow.QueueCaps.Apply).
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		 values ('acme/private', 'main', 'base', '{merge-window}', now())`,
		`insert into merge_window_queues (repo, read_at, entries) values ('acme/private', now(),
		 '[{"number":1,"head":"one","position":1,"state":"QUEUED"},
		   {"number":2,"head":"two","position":2,"state":"QUEUED"},
		   {"number":3,"head":"three","position":3,"state":"QUEUED"}]')`,
	} {
		if _, err := w.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	// The repository rule (dispatch_repo_visible) reads a project's default repository as the
	// project's through an issue of it that names no repository, and passes an open viewer a
	// repository no issue resolves to (TestGitHubProxyEnforcesViewerRepositories, G2 and G4). So
	// HUSH holds such an issue, and acme/private is hidden from bob once HUSH is private.
	createdIssue(t, "file "+rlsHush+"'s issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsHush, "title": "An issue of the private repository's project", "force": true,
	}))
	path := "/api/v1/merge-window/repos/ACME/Private/tail"
	before := w.asOK(t, "alice", http.MethodGet, path, nil, http.StatusOK)
	tail := decodeBody[delivery.WindowTail](t, before)
	if tail.Repo != repo || tail.QueueCap != 1 || tail.QueueEntries != 3 {
		t.Fatalf("public tail = %+v, want the configured repo, cap 1 and all three real queue rows", tail)
	}
	if bob := w.asOK(t, "bob", http.MethodGet, path, nil, http.StatusOK); bob.Body.String() != before.Body.String() {
		t.Fatalf("all-public tail differs by reader:\n%s\n%s", bob.Body.String(), before.Body.String())
	}
	w.hush(t)
	hidden := wantStatus(t, "bob's hidden repository", w.as(t, "bob", http.MethodGet, path, nil), http.StatusNotFound)
	unserved := newRLSServer(t, w.database, rlsServerConfig{})
	absent := wantStatus(t, "the same repository not served by this process", unserved.as(t, "bob", http.MethodGet, path, nil), http.StatusNotFound)
	if hidden.Body.String() != absent.Body.String() {
		t.Errorf("hidden tail = %q, unserved tail = %q", hidden.Body.String(), absent.Body.String())
	}
	if alice := w.asOK(t, "alice", http.MethodGet, path, nil, http.StatusOK); alice.Body.String() != before.Body.String() {
		t.Errorf("alice's tail changed when its repository became private:\n%s\nwant\n%s", alice.Body.String(), before.Body.String())
	}
}
