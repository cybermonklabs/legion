package heldpulumi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/common/apitype"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource/urn"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/infra/internal/heldpulumi"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const (
	pinned    = "v" + heldpulumi.CLIVersion
	runInput  = "ENVOY_RUN_HELD_DELETE"
	jobType   = "kubernetes:batch/v1:Job"
	jobName   = "envoy-topology-apply"
	stackURN  = "urn:pulumi:prod::envoy-cluster::"
	jobURN    = stackURN + jobType + "::" + jobName
	inputText = "s3cr3t-run-input"
	credsText = "s3cr3t-credential"
)

const fakePulumi = `#!/bin/sh
set -eu
home=$(dirname "$0")
runs=$(ls "$home/runs" | wc -l)
run="$home/runs/$((runs + 1))"
mkdir "$run"
printf '%%s\n' "$@" > "$run/args"
awk 'BEGIN { for (name in ENVIRON) print name }' > "$run/names"
printf '%%s' "${%[1]s-}" > "$run/input"
printf '%%s' "${%[2]s-}" > "$run/credentials"
pwd -P > "$run/dir"
command=$1
if [ "$command" = version ]; then
  cat "$home/version"
  exit
fi
git status --porcelain > "$run/status"
echo "$command output"
echo "$command diagnostics" >&2
if [ -e "$home/$command.sh" ]; then . "$home/$command.sh"; fi
while [ $# -gt 0 ]; do
  case $1 in
  --save-plan) cp "$home/plan.json" "$2" ;;
  --plan) cp "$2" "$run/applied.json" ;;
  esac
  shift
done
`

type fakeCLI struct {
	t    *testing.T
	home string
}

type run struct {
	args, names                              []string
	input, credentials, dir, status, applied string
	planFile                                 string
}

func newFakeCLI(t *testing.T) *fakeCLI {
	t.Helper()
	f := &fakeCLI{t: t, home: t.TempDir()}
	require.NoError(t, os.Mkdir(filepath.Join(f.home, "runs"), 0o700))
	require.NoError(t, testexec.WriteFile(filepath.Join(f.home, "pulumi"),
		fmt.Appendf(nil, fakePulumi, runInput, heldpulumi.CensusCredentials), 0o700))
	t.Setenv("PATH", f.home+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.write("version", pinned+"\n")
	f.write("plan.json", planJSON(t, pinned, map[string][]apitype.OpType{jobURN: {apitype.OpCreate}}))
	return f
}

func (f *fakeCLI) write(name, text string) {
	f.t.Helper()
	require.NoError(f.t, os.WriteFile(filepath.Join(f.home, name), []byte(text), 0o600))
}

func (f *fakeCLI) read(parts ...string) string {
	f.t.Helper()
	text, err := os.ReadFile(filepath.Join(append([]string{f.home}, parts...)...))
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(f.t, err)
	return string(text)
}

func (f *fakeCLI) runs() []run {
	f.t.Helper()
	entries, err := os.ReadDir(filepath.Join(f.home, "runs"))
	require.NoError(f.t, err)
	runs := make([]run, len(entries))
	for i := range runs {
		read := func(name string) string { return f.read("runs", strconv.Itoa(i+1), name) }
		args := strings.Split(strings.TrimSuffix(read("args"), "\n"), "\n")
		planFile := ""
		if at := slices.IndexFunc(args, func(arg string) bool { return arg == "--save-plan" || arg == "--plan" }); at >= 0 {
			planFile = args[at+1]
		}
		runs[i] = run{
			args: args, names: strings.Fields(read("names")), planFile: planFile,
			input: read("input"), credentials: read("credentials"), dir: strings.TrimSuffix(read("dir"), "\n"),
			status: read("status"), applied: read("applied.json"),
		}
	}
	return runs
}

func (f *fakeCLI) last(command string) run {
	f.t.Helper()
	for _, r := range slices.Backward(f.runs()) {
		if r.args[0] == command {
			return r
		}
	}
	require.Fail(f.t, "no pulumi "+command+" ran")
	return run{}
}

func (f *fakeCLI) commands() []string {
	var commands []string
	for _, r := range f.runs() {
		commands = append(commands, r.args[0])
	}
	return commands
}

// The CLI writes a plan file as this type, indented by four spaces: pkg/cmd/pulumi/plan/plan.go
// and sdk/go/common/apitype/plan.go of github.com/pulumi/pulumi at v3.268.0. Its manifest names the
// CLI as `pulumi version` does, with a leading v (pkg/resource/deploy/plan.go, NewPlan).
func planJSON(t *testing.T, version string, steps map[string][]apitype.OpType) string {
	t.Helper()
	manifest := apitype.ManifestV1{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Version: version}
	manifest.Magic = manifest.NewMagic()
	plan := apitype.DeploymentPlanV1{Manifest: manifest, ResourcePlans: map[urn.URN]apitype.ResourcePlanV1{}}
	for resource, ops := range steps {
		plan.ResourcePlans[urn.URN(resource)] = apitype.ResourcePlanV1{Steps: ops}
	}
	text, err := json.MarshalIndent(plan, "", "    ")
	require.NoError(t, err)
	return string(text)
}

type fixture struct {
	t              *testing.T
	root           string
	program        heldpulumi.Program
	stdout, stderr bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "")
			require.NoError(t, os.Unsetenv(name))
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	f := &fixture{t: t, root: root}
	f.git("init", "-q")
	f.write(".gitignore", "/gha-creds-*.json\n")
	f.write("envoy-cluster/Pulumi.yaml", "name: envoy-cluster\nruntime: yaml\n")
	f.commit()
	credentials := filepath.Join(t.TempDir(), "applier.json")
	require.NoError(t, os.WriteFile(credentials, []byte(credsText), 0o600))
	f.program = heldpulumi.Program{
		Dir: filepath.Join(root, "envoy-cluster"), Stack: "prod", ApplierCredentials: credentials,
		RunInputs: map[string]string{runInput: inputText}, Stdout: &f.stdout, Stderr: &f.stderr,
	}
	return f
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=ACME CI", "-c", "user.email=ci@example.com"}, args...)...)
	cmd.Dir = f.root
	out, err := cmd.CombinedOutput()
	require.NoError(f.t, err, "git %s: %s", strings.Join(args, " "), out)
	return string(out)
}

