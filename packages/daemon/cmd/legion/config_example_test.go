package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	configpkg "github.com/sjawhar/legion/daemon/internal/config"
)

// The legion.yaml example the repository ships (deploy/kubernetes/daemon/legion.yaml.example, the
// docs site's configuration reference) passes `legion config check` once the files it
// names exist, as its header says: a loader change that would refuse it fails here rather than on
// an operator's first check. The example names no Postgres; the environment does, as its comment
// offers.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestShippedLegionYAMLExamplePassesCheckConfig(t *testing.T) {
	checkShippedExample(t, func(example string) string { return example })
}

// The example's commented role_config_files, uncommented with the operator-roles volume and mount
// it points to, passes the same check, and names the three roles' overlays.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestShippedLegionYAMLExamplesRoleConfigFilesPassCheckConfig(t *testing.T) {
	config := checkShippedExample(t, func(example string) string {
		return uncommentExample(t, example,
			"# role_config_files:",
			"#   implementer: [/etc/legion-operator-roles/fallback.yml]",
			"#   tester: [/etc/legion-operator-roles/fallback.yml]",
			"#   merger: [/etc/legion-operator-roles/fallback.yml]",
			"        # - name: operator-roles",
			"        #   config_map: {name: legion-operator-roles}",
			"        # - {volume: operator-roles, mount_path: /etc/legion-operator-roles}",
		)
	})
	cfg, err := configpkg.LoadForValidation(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.RoleConfigFiles) != 3 {
		t.Errorf("RoleConfigFiles = %v, want the implementer's, the tester's and the merger's", cfg.RoleConfigFiles)
	}
}

// `legion config check` reads back the models a role of an owner's plan may name
// (config.Config.ListedModels), on one line right after the project lines: the file's `models`,
// then each model a role of `roles` names that `models` lacks, in the file's order. It says `none`
// where there is no such model. A deployment whose only model is a role's prints that model, the
// list the owner is told and register_plan judges a plan by.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestCheckConfigPrintsTheListedModels(t *testing.T) {
	const checker = "roles: {checker: {type: testing, prompt_file: checker.md, model: m-two}}\n"
	const checkerLine = "roles.checker: type testing, model m-two, App review, prompt <dir>/checker.md\n"
	for _, tc := range []struct{ name, key, line, roles string }{
		{name: "two models", key: "models: [m-one, m-two]\n", line: "models: m-one, m-two\n"},
		{name: "no key", line: modelsNoneLine},
		{name: "a role's model alone", key: checker, line: "models: m-two\n", roles: checkerLine},
		{name: "the key, then a role's model", key: "models: [m-one]\n" + checker, line: "models: m-one, m-two\n", roles: checkerLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := stageShippedExample(t, func(example string) string { return example + "\n" + tc.key })
			dir := filepath.Dir(config)
			if err := os.WriteFile(filepath.Join(dir, "checker.md"), []byte("You check the change.\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errb bytes.Buffer
			code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
			want := strings.Replace(shippedExampleCheckOK, modelsNoneLine, tc.line+strings.ReplaceAll(tc.roles, "<dir>", dir), 1)
			if code != 0 || out.String() != want {
				t.Fatalf("legion config check with %q = %d, stdout %q, stderr %q; want 0 and %q", tc.key, code, out.String(), errb.String(), want)
			}
		})
	}
}

