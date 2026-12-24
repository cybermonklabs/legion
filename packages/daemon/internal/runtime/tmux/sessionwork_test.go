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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/runtime-handles/"+runtimeHandle || r.Header.Get("Authorization") != "DPoP "+token || r.Header.Get("DPoP") == "" {
			t.Error("runtime did not present its own credential and proof at the handle route")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":%q,"request_id":%q,"role":"implementer","state":"open","run_epoch":1,"mode_epoch":1,"brief":%q,"checkout":{"repo":"acme/widgets","ref":"main","base":%q}}`, runtimeHandle, spec.Issue, requestID, brief, base)
	}))
	t.Cleanup(server.Close)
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

func TestRoleOverlayUsesDaemonGitWithPaneUserConfigured(t *testing.T) {
	t.Parallel()
	git := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(git, []byte(`#!/bin/sh
case " $* " in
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
