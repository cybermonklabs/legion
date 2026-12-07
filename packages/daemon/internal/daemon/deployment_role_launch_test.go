package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// checkerWords are the words of the checker's prompt file when its daemon boots.
const checkerWords = "You are the checker. Run the checks and report pass or fail."

// bootedChecker is the specs a daemon launches with (launchSpecs, as openSupervision builds them,
// on a runtime that provisions each claim's workspace itself and with no experiment) once boot has
// read its configuration and written its copies (prepare), for a deployment whose `roles` defines
// checker, of the type testing and the model checker-model, whose prompt file holds checkerWords;
// and the path of that prompt file.
func bootedChecker(t *testing.T, profile config.RoleProfile) (specs, string) {
	t.Helper()
	promptFile := filepath.Join(t.TempDir(), "checker.md")
	writeInstructions(t, promptFile, checkerWords+"\n")
	cfg := kubernetesConfig(t, "https://127.0.0.1:1")
	if profile != "" {
		cfg.Projects = map[string]config.Project{cfg.Project: {RoleProfile: profile}}
	}
	cfg.EnvoyTokenFile = writeSecret(t, "envoy-token", "envoy-bearer")
	cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))
	cfg.Roles = []config.Role{{Name: "checker", Type: "testing", PromptFile: promptFile, Model: "checker-model"}}
	p, err := prepare(cfg, quietLogger(), overrides{environ: []string{}})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	s := launchSpecs(cfg, &p, quietLogger(), false, nil, nil)
	return s, promptFile
}

// launchOf is s's spawn spec of role on issue, a child of the tree S1-1.
func launchOf(t *testing.T, s specs, issue string, role claim.Role) (runtime.SpawnSpec, error) {
	t.Helper()
	token, err := claim.NewToken(s.project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return s.SpawnSpec(context.Background(), supervise.Claim{Token: token, Issue: issue, Tree: "S1-1", Role: role})
}

// A deployment-defined role runs its own words between its selected profile's shared guidance,
// using its configured model. The test plants text in the state-local fragments and reads the
// same prompt assembler as a launch.
func TestADeploymentRoleLaunchesWithItsPromptAndModel(t *testing.T) {
	t.Parallel()
	for _, profile := range []config.RoleProfile{"", config.RoleProfileRebuilt} {
		t.Run(profile.Word(), func(t *testing.T) {
			t.Parallel()
			s, _ := bootedChecker(t, profile)
			beforePath := filepath.Join(s.stateDir, "prompts", "legacy", "roles", "mechanics", "headless.md")
			afterPath := s.prompts.Part("worker-common.md")
			if profile == config.RoleProfileRebuilt {
				beforePath, afterPath = s.prompts.Part("pod.md"), s.prompts.Part("core/common.md")
			}
			const before = "planted-before-marker-4333-b7e1"
			const after = "planted-shared-marker-4333-b7e1"
			for path, marker := range map[string]string{beforePath: before, afterPath: after} {
				part, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = part.WriteString("\n" + marker + "\n")
				if err := errors.Join(err, part.Close()); err != nil {
					t.Fatal(err)
				}
			}

			spec, err := launchOf(t, s, "S1-2", "checker")
			if err != nil {
				t.Fatalf("the checker's spawn spec: %v", err)
			}
			if want := []string{beforePath, config.RolePromptCopy(s.stateDir, "checker"), afterPath}; !slices.Equal(spec.Prompt.RolePromptPaths, want) {
				t.Errorf("the checker's prompt paths = %q, want %q", spec.Prompt.RolePromptPaths, want)
			}
			if spec.Model != "checker-model" {
				t.Errorf("the checker's model = %q, want checker-model", spec.Model)
			}
			prompt, err := runtime.ComposePrompt(spec.Prompt)
			if err != nil {
				t.Fatal(err)
			}
			start, own, end := strings.Index(prompt, before), strings.Index(prompt, "\n\n"+checkerWords), strings.Index(prompt, after)
			if start < 0 || own <= start || end <= own {
				t.Fatalf("checker prompt does not put its own paragraph between the selected shared guidance")
			}

			tester, err := launchOf(t, s, "S1-3", claim.RoleTester)
			if err != nil {
				t.Fatalf("the tester's spawn spec: %v", err)
			}
			if tester.Model != "" {
				t.Errorf("the tester's model = %q, want none: Legion's roles run the profile's @default", tester.Model)
			}

			if _, err := launchOf(t, s, "S1-4", "ghost"); err == nil || !strings.Contains(err.Error(), `unsupported role "ghost"`) {
				t.Errorf("the ghost's spawn spec = %v, want the refusal %q", err, `unsupported role "ghost"`)
			}
		})
	}
}

// A launch of a role the deployment defines reads the daemon's copy of the role's prompt file,
// never the operator's path: the file renamed after boot launches the role with the words boot
// read, as a launch keeps the copy of an instructions file that no longer reads
// (instructionsCopies). A file at the path again is read before the next launch, which carries its
// words with no restart.
func TestARolesPromptFileRenamedAfterBootLaunchesWithTheWordsBootRead(t *testing.T) {
	t.Parallel()
	s, promptFile := bootedChecker(t, "")
	prompt := func(issue string) string {
		t.Helper()
		spec, err := launchOf(t, s, issue, "checker")
		if err != nil {
			t.Fatalf("the checker's spawn spec on %s: %v", issue, err)
		}
		composed, err := runtime.ComposePrompt(spec.Prompt)
		if err != nil {
			t.Fatalf("the checker's prompt on %s: %v", issue, err)
		}
		return composed
	}

	if err := os.Rename(promptFile, promptFile+".renamed"); err != nil {
		t.Fatal(err)
	}
	if got := prompt("S1-2"); !strings.Contains(got, checkerWords) {
		t.Errorf("the launch after the rename lacks the words boot read, %q:\n%s", checkerWords, got)
	}

	const edited = "You are the checker. Report each failing check by name."
	writeInstructions(t, promptFile, edited+"\n")
	if got := prompt("S1-3"); !strings.Contains(got, edited) || strings.Contains(got, checkerWords) {
		t.Errorf("the launch after a new file at the path, want it to hold %q and not %q:\n%s", edited, checkerWords, got)
	}
}