// The example's commented memory block, uncommented with the operator-memory volume and mount it
// points to, passes the same check, and names the project's mode and overlay. The block's
// `instructions` stays commented: boot reads that file from the daemon's own disk, and the example
// names a path only an operator has.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestShippedLegionYAMLExamplesMemoryPassesCheckConfig(t *testing.T) {
	config := checkShippedExample(t, func(example string) string {
		example = uncommentExample(t, example,
			"  # WIDGETS:",
			"  #   memory:",
			"  #     mode: on",
			"  #     config_files: [/etc/legion-memory/memory.yml]",
			"        # - name: operator-memory",
			"        #   config_map: {name: legion-operator-memory}",
			"        # - {volume: operator-memory, mount_path: /etc/legion-memory}",
		)
		// The example's two forms of the project entry are alternatives: the empty one it ships
		// active, and the commented one that carries the optional keys. An operator turning memory
		// on moves to the second, so this comments the first out, after the uncommenting above, to
		// which a commented `WIDGETS: {}` would otherwise be the first `# WIDGETS:` line.
		return strings.Replace(example, "\n  WIDGETS: {}", "\n  # WIDGETS: {}", 1)
	})
	cfg, err := configpkg.LoadForValidation(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	memory := cfg.Projects["WIDGETS"].Memory
	if memory.Mode != configpkg.ExperimentOn || !slices.Equal(memory.ConfigFiles, []string{"/etc/legion-memory/memory.yml"}) {
		t.Errorf("the WIDGETS memory block = %+v, want mode on with the operator-memory overlay alone", memory)
	}
	if memory.InstructionsPath != "" {
		t.Errorf("the WIDGETS memory instructions = %q, want none: the example leaves that key commented", memory.InstructionsPath)
	}
}

// The example's commented experiments block, uncommented with the operator-experiments volume and
// mount its one arm's overlay points to, passes the same check, and names the experiment the
// project declares: its mode, its unit, and the two arms it compares. The arm that names no file
// is the control, which is why only one of the two carries an overlay.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestShippedLegionYAMLExamplesExperimentsPassCheckConfig(t *testing.T) {
	config := checkShippedExample(t, func(example string) string {
		example = uncommentExample(t, example,
			"  # WIDGETS:",
			"  #   experiments:",
			"  #     plan-length:",
			"  #       mode: random",
			"  #       unit: issue",
			"  #       variants:",
			"  #         - name: long",
			"  #           weight: 1",
			"  #           config_files: [/etc/legion-experiments/plan-length.yml]",
			"  #         - name: control",
			"        # - name: operator-experiments",
			"        #   config_map: {name: legion-operator-experiments}",
			"        # - {volume: operator-experiments, mount_path: /etc/legion-experiments}",
		)
		// The example's two forms of the project entry are alternatives, as the memory test says:
		// the active empty one is commented out so the uncommented one is the project's whole entry.
		return strings.Replace(example, "\n  WIDGETS: {}", "\n  # WIDGETS: {}", 1)
	})
	cfg, err := configpkg.LoadForValidation(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	declared := cfg.Projects["WIDGETS"].Experiments
	if len(declared) != 1 {
		t.Fatalf("the WIDGETS experiments = %+v, want the plan-length experiment alone", declared)
	}
	plan := declared[0]
	if plan.Name != "plan-length" || plan.Mode != configpkg.ExperimentRandom || plan.Unit != configpkg.ExperimentIssue {
		t.Errorf("the WIDGETS experiment = %+v, want plan-length at mode random over the issue", plan)
	}
	want := []configpkg.Variant{
		{Name: "long", Weight: 1, ConfigFiles: []string{"/etc/legion-experiments/plan-length.yml"}},
		{Name: "control", Weight: 1},
	}
	if !slices.EqualFunc(plan.Variants, want, func(got, want configpkg.Variant) bool {
		return got.Name == want.Name && got.Weight == want.Weight &&
			slices.Equal(got.ConfigFiles, want.ConfigFiles) && got.InstructionsPath == want.InstructionsPath
	}) {
		t.Errorf("the plan-length variants = %+v, want %+v: the control arm names no file", plan.Variants, want)
	}
	// The `memory` block stays commented beside it, so the project declares the one experiment:
	// a project writing the block and experiments.memory together is refused.
	if memory := cfg.Projects["WIDGETS"].Memory; memory.Mode != "" {
		t.Errorf("the WIDGETS memory block = %+v, want none: this test uncomments the experiments block alone", memory)
	}
}