func (f *fixture) commit() {
	f.t.Helper()
	f.git("add", "-A")
	f.git("commit", "-q", "-m", "a reviewed change")
}

func (f *fixture) write(name, text string) {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(f.t, os.WriteFile(path, []byte(text), 0o600))
}

func (f *fixture) start() *heldpulumi.Runner {
	f.t.Helper()
	runner, err := heldpulumi.New(testwait.Context(f.t), f.program)
	require.NoError(f.t, err)
	return runner
}

func (f *fixture) preview(runner *heldpulumi.Runner) *heldpulumi.Plan {
	f.t.Helper()
	plan, err := runner.Preview(testwait.Context(f.t))
	require.NoError(f.t, err, "%s%s", &f.stdout, &f.stderr)
	f.t.Cleanup(func() { require.NoError(f.t, plan.Close()) })
	return plan
}

func requireNoValue(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	require.NotContains(t, err.Error(), inputText)
	require.NotContains(t, err.Error(), credsText)
}

func TestTheCLIVersionIsTheManifestsRow(t *testing.T) {
	t.Parallel()
	path := "pulumi_cli_rows.yaml"
	if os.Getenv("TEST_SRCDIR") == "" {
		path = filepath.Join("..", "..", "..", "..", "..", ".github", "ci-tools.yaml")
	}
	text, err := os.ReadFile(path)
	require.NoError(t, err)
	var manifest struct {
		Tools []struct{ Name, Version string }
	}
	require.NoError(t, yaml.Unmarshal(text, &manifest))
	rows := map[string]string{}
	for _, tool := range manifest.Tools {
		rows[tool.Name] = tool.Version
	}
	for _, row := range []string{"pulumi-cli", "pulumi-cli-aarch64"} {
		require.Equal(t, rows[row], heldpulumi.CLIVersion,
			"the %s row of .github/ci-tools.yaml and cliVersion of heldpulumi.go name one release: move them together", row)
	}
}

