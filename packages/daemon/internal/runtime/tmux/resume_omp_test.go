package tmux

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A role moved back to Oh My Pi from Claude Code resumes the session file its claim recorded, which
// is a Claude Code transcript, and the omp launcher passes it to `omp --resume` as it passes any
// recorded file. On the pinned binary that launch fails loudly: omp exits non-zero naming the file
// and saying it left it unmodified, answers no RPC frame, and the transcript's bytes are the same
// after. A fresh launch from the same command, HOME and profile answers `ready`, so the refusal is
// the transcript's, not a launch that could not start.
func TestThePinnedOhMyPiRefusesToResumeAClaudeCodeTranscript(t *testing.T) {
	omp := testbin.OMP(t)
	dir := t.TempDir()
	home, work := filepath.Join(dir, "home"), filepath.Join(dir, "work")
	testbin.OMPHome(t, omp, home)
	// A profile whose one model is an operator's provider that nothing listens on: RPC mode starts
	// only on a profile with a model, and naming it keeps the test off any credential the machine
	// carries. get_state makes no model call, so the provider is never dialled.
	agent := filepath.Join(home, ".omp", "profiles", "legion", "agent")
	for path, content := range map[string]string{
		filepath.Join(agent, "models.yml"): "providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n" +
			"    apiKey: unused\n    models:\n      - id: resume-test\n        name: Resume test\n",
		filepath.Join(agent, "config.yml"): "modelRoles:\n  default: operator/resume-test\n",
		filepath.Join(dir, "role.md"):      "The test's role prompt.\n",
		filepath.Join(work, ".keep"):       "",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	transcript, err := os.ReadFile(filepath.Join("testdata", "claude-transcript.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	recorded := filepath.Join(dir, "claude", "projects", "-workspace-LEGION-43", "11111111-2222-4333-8444-555555555555.jsonl")
	if err := os.MkdirAll(filepath.Dir(recorded), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recorded, transcript, 0o600); err != nil {
		t.Fatal(err)
	}

	launch := func(resume string) (stdout, stderr string, exitErr error) {
		t.Helper()
		spec := runtime.SpawnSpec{Claim: "legion-omp-legion-43-tester", ResumeSessionFile: resume, Prompt: runtime.PromptParts{RolePromptPaths: []string{filepath.Join(dir, "role.md")}}}
		host := Host{StateDir: dir}
		promptFile := writeLaunchPrompt(t, spec, host)
		inner, pairs, err := NewOmpLauncher(nil, shellprefix.Word(omp)).Launch(spec, host, promptFile)
		var want []string
		if resume != "" {
			want = []string{"-e", runtime.SessionExclusiveVariable + "=1"}
		}
		if err != nil || !slices.Equal(pairs, want) {
			t.Fatalf("Launch = %q, %v; want the pairs %q", pairs, err, want)
		}
		cmd := exec.CommandContext(testwait.Context(t), shell, "-c", inner)
		cmd.Dir = work
		cmd.Env = []string{"HOME=" + home, "OMP_PROFILE=legion", "PATH=/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}
		// The pane's own pairs, as tmux hands them to the pane's environment.
		for i := 1; i < len(pairs); i += 2 {
			cmd.Env = append(cmd.Env, pairs[i])
		}
		// One RPC request, then end of input: a session that started answers it and exits.
		cmd.Stdin = strings.NewReader(`{"type":"get_state","id":"1"}` + "\n")
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err = cmd.Run()
		return out.String(), errOut.String(), err
	}

	if stdout, stderr, err := launch(""); err != nil || !strings.Contains(stdout, `"type":"ready"`) {
		t.Fatalf("a fresh launch = %v, want ready on stdout\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}

	stdout, stderr, err := launch(recorded)
	if err == nil {
		t.Errorf("resuming the Claude Code transcript exited 0, want a refusal\nstdout: %s", stdout)
	}
	if want := `Cannot resume session "` + recorded + `": the session header is missing or malformed. The file was not modified.`; !strings.Contains(stderr, want) {
		t.Errorf("stderr does not say %q:\n%s", want, stderr)
	}
	if stdout != "" {
		t.Errorf("resuming the Claude Code transcript wrote RPC frames, want none:\n%s", stdout)
	}
	if after, err := os.ReadFile(recorded); err != nil || !bytes.Equal(after, transcript) {
		t.Errorf("the transcript after the refusal = %q, %v, want its bytes unchanged", after, err)
	}
}

func TestAResumedReviewerUsesTheOrdinarySessionDirectory(t *testing.T) {
	omp := testbin.OMP(t)
	dir := t.TempDir()
	home, recorded, launch := filepath.Join(dir, "home"), filepath.Join(dir, "recorded"), filepath.Join(dir, "launch")
	for _, path := range []string{recorded, launch} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPProfile(t, home,
		"providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: resume-test\n        name: Resume test\n",
		"modelRoles:\n  default: operator/resume-test\n")
	prompt := filepath.Join(dir, "role.md")
	if err := os.WriteFile(prompt, []byte("Review the fixture.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role claim.Role
		want string
	}{
		{claim.RoleReviewer, recorded},
		{claim.RoleTester, recorded},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			session := filepath.Join(t.TempDir(), "2000-01-01T00-00-00-000Z_11111111-2222-4333-8444-555555555555.jsonl")
			const header = `{"type":"session","version":3,"id":"11111111-2222-4333-8444-555555555555","timestamp":"2000-01-01T00:00:00.000Z","cwd":%q}` + "\n"
			if err := os.WriteFile(session, fmt.Appendf(nil, header, recorded), 0o600); err != nil {
				t.Fatal(err)
			}
			spec := runtime.SpawnSpec{Role: tc.role, ResumeSessionFile: session}
			command, pairs, err := NewOmpLauncher(nil, shellprefix.Word(omp)).Launch(spec, Host{StateDir: dir}, prompt)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(testwait.Context(t), shell, "-c", "exec "+command)
			cmd.Dir, cmd.Env = launch, testbin.OMPEnviron(home)
			for i := 1; i < len(pairs); i += 2 {
				cmd.Env = append(cmd.Env, pairs[i])
			}
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}()
			if _, err := in.Write([]byte(`{"type":"get_state","id":"1"}` + "\n")); err != nil {
				t.Fatal(err)
			}
			lines := bufio.NewScanner(out)
			for lines.Scan() {
				if line := lines.Text(); strings.Contains(line, `"command":"get_state"`) && strings.Contains(line, `"success":true`) {
					cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", cmd.Process.Pid))
					if err != nil || cwd != tc.want {
						t.Fatalf("resumed %s cwd = %q, %v; want %s", tc.role, cwd, err, tc.want)
					}
					return
				}
			}
			t.Fatalf("resumed %s did not answer get_state: %v", tc.role, lines.Err())
		})
	}
}