// The example's commented experiment that sets how each issue is done, uncommented alone, passes
// the same check, and names its two arms with the group each sets: `owner`, whose issues take the
// plan their owner gives, and `default`, whose issues run the project's default steps. It needs no
// volume and no mount: neither arm names a file.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestShippedLegionYAMLExamplesPlanningExperimentPassesCheckConfig(t *testing.T) {
	config := checkShippedExample(t, func(example string) string {
		example = uncommentExample(t, example,
			"  # WIDGETS:",
			"  #   experiments:",
			"  #     planning: {mode: random, unit: issue, variants: [{name: owner, plan: owner}, {name: default, plan: default}]}",
		)
		return strings.Replace(example, "\n  WIDGETS: {}", "\n  # WIDGETS: {}", 1)
	})
	cfg, err := configpkg.LoadForValidation(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	declared := cfg.Projects["WIDGETS"].Experiments
	if len(declared) != 1 || declared[0].Name != "planning" || declared[0].Mode != configpkg.ExperimentRandom || declared[0].Unit != configpkg.ExperimentIssue {
		t.Fatalf("the WIDGETS experiments = %+v, want the planning experiment alone, at mode random over the issue", declared)
	}
	want := []configpkg.Variant{
		{Name: "owner", Weight: 1, Plan: configpkg.PlanGroupOwner},
		{Name: "default", Weight: 1, Plan: configpkg.PlanGroupDefault},
	}
	if !slices.EqualFunc(declared[0].Variants, want, func(got, want configpkg.Variant) bool {
		return got.Name == want.Name && got.Weight == want.Weight && got.Plan == want.Plan && len(got.ConfigFiles) == 0
	}) {
		t.Errorf("the planning variants = %+v, want %+v", declared[0].Variants, want)
	}
}

// The example's commented commit_issue_trailer_repos, uncommented, passes the same check and
// names the one repository whose commits a pane of the project stamps with its issue key. It
// needs no volume and no mount: the key names repositories, not files.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestShippedLegionYAMLExamplesCommitIssueTrailerReposPassesCheckConfig(t *testing.T) {
	config := checkShippedExample(t, func(example string) string {
		example = uncommentExample(t, example,
			"  # WIDGETS:",
			"  #   commit_issue_trailer_repos: [acme/widgets]",
		)
		// The example's two forms of the project entry are alternatives, as the memory test says:
		// the active empty one is commented out so the uncommented one is the project's whole entry.
		return strings.Replace(example, "\n  WIDGETS: {}", "\n  # WIDGETS: {}", 1)
	})
	cfg, err := configpkg.LoadForValidation(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	stamped := cfg.Projects["WIDGETS"].CommitIssueTrailerRepos
	if len(stamped) != 1 || stamped[0].String() != "acme/widgets" {
		t.Errorf("the WIDGETS commit_issue_trailer_repos = %v, want acme/widgets alone", stamped)
	}
}

// The example's commented review_on_github, uncommented, passes the same check with the same
// stdout, and leaves the project's reviewer approving on GitHub: the word the example ships is
// the one this release takes.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestShippedLegionYAMLExamplesReviewOnGitHubPassesCheckConfig(t *testing.T) {
	config := checkShippedExample(t, func(example string) string {
		example = uncommentExample(t, example,
			"  # WIDGETS:",
			"  #   review_on_github: approve",
		)
		// The example's two forms of the project entry are alternatives, as the memory test says:
		// the active empty one is commented out so the uncommented one is the project's whole entry.
		return strings.Replace(example, "\n  WIDGETS: {}", "\n  # WIDGETS: {}", 1)
	})
	cfg, err := configpkg.LoadForValidation(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Projects["WIDGETS"].CommentReviews {
		t.Error("the WIDGETS review_on_github uncommented gives comment reviews, want the approving reviews of approve")
	}
}

