package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

type remapGitHubTransport struct {
	host string
	next http.RoundTripper
}

func (tr remapGitHubTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Host == "api.github.com" {
		request = request.Clone(request.Context())
		request.URL.Scheme = "http"
		request.URL.Host = tr.host
	}
	return tr.next.RoundTrip(request)
}

func TestMergeProofsJobKeepsRepositoryStateAcrossProjects(t *testing.T) {
	h := newProofJobFixture(t)
	first := h.proofCommit(h.anchor, 1)
	second := h.commit(first, 2)
	h.answer[first] = proofJobComplete
	h.publish(first)

	oldBinding := proofSourceBinding{
		proofSourcePair:     proofSourcePair{Project: "EXAMPLE", ExperimentID: "remapped-fixture"},
		RegistrationVersion: "1", RepositoryID: proofSourceID(proofJobRepoID),
		Repository: proofJobRepo, DefaultRef: proofJobRef,
	}
	newBinding := oldBinding
	newBinding.Project = "DEMO"
	newBinding.RegistrationVersion = "2"
	newBinding.DefaultRef = "refs/heads/next"
	var active atomic.Pointer[proofSourceBinding]
	active.Store(&oldBinding)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		payload, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		query := string(payload)
		if !strings.Contains(query, "FROM events.experiment_source_bindings_scoped(") {
			req.Body = io.NopCloser(bytes.NewReader(payload))
			h.store.ServeHTTP(w, req)
			return
		}
		for _, pair := range []proofSourcePair{oldBinding.proofSourcePair, newBinding.proofSourcePair} {
			if strings.Contains(query, "project = '"+pair.Project+"', experiment_id = 'remapped-fixture'") {
				binding := active.Load()
				if binding.proofSourcePair == pair {
					if err := json.NewEncoder(w).Encode(binding); err != nil {
						t.Error(err)
					}
				}
				return
			}
		}
		t.Errorf("unexpected binding query %q", query)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	api, err := url.Parse(h.github.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	core, err := newClickhouseGitStore(ctx, server.URL, telemetry.Login{User: "merge_proofs", Password: proofJobPassword})
	if err != nil {
		t.Fatal(err)
	}
	savedTransport := http.DefaultTransport
	http.DefaultTransport = remapGitHubTransport{api.Host, savedTransport}
	t.Cleanup(func() { http.DefaultTransport = savedTransport })

	job := mergeProofsJob{
		store:   &clickhouseMergeProofStore{clickhouseGitStore: core, quorum: 2},
		git:     gitFactsJob{git: "git", gitEnv: h.remote.env, home: h.workDir},
		gitBase: h.remote.base,
		workDir: h.workDir, now: func() time.Time { return h.now }, readRows: h.readMergeProofRows, newLimit: h.newLimit,
	}
	file := filepath.Join(h.workDir, "scoped-token-fixture.json")
	grant := func(binding proofSourceBinding) {
		t.Helper()
		payload, err := json.Marshal(proofSourceEnvelope{
			Schema: "merge-proofs-github/v1", MintID: "synthetic-grant", Outcome: "minted", Token: "fixture-token",
			ReadAt: h.now.Add(-time.Minute), ExpiresAt: h.now.Add(30 * time.Minute), RepositorySelection: "selected",
			Permissions:  map[string]string{"metadata": "read", "contents": "read"},
			Repositories: []proofSourceInventoryEntry{{ID: binding.RepositoryID, Name: binding.Repository}},
			Bindings:     []proofSourceBinding{binding},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(binding proofSourceBinding) error {
		selection := proofSourceSelection{proofSourcePair: binding.proofSourcePair, WalkFromExclusive: h.anchor}
		return job.runBound(ctx, []proofSourceSelection{selection}, file, 0)
	}
	wantRefused := func(binding proofSourceBinding, reason string) {
		t.Helper()
		var refused proofSourceDeferred
		if err := run(binding); !errors.As(err, &refused) || refused.reason != reason {
			t.Fatalf("authorization for %s on %s returned %v, want %s", binding.Project, binding.DefaultRef, err, reason)
		}
		h.wantInserted(first)
		h.wantReads([]string{first}, []string{h.anchor})
	}
	clonePath := filepath.Join(h.workDir, "merge-proofs-clones", strconv.FormatUint(proofJobRepoID, 10)+".git")
	grant(oldBinding)
	if err := run(oldBinding); err != nil {
		t.Fatal(err)
	}
	h.wantInserted(first)
	oldClone, err := os.Stat(clonePath)
	if err != nil {
		t.Fatal(err)
	}
	oldProof := h.final(first)

	wantRefused(newBinding, "source_binding_unknown")
	active.Store(&newBinding)
	h.remote.git(h.remote.work, nil, "push", "-q", h.remote.bare, second+":refs/heads/next")
	h.remote.git(h.remote.bare, nil, "symbolic-ref", "HEAD", "refs/heads/next")
	h.store.mu.Lock()
	h.store.defaultBranch = "next"
	h.store.mu.Unlock()
	h.markRun(second, 1)
	wantRefused(newBinding, "source_token_scope")
	staleRef := newBinding
	staleRef.DefaultRef = "refs/heads/main"
	grant(staleRef)
	wantRefused(newBinding, "source_token_scope")
	grant(newBinding)
	if err := run(newBinding); err != nil {
		t.Fatal(err)
	}
	h.wantInserted(first, second)
	h.wantReads([]string{first, second}, []string{h.anchor, first})
	h.wantAttempts(first, 1)
	h.wantAttempts(second, 1)
	if got := h.final(first); got.RunAt != oldProof.RunAt || !bytes.Equal(got.Files, oldProof.Files) {
		t.Fatal("a different project changed the confirmed proof for the same repository and merge")
	}
	newClone, err := os.Stat(clonePath)
	if err != nil || !os.SameFile(oldClone, newClone) {
		t.Fatalf("the new project replaced the repository clone: %v", err)
	}
}
