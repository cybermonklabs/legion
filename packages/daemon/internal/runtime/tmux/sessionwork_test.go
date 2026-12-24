package tmux

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestLaunchPromptCarriesHandleBrief(t *testing.T) {
	t.Parallel()
	const brief = "Build the endpoint named only in the Dispatch handle."
	const token = "runtime-fixture-credential"
	const requestID = "e115361e-9b32-48bd-a1d2-15ffe72d7132"
	const runtimeHandle = "rh_0149118c-5d06-43bb-8027-50f529d29856"
	f := newFakeServerRuntime(t, nil, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	spec := f.spec(t, claim.RoleImplementer)
	spec.Session = runtime.SessionStart{Issue: spec.Issue, Role: string(spec.Role), Mode: "a2", RunEpoch: 1, ModeEpoch: 1, RequestID: requestID, RuntimeHandle: runtimeHandle}
	const baseText = "Role guidance only at the pinned base."
	const base = "1111111111111111111111111111111111111111"
	const commit = "2222222222222222222222222222222222222222"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/runtime-handles/"+runtimeHandle || r.Header.Get("Authorization") != "DPoP "+token || r.Header.Get("DPoP") == "" {
			t.Error("runtime did not present its own credential and proof at the handle route")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":%q,"request_id":%q,"role":"implementer","state":"open","run_epoch":1,"mode_epoch":1,"brief":%q,"checkout":{"repo":"acme/widgets","ref":"main","commit":%q,"base":%q}}`, runtimeHandle, spec.Issue, requestID, brief, commit, base)
	}))
	t.Cleanup(server.Close)
	path := writeRuntimeHandleCredential(t, token)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.sessionWork = handle.SessionWork{
		Prompts: composer, Resolver: handle.New(server.URL, path),
		ReadRole: func(_ context.Context, repo ghrepo.Repository, ref, role string) (string, error) {
			if repo.String() != "acme/widgets" || ref != base || role != "implementer" {
				t.Errorf("overlay resolved from %s %q %q, want the handle's checkout and role", repo, ref, role)
			}
			return baseText, nil
		},
	}
	copyDir := t.TempDir()
	f.provisionSession = func(_ context.Context, req workspace.Request, target workspace.Checkout) (workspace.Copy, error) {
		if req.Repo.String() != "acme/widgets" || req.Issue != spec.Issue || target.Ref != "main" || target.Base != base || target.RequestID != requestID {
			t.Fatalf("provisioned %+v, %+v, want the resolved repository and target", req, target)
		}
		return workspace.Copy{Workspace: workspace.Workspace{Dir: copyDir}, TargetRef: "refs/legion/target/" + requestID}, nil
	}
	stale := spec
	stale.Session.RunEpoch++
	if _, err := f.Spawn(t.Context(), stale); !errors.Is(err, runtime.ErrStaleHandle) {
		t.Fatalf("stale launch returned %v; want stale_handle", err)
	}
	if len(f.argvs) != 0 {
		t.Fatal("a stale handle reached the tmux server")
	}
	if _, err := f.Spawn(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(runtime.SecretsDir(f.stateDir), runtime.ClaimFile(spec.Claim, runtime.SystemPromptFile)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), brief) || strings.Contains(string(body), token) {
		t.Fatal("the system prompt must contain the brief and no runtime credential")
	}
	if !strings.Contains(string(body), baseText) {
		t.Fatal("the system prompt must use the pinned base's overlay, not the working copy's")
	}
	for _, want := range []string{commit, "refs/legion/target/" + requestID, base, "refs/legion/base/" + requestID} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the session's work does not name its checkout's %s", want)
		}
	}
	if strings.Contains(strings.Join(f.pairs(t), "\n"), token) {
		t.Fatal("the pane environment must not carry the runtime credential")
	}
	if got := strings.Join(f.pairs(t), "\n"); !strings.Contains(got, "LEGION_CHECKOUT_TARGET=refs/legion/target/"+requestID) {
		t.Fatalf("the pane did not receive the request's checkout target: %s", got)
	}
	if got := strings.Join(f.pairs(t), "\n"); !strings.Contains(got, "LEGION_WORKSPACE="+copyDir+"\n") {
		t.Fatal("the pane did not start in the runtime's copy")
	}
}

