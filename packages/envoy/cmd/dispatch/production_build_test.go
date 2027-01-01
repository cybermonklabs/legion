package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func runProductionBuild(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	command := releaseCommand(t, env, args...)
	command.Path = cmdtest.Build(t, "envoy-dispatch")
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	err := command.Run()
	return exitCode(t, command, err, out.String()+errOut.String()), out.String(), errOut.String()
}

func TestDeployedDispatchDoesNotReadTheHoldTestDivisor(t *testing.T) {
	t.Parallel()
	if !testSettingsTaken {
		looked := false
		env := readSettings(func(name string) (string, bool) {
			switch name {
			case "DISPATCH_TEST_HOOKS":
				return "1", true
			case holdBoundDivisorEnv:
				looked = true
				return "4", true
			default:
				return "", false
			}
		})
		boot := collectBootTestSettings(env, bootConfig{}, &settingProblems{})
		if looked || boot.HoldTimingScale != 0 || boot.maintenanceSweepInterval() != time.Minute {
			t.Errorf("untagged build: read divisor=%v, hold scale=%d, sweep=%s; want no read, zero scale and 1m sweep",
				looked, boot.HoldTimingScale, boot.maintenanceSweepInterval())
		}
	}

	code, out, errOut := runProductionBuild(t, map[string]string{
		"DISPATCH_TEST_HOOKS": "1",
		holdBoundDivisorEnv:   "4",
	}, "migrate")
	if code != 1 || out != "" || !strings.Contains("\n"+errOut, "\nDISPATCH_TEST_HOOKS: refused\n") {
		t.Fatalf("production migrate with test hooks set exited %d, want exit 1 and refusal of DISPATCH_TEST_HOOKS:\n%s%s", code, out, errOut)
	}
	if strings.Contains("\n"+errOut, "\n"+holdBoundDivisorEnv+": ") {
		t.Errorf("production migrate read the hold test divisor, want it ignored:\n%s", errOut)
	}
}

func TestTheProductionServerRefusesToStartWithATestSetting(t *testing.T) {
	t.Parallel()
	for _, name := range testSettingNames {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := name + " is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it"
			if code, out, errOut := runProductionBuild(t, map[string]string{name: "1"}); code != 1 || !strings.Contains(out+errOut, want) {
				t.Errorf("the production server started with %s=1 ended with %d, want 1 and %q:\n%s%s", name, code, want, out, errOut)
			}
		})
	}
}

func TestTheProductionBuildRefusesTheTestReranker(t *testing.T) {
	t.Parallel()
	code, out, errOut := runProductionBuild(t, map[string]string{"DISPATCH_RERANKER": "reverse", "DISPATCH_RERANK_TIMEOUT": "1s"}, "config", "check")
	if code != 1 || !strings.Contains("\n"+out+errOut, "\nDISPATCH_RERANKER: invalid\n") || strings.Contains(out+errOut, "DISPATCH_RERANK_TIMEOUT") {
		t.Errorf("the production build's config check with DISPATCH_RERANKER=reverse ended with %d, want 1, naming DISPATCH_RERANKER invalid and DISPATCH_RERANK_TIMEOUT not at all:\n%s%s", code, out, errOut)
	}
}

func TestTheProductionBuildTakesEveryVariableOfTheLoadTestsCopy(t *testing.T) {
	t.Parallel()
	const manifest = "../../loadtest/cluster/manifests/dispatch.yaml"
	b, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	placeholder := regexp.MustCompile(`__[A-Z_]+__`)
	for objects := yaml.NewDecoder(bytes.NewReader(b)); ; {
		var object struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Name string
							Env  []struct {
								Name, Value string
								ValueFrom   map[string]any `yaml:"valueFrom"`
							}
						}
					}
				}
			}
		}
		if err := objects.Decode(&object); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("%s: %v", manifest, err)
		}
		for _, container := range object.Spec.Template.Spec.Containers {
			if container.Name != "envoy-dispatch" {
				continue
			}
			for _, variable := range container.Env {
				env[variable.Name] = placeholder.ReplaceAllString(variable.Value, "loadtest")
				if variable.ValueFrom != nil {
					env[variable.Name] = strings.Repeat("5e", 32)
				}
			}
		}
	}
	if env["DATABASE_URL"] == "" {
		t.Fatalf("%s gives the envoy-dispatch container no DATABASE_URL: %v", manifest, env)
	}
	env["DATABASE_URL"] = "postgres://dispatch@127.0.0.1:5432/dispatch"
	if code, out, errOut := runProductionBuild(t, env, "config", "check"); code != 0 {
		t.Errorf("the production build's config check of %s ended with %d, want 0:\n%s%s", manifest, code, out, errOut)
	}
}

func TestTheProductionMigrateNamesEveryTestSettingBeforeItOpensTheDatabase(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	env := map[string]string{
		"DATABASE_URL":               "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
		"DISPATCH_TEST_DATABASE_URL": "postgres://test@127.0.0.1:1/never-read", "DISPATCH_TEST_BUILD": "1",
	}
	for _, name := range testSettingNames {
		env[name] = "1"
	}
	code, out, errOut := runProductionBuild(t, env, "migrate")
	if code != 1 || out != "" {
		t.Errorf("migrate with every test setting set ended with %d and printed %q, want 1 and nothing", code, out)
	}
	for _, name := range testSettingNames {
		if !strings.Contains("\n"+errOut, "\n"+name+": refused\n") {
			t.Errorf("migrate did not name %s as refused:\n%s", name, errOut)
		}
	}
	for _, name := range []string{"DISPATCH_TEST_DATABASE_URL", "DISPATCH_TEST_BUILD"} {
		if strings.Contains("\n"+errOut, "\n"+name+": ") {
			t.Errorf("migrate refused %s, which is a setting of neither build:\n%s", name, errOut)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("migrate opened %d connections to the database, want none", got)
	}
}

func TestTheProductionSettingsTableHoldsNoTestSetting(t *testing.T) {
	t.Parallel()
	code, out, errOut := runProductionBuild(t, nil, "settings")
	if code != 0 {
		t.Fatalf("the production build's settings ended with %d, want 0:\n%s%s", code, out, errOut)
	}
	var table struct {
		Settings []settingEntry `json:"settings"`
	}
	if err := json.Unmarshal([]byte(out), &table); err != nil {
		t.Fatalf("decode the production build's settings: %v\n%s", err, out)
	}
	names := make([]string, len(table.Settings))
	for i, entry := range table.Settings {
		names[i] = entry.Name
	}
	if !slices.Contains(names, "DATABASE_URL") {
		t.Errorf("the production build's settings do not list DATABASE_URL: %q", names)
	}
	for _, name := range names {
		if strings.HasPrefix(name, "DISPATCH_TEST_") {
			t.Errorf("the production build's settings list %s, a setting of dispatchd-test", name)
		}
	}
}
