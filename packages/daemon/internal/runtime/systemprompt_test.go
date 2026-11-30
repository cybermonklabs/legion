package runtime

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updateGolden = flag.Bool("update", false, "rewrite the prompt goldens this package pins")

// resumePromptDir holds the synthetic inputs of INFRA-6536's resume rows and, under golden/, the
// prompt files ComposePrompt makes of them (TestComposePromptResumeGoldens).
var resumePromptDir = filepath.Join("testdata", "resume-prompt")

// writePromptFiles writes each name's text under dir and returns the paths, in the order given.
func writePromptFiles(t *testing.T, dir string, files ...[2]string) []string {
	t.Helper()
	paths := make([]string, 0, len(files))
	for _, file := range files {
		path := filepath.Join(dir, file[0])
		if err := os.WriteFile(path, []byte(file[1]), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return paths
}

// The one text every launch's agent reads from its prompt file: the role prompt files
// concatenated, the addressing text as written (no shell reads it any more, so nothing in it is
// escaped), the deployment instructions, then one instructions file per arm in declaration order,
// joined by blank lines, each file's trailing newlines dropped. A launch in no experiment ends at
// the deployment's own.
func TestComposePrompt(t *testing.T) {
	dir := t.TempDir()
	roles := writePromptFiles(t, dir, [2]string{"common.md", "Common.\n"}, [2]string{"tester.md", "Tester.\n\n"})
	extra := writePromptFiles(t, dir, [2]string{"deployment.md", "Deployment.\n"},
		[2]string{"memory.md", "Memory.\n"}, [2]string{"long.md", "Long plans.\n"})
	addressing := "Your topic is `notifications.role.legion-omp-LEGION-42-tester` \"$HOME\" \\"
	for _, tc := range []struct {
		name  string
		parts PromptParts
		want  string
	}{
		{name: "role prompt alone", parts: PromptParts{RolePromptPaths: roles[:1]}, want: "Common."},
		{name: "role prompts, addressing and the deployment's instructions",
			parts: PromptParts{RolePromptPaths: roles, Addressing: addressing, DeploymentInstructionsPath: extra[0]},
			want:  "Common.\nTester.\n\n" + addressing + "\n\nDeployment."},
		{name: "every fragment, one variant instructions file per arm, in declaration order",
			parts: PromptParts{RolePromptPaths: roles, Addressing: addressing, DeploymentInstructionsPath: extra[0], VariantInstructionsPaths: extra[1:]},
			want:  "Common.\nTester.\n\n" + addressing + "\n\nDeployment.\n\nMemory.\n\nLong plans."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ComposePrompt(tc.parts)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("ComposePrompt =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
	if _, err := ComposePrompt(PromptParts{RolePromptPaths: []string{filepath.Join(dir, "missing.md")}}); !errors.Is(err, os.ErrNotExist) ||
		!strings.HasPrefix(err.Error(), "prompt file: ") {
		t.Errorf("ComposePrompt over a missing role prompt = %v, want the prompt file's own error", err)
	}
}

// The appended prompt files of INFRA-6536's resume rows
// (packages/pi-legion/extensions/infra-6536-resume-prefix-omp.test.ts), each the daemon's own
// output: what ComposePrompt makes for a root architect's launch from the synthetic role files and
// deployment instructions under testdata/resume-prompt, once for the first launch and once for
// each relaunch whose files changed one section, the deployment instructions' or the role
// prompt's. Each is testdata/resume-prompt/golden/<launch>.md, which -update writes and each row
// hands Oh My Pi as the launch's `--append-system-prompt` file. A relaunch differs from the first
// launch only where its changed file does: the first launch's text holds the unchanged file's text
// once, and that text replaced by the changed file's is the relaunch's.
func TestComposePromptResumeGoldens(t *testing.T) {
	in := func(name string) string { return filepath.Join(resumePromptDir, name) }
	// The rows' pane's role topic: `runLegionPane`'s claim token for its name, issue and role.
	first := PromptParts{
		RolePromptPaths:            []string{in("role-common.md"), in("role-architect.md")},
		Addressing:                 "Legion addressing: your role topic is `notifications.role.legion-resume-resume-1-architect`.",
		DeploymentInstructionsPath: in("deployment.md"),
	}
	deployment := first
	deployment.DeploymentInstructionsPath = in("deployment-changed.md")
	role := first
	role.RolePromptPaths = []string{in("role-common.md"), in("role-architect-changed.md")}
	base := composeGolden(t, "launch", first)
	for _, tc := range []struct {
		golden        string
		parts         PromptParts
		before, after string
	}{
		{"relaunch-deployment-section", deployment, "deployment.md", "deployment-changed.md"},
		{"relaunch-role-section", role, "role-architect.md", "role-architect-changed.md"},
	} {
		t.Run(tc.golden, func(t *testing.T) {
			got := composeGolden(t, tc.golden, tc.parts)
			was, now := trimmedFile(t, in(tc.before)), trimmedFile(t, in(tc.after))
			if strings.Count(base, was) != 1 {
				t.Fatalf("the first launch's text holds %s's text %d times, want once", tc.before, strings.Count(base, was))
			}
			if want := strings.Replace(base, was, now, 1); got != want {
				t.Errorf("the relaunch over %s composes\n%q\nwant the first launch's text with %s's in place of %s's:\n%q", tc.after, got, tc.after, tc.before, want)
			}
		})
	}
}

// composeGolden composes parts and compares the text with testdata/resume-prompt/golden/<name>.md,
// or writes it there under -update, and returns it.
func composeGolden(t *testing.T, name string, parts PromptParts) string {
	t.Helper()
	text, err := ComposePrompt(parts)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(resumePromptDir, "golden", name+".md")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return text
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run `go test ./internal/runtime/ -run '^TestComposePromptResumeGoldens$' -update`): %v", err)
	}
	if string(want) != text {
		t.Fatalf("%s is stale\n got: %q\nwant: %q", path, text, want)
	}
	return text
}

// trimmedFile is the text ComposePrompt takes from the file at path: its bytes without their
// trailing newlines.
func trimmedFile(t *testing.T, path string) string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimRight(string(text), "\n")
}

// A claim's prompt file is its own under the secrets directory, so the daemon prunes it with the
// claim's other files, and it is written as every secret file there is (WriteSecretFile).
func TestWriteSystemPromptWritesTheClaimsOwnFile(t *testing.T) {
	state := t.TempDir()
	path, err := WriteSystemPrompt(state, "legion-legion-legion-42-tester", "the prompt")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(state, "secrets", "legion-legion-legion-42-tester-system-prompt.md")
	if path != want {
		t.Fatalf("WriteSystemPrompt wrote %s, want %s", path, want)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "the prompt" {
		t.Fatalf("the prompt file holds %q, %v; want the prompt", got, err)
	}
}
