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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
// `legion config check` reads back the models a role of an owner's plan may name
// (config.Config.ListedModels), on one line right after the project lines: the file's `models`,
// in the file's order, the list the owner is told and register_plan judges a plan by. It says
// `none` where the file lists none.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestCheckConfigPrintsTheListedModels(t *testing.T) {
	for _, tc := range []struct{ name, key, line string }{
		{name: "two models", key: "models: [m-one, m-two]\n", line: "models: m-one, m-two\n"},
		{name: "no key", line: modelsNoneLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := stageShippedExample(t, func(example string) string { return example + "\n" + tc.key })
			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
			want := strings.Replace(shippedExampleCheckOK, modelsNoneLine, tc.line, 1)
			if code != 0 || out.String() != want {
				t.Fatalf("legion config check with %q = %d, stdout %q, stderr %q; want 0 and %q", tc.key, code, out.String(), errb.String(), want)
			}
		})
	}
}

// stageShippedExample writes the shipped example as edit leaves it beside the files it names,
// and answers the configuration's path, ready for `legion config check` to be run over
// it (checkShippedExample).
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

// A model is any word to the loader, so the check's models line shows it as written only where
// it holds no token's run, and names its entry, `models entry <n>`, in its place otherwise
// (config.Config.ModelsShown): neither stream holds an 8-character piece of a token pasted there.
// The token is made up, and joined so that no scanner of this file reads one.
//
//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestCheckConfigNamesATokenShapedModelByItsEntry(t *testing.T) {
	pasted := "sk-ant" + "-api03-" + "Fq7Zm2Xw9Rt4Pvn8Ys3Lgj5Kb6Hc1Nd0"
	config := stageShippedExample(t, func(example string) string {
		return example + "\nmodels: [m-one, " + pasted + "]\n"
	})

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

	want := strings.Replace(shippedExampleCheckOK, modelsNoneLine, "models: m-one, models entry 2\n", 1)
	if code != 0 || out.String() != want {
		t.Fatalf("legion config check with a token as a model = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}
	for i := 0; i+8 <= len(pasted); i++ {
		if strings.Contains(out.String()+errb.String(), pasted[i:i+8]) {
			t.Fatalf("legion config check printed %q of the model pasted from a token", pasted[i:i+8])
		}
	}
}
