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
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	handleBriefText   = "Build the endpoint named only in the Dispatch handle."
	handleAccessToken = "runtime-fixture-credential"
	handleOverlayText = "Role guidance only at the pinned base."
)

func setUpHandleWork(t *testing.T, f *fakeServerRuntime, spec *runtime.SpawnSpec, checkout ghrepo.Repository) {
	t.Helper()
	const requestID = "e115361e-9b32-48bd-a1d2-15ffe72d7132"
	const runtimeHandle = "rh_0149118c-5d06-43bb-8027-50f529d29856"
	spec.Session = runtime.SessionStart{Issue: spec.Issue, Role: string(spec.Role), Mode: "a2", RunEpoch: 1, ModeEpoch: 1, RequestID: requestID, RuntimeHandle: runtimeHandle}
	const base = "1111111111111111111111111111111111111111"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/runtime-handles/"+runtimeHandle || r.Header.Get("Authorization") != "DPoP "+handleAccessToken || r.Header.Get("DPoP") == "" {
			t.Error("runtime did not present its own credential and proof at the handle route")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":%q,"request_id":%q,"role":"implementer","state":"open","run_epoch":1,"mode_epoch":1,"brief":%q,"checkout":{"repo":%q,"ref":"main","base":%q}}`, runtimeHandle, spec.Issue, requestID, handleBriefText, checkout.String(), base)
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
	file, err := json.Marshal(map[string]string{"access_token": handleAccessToken, "dpop_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))})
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
			if repo != checkout || ref != base || role != "implementer" {
				t.Errorf("overlay resolved from %s %q %q, want the handle's checkout and role", repo, ref, role)
			}
			return handleOverlayText, nil
		},
	}
}

func TestLaunchPromptCarriesHandleBrief(t *testing.T) {
	t.Parallel()
	f := newFakeServerRuntime(t, nil, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	spec := f.spec(t, claim.RoleImplementer)
	setUpHandleWork(t, f, &spec, spec.Repository)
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
	if !strings.Contains(string(body), handleBriefText) || strings.Contains(string(body), handleAccessToken) {
		t.Fatal("the system prompt must contain the brief and no runtime credential")
	}
	if !strings.Contains(string(body), handleOverlayText) {
		t.Fatal("the system prompt must use the pinned base's overlay, not the working copy's")
	}
	if strings.Contains(strings.Join(f.pairs(t), "\n"), handleAccessToken) {
		t.Fatal("the pane environment must not carry the runtime credential")
	}
}

func TestEngineLaunchUsesItsRequestedRepositoryWorkspace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, repo string
		prepares   int
	}{
		{"same repository", "acme/widgets", 0},
		{"different repository", "acme/tools", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFakeServerRuntime(t, nil, quietLog())
			spec := f.spec(t, claim.RoleImplementer)
			target := ghrepo.MustParse(row.repo)
			setUpHandleWork(t, f, &spec, target)
			located, err := workspace.Location(f.stateDir, target, spec.Issue)
			if err != nil {
				t.Fatal(err)
			}
			preparations := 0
			f.prepareEngineWorkspace = func(_ context.Context, issue string, repo ghrepo.Repository) (string, error) {
				preparations++
				if repo != target || issue != spec.Issue {
					t.Fatalf("prepare workspace for %s %s, want %s %s", issue, repo, spec.Issue, target)
				}
				return "trunk", os.MkdirAll(located.Dir, 0o700)
			}
			readRole := f.sessionWork.ReadRole
			f.sessionWork.ReadRole = func(ctx context.Context, repo ghrepo.Repository, base, role string) (string, error) {
				if _, err := os.Stat(located.Dir); err != nil {
					t.Fatalf("read an overlay before preparing the checkout workspace: %v", err)
				}
				return readRole(ctx, repo, base, role)
			}
			loc, err := f.Spawn(t.Context(), spec)
			if err != nil {
				t.Fatalf("launch with handle checkout in %s: %v", target, err)
			}
			if preparations != row.prepares {
				t.Errorf("workspace preparations = %d, want %d", preparations, row.prepares)
			}
			if want := "LEGION_WORKSPACE=" + located.Dir; !slices.Contains(f.pairs(t), want) {
				t.Errorf("the launched pane's environment lacks %q", want)
			}
			if got, err := f.PodRepository(t.Context(), runtime.Known{Claim: spec.Claim, Locator: &loc}); err != nil || got != target.String() {
				t.Errorf("the launched pane records %q, %v, want the workspace repository %s", got, err, target)
			}
		})
	}
}

func TestRoleOverlayUsesDaemonGitWithPaneUserConfigured(t *testing.T) {
	t.Parallel()
	git := filepath.Join(t.TempDir(), "git")
	if err := execfile.Write(git, []byte(`#!/bin/sh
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
		opts.OverlayGit = git
		opts.OverlayReadToken = func(context.Context, ghrepo.Repository) (string, error) { return "fixture-token", nil }
	})
	got, err := r.sessionWork.ReadRole(t.Context(), ghrepo.MustParse("acme/widgets"), "main", "implementer")
	if err != nil || got != "daemon overlay text" {
		t.Fatalf("overlay = %q, %v; want the daemon's Git read", got, err)
	}
}
