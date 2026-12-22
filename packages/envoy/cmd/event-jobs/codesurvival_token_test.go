package main

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// envelope is a token file as its minter writes it: one line of JSON whose other fields hold
// values no error may show.
func envelope(token string) string {
	return `{"token":"` + token + `","expires_at":"2026-12-23T02:22:00Z","permissions":{"contents":"read","pull_requests":"read"},"repository_selection":"selected"}` + "\n"
}

// TestReadTokenFileReadsTheMintersObjectOrABareToken reads the minter's JSON object and a bare
// token, and refuses an object with no token, an empty one, broken JSON, an empty file, a token
// holding white space and a file that does not exist, each with an error that names the file and
// shows nothing it holds.
func TestReadTokenFileReadsTheMintersObjectOrABareToken(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, want := range map[string]string{envelope("ghs_fromjson"): "ghs_fromjson", "ghs_bare\n": "ghs_bare", "  ghs_padded \n\n": "ghs_padded"} {
		got, err := readTokenFile(write("good", name))
		if err != nil || got != want {
			t.Errorf("a file holding %q read %q, %v; want %q", name, got, err, want)
		}
	}
	for name, text := range map[string]string{
		"an object with no token":     `{"expires_at":"2026-12-23T02:22:00Z","permissions":{"contents":"read"},"repository_selection":"selected"}`,
		"an object with an empty one": envelope(""),
		"an object with a number":     `{"token":12345,"repository_selection":"selected"}`,
		"broken JSON":                 `{"token":"ghs_secretvalue"`,
		"an empty file":               "\n",
		"a token holding a space":     "ghs_secret value\n",
		"two lines":                   "ghs_secretvalue\nghs_other\n",
	} {
		path := write(strings.ReplaceAll(name, " ", "-"), text)
		got, err := readTokenFile(path)
		if err == nil {
			t.Errorf("%s: read %q and no error", name, got)
			continue
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("%s: the error %q does not name the file", name, err)
		}
		for _, held := range []string{"secret", "selected", "contents", "2026-12-23", "12345"} {
			if strings.Contains(err.Error(), held) {
				t.Errorf("%s: the error %q shows the file's %q", name, err, held)
			}
		}
	}
	missing := filepath.Join(dir, "missing")
	if _, err := readTokenFile(missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("a missing file: %v, want an error naming it", err)
	}
}

// TestGitHubTokenSettingTakesTheFileOverTheVariable: GITHUB_TOKEN_FILE's token, and the file to
// read again, where it is set; GITHUB_TOKEN's value and no file where it is not.
func TestGitHubTokenSettingTakesTheFileOverTheVariable(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(envelope("file-token")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_TOKEN", "env-token")
	t.Setenv("GITHUB_TOKEN_FILE", file)
	if token, current, err := githubTokenSetting(); err != nil || current != "file-token" || token != (githubToken{file: file}) {
		t.Fatalf("with both set: %+v, %q, %v; want the file and its token", token, current, err)
	}
	t.Setenv("GITHUB_TOKEN_FILE", "")
	if token, current, err := githubTokenSetting(); err != nil || current != "env-token" || token != (githubToken{value: "env-token"}) {
		t.Fatalf("control, GITHUB_TOKEN alone: %+v, %q, %v; want its value and no file", token, current, err)
	}
}

// TestGitHubClientReadsTheTokenFileAtEachRequest: a client on a token file sends, with each
// request and each attempt of one, the token the file holds as it is sent. The server rewrites the
// file while it answers a first read with a redirect, and the redirected attempt carries the new
// token, as a read sent again after a rate limit's wait does; the next read carries the newest.
// A file whose JSON object has no token fails the read with an error naming the file, and sends
// nothing. Control: a client on a fixed token sends it whatever the file holds.
func TestGitHubClientReadsTheTokenFileAtEachRequest(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "token")
	rewrite := func(text string) {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Error(err)
		}
	}
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.URL.Path == "/first" {
			rewrite("ghs_second\n")
			http.Redirect(w, r, "/redirected", http.StatusFound)
			return
		}
		fmt.Fprint(w, "[]")
	}))
	t.Cleanup(server.Close)
	rewrite(envelope("ghs_first"))
	client := newTokenGitHubClient(server.URL, githubToken{file: file}, 0, server.Client().Transport)
	var into []any
	if _, err := client.get(t.Context(), server.URL+"/first", &into); err != nil {
		t.Fatal(err)
	}
	rewrite(envelope("ghs_third"))
	if _, err := client.get(t.Context(), server.URL+"/next", &into); err != nil {
		t.Fatal(err)
	}
	rewrite(`{"expires_at":"2026-12-23T02:22:00Z","repository_selection":"selected"}`)
	_, err := client.get(t.Context(), server.URL+"/none", &into)
	if err == nil || !strings.Contains(err.Error(), file) || strings.Contains(err.Error(), "selected") {
		t.Fatalf("a file with no token: %v, want an error naming the file and showing nothing it holds", err)
	}
	fixed := newGitHubClient(server.URL, "ghs_fixed", server.Client().Transport)
	if _, err := fixed.get(t.Context(), server.URL+"/fixed", &into); err != nil {
		t.Fatal(err)
	}
	want := []string{"/first Bearer ghs_first", "/redirected Bearer ghs_second", "/next Bearer ghs_third", "/fixed Bearer ghs_fixed"}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(seen, want) {
		t.Fatalf("the server saw %q, want %q", seen, want)
	}
}