func TestPaneLaunchUsesAuthenticatedReviewRound(t *testing.T) {
	t.Parallel()
	const token = "runtime-fixture-credential"
	const requestID = "e115361e-9b32-48bd-a1d2-15ffe72d7132"
	const runtimeHandle = "rh_0149118c-5d06-43bb-8027-50f529d29856"
	const reviewRound = "f2475550-bfd9-4c92-a8e6-de899967c20a"
	for _, tc := range []struct {
		name   string
		role   claim.Role
		state  string
		round  bool
		resume bool
	}{
		{name: "fresh reviewer", role: claim.RoleReviewer, state: "open", round: true},
		{name: "resumed reviewer", role: claim.RoleReviewer, state: "open", round: true, resume: true},
		{name: "tester", role: claim.RoleTester, state: "open"},
		{name: "superseded round", role: claim.RoleReviewer, state: "stale", round: true, resume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServerRuntime(t, nil, quietLog())
			spec := f.spec(t, tc.role)
			spec.Session = runtime.SessionStart{Issue: spec.Issue, Role: string(tc.role), Mode: "a2", RunEpoch: 1, ModeEpoch: 1, RequestID: requestID, RuntimeHandle: runtimeHandle}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/runtime-handles/"+runtimeHandle ||
					r.Header.Get("Authorization") != "DPoP "+token || r.Header.Get("DPoP") == "" {
					http.Error(w, "unexpected runtime handle read", http.StatusForbidden)
					return
				}
				round := ""
				if tc.round {
					round = fmt.Sprintf(`,"review_round":{"round_id":%q,"pull_requests":[{"repo":"acme/widgets","number":41,"head":"1111111111111111111111111111111111111111"}]}`, reviewRound)
				}
				fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":%q,"request_id":%q,"role":%q,"state":%q,"run_epoch":1,"mode_epoch":1%s}`,
					runtimeHandle, spec.Issue, requestID, tc.role, tc.state, round)
			}))
			t.Cleanup(server.Close)
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			f.sessionWork = handle.NewSessionWork(server.URL, writeRuntimeHandleCredential(t, token), composer)
			if tc.resume {
				spec.ResumeSessionFile = filepath.Join(t.TempDir(), "reviewer.jsonl")
				if err := os.WriteFile(spec.ResumeSessionFile, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				_, err = f.Resume(t.Context(), nil, spec)
			} else {
				_, err = f.Spawn(t.Context(), spec)
			}
			if tc.state == "stale" {
				if !errors.Is(err, runtime.ErrStaleHandle) || len(f.argvs) != 0 {
					t.Fatalf("superseded round touched tmux: err=%v commands=%d", err, len(f.argvs))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got, want []string
			for _, pair := range f.pairs(t) {
				if value, ok := strings.CutPrefix(pair, "LEGION_REVIEW_ROUND_ID="); ok {
					got = append(got, value)
				}
			}
			if tc.round {
				want = []string{reviewRound}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("tmux new-window set LEGION_REVIEW_ROUND_ID to %q, want %q", got, want)
			}
		})
	}
}

func writeRuntimeHandleCredential(t *testing.T, token string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	file, err := json.Marshal(map[string]string{"access_token": token, "dpop_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRoleOverlayUsesDaemonGitWithPaneUserConfigured(t *testing.T) {
	t.Parallel()
	git := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(git, []byte(`#!/bin/sh
case " $* " in
  *" ls-remote "*) printf '1111111111111111111111111111111111111111\trefs/heads/main\n' ;;
  *" rev-parse "*) printf '1111111111111111111111111111111111111111\n' ;;
  *" ls-tree "*) printf '100644 blob 1111111111111111111111111111111111111111\t.legion/roles/implementer.md\n' ;;
  *" cat-file -s "*) printf '19\n' ;;
  *" cat-file blob "*) printf 'daemon overlay text' ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	r := newPaneUserRuntimeWith(t, &paneUserSessions{}, quietLog(), func(opts *Options, _ paneuser.Account) {
		opts.SessionWork.ReadRole = handle.NewRoleReader(git, workspace.GitOrigin{}, func(context.Context, ghrepo.Repository) (string, error) {
			return "fixture-token", nil
		})
	})
	got, err := r.sessionWork.ReadRole(t.Context(), ghrepo.MustParse("acme/widgets"), "main", "implementer")
	if err != nil || got != "daemon overlay text" {
		t.Fatalf("overlay = %q, %v; want the daemon's Git read", got, err)
	}
}