//nolint:paralleltest // newFakeCLI and newFixture set the environment.
func TestAnotherCLIVersionRefusesToStart(t *testing.T) {
	cli, f := newFakeCLI(t), newFixture(t)
	for _, version := range []string{"v3.267.0\n", "v3.268.1\n", pinned + "-alpha.1\n", "vv" + heldpulumi.CLIVersion + "\n", "\n"} {
		cli.write("version", version)
		_, err := heldpulumi.New(testwait.Context(t), f.program)
		requireNoValue(t, err)
		require.ErrorContains(t, err, heldpulumi.CLIVersion)
		judged := cli.last("version")
		require.Equal(t, []string{"version"}, judged.args)
		require.NotContains(t, judged.names, heldpulumi.CensusCredentials)
		require.NotContains(t, judged.names, runInput)
	}
	require.NotContains(t, cli.commands(), "preview")
	t.Run("no CLI", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		_, err := heldpulumi.New(testwait.Context(t), f.program)
		require.ErrorIs(t, err, exec.ErrNotFound)
	})
}

//nolint:paralleltest // newFakeCLI and newFixture set the environment.
func TestAPlanThatThePinnedCLIDidNotWriteIsRefused(t *testing.T) {
	cli, f := newFakeCLI(t), newFixture(t)
	runner := f.start()
	created := map[string][]apitype.OpType{jobURN: {apitype.OpCreate}}
	for name, plan := range map[string]string{
		"an older CLI's":  planJSON(t, "v3.267.0", created),
		"a newer CLI's":   planJSON(t, "v3.268.1", created),
		"no version":      planJSON(t, "", created),
		"no manifest":     "{}",
		"not a plan":      "[]",
		"an unended plan": `{"manifest": {"version": "` + pinned + `"}`,
		"an empty file":   "",
	} {
		cli.write("plan.json", plan)
		_, err := runner.Preview(testwait.Context(t))
		require.Error(t, err, name)
		requireNoValue(t, err)
		require.NoDirExists(t, filepath.Dir(cli.last("preview").planFile), name)
	}
	require.NotContains(t, cli.commands(), "up")
	cli.write("plan.json", planJSON(t, heldpulumi.CLIVersion, created))
	f.preview(runner)
}

//nolint:paralleltest // newFakeCLI and newFixture set the environment.
func TestARunSavesAPlanOutsideTheCheckoutAndAppliesThatPlanAlone(t *testing.T) {
	cli, f := newFakeCLI(t), newFixture(t)
	runner := f.start()
	plan := f.preview(runner)
	require.Equal(t, []string{"version", "preview"}, cli.commands())
	require.NoError(t, plan.Apply(testwait.Context(t)))

	runs := cli.runs()
	require.Len(t, runs, 3)
	preview, up := runs[1], runs[2]
	require.Equal(t, []string{"preview", "--stack", "prod", "--non-interactive", "--save-plan", preview.planFile}, preview.args)
	require.Equal(t, []string{"up", "--stack", "prod", "--non-interactive", "--yes", "--plan", preview.planFile}, up.args)
	require.Equal(t, cli.read("plan.json"), up.applied)
	require.True(t, filepath.IsAbs(preview.planFile))
	info, err := os.Stat(filepath.Dir(preview.planFile))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())

	for _, r := range []run{preview, up} {
		require.Equal(t, f.program.Dir, r.dir)
		require.Empty(t, r.status, "git status in the checkout while pulumi %s ran", r.args[0])
	}
	require.Empty(t, f.git("status", "--porcelain"))
	require.NoError(t, plan.Close())
	require.NoDirExists(t, filepath.Dir(preview.planFile))
	require.Empty(t, f.git("status", "--porcelain", "--ignored"))

	require.Equal(t, "preview output\nup output\n", f.stdout.String())
	require.Equal(t, "preview diagnostics\nup diagnostics\n", f.stderr.String())
}

