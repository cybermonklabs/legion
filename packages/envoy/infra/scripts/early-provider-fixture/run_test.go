package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAFailedStepOfTheReleaseCheckStopsNoOtherStep(t *testing.T) {
	const pulumi = `#!/bin/sh
case "$1 $2" in
"package get-schema") [ "$FAILED_STEP" = schema ] && exit 1; echo '{"name":"envoy-infra","version":"1.2.3","functions":{"envoy-infra:index:readLayoutStep":{}}}' ;;
"stack output") echo '{"base":"base-digest","mutated":"mutated-digest"}' ;;
"up --stack") [ "$FAILED_STEP" != digest ] ;;
"config set") case "$PWD" in */early-provider-"$FAILED_STEP") exit 1 ;; esac ;;
"preview --stack") echo '{"steps":[]}' ;;
esac
`
	const docker = `#!/bin/sh
case "$1" in
port) echo 127.0.0.1:5432 ;;
inspect) echo false 3 ;;
esac
`
	for _, row := range []struct{ name, step, problem string }{
		{"refused schema", "", "the plugin's schema still has the function envoy-infra:index:readLayoutStep"},
		{"no schema", "schema", "pulumi package get-schema"},
		{"failed digest", "digest", "pulumi up of the digest program"},
		{"failed gate", "gate", "pulumi config set kubeconfig early-provider-gate"},
	} {
		t.Run(row.name, func(t *testing.T) {
			tools, out := t.TempDir(), t.TempDir()
			for name, script := range map[string]string{"pulumi": pulumi, "docker": docker, "envoy-infra": "#!/bin/sh\n"} {
				if err := os.WriteFile(filepath.Join(tools, name), []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", tools+":"+os.Getenv("PATH"))
			t.Setenv("FAILED_STEP", row.step)
			var stdout, stderr strings.Builder
			if code := run(t.Context(), []string{"run", "--plugin", filepath.Join(tools, "plugin"), "--pulumi-home", t.TempDir(), "--cli", filepath.Join(tools, "envoy-infra"),
				"--image", "broker-image", "--postgres-image", "postgres-image", "--version", "1.2.3", "--commit", strings.Repeat("a", 40), "--out", out}, &stdout, &stderr); code != exitFail {
				t.Fatalf("exit %d, want %d: %s", code, exitFail, stderr.String())
			}
			recorded, err := os.ReadFile(filepath.Join(out, "fixture.json"))
			if err != nil {
				t.Fatal(err)
			}
			var record fixtureRecord
			if err := json.Unmarshal(recorded, &record); err != nil {
				t.Fatal(err)
			}
			if record.Verdict != "fail" || !strings.Contains(record.Problems, row.problem) {
				t.Errorf("verdict %q with problems %q, want fail naming %q", record.Verdict, record.Problems, row.problem)
			}
			var ran []string
			for _, process := range record.Processes {
				ran = append(ran, process.Command)
			}
			for _, want := range []string{"pulumi up (digest)", "pulumi stack init (early-provider-gate)", "envoy-infra census read"} {
				if !slices.Contains(ran, want) {
					t.Errorf("the check never ran %q; it ran %q", want, ran)
				}
			}
			if record.Broker.BrokerExit == nil || *record.Broker.BrokerExit != 3 {
				t.Errorf("the check has no broker evidence: %+v", record.Broker)
			}
		})
	}
}
