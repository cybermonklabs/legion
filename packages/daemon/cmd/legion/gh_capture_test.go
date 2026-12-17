package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/ghairlock"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// realGHCandidates are the gh programs a test that drives the real gh may run, in the order it
// tries them: LEGION_GH_PATH alone when it is set (named), as in a Legion pane or pod, whose `gh`
// on PATH is the wrapper; otherwise every gh on PATH, first to last, but a script. A script is a
// wrapper of the machine's own (a gh shim that hands each call to the next gh on PATH), as boot
// refuses one for the real gh (daemon.RefuseScriptGH). The first gh on PATH need not be the real
// one: a machine's own gh wrapper can head PATH with the real gh further down it, as on a devbox
// whose dotfiles shim comes first, then mise's shim, then mise's install of gh.
func realGHCandidates() (candidates []string, named bool) {
	if path := os.Getenv("LEGION_GH_PATH"); path != "" {
		return []string{path}, true
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		// A relative PATH entry is skipped, as exec.LookPath("gh") refuses one (exec.ErrDot).
		if !filepath.IsAbs(dir) {
			continue
		}
		path, err := exec.LookPath(filepath.Join(dir, "gh"))
		if err != nil || slices.Contains(candidates, path) || daemon.RefuseScriptGH(path) != nil {
			continue
		}
		candidates = append(candidates, path)
	}
	return candidates, false
}

// gh runs with the projection's own gh directory for every command, so the token it prints is the
// role's real one even where its relay sends gh's requests through the airlock with the grant's
// placeholder: through the real gh, `gh auth token` prints the projection's token, and so does
// `gh auth status --show-token`, whose check of the token reached the airlock with the
// placeholder in its place, which shows the airlock route was live for the call. The real gh
// reads the projection's hosts.yml, whose github.com entry carries the airlock's marker, as it
// reads one without it: run alone with that directory, it prints the token (the control that
// chooses the gh under test).
func TestAuthTokenAndShowTokenPrintTheProjectionsToken(t *testing.T) {
	t.Parallel()
	candidates, named := realGHCandidates()
	if len(candidates) == 0 {
		t.Skip("no gh on this machine that is not a script: this test drives the real one")
	}
	const token = "ghs_acme_write"
	direct, airlock := startCaptureProxy(t), startCaptureProxy(t)
	for _, proxy := range []*captureProxy{direct, airlock} {
		proxy.answer("GET /", "{}")
	}
	root := filepath.Join(t.TempDir(), "gh")
	if _, err := ghconfig.WriteBundle(root, ghconfig.Bundle{Default: "acme", Dirs: map[string]ghconfig.Rendered{
		"acme": ghconfig.RenderAirlock(ghconfig.Render(token, "implement", time.Now().Add(time.Hour)), ghAirlockMarker),
	}}, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	mirror := filepath.Join(t.TempDir(), "gh-airlock")
	ghAirlockReleaseThrough(t, mirror, airlock)
	home := t.TempDir()
	env := map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_STATE_HOME": filepath.Join(home, ".state"),
		"XDG_DATA_HOME": filepath.Join(home, ".data"), "XDG_CACHE_HOME": filepath.Join(home, ".cache"),
		"HTTPS_PROXY": direct.url, "https_proxy": direct.url, "NO_PROXY": "", "no_proxy": "",
		"GH_NO_UPDATE_NOTIFIER": "1", "GH_PROMPT_DISABLED": "1", "GH_SPINNER_DISABLED": "1", "NO_COLOR": "1",
		"GH_TELEMETRY": "false", "DO_NOT_TRACK": "1", "GH_TOKEN": "", "GITHUB_TOKEN": "", "GH_HOST": "",
		"GH_CONFIG_DIR": ghconfig.Dir(root, "acme"), "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK":    leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
		leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
		// The capture proxy's CA stands in for GitHub's, and reaches the gh `legion gh` runs only
		// this way (testGhChildEnviron); an empty SSL_CERT_DIR trusts no system CA beside it.
		testGhChildEnv: "SSL_CERT_FILE=" + direct.caFile + "\nSSL_CERT_DIR=" + t.TempDir(),
	}
	gh, refused := "", []string{}
	for _, candidate := range candidates {
		cmd := exec.Command(candidate, "auth", "token")
		for name, value := range env {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
		cmd.Env = append(cmd.Env, "PATH="+os.Getenv("PATH"))
		out, err := cmd.Output()
		if err == nil && string(out) == token+"\n" {
			gh = candidate
			break
		}
		refused = append(refused, candidate+" printed "+strings.TrimSpace(string(out)))
	}
	switch {
	case gh == "" && named:
		t.Fatalf("LEGION_GH_PATH names no real gh: run with acme's directory, %s", refused[0])
	case gh == "":
		t.Skipf("no gh on PATH prints the token of the directory it is given: %s; set LEGION_GH_PATH to the real gh", strings.Join(refused, "; "))
	}
	env["LEGION_GH_PATH"] = gh
	env[ghairlock.DirVar] = mirror
	run := func(args ...string) (string, string) {
		t.Helper()
		cmd := legionCommand(t, home, env, append([]string{"gh"}, args...)...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("legion gh %s: %v: stdout %q, stderr %q", strings.Join(args, " "), err, stdout.String(), stderr.String())
		}
		return stdout.String(), stderr.String()
	}

	if stdout, stderr := run("auth", "token"); stdout != token+"\n" {
		t.Errorf("legion gh auth token printed %q (stderr %q), want the projection's token", stdout, stderr)
	}
	stdout, stderr := run("auth", "status", "--show-token")
	if printed := stdout + stderr; !strings.Contains(printed, "Token: "+token) || strings.Contains(printed, ghAirlockGrantPlaceholder) {
		t.Errorf("legion gh auth status --show-token printed %q, want the projection's token and no placeholder", printed)
	}
	var checks []string
	for _, request := range airlock.take() {
		checks = append(checks, request.host+request.path+" "+request.auth)
	}
	if want := "api.github.com/ token " + ghAirlockGrantPlaceholder; !slices.Contains(checks, want) {
		t.Errorf("the airlock received %q, want gh's check of its token, %q: the call's airlock route was not live", checks, want)
	}
	for _, request := range direct.take() {
		if request.auth == "token "+token {
			t.Errorf("gh's check of its token went direct to %s%s with the directory's token, want it through the airlock", request.host, request.path)
		}
	}
}
