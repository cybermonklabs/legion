package main

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// stderrToken is the fake credential these tests put in a URL; no real token is ever used.
const stderrToken = "FAKEtok3nZQ9x"

// What `legion gh` prints itself passes the URL rule on its way to stderr (newRoot). It refuses a
// call in a checkout whose remotes name two owners and names each remote by its URL as `git
// remote -v` lists it (ghroute.Remote.what), and a remote's URL can carry a token, as a remote
// added as https://x-access-token:<token>@github.com/... does: the refusal names that remote by
// its URL as the URL rule writes it (redact.URL, read from the rule, never written out here), and
// holds no token.
func TestLegionGhPrintsNoCredentialARemotesURLCarries(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	stub, _ := visibilityReadGh(t, ":\n")
	repository := t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	tmpRemote := "https://x-access-token:" + stderrToken + "@github.com/sjawhar/legion.git"
	for _, args := range [][]string{
		fixturegit.InitWorkTree("", "")[1:],
		{"remote", "add", "origin", "https://github.com/acme/widgets.git"},
		{"remote", "add", "tmp", tmpRemote},
	} {
		fixture.Run(repository, append([]string{"git"}, args...)...)
	}
	code, stdout, stderr := legionGhIn(t, repository, map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"GH_TOKEN": "", "GITHUB_TOKEN": "", "XDG_STATE_HOME": t.TempDir(),
	}, "", "pr", "list", "--json", "title")
	shown := strings.ReplaceAll(stdout+stderr, stderrToken, "<the token>")
	if code != 2 {
		t.Errorf("legion gh pr list = exit %d, %q; want exit 2", code, shown)
	}
	if strings.Contains(stdout+stderr, stderrToken) {
		t.Errorf("legion gh printed the token a remote's URL carries: %s", shown)
	}
	if want := `remote "tmp" (` + redact.URL(tmpRemote) + `)`; !strings.Contains(stderr, want) {
		t.Errorf("legion gh printed %q, want it to name %s", shown, want)
	}
}

// What any command prints itself passes the URL rule on its way to stderr (newRoot), cobra's own
// refusal of a flag's value among it: `legion state --port <url>` quotes the value it could not
// read, and prints that URL as the URL rule writes it (redact.URLCredentials, read from the rule,
// never written out here), with no credential.
func TestACommandsFlagRefusalPrintsNoCredentialItsValueCarries(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	const user = "x-access-token"
	value := "https://" + user + ":" + stderrToken + "@github.com/acme/widgets.git"
	code := run(context.Background(), []string{"legion", "state", "--port", value}, &stdout, &stderr)
	shown := strings.ReplaceAll(stdout.String()+stderr.String(), stderrToken, "<the token>")
	if code != 2 {
		t.Errorf("legion state --port <url> = exit %d, %q; want exit 2", code, shown)
	}
	if strings.Contains(stdout.String()+stderr.String(), stderrToken) {
		t.Errorf("legion state printed the token its flag's value carries: %s", shown)
	}
	if strings.Contains(stdout.String()+stderr.String(), user) {
		t.Errorf("legion state printed the user name its flag's value carries: %s", shown)
	}
	if want := redact.URLCredentials(`"` + value + `"`); !strings.Contains(stderr.String(), want) {
		t.Errorf("legion state printed %q, want it to quote the value as %s", shown, want)
	}
}

func TestRefusalNamesTheCodeOfACodedBodyAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		body string
		want string
	}{
		{"coded", `{"code":"ISSUE_CHANGED","error":"Dispatch refused the status write"}`, "the daemon answered 409 Conflict (ISSUE_CHANGED): Dispatch refused the status write"},
		{"sentence only", `{"error":"resume refused: the claim is launching"}`, "the daemon answered 409 Conflict: resume refused: the claim is launching"},
		{"not JSON", "upstream connect error\n", "the daemon answered 409 Conflict: upstream connect error"},
		{"not the coded shape", `{"code":"ISSUE_CHANGED","error":7}`, `the daemon answered 409 Conflict: {"code":"ISSUE_CHANGED","error":7}`},
		{"empty", "", "the daemon answered 409 Conflict"},
	} {
		if got := refusal(http.StatusConflict, []byte(row.body)); got != row.want {
			t.Errorf("%s: refusal(409, %q) = %q, want %q", row.name, row.body, got, row.want)
		}
	}
}
