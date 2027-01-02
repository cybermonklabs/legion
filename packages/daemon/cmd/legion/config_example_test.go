package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it sets environment variables of the whole process (checkShippedExample).
func TestShippedLegionYAMLExamplePassesCheckConfig(t *testing.T) {
	checkShippedExample(t, func(example string) string { return example })
}

// If this test fails because it is brittle, delete it.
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
			code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
			want := strings.Replace(shippedExampleCheckOK, modelsNoneLine, tc.line, 1)
			if code != 0 || out.String() != want {
				t.Fatalf("legion config check with %q = %d, stdout %q, stderr %q; want 0 and %q", tc.key, code, out.String(), errb.String(), want)
			}
		})
	}
}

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
		config:               edit(string(example)),
		"operator-token":     "operator\n",
		"dispatch-token":     "dispatch\n",
		"envoy-token":        "envoy\n",
		"nats-service-token": testnkeys.ServiceToken("system:serviceaccount:legion:daemon", time.Now().Add(time.Hour)) + "\n",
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

var shippedExampleCheckOK = "Config OK: project=WIDGETS design-gate-steps=spec\n" +
	productionCheckTesterLine("WIDGETS") + defaultStepsTodayLine("WIDGETS") + modelsNoneLine +
	defaultCacheLine +
	"plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract\n"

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

//nolint:paralleltest // it sets environment variables of the whole process (stageShippedExample).
func TestCheckConfigNamesATokenShapedModelByItsEntry(t *testing.T) {
	pasted := "sk-ant" + "-api03-" + "Fq7Zm2Xw9Rt4Pvn8Ys3Lgj5Kb6Hc1Nd0"
	config := stageShippedExample(t, func(example string) string {
		return example + "\nmodels: [m-one, " + pasted + "]\n"
	})

	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)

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
