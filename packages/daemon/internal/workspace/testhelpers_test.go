package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type testClock struct {
	now       time.Time
	overshoot time.Duration
	waits     []time.Duration
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 10, 13, 17, 49, 23, 0, time.UTC)}
}

func (c *testClock) Now() time.Time { return c.now }

func (c *testClock) Sleep(ctx context.Context, d time.Duration) error {
	c.advance(d + c.overshoot)
	c.waits = append(c.waits, d)
	return ctx.Err()
}

func (c *testClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func jjWrapper(t *testing.T, jj, before string) string {
	t.Helper()
	wrapper := filepath.Join(t.TempDir(), "jj")
	writeExecutable(t, wrapper, "#!/bin/sh\n"+before+"exec "+shellprefix.Literal(jj)+" \"$@\"\n")
	return wrapper
}

var provisionModes = []struct {
	name     string
	issuePod bool
}{
	{"tmux", false},
	{"issue pod", true},
}

func provisionSource(t *testing.T, req Request, issuePod bool) Source {
	t.Helper()
	if issuePod {
		return ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
	}
	return req.Source
}

func cutPackGitConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	hook := filepath.Join(dir, "cut-pack")
	writeExecutable(t, hook, "#!/bin/sh\n\"$@\" | head -c 20\n")
	config := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(config, []byte("[uploadpack]\n\tpackObjectsHook = "+hook+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return "GIT_CONFIG_GLOBAL=" + config
}

const testInstallationToken = "test-installation-token"

func fetchRequest(t *testing.T) FetchRequest {
	t.Helper()
	return FetchRequest{
		Repo: ghrepo.MustParse("acme/widgets"), Token: staticToken(testInstallationToken),
		CredentialDir: t.TempDir(), Root: t.TempDir(),
		Log: func(string) {}, Clock: clock.Real(),
	}
}

func isSharedCloneStep(argv []string) bool {
	return commandWith(argv, "jj", "git", "clone") || commandWith(argv, "jj", "git", "init", "--colocate") ||
		len(argv) > 0 && argv[0] == "git" && slices.Contains(argv, "ls-remote")
}

var literalRootCases = []struct{ name, root, sibling string }{
	{"unmatched bracket", "r[case", ""},
	{"backslash character", `r\case`, ""},
	{"bracket beside sibling", "r[x]", "rx"},
	{"backslash beside sibling", `r\case`, "rcase"},
	{"ordinary", "root", ""},
}

func literalRootDirs(t *testing.T, root, sibling string) (string, string) {
	t.Helper()
	parent := t.TempDir()
	root = filepath.Join(parent, root)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if sibling != "" {
		sibling = filepath.Join(parent, sibling)
		if err := os.MkdirAll(sibling, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return root, sibling
}