// The example's commented watched_workflows, uncommented, passes the same check, whose stdout is
// the shipped example's with the one line naming the project's two workflows, each with the
// events it resolved to: the entry that names none watches schedule runs alone. The list is a
// block list, one entry a line, as the example writes it, since an entry's events hold a comma.
// It needs no volume, no mount and no controller setting.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestShippedLegionYAMLExamplesWatchedWorkflowsPassesCheckConfig(t *testing.T) {
	config := stageShippedExample(t, func(example string) string {
		example = uncommentExample(t, example,
			"  # WIDGETS:",
			"  #   watched_workflows:",
		)
		example = uncommentFoldedLines(t, example, "\n    watched_workflows:\n", "  #     - ")
		// The example's two forms of the project entry are alternatives, as the memory test says:
		// the active empty one is commented out so the uncommented one is the project's whole entry.
		return strings.Replace(example, "\n  WIDGETS: {}", "\n  # WIDGETS: {}", 1)
	})

	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

	// The line after the project's steps line names the two entries, each with the events it
	// resolved to; the explanation after them is the CLI's to word.
	steps := defaultStepsTodayLine("WIDGETS")
	before, after, found := strings.Cut(shippedExampleCheckOK, steps)
	head := before + steps
	entries := `projects.WIDGETS.watched_workflows: ["acme/widgets/release.yml@schedule", "acme/widgets/nightly.yaml@schedule,workflow_dispatch"] — `
	got := out.String()
	line, rest, cut := strings.Cut(strings.TrimPrefix(got, head), "\n")
	if code != 0 || errb.Len() != 0 || !found || !strings.HasPrefix(got, head) || !cut || !strings.HasPrefix(line, entries) || rest != after {
		t.Fatalf("legion config check on the example with watched_workflows = %d, stdout %q, stderr %q; want 0 and %q, then a line starting %q, then %q", code, got, errb.String(), head, entries, after)
	}
}

// The example's commented leak_check block, uncommented with a digest in place of its placeholder,
// passes the same check and settles on the repository and the manifest digest it names. It needs
// no volume and no mount: the block names a repository and a digest, not files.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestShippedLegionYAMLExamplesLeakCheckPassesCheckConfig(t *testing.T) {
	checker := strings.Repeat("5e", 32)
	config := checkShippedExample(t, func(example string) string {
		example = uncommentExample(t, example,
			"# leak_check:",
			"#   repository: example-org/deployment",
			"#   manifest_sha256: <64 hex digits>",
		)
		return strings.Replace(example, "manifest_sha256: <64 hex digits>", "manifest_sha256: "+checker, 1)
	})
	cfg, err := configpkg.LoadForValidation(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.LeakCheck; got.Repository.String() != "example-org/deployment" || got.ManifestSHA256 != checker {
		t.Errorf("the leak_check block uncommented settles on %+v, want example-org/deployment and %s", got, checker)
	}
}

// The example's first commented hook is the hook a file that names no `hooks:` key runs, its
// words included, so an operator reads the shipped default in the file it edits. Uncommented, it
// loads as exactly that hook: a default changed in one place and not the other would have the
// example teach a hook no daemon runs. The lines of its folded `prompt` are uncommented by their
// form, not their words, so the two copies are held to each other and no third copy is held here.
// The example's second hook names a `prompt_file`, a path only an operator has, whose words the
// check reads, so it is covered no more than the memory block's `instructions` is.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestShippedLegionYAMLExamplesFirstHookIsTheShippedDefault(t *testing.T) {
	config := checkShippedExample(t, func(example string) string {
		example = uncommentExample(t, example,
			"# hooks:",
			"#   - name: work-back",
			"#     on: work_back",
			"#     moves: any",
			"#     every: 5",
			"#     roles: [implementer, tester, reviewer]",
			"#     prompt: >-",
		)
		return uncommentFoldedLines(t, example, "\n    prompt: >-\n", "#       ")
	})
	cfg, err := configpkg.LoadForValidation(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := configpkg.DefaultHooks()
	if !reflect.DeepEqual(cfg.Hooks, want) {
		t.Errorf("the hooks of the example's first hook uncommented = %+v, want the shipped default %+v", cfg.Hooks, want)
	}
}

// The example's commented worker_silence_minutes, uncommented with a value one minute under the
// floor, is refused by the same check, which names the key, the value and the floor. The shipped
// line is where an operator reads what the key takes, so a floor it stated wrongly would be an
// operator's file refused on their first check; here it is this test that fails instead. The line
// stays commented in the file itself: an active key would change the stdout
// TestShippedLegionYAMLExamplePassesCheckConfig holds exactly.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestShippedLegionYAMLExampleRefusesAWorkerSilenceUnderTheFloor(t *testing.T) {
	config := stageShippedExample(t, func(example string) string {
		example = uncommentExample(t, example, "# worker_silence_minutes: 30")
		return strings.Replace(example, "worker_silence_minutes: 30", "worker_silence_minutes: 5", 1)
	})

	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

	want := "legion config check: worker_silence_minutes (5m0s) is below the 6m0s floor under it: a healthy phase worker that has not completed its phase is quiet for the 5m its phase reminder waits before it comes again (DEFAULT_STALL_LIMITS.reminderMs), so a shorter bound would send a second task for work the worker already holds, to a worker whose own reminder is about to start a turn\n"
	if code != 1 || out.Len() != 0 || errb.String() != want {
		t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
	}
}

