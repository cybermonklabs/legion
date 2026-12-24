package main

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestRuntimeDiagnosticOverlayUsesTheConfiguredReviewReadLease(t *testing.T) {
	const token = "ghs_review_read_fixture"
	const overlay = "Only the configured Git origin supplies this role."
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token "+token {
			t.Error("App identity was not read under the review lease")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/graphql":
			fmt.Fprint(w, `{"data":{"viewer":{"login":"fixture-review[bot]"}}}`)
		case "/apps/fixture-review":
			fmt.Fprint(w, `{"id":2,"slug":"fixture-review"}`)
		case "/users/fixture-review[bot]":
			fmt.Fprint(w, `{"id":42}`)
		default:
			t.Errorf("unexpected App identity read: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	git := filepath.Join(dir, "git")
	proof := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	gitBody := fmt.Sprintf(`#!/bin/sh
set -eu
case " $* " in
  *" fetch "*" HEAD "*) test "$GIT_CONFIG_KEY_0" = 'http.https://github.com/acme/widgets.extraHeader'; test "$GIT_CONFIG_VALUE_0" = '%s' ;;
  *" fetch "*) exit 1 ;;
  *" rev-parse "*) printf '1111111111111111111111111111111111111111\n' ;;
  *" ls-tree "*) printf '100644 blob 1111111111111111111111111111111111111111\t.legion/roles/implementer.md\n' ;;
  *" cat-file -s "*) printf '52\n' ;;
  *" cat-file blob "*) printf '%%s' '%s' ;;
esac
`, proof, overlay)
	if err := os.WriteFile(git, []byte(gitBody), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nprintf '%s\\n' 'not logged in to any GitHub hosts' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	review := fmt.Sprintf(`test "$LEGION_GITHUB_OWNER" = acme && test "$LEGION_GITHUB_READ_ONLY" = 1 && printf '%%s' '{"installations":{"acme":{"installation_id":7,"token":%q,"expires_at":%q}}}'`, token, expires)
	cfg := config.Config{GitHubApps: config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", TokenCommand: "exit 1"},
		Review:    config.GitHubApp{AppID: "2", TokenCommand: review},
	}}
	read, closeReader, err := runtimeDiagnosticRoleReader(cfg, appauth.Options{BaseURL: server.URL, HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer closeReader()
	got, err := read(t.Context(), ghrepo.MustParse("acme/widgets"), "implementer")
	if err != nil || got != overlay {
		t.Fatalf("diagnostic overlay = %q, %v; want the configured read lease's overlay", got, err)
	}

	cfg.GitHubApps.Review.TokenCommand = `printf '%s' '{"installations":{}}'`
	readWithoutLease, closeWithoutLease, err := runtimeDiagnosticRoleReader(cfg, appauth.Options{BaseURL: server.URL, HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	defer closeWithoutLease()
	if _, err := readWithoutLease(t.Context(), ghrepo.MustParse("acme/widgets"), "implementer"); err == nil ||
		!strings.Contains(err.Error(), "GitHub Review App read lease for role overlays in acme/widgets") {
		t.Fatalf("missing lease returned %v; want a Review App read lease error", err)
	}
}
