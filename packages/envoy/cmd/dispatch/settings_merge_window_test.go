package main

import (
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/logtest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MERGE_WINDOW_REPOS":                 TestMergeWindowRepositoriesSetting,
	"DISPATCH_MERGE_WINDOW_WORKER_URL":            TestMergeWindowWorkerURLSetting,
	"DISPATCH_MERGE_GROUP_CANCELS":                TestMergeGroupCancelsSetting,
	"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":            TestMergeWindowQueueCapsSetting,
	"DISPATCH_MERGE_BOT_MODES":                    TestMergeBotModesSetting,
	"DISPATCH_MERGE_BOT_GROUP_SIZES":              TestMergeBotGroupSizesSetting,
	"DISPATCH_MERGE_BOT_STACKS":                   retiredMergeBotStacksSetting,
	"DISPATCH_MERGE_WINDOW_CI_GATE":               TestMergeWindowCIGateSetting,
	"DISPATCH_CLOSE_PULL_REQUESTS":                TestTheCloseSettingIsOffUnlessOn,
	"DISPATCH_MERGE_BOT_CI":                       retiredMergeBotCISetting,
	"DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS": TestMergeWindowRunningHolderLimitsSetting,
})

func retiredMergeBotCISetting(t *testing.T) {
	requireRetiredSettingWarning(t, "DISPATCH_MERGE_BOT_CI", "dispatch",
		"the merge bot starts CI by pushing its staging branch, and no setting chooses another way")
}

// retiredMergeBotStacksSetting boots with a value the setting refused before it was retired: a name
// that is no owner/name, named twice, beside no merge window.
func retiredMergeBotStacksSetting(t *testing.T) {
	requireRetiredSettingWarning(t, "DISPATCH_MERGE_BOT_STACKS", "widgets,ACME/Widgets,acme/widgets",
		"the merge bot takes every stack, and right before it merges a chain of pull requests made by hand, it makes the chain a GitHub stack")
}

// requireRetiredSettingWarning boots without the retired setting name and then with it set to
// value, and fails unless the boot starts both times and logs one warning naming the replacement,
// only when the setting is set.
func requireRetiredSettingWarning(t *testing.T, name, value, replacement string) {
	t.Helper()
	log := &logtest.Recorder{}
	logtest.SetDefault(t, log)
	resolveWith(t, nil)
	for _, record := range log.Records() {
		if strings.Contains(record.Message, name) {
			t.Fatalf("an unset retired setting logged %v", record)
		}
	}
	before := len(log.Records())
	resolveWith(t, map[string]string{name: value})
	var got []slog.Record
	for _, record := range log.Records()[before:] {
		if strings.Contains(record.Message, name) {
			got = append(got, record)
		}
	}
	want := name + " is no longer read by Dispatch: " + replacement
	if len(got) != 1 || got[0].Level != slog.LevelWarn || got[0].Message != want {
		t.Errorf("boot logged %v, want one warning: %s", got, want)
	}
}

// TestConfigCheckAndMigrateTakeAnyValueOfTheRetiredStacksSetting sets DISPATCH_MERGE_BOT_STACKS
// beside a refused DISPATCH_MERGE_BOT_MODES, so migrate stops before it connects. Each command
// must name the refused mode alone, also for a value the setting refused before it was retired. A
// command that still checks the setting names it too and fails, and so does config check where the
// name is missing from the retired list, since it then names the setting unknown. Migrate goes on
// past a setting it does not know with a warning, so its stderr is read whole for that warning
// too; a setting no build knows shows the warning can be seen.
func TestConfigCheckAndMigrateTakeAnyValueOfTheRetiredStacksSetting(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	peer := releaseNetworkRecorder(t, &calls, false)
	const (
		modes  = "DISPATCH_MERGE_BOT_MODES"
		stacks = "DISPATCH_MERGE_BOT_STACKS"
	)
	env := func(value string) map[string]string {
		return map[string]string{
			"DATABASE_URL":                     "postgres://" + strings.TrimPrefix(peer.URL, "http://") + "/dispatch",
			"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
			"DISPATCH_MERGE_WINDOW_WORKER_URL": peer.URL,
			"DISPATCH_MERGE_WINDOW_QUEUE_CAPS": "acme/widgets=3",
			"DISPATCH_MERGE_BOT_GROUP_SIZES":   "acme/widgets=4",
			modes:                              configCheckCases[modes].value,
			stacks:                             value,
		}
	}
	for _, row := range []struct{ name, value string }{
		{"a window repository", "acme/widgets"},
		{"a repository outside the window", "acme/other"},
		{"a name with no owner", "widgets"},
		{"a repository named twice", "acme/widgets,ACME/Widgets"},
		{"an empty entry", "acme/widgets,"},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireReleaseCommandRefusal(t, env(row.value), modes+": invalid\n")
			if _, _, errOut := runReleaseCommand(t, env(row.value), "migrate"); migrateGoesOnPastSetting(errOut, stacks) {
				t.Errorf("migrate named %s a setting this build does not know:\n%s", stacks, errOut)
			}
		})
	}
	t.Run("control: a setting no build knows", func(t *testing.T) {
		const unknown = "DISPATCH_MERGE_BOT_STACKZ"
		known := env("acme/widgets")
		known[unknown] = "acme/widgets"
		if _, _, errOut := runReleaseCommand(t, known, "migrate"); !migrateGoesOnPastSetting(errOut, unknown) {
			t.Errorf("migrate gave no warning that it goes on past %s:\n%s", unknown, errOut)
		}
	})
	if n := calls.Load(); n != 0 {
		t.Errorf("commands with a refused merge bot mode made %d connections, want none", n)
	}
}

func migrateGoesOnPastSetting(errOut, name string) bool {
	for line := range strings.Lines(errOut) {
		if !migrateGoesOnPast.in(line) {
			continue
		}
		if got, _ := dispatchlog.ServerLines(line)[0].Field("setting"); got == name {
			return true
		}
	}
	return false
}
