package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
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
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
			want := strings.Replace(shippedExampleCheckOK, modelsNoneLine, tc.line+strings.ReplaceAll(tc.roles, "<dir>", dir), 1)
			if code != 0 || out.String() != want {
				t.Fatalf("legion config check with %q = %d, stdout %q, stderr %q; want 0 and %q", tc.key, code, out.String(), errb.String(), want)
			}
		})
	}
}

// stageShippedExample writes the shipped example as edit leaves it beside the files it names,
// and answers the configuration's path, ready for `legion config check` to be run over
// it: the check that passes (checkShippedExample) and the check a bad value makes fail
// (TestShippedLegionYAMLExampleRefusesAWorkerSilenceUnderTheFloor) stage the same files.
func stageShippedExample(t *testing.T, edit func(string) string) string {
	t.Helper()
	legionState(t)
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
	code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	t.Logf("legion config check exited %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errb.String())

	if code != 0 || out.String() != shippedExampleCheckOK {
		t.Fatalf("legion config check on the shipped example = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), shippedExampleCheckOK)
	}
	return config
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
	code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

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
	code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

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