// TestCodeSurvivalReadsTheTokenFileBeforeEachRepository runs the job over two repositories with
// a token file that a git wrapper rewrites while the first is cloned, from the minter's object to
// a bare token. The first repository's clone carries the old token, the second's the new one, and
// so does each of its GitHub reads, which the fake GitHub holds to the new token. Control: with no
// token file the job keeps the token it started with, GITHUB_TOKEN's, for both, though the file
// changes.
func TestCodeSurvivalReadsTheTokenFileBeforeEachRepository(t *testing.T) {
	// The first repository by name, which asks GitHub nothing; survivalRepo asks it.
	const first = "example-org/an-earlier-repo"
	header := func(token string) string {
		return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	}
	run := func(t *testing.T, useFile bool, servedToken string) map[string]string {
		h := buildSurvivalHistory(t)
		bare := filepath.Join(strings.TrimPrefix(h.remote.base, "file://"), first+".git")
		if err := os.MkdirAll(bare, 0o755); err != nil {
			t.Fatal(err)
		}
		h.remote.git(bare, nil, "init", "-q", "--bare", "--initial-branch=main", bare)
		h.remote.git(h.remote.work, nil, "push", "-q", bare, h.c0+":refs/heads/main")
		store := historyStore(t, h)
		store.listed = append(store.listed, listedRepository{Project: "EXAMPLE", Repository: first, StartMillis: survivalT0.UnixMilli()})
		github := historyGitHub(t, h, servedToken)

		dir := t.TempDir()
		tokenFile := filepath.Join(dir, "token")
		if err := os.WriteFile(tokenFile, []byte(envelope("old-token")), 0o600); err != nil {
			t.Fatal(err)
		}
		real, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		log, wrapper := filepath.Join(dir, "calls"), filepath.Join(dir, "git")
		script := "#!/bin/sh\nprintf '%s\\t%s\\n' \"$GIT_CONFIG_VALUE_0\" \"$*\" >> '" + log + "'\n" +
			"case \"$*\" in clone*" + first + ".git*) printf 'new-token\\n' > '" + tokenFile + "' ;; esac\n" +
			"exec '" + real + "' \"$@\"\n"
		if err := testexec.WriteFile(wrapper, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		job := survivalJobAt(t, store, h.remote, github, at(80))
		job.git = wrapper
		if useFile {
			job.home = t.TempDir()
			job.github = newTokenGitHubClient(github.server.URL, githubToken{file: tokenFile}, 0, github.server.Client().Transport)
		}
		runJob(t, job)
		if github.requests == 0 {
			t.Fatalf("the run asked GitHub nothing, want %s's reads", survivalRepo)
		}
		calls, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		clones := map[string]string{}
		for line := range strings.Lines(string(calls)) {
			value, args, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
			if !strings.HasPrefix(args, "clone ") {
				continue
			}
			for _, repo := range []string{first, survivalRepo} {
				if strings.Contains(args, "/"+repo+".git ") {
					clones[repo] = value
				}
			}
		}
		return clones
	}
	t.Run("a token file", func(t *testing.T) {
		clones := run(t, true, "new-token")
		if clones[first] != header("old-token") || clones[survivalRepo] != header("new-token") {
			t.Fatalf("the clones carried %q, want %s's the old token's header and %s's the new one's", clones, first, survivalRepo)
		}
	})
	t.Run("control: GITHUB_TOKEN alone", func(t *testing.T) {
		clones := run(t, false, "env-token")
		if clones[first] != header("env-token") || clones[survivalRepo] != header("env-token") {
			t.Fatalf("the clones carried %q, want each the starting token's header", clones)
		}
	})
}