func TestRunInputsAndTheApplierReachThePulumiRunsAlone(t *testing.T) {
	// Not parallel: t.Setenv and t.Chdir.
	cli, f := newFakeCLI(t), newFixture(t)
	t.Setenv("ENVOY_AMBIENT", "kept")
	t.Setenv(heldpulumi.CensusCredentials, "another run's")
	t.Setenv(runInput, "another run's")
	t.Chdir(filepath.Dir(f.program.ApplierCredentials))
	credentials := f.program.ApplierCredentials
	f.program.ApplierCredentials = filepath.Base(credentials)
	require.NoError(t, f.preview(f.start()).Apply(testwait.Context(t)))

	for _, r := range cli.runs()[1:] {
		require.Equal(t, inputText, r.input)
		sent, err := filepath.EvalSymlinks(r.credentials)
		require.NoError(t, err)
		want, err := filepath.EvalSymlinks(credentials)
		require.NoError(t, err)
		require.Equal(t, want, sent)
		require.True(t, filepath.IsAbs(r.credentials))
		require.Contains(t, r.names, "ENVOY_AMBIENT")
		for _, arg := range r.args {
			require.NotContains(t, arg, inputText)
			require.NotContains(t, arg, credentials)
		}
	}
	require.Equal(t, "another run's", os.Getenv(runInput))
	require.Equal(t, "another run's", os.Getenv(heldpulumi.CensusCredentials))
	require.Empty(t, f.git("status", "--porcelain", "--ignored"))
}

//nolint:paralleltest // newFakeCLI and newFixture set the environment.
func TestAPlanSaysWhatItDoesToAResource(t *testing.T) {
	job := func(name string) string { return stackURN + jobType + "::" + name }
	inAComponent := func(name string) string { return stackURN + "acme:index:Hub$" + jobType + "::" + name }
	cli, f := newFakeCLI(t), newFixture(t)
	cli.write("plan.json", planJSON(t, pinned, map[string][]apitype.OpType{
		job("created"):                     {apitype.OpCreate},
		inAComponent("created-in-a-hub"):   {apitype.OpCreate},
		job("replaced-created-first"):      {apitype.OpCreateReplacement, apitype.OpReplace, apitype.OpDeleteReplaced},
		job("replaced-deleted-first"):      {apitype.OpDeleteReplaced, apitype.OpReplace, apitype.OpCreateReplacement},
		job("same"):                        {apitype.OpSame},
		job("updated"):                     {apitype.OpUpdate},
		job("same-and-old-copy-deleted"):   {apitype.OpSame, apitype.OpDelete},
		job("deleted"):                     {apitype.OpDelete},
		stackURN + "acme:index:Job::other": {apitype.OpCreate},
		job("twice"):                       {apitype.OpSame},
		inAComponent("twice"):              {apitype.OpCreate},
		job("imported"):                    {apitype.OpImport},
		job("replaced-and-never-created"):  {apitype.OpDeleteReplaced, apitype.OpReplace},
		job("no-step"):                     nil,
	}))
	plan := f.preview(f.start())
	for name, want := range map[string]heldpulumi.Change{
		"created": heldpulumi.Created, "created-in-a-hub": heldpulumi.Created,
		"replaced-created-first": heldpulumi.Replaced, "replaced-deleted-first": heldpulumi.Replaced,
		"same": heldpulumi.Kept, "updated": heldpulumi.Kept, "same-and-old-copy-deleted": heldpulumi.Kept,
		"deleted": heldpulumi.Absent, "other": heldpulumi.Absent, "in-no-plan": heldpulumi.Absent,
	} {
		change, err := plan.Change(jobType, name)
		require.NoError(t, err, name)
		require.Equal(t, want, change, name)
	}
	for _, name := range []string{"twice", "imported", "replaced-and-never-created", "no-step"} {
		_, err := plan.Change(jobType, name)
		require.ErrorContains(t, err, name)
	}
}

