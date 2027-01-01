package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// botNameCases gives each Actions setting a name the merge bot does not read, and the words that
// name the difference. The merge bot on main reads fixed names, so a check that judged runs by
// another name would judge runs the bot never read.
var botNameCases = []struct {
	key   string
	value any
	want  string
}{
	{"workflow", "verify.yml", `workflow "verify.yml" is not the merge bot's "ci.yaml"`},
	{"verdictJob", "Summary verdict", `verdictJob "Summary verdict" is not the merge bot's "ci-ok"`},
	{"singleJob", "single runner", `singleJob "single runner" is not the merge bot's "ci"`},
	{"skippedJobs", []string{"prepare-packages"}, `skippedJobs ["prepare-packages"] are not the jobs the merge bot reads as skipped beside "ci"`},
	{"skippedJobs", []string{"prepare-packages", "package-part", "lint"}, `skippedJobs ["prepare-packages" "package-part" "lint"] are not the jobs the merge bot reads as skipped beside "ci"`},
	{"exemptJob", "private-names", `exemptJob "private-names": the merge bot reads no exempt job`},
	{"failedTargetsStep", "Evaluate the shard", `failedTargetsStep "Evaluate the shard" is not the merge bot's "Judge this leg"`},
	{"buildStep", "Compile and test", `buildStep "Compile and test" is not the merge bot's "Build and test"`},
	{"setupSteps", []string{"Set up job", "Warm the cache"}, `setupSteps "Warm the cache" is not a step the merge bot reads as setup`},
	{"singleSetupSteps", []string{"Set up job", "Warm the cache"}, `singleSetupSteps "Warm the cache" is not a step the merge bot reads as setup`},
}

func botActions(t *testing.T, key string, value any) map[string]any {
	t.Helper()
	actions := readFixture[map[string]any](t, "staging", "actions")
	if key != "" {
		actions[key] = value
	}
	return actions
}

func writeJSON(t *testing.T, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "file.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestActionsConfigRefusesANameTheMergeBotDoesNotRead: --actions-config that names a workflow, job
// or step other than the merge bot's own is a usage error (exit 2) that names the setting, for
// each command that takes it. The bot's own names pass the flag: the same read then goes on to
// GitHub, which this test does not serve, and ends UNKNOWN (exit 3).
func TestActionsConfigRefusesANameTheMergeBotDoesNotRead(t *testing.T) {
	t.Parallel()
	commands := map[string][]string{
		"staging":   append([]string{"staging", "--repo", "acme/widgets", "--run", "101", "--sha", strings.Repeat("a", 40)}, legionBotFlags()...),
		"cause":     {"cause", "--repo", "acme/widgets", "--run", "101", "--members", "1@" + strings.Repeat("b", 40)},
		"untouched": {"untouched", "--repo", "acme/widgets", "--run", "100", "--self", "1", "--base", "fixture"},
	}
	for name, args := range commands {
		t.Run(name+"/the bot's names", func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append(append(args, "--github-api", "http://127.0.0.1:1", "--actions-config"), writeJSON(t, botActions(t, "", nil))), &stdout, &stderr)
			if code == 2 || strings.Contains(stderr.String(), "merge bot's") {
				t.Fatalf("exit %d: %s%s; want the bot's own names to pass --actions-config", code, &stdout, &stderr)
			}
		})
		for _, tc := range botNameCases {
			t.Run(name+"/"+tc.key+"/"+tc.want, func(t *testing.T) {
				t.Parallel()
				var stdout, stderr bytes.Buffer
				code := run(t.Context(), append(append(args, "--github-api", "http://127.0.0.1:1", "--actions-config"), writeJSON(t, botActions(t, tc.key, tc.value))), &stdout, &stderr)
				if code != 2 || !strings.Contains(stderr.String(), tc.want) {
					t.Fatalf("exit %d: %s%s; want exit 2 naming %q", code, &stdout, &stderr, tc.want)
				}
			})
		}
	}
}