// The example's commented worker_background_hours, uncommented with a value at the silence bound
// the file ships commented beside it, is refused by the check that holds the two to their
// relation, which names both keys and both values. The shipped line is where an operator reads
// what the key takes, so a relation it stated wrongly would be an operator's file refused on
// their first check; here it is this test that fails instead. The line stays commented in the
// file itself, as the silence key's does, for the same reason: an active key would change the
// stdout TestShippedLegionYAMLExamplePassesCheckConfig holds exactly.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestShippedLegionYAMLExampleRefusesAWorkerBackgroundAtTheSilenceBound(t *testing.T) {
	config := stageShippedExample(t, func(example string) string {
		example = uncommentExample(t, example, "# worker_background_hours: 4")
		return strings.Replace(example, "worker_background_hours: 4", "worker_background_hours: 0.5", 1)
	})

	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

	want := "legion config check: worker_background_hours (30m0s) is at or below worker_silence_minutes (30m0s): the bound on background work a worker reports must be above the bound on its silence, since a shorter one would name a job that has barely begun and would race the repair that sends the same worker its phase's task again\n"
	if code != 1 || out.Len() != 0 || errb.String() != want {
		t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
	}
}

// memoryGuardExampleLines are the example's commented memory_guard block, line by line, as an
// operator turning it on uncomments it: `issue_pods` first and `controller_pod` after it, in the
// file's order, since uncommentExample takes the first commented line that starts with each, and
// the two blocks carry the same members at the same defaults but the act share, 75 for issue pods
// and 85 for the controller's pod, and the wait after a kill, 5 seconds for issue pods and 1 for
// the controller's pod.
var memoryGuardExampleLines = []string{
	"    # memory_guard:",
	"    #   issue_pods:",
	"    #     enabled: true",
	"    #     act_percent: 75",
	"    #     floor_percent: 10",
	"    #     wait_seconds: 5",
	"    #     interval_milliseconds: 100",
	"    #   controller_pod:",
	"    #     enabled: true",
	"    #     act_percent: 85",
	"    #     floor_percent: 10",
	"    #     wait_seconds: 1",
	"    #     interval_milliseconds: 100",
}

// The example's commented memory_guard block, uncommented, passes the same check and settles on
// the guard on for both pod kinds at the defaults the block states, which are the wire's own
// (config.DefaultMemoryGuard): a default changed in the wire and not in the example would have the
// example teach a number no daemon runs. Issue pods act at 75% and the controller's pod at 85%, and
// the controller pod's wait_seconds is 1. The block writes issue_pods' act share out, and a share
// the file sets is sent to every issue pod launcher, so an issue pod launcher whose hello does not
// say that its guard acts again after a give-up is sent 75 under the block where the defaults send
// it 85; the block's own comment says so.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestMemoryGuardTheShippedExamplesBlockPassesCheckConfig(t *testing.T) {
	config := checkShippedExample(t, func(example string) string {
		return uncommentExample(t, example, memoryGuardExampleLines...)
	})
	cfg, err := configpkg.LoadForValidation(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	guard := cfg.Runtime.Kubernetes.MemoryGuard
	want := configpkg.DefaultMemoryGuard()
	want.IssuePodsActPercentSet = true
	if guard != want {
		t.Errorf("the example's memory_guard block uncommented settles on %+v, want the defaults with issue_pods' act share set, so it is sent to every issue pod launcher %+v", guard, want)
	}
	if issue, controller := guard.IssuePods.ActPercent, guard.ControllerPod.ActPercent; issue != 75 || controller != 85 {
		t.Errorf("the example's issue_pods acts at %d%% and its controller_pod at %d%%, want 75 and 85", issue, controller)
	}
	if got := guard.ControllerPod.WaitSeconds; got != 1 {
		t.Errorf("the example's controller_pod waits %d seconds after a kill, want 1", got)
	}
}