//nolint:paralleltest // newFakeCLI and newFixture set the environment.
func TestACheckoutPulumiWouldRecordAsDirtyIsRefused(t *testing.T) {
	const credentials = "gha-creds-1f2e.json"
	t.Run("a credentials file that git ignores is no change", func(t *testing.T) {
		newFakeCLI(t)
		f := newFixture(t)
		f.write(credentials, credsText)
		f.program.ApplierCredentials = filepath.Join(f.root, credentials)
		require.NoError(t, f.preview(f.start()).Apply(testwait.Context(t)))
	})
	for name, dirty := range map[string]func(f *fixture){
		"a credentials file that git does not ignore": func(f *fixture) {
			f.write("applier.json", credsText)
			f.program.ApplierCredentials = filepath.Join(f.root, "applier.json")
		},
		"an edited program": func(f *fixture) { f.write("envoy-cluster/Pulumi.yaml", "name: edited\nruntime: yaml\n") },
		"no checkout":       func(f *fixture) { f.program.Dir = f.t.TempDir() },
	} {
		t.Run(name, func(t *testing.T) {
			cli, f := newFakeCLI(t), newFixture(t)
			dirty(f)
			_, err := heldpulumi.New(testwait.Context(t), f.program)
			requireNoValue(t, err)
			require.ErrorContains(t, err, "--program-dir")
			require.NotContains(t, cli.commands(), "preview")
		})
	}
	t.Run("a preview that writes into the checkout", func(t *testing.T) {
		cli, f := newFakeCLI(t), newFixture(t)
		cli.write("preview.sh", "echo built > built-by-the-program\n")
		_, err := f.start().Preview(testwait.Context(t))
		requireNoValue(t, err)
		require.ErrorContains(t, err, "built-by-the-program")
		require.NoDirExists(t, filepath.Dir(cli.last("preview").planFile))
	})
}

//nolint:paralleltest // newFakeCLI and newFixture set the environment.
func TestAMissingInputRefusesToStart(t *testing.T) {
	for flag, clear := range map[string]func(*heldpulumi.Program){
		"--program-dir":         func(p *heldpulumi.Program) { p.Dir = "" },
		"--stack":               func(p *heldpulumi.Program) { p.Stack = "" },
		"--applier-credentials": func(p *heldpulumi.Program) { p.ApplierCredentials = "" },
	} {
		t.Run(flag, func(t *testing.T) {
			cli, f := newFakeCLI(t), newFixture(t)
			clear(&f.program)
			_, err := heldpulumi.New(testwait.Context(t), f.program)
			require.ErrorContains(t, err, flag)
			require.Empty(t, cli.commands())
		})
	}
	t.Run("a credential given in place of its file is not echoed", func(t *testing.T) {
		cli, f := newFakeCLI(t), newFixture(t)
		f.program.ApplierCredentials = credsText
		_, err := heldpulumi.New(testwait.Context(t), f.program)
		requireNoValue(t, err)
		require.ErrorIs(t, err, os.ErrNotExist)
		require.Empty(t, cli.commands())
	})
}

//nolint:paralleltest // newFakeCLI and newFixture set the environment.
func TestAFailedRunIsNamedWithNoValue(t *testing.T) {
	const fails = "echo \"$" + runInput + "\" >&2\nexit 3\n"
	t.Run("preview", func(t *testing.T) {
		cli, f := newFakeCLI(t), newFixture(t)
		cli.write("preview.sh", fails)
		_, err := f.start().Preview(testwait.Context(t))
		requireNoValue(t, err)
		require.ErrorContains(t, err, "pulumi preview: exit status 3")
		require.NoDirExists(t, filepath.Dir(cli.last("preview").planFile))
	})
	t.Run("up", func(t *testing.T) {
		cli, f := newFakeCLI(t), newFixture(t)
		cli.write("up.sh", fails)
		err := f.preview(f.start()).Apply(testwait.Context(t))
		requireNoValue(t, err)
		require.ErrorContains(t, err, "pulumi up: exit status 3")
	})
}

