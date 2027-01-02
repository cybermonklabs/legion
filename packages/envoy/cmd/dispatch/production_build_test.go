package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/natscred"
	"gopkg.in/yaml.v3"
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

func TestTheProductionServerRefusesTheFleetPodNameWithoutPrintingItsValue(t *testing.T) {
	t.Parallel()
	const name, value = "DISPATCH_TEST_FLEET_POD_NAME", "hidden-hook-value"
	if !slices.Contains(testSettingNames, name) {
		t.Fatalf("NORESULT: testSettingNames does not hold %s, so the production build does not refuse it", name)
	}
	want := name + " is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it"
	code, out, errOut := runProductionBuild(t, map[string]string{name: value})
	if code != 1 || !strings.Contains(out+errOut, want) {
		t.Errorf("the production server started with %s=%s ended with %d, want 1 and %q:\n%s%s", name, value, code, want, out, errOut)
	}
	for stream, printed := range map[string]string{"stdout": out, "stderr": errOut} {
		if strings.Contains(printed, value) {
			t.Errorf("the production server printed the value of %s on %s:\n%s", name, stream, printed)
		}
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
	for _, name := range []string{"DATABASE_URL", natscred.ServiceTokenFileEnvVar} {
		if env[name] == "" {
			t.Fatalf("%s gives the envoy-dispatch container no %s: %v", manifest, name, env)
		}
	}
	env["DATABASE_URL"] = "postgres://dispatch@127.0.0.1:5432/dispatch"
	env[natscred.ServiceTokenFileEnvVar] = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(env[natscred.ServiceTokenFileEnvVar], []byte("the-copys-mounted-token"), 0o600); err != nil {
		t.Fatal(err)
	}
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