// The example's memory_guard block, uncommented with either pod kind's act_percent at 91, one
// above the 90 both kinds take (INFRA-3531 R4 of spec version 43), is refused by the same check:
// exit 1 and one line naming that kind's whole key and both ends of its range, which is what an
// operator who edits the shipped block past that range reads. It checks the loader's refusal, not
// the range the block's own comment states. The block stays commented in the file itself: its
// values are the defaults, which apply without it.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestMemoryGuardTheShippedExampleRefusesAnActShareAboveItsRange(t *testing.T) {
	for _, kind := range []struct {
		name    string
		shipped int
		max     int
	}{{"issue_pods", 75, 90}, {"controller_pod", 85, 90}} {
		t.Run(kind.name, func(t *testing.T) {
			config := stageShippedExample(t, func(example string) string {
				example = uncommentExample(t, example, memoryGuardExampleLines...)
				// The kind's own act_percent, the one the example ships it with: the first after
				// its key.
				at := strings.Index(example, "\n      "+kind.name+":")
				if at < 0 {
					t.Fatalf("the uncommented example has no %s block", kind.name)
				}
				shipped := fmt.Sprintf("act_percent: %d", kind.shipped)
				if !strings.Contains(example[at:], shipped) {
					t.Fatalf("the uncommented example's %s block has no %q", kind.name, shipped)
				}
				return example[:at] + strings.Replace(example[at:], shipped, fmt.Sprintf("act_percent: %d", kind.max+1), 1)
			})

			var out, errb bytes.Buffer
			code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
			t.Logf("legion config check exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())

			want := fmt.Sprintf("legion config check: runtime.kubernetes.memory_guard.%s.act_percent must be between 50 and %d\n", kind.name, kind.max)
			if code != 1 || out.Len() != 0 || errb.String() != want {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
			}
		})
	}
}

// The example's commented session_database block, its writer_audience included, uncommented under
// `session_store: cloudsql-iam` with session_dsn_secret taken out, passes the same check as
// shipped, with the same stdout. Its impersonate_service_account set to the account's login form
// rather than its email is refused, naming the member and the value, and a user that is not the
// account's login is refused, naming the login the account has. The block is where an operator
// reads what each member takes, so a member it showed wrongly would be an operator's file refused
// on their first check; here it is this test that fails instead. The block stays commented in the
// file itself: the shipped store is postgres, and the stdout
// TestShippedLegionYAMLExamplePassesCheckConfig holds is that store's.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestShippedLegionYAMLExamplesSessionDatabasePassesCheckConfigOnlyWithTheAccountsEmailAndLogin(t *testing.T) {
	for _, tc := range []struct {
		name           string
		edit           [][2]string
		code           int
		stdout, stderr string
	}{
		{name: "as shipped", code: 0, stdout: shippedExampleCheckOK},
		{name: "impersonate_service_account as the account's login",
			edit: [][2]string{{"impersonate_service_account: legion-sessions@example-project.iam.gserviceaccount.com", "impersonate_service_account: legion-sessions@example-project.iam"}},
			code: 1,
			stderr: `legion config check: runtime.kubernetes.session_database.impersonate_service_account must be a Google service account's email,` +
				" such as <name>@<project>.iam.gserviceaccount.com\n"},
		{name: "user as another login",
			edit: [][2]string{{"user: legion-sessions@example-project.iam ", "user: other@example-project.iam "}},
			code: 1,
			stderr: `legion config check: runtime.kubernetes.session_database.user must be "legion-sessions@example-project.iam":` +
				" Cloud SQL's IAM login for the service account impersonate_service_account names is its email without .gserviceaccount.com\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := stageShippedExample(t, func(example string) string {
				example = uncommentExample(t, example,
					"    # session_database:",
					"    #   instance: example-project:us-central1:example-instance",
					"    #   name: legion_sessions",
					"    #   user: legion-sessions@example-project.iam",
					"    #   impersonate_service_account: legion-sessions@example-project.iam.gserviceaccount.com",
					"    #   writer_audience: //iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/legion-session-writer/providers/example-cluster",
				)
				for _, edit := range append([][2]string{
					{"\n    session_store: postgres ", "\n    session_store: cloudsql-iam "},
					{"\n    session_dsn_secret: ", "\n    # session_dsn_secret: "},
				}, tc.edit...) {
					if !strings.Contains(example, edit[0]) {
						t.Fatalf("the example has no %q", edit[0])
					}
					example = strings.Replace(example, edit[0], edit[1], 1)
				}
				return example
			})

			var out, errb bytes.Buffer
			code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

			if code != tc.code || out.String() != tc.stdout || errb.String() != tc.stderr {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want %d, %q and %q", code, out.String(), errb.String(), tc.code, tc.stdout, tc.stderr)
			}
		})
	}
}