//nolint:paralleltest // newFakeCLI and newFixture set the environment.
func TestAnEndedContextInterruptsPulumiAndWaitsForIt(t *testing.T) {
	cli, f := newFakeCLI(t), newFixture(t)
	cli.write("up.sh", `trap 'kill $!; echo recorded > "$home/recorded"; exit 1' INT
sleep 600 > /dev/null 2>&1 &
echo $$ > "$home/started"
wait $!
`)
	plan := f.preview(f.start())
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- plan.Apply(ctx) }()
	pid := testwait.Until(t, "pulumi up runs", func() (int, bool) {
		pid, err := strconv.Atoi(strings.TrimSpace(cli.read("started")))
		return pid, err == nil
	})
	group, err := syscall.Getpgid(pid)
	require.NoError(t, err)
	require.Equal(t, pid, group, "a terminal's ^C would reach Pulumi beside the runner's interrupt")
	cancel()
	require.Error(t, testwait.Receive(t, "the interrupted apply", ended))
	require.Equal(t, "recorded\n", cli.read("recorded"))
}

func stashes(resources string) string {
	return "name: envoy-cluster\nruntime: yaml\nresources:" + resources + "\n"
}

//nolint:paralleltest // newFixture sets the environment.
func TestThePinnedCLIRunsAPlan(t *testing.T) {
	if _, err := exec.LookPath("pulumi"); err != nil && os.Getenv("TEST_SRCDIR") == "" {
		t.Skip("no pulumi on PATH; the Bazel target declares the pinned one")
	}
	const stash = "pulumi:index:Stash"
	f := newFixture(t)
	for name, value := range map[string]string{
		"PULUMI_HOME": t.TempDir(), "PULUMI_BACKEND_URL": "file://" + t.TempDir(), "PULUMI_CONFIG_PASSPHRASE": "test",
		"PULUMI_SKIP_UPDATE_CHECK": "true", "PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION": "true",
	} {
		t.Setenv(name, value)
	}
	pulumi := func(args ...string) string {
		cmd := exec.CommandContext(testwait.Context(t), "pulumi", append(args, "--stack", "prod", "--non-interactive")...)
		cmd.Dir, cmd.Stderr = f.program.Dir, &f.stderr
		out, err := cmd.Output()
		require.NoError(t, err, "pulumi %s: %s", strings.Join(args, " "), &f.stderr)
		return string(out)
	}
	program := func(resources string) {
		f.write("envoy-cluster/Pulumi.yaml", stashes(resources))
		f.commit()
	}
	requireChange := func(plan *heldpulumi.Plan, name string, want heldpulumi.Change) {
		t.Helper()
		change, err := plan.Change(stash, name)
		require.NoError(t, err)
		require.Equal(t, want, change, name)
	}
	const job, added = `
  job: {type: "` + stash + `", properties: {input: %s}, options: {replaceOnChanges: [input], deleteBeforeReplace: %t}}`,
		`
  added: {type: "` + stash + `", properties: {input: one}}`

	pulumi("stack", "init")
	program(fmt.Sprintf(job, "one", false))
	runner := f.start()
	plan := f.preview(runner)
	requireChange(plan, "job", heldpulumi.Created)
	requireChange(plan, "added", heldpulumi.Absent)
	require.NoError(t, plan.Apply(testwait.Context(t)), "%s", &f.stderr)

	program(fmt.Sprintf(job, "two", true) + added)
	plan = f.preview(runner)
	requireChange(plan, "job", heldpulumi.Replaced)
	requireChange(plan, "added", heldpulumi.Created)

	program(fmt.Sprintf(job, "three", true) + added)
	require.Error(t, plan.Apply(testwait.Context(t)), "an apply of another program than the plan's")
	program(fmt.Sprintf(job, "two", true) + added)
	require.NoError(t, plan.Apply(testwait.Context(t)), "%s%s", &f.stdout, &f.stderr)

	program(fmt.Sprintf(job, "two", true))
	plan = f.preview(runner)
	requireChange(plan, "job", heldpulumi.Kept)
	requireChange(plan, "added", heldpulumi.Absent)
	program(fmt.Sprintf(job, "three", false))
	requireChange(f.preview(runner), "job", heldpulumi.Replaced)

	var history []struct {
		Result      string
		Environment map[string]string
	}
	require.NoError(t, json.Unmarshal([]byte(pulumi("stack", "history", "--json")), &history))
	succeeded := 0
	for _, update := range history {
		require.Equal(t, "false", update.Environment["git.dirty"])
		if update.Result == "succeeded" {
			succeeded++
		}
	}
	require.Equal(t, 2, succeeded)
}