// TestActionsConfigTakesTheLastFileWhole: --actions-config given twice reads the second file
// alone. A setting the second file leaves out names nothing; it does not keep the first file's
// name, so a replay compares the record with the settings given last.
func TestActionsConfigTakesTheLastFileWhole(t *testing.T) {
	t.Parallel()
	full := botActions(t, "", nil)
	if full["verdictJob"] == nil {
		t.Fatal("control: the fixture settings name no verdict job to leave out")
	}
	partial := botActions(t, "", nil)
	delete(partial, "verdictJob")
	fs := flag.NewFlagSet("actions-config", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o options
	actionsConfigFlag(fs, &o)
	if err := fs.Parse([]string{"--actions-config", writeJSON(t, full), "--actions-config", writeJSON(t, partial)}); err != nil {
		t.Fatal(err)
	}
	want := readFixture[stagingConfig](t, "staging", "actions")
	want.VerdictJob = ""
	if o.actions == nil || !reflect.DeepEqual(*o.actions, want) {
		t.Fatalf("settings = %+v; want the second file alone, %+v", o.actions, want)
	}
}

// TestRecordedActionsNamingAnotherNameFail: a record whose Actions settings name a workflow, job
// or step other than the merge bot's own fails (exit 1), naming the setting: its runs are not the
// runs the bot read. The recorded bot's own names pass.
func TestRecordedActionsNamingAnotherNameFail(t *testing.T) {
	t.Parallel()
	replay := func(t *testing.T, actions map[string]any) (int, string) {
		t.Helper()
		record := readFixture[map[string]any](t, "staging", "synthetic-pass")
		record["actions"] = actions
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"staging", "--from-file", writeJSON(t, record)}, &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	t.Run("the bot's names", func(t *testing.T) {
		t.Parallel()
		if code, text := replay(t, botActions(t, "", nil)); code != 0 || !strings.Contains(text, "PASS") {
			t.Fatalf("exit %d: %s; want the recorded bot's names to pass", code, text)
		}
	})
	for _, tc := range botNameCases {
		t.Run(tc.key+"/"+tc.want, func(t *testing.T) {
			t.Parallel()
			if code, text := replay(t, botActions(t, tc.key, tc.value)); code != 1 || !strings.Contains(text, "FAIL: the recorded Actions settings: "+tc.want) {
				t.Fatalf("exit %d: %s; want exit 1 and FAIL naming %q", code, text, tc.want)
			}
		})
	}
}

// TestGoalRefusesAMainRecordWorkflowTheMergeBotDoesNotRead: the merge bot reads main records only
// from mergebotgithub.MainRecordWorkflow. --main-record-workflow naming another workflow is a usage
// error (exit 2), and a goal record that names another fails (exit 1).
func TestGoalRefusesAMainRecordWorkflowTheMergeBotDoesNotRead(t *testing.T) {
	t.Parallel()
	const other = ".github/workflows/publish-record.yml"
	const want = ` ".github/workflows/publish-record.yml" is not the merge bot's ".github/workflows/ci-main-record.yaml"`
	t.Run("flag", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"goal", "--actions-config", "testdata/staging/actions.json", "--main-record-workflow", other,
			"--repo", "acme/widgets", "--branch", "main", "--bot-login", stagingBot.Login, "--from", "2026-12-20T00:00:00Z", "--github-api", "http://127.0.0.1:1"}, &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "--main-record-workflow"+want) {
			t.Fatalf("exit %d: %s%s; want exit 2 naming %q", code, &stdout, &stderr, "--main-record-workflow"+want)
		}
	})
	t.Run("record", func(t *testing.T) {
		t.Parallel()
		record := readFixture[map[string]any](t, "goal", "week")
		record["main_record_workflow"] = other
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"goal", "--actions-config", "testdata/staging/actions.json", "--from-file", writeJSON(t, record)}, &stdout, &stderr)
		if text := stdout.String() + stderr.String(); code != 1 || !strings.Contains(text, "FAIL: the recorded main_record_workflow"+want) {
			t.Fatalf("exit %d: %s; want exit 1 and FAIL naming %q", code, text, "main_record_workflow"+want)
		}
	})
}