// uncommentExample is the example with each named line uncommented, each line the start of one of
// the example's own commented lines: the file comments a block out line by line, so turning it on
// is one `# ` removed per line, and a line the example does not hold is the test's own mistake.
func uncommentExample(t *testing.T, example string, lines ...string) string {
	t.Helper()
	for _, line := range lines {
		at := strings.Index(example, "\n"+line)
		if at < 0 {
			t.Fatalf("the example has no line starting %q", line)
		}
		uncommented := strings.Replace(line, "# ", "", 1)
		example = example[:at+1] + uncommented + example[at+1+len(line):]
	}
	return example
}

// uncommentFoldedLines is the example with the commented lines that follow the line `after` ends
// with uncommented, each one `# ` removed, for as long as a line starts with prefix: the body of a
// folded scalar, read by its indent rather than its words. A key with no such line is the test's
// own mistake.
func uncommentFoldedLines(t *testing.T, example, after, prefix string) string {
	t.Helper()
	at := strings.Index(example, after)
	if at < 0 {
		t.Fatalf("the example has no %q", after)
	}
	head, rest := example[:at+len(after)], example[at+len(after):]
	folded := 0
	for strings.HasPrefix(rest, prefix) {
		end := strings.IndexByte(rest, '\n') + 1
		if end == 0 {
			end = len(rest)
		}
		head += strings.Replace(rest[:end], "# ", "", 1)
		rest = rest[end:]
		folded++
	}
	if folded == 0 {
		t.Fatalf("no line starting %q follows %q in the example", prefix, after)
	}
	return head + rest
}

