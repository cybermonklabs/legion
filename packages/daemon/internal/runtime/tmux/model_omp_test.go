package tmux

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/modelfake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

//nolint:paralleltest // testbin.OMPDir points the process's TMPDIR at its directory (t.Setenv).
func TestTheResumedPaneRunsTheConfiguredModel(t *testing.T) {
	omp := testbin.OMP(t)
	dir := testbin.OMPDir(t)
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		modelfake.WriteAnthropicText(w, "saved", "ok")
	}))
	defer server.Close()
	testbin.OMPHome(t, omp, home)
	agent := testbin.WriteOMPProfile(t, home,
		"providers:\n  operator:\n    baseUrl: "+server.URL+"\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: saved\n        name: Saved\n      - id: configured\n        name: Configured\n",
		"modelRoles:\n  default: operator/saved\n")
	if err := os.WriteFile(filepath.Join(dir, "role.md"), []byte("The test's role prompt.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	environ := testbin.OMPEnviron(home)
	run := func(command, stdin string) (stdout, stderr string, exitErr error) {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), shell, "-c", command)
		cmd.Dir, cmd.Env, cmd.Stdin = work, environ, strings.NewReader(stdin)
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		return out.String(), errOut.String(), err
	}

	if stdout, stderr, err := run(shellprefix.Word(omp)+" -p 'Reply ok.'", ""); err != nil {
		t.Fatalf("saving a session: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	sessions := filepath.Join(agent, "sessions")
	saved := testbin.SessionFiles(t, sessions)
	if len(saved) != 1 {
		t.Fatalf("the profile holds %q after one print-mode turn, want one session file", saved)
	}
	before, err := os.ReadFile(saved[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(before, []byte(`"model":"operator/saved"`)) {
		t.Fatalf("the saved session names no model_change on operator/saved:\n%s", before)
	}

	if err := os.WriteFile(filepath.Join(agent, "config.yml"), []byte("modelRoles:\n  default: operator/configured\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	spec := runtime.SpawnSpec{Claim: "legion-omp-legion-43-tester", ResumeSessionFile: saved[0], Prompt: runtime.PromptParts{RolePromptPaths: []string{filepath.Join(dir, "role.md")}}}
	host := Host{StateDir: dir}
	promptFile := writeLaunchPrompt(t, spec, host)
	inner, pairs, err := NewOmpLauncher(nil, shellprefix.Word(omp)).Launch(spec, host, promptFile)
	if want := []string{"-e", runtime.SessionExclusiveVariable + "=1"}; err != nil || !slices.Equal(pairs, want) {
		t.Fatalf("Launch = %q, %v; want the resumed pane's one pair %q", pairs, err, want)
	}
	environ = append(environ, pairs[1])

	without := strings.Replace(inner, " --model @default", "", 1)
	if without == inner {
		t.Fatalf("the pane's command carries no --model @default: %s", inner)
	}
	plain, stderr, err := run(without, `{"type":"get_state","id":"1"}`+"\n")
	if err != nil {
		t.Fatalf("%s: %v\nstdout: %s\nstderr: %s", without, err, plain, stderr)
	}
	if got := testbin.StateModel(t, plain); got != "operator/saved" {
		t.Errorf("without the flag the resumed pane runs %s, want the session's own operator/saved", got)
	}
	if got, want := testbin.ModelChanges(t, saved[0]), []string{"operator/saved"}; !slices.Equal(got, want) {
		t.Errorf("after the plain control, recorded model changes = %q, want %q", got, want)
	}

	stdout, stderr, err := run(inner, `{"type":"get_state","id":"1"}`+"\n")
	if err != nil {
		t.Fatalf("%s: %v\nstdout: %s\nstderr: %s", inner, err, stdout, stderr)
	}
	if got := testbin.StateModel(t, stdout); got != "operator/configured" {
		t.Errorf("the resumed pane runs %s, want the profile's operator/configured\nstderr: %s", got, stderr)
	}
	if got, want := testbin.ModelChanges(t, saved[0]), []string{"operator/saved", "operator/configured"}; !slices.Equal(got, want) {
		t.Errorf("after the role-alias resume, recorded model changes = %q, want %q", got, want)
	}

	if err := os.WriteFile(filepath.Join(agent, "config.yml"), []byte("modelRoles:\n  default: operator/saved\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plain, stderr, err = run(without, `{"type":"get_state","id":"1"}`+"\n")
	if err != nil {
		t.Fatalf("%s: %v\nstdout: %s\nstderr: %s", without, err, plain, stderr)
	}
	if got, want := testbin.StateModel(t, plain), "operator/configured"; got != want {
		t.Errorf("after the role moves back, the plain resumed pane runs %s, want the durable %s", got, want)
	}

	after, err := os.ReadFile(saved[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(after, before) {
		t.Errorf("the resumed session's earlier bytes changed:\nbefore: %s\nafter:  %s", before, after)
	}
	if files := testbin.SessionFiles(t, sessions); !slices.Equal(files, saved) {
		t.Errorf("the profile holds %q after the resumes, want the one session file %q", files, saved)
	}
}

//nolint:paralleltest // testbin.OMPDir points the process's TMPDIR at its directory (t.Setenv).
func TestAPaneNamingItsRolesModelRunsThatModel(t *testing.T) {
	omp := testbin.OMP(t)
	dir := testbin.OMPDir(t)
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPProfile(t, home,
		"providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: role-default\n        name: Role default\n      - id: checker\n        name: Checker\n",
		"modelRoles:\n  default: operator/role-default\n")
	if err := os.WriteFile(filepath.Join(dir, "role.md"), []byte("The test's role prompt.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := Host{StateDir: dir}
	for _, tc := range []struct{ model, want string }{
		{"", "operator/role-default"},
		{"operator/checker", "operator/checker"},
	} {
		spec := runtime.SpawnSpec{Claim: "legion-omp-legion-43-checker", Model: tc.model,
			Prompt: runtime.PromptParts{RolePromptPaths: []string{filepath.Join(dir, "role.md")}}}
		inner, _, err := NewOmpLauncher(nil, shellprefix.Word(omp)).Launch(spec, host, writeLaunchPrompt(t, spec, host))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(testwait.Context(t), shell, "-c", inner)
		var out, errOut bytes.Buffer
		cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = work, testbin.OMPEnviron(home), strings.NewReader(`{"type":"get_state","id":"1"}`+"\n"), &out, &errOut
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s: %v\nstdout: %s\nstderr: %s", inner, err, out.String(), errOut.String())
		}
		if got := testbin.StateModel(t, out.String()); got != tc.want {
			t.Errorf("the pane of a spec naming the model %q runs %s, want %s\nstderr: %s", tc.model, got, tc.want, errOut.String())
		}
	}
}