// stageShippedExample writes the shipped example as edit leaves it beside the files it names,
// and answers the configuration's path, ready for `legion config check` to be run over
// it: the check that passes (checkShippedExample) and the check a bad value makes fail
// (TestShippedLegionYAMLExampleRefusesAWorkerSilenceUnderTheFloor) stage the same files.
func stageShippedExample(t *testing.T, edit func(string) string) string {
	t.Helper()
	legiontest.LegionState(t)
	t.Setenv("LEGION_POSTGRES_DSN", "postgres://legion:legion@127.0.0.1:1/legion")
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate command test source")
	}
	example, err := os.ReadFile(filepath.Join(filepath.Dir(testcheckout.Runfile(source)), "../../../../deploy/kubernetes/daemon/legion.yaml.example"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "legion.yaml")
	for name, contents := range map[string]string{
		config:           edit(string(example)),
		"operator-token": "operator\n",
		"dispatch-token": "dispatch\n",
		"envoy-token":    "envoy\n",
		// The context the example names, and nothing the check would dial.
		"kubeconfig": `apiVersion: v1
kind: Config
clusters: [{name: example, cluster: {server: "https://192.0.2.20:6443"}}]
users: [{name: legion-daemon, user: {token: placeholder}}]
contexts: [{name: legion-daemon, context: {cluster: example, user: legion-daemon, namespace: legion}}]
current-context: legion-daemon
`,
	} {
		if !filepath.IsAbs(name) {
			name = filepath.Join(dir, name)
		}
		if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return config
}

// shippedExampleCheckOK is the whole stdout of `legion config check` on the shipped
// example, the same under either session store the example shows.
var shippedExampleCheckOK = "Config OK: project=WIDGETS design-gate-steps=spec\n" +
	productionCheckTesterLine("WIDGETS") + defaultStepsTodayLine("WIDGETS") + modelsNoneLine +
	defaultCacheLine +
	"plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract\n"

// checkShippedExample runs `legion config check` on the shipped example as edit leaves
// it, beside the files it names, and answers the file's path. It logs the command's exit code,
// stdout and stderr, so a `-v` run shows what the check printed for each edit of the example.
func checkShippedExample(t *testing.T, edit func(string) string) string {
	t.Helper()
	config := stageShippedExample(t, edit)

	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	t.Logf("legion config check exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())

	if code != 0 || out.String() != shippedExampleCheckOK {
		t.Fatalf("legion config check on the shipped example = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), shippedExampleCheckOK)
	}
	return config
}

// A role the deployment defines in `roles` gets one line of `legion config check` after
// the projects' lines and the models line, which lists the role's model: its type, its model, the
// GitHub App it names (the review App, since the file names none) and its prompt file as the
// loader resolved it beside the file.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestCheckConfigPrintsEachRoleOfTheDeployment(t *testing.T) {
	config := stageShippedExample(t, func(example string) string {
		return example + "\nroles: {checker: {type: testing, prompt_file: checker.md, model: checker-model}}\n"
	})
	prompt := filepath.Join(filepath.Dir(config), "checker.md")
	if err := os.WriteFile(prompt, []byte("You check the change.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

	projectLines := productionCheckTesterLine("WIDGETS") + defaultStepsTodayLine("WIDGETS")
	roleLines := "models: checker-model\nroles.checker: type testing, model checker-model, App review, prompt " + prompt + "\n"
	want := strings.Replace(shippedExampleCheckOK, projectLines+modelsNoneLine, projectLines+roleLines, 1)
	if code != 0 || out.String() != want {
		t.Fatalf("legion config check with a role = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}
}

// A role whose prompt file boot cannot read refuses boot (daemon.CheckStart's readBoot, which
// reads it as it reads a hook's), so the check of the file refuses it too, naming the key and the
// path, rather than pass a file the start then refuses.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestCheckConfigRefusesARolesPromptFileItCannotRead(t *testing.T) {
	config := stageShippedExample(t, func(example string) string {
		return example + "\nroles: {checker: {type: testing, prompt_file: checker.md}}\n"
	})
	prompt := filepath.Join(filepath.Dir(config), "checker.md")

	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

	want := "legion config check: roles.checker.prompt_file " + prompt + " could not be read: open " + prompt + ": no such file or directory\n"
	if code != 1 || out.String() != "" || errb.String() != want {
		t.Fatalf("legion config check with no prompt file = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
	}
}

// A role's model is any string to the loader, so the check's line shows it as written only where
// it holds no token's run, and names the key `roles.<name>.model` in its place otherwise
// (config.Role.ModelShown), on the role's line and on the models line that lists it:
// neither stream holds an 8-character piece of a token pasted there. The token is made up, and
// joined so that no scanner of this file reads one.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestCheckConfigNamesATokenShapedRoleModelByItsKey(t *testing.T) {
	pasted := "sk-ant" + "-api03-" + "Fq7Zm2Xw9Rt4Pvn8Ys3Lgj5Kb6Hc1Nd0"
	config := stageShippedExample(t, func(example string) string {
		return example + "\nroles: {checker: {type: testing, prompt_file: checker.md, model: " + pasted + "}}\n"
	})
	prompt := filepath.Join(filepath.Dir(config), "checker.md")
	if err := os.WriteFile(prompt, []byte("You check the change.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

	projectLines := productionCheckTesterLine("WIDGETS") + defaultStepsTodayLine("WIDGETS")
	roleLines := "models: roles.checker.model\nroles.checker: type testing, model roles.checker.model, App review, prompt " + prompt + "\n"
	want := strings.Replace(shippedExampleCheckOK, projectLines+modelsNoneLine, projectLines+roleLines, 1)
	if code != 0 || out.String() != want {
		t.Fatalf("legion config check with a token as a role's model = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}
	for i := 0; i+8 <= len(pasted); i++ {
		if strings.Contains(out.String()+errb.String(), pasted[i:i+8]) {
			t.Fatalf("legion config check printed %q of the model pasted from a token", pasted[i:i+8])
		}
	}
}
