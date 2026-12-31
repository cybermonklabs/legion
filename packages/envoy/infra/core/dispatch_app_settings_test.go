package core

import (
	"reflect"
	"testing"
)

func TestDispatchAppSettingsRenderMergeWindowConfiguration(t *testing.T) {
	t.Parallel()
	settings := DispatchAppSettings[string]{
		MergeWindowWorkerURL:           "http://merge-window.internal:8780",
		MergeWindowRepos:               []string{"acme/zeta", "acme/alpha"},
		MergeWindowQueueCaps:           map[string]int{"acme/zeta": 12, "acme/alpha": 4},
		MergeWindowRunningHolderLimits: map[string]string{"acme/zeta": " 30m ", "acme/alpha": "10m"},
		MergeBotModes:                  map[string]string{"acme/zeta": "stage", "acme/alpha": "print"},
		MergeBotGroupSizes:             map[string]int{"acme/zeta": 8, "acme/alpha": 3},
		MergeBotStacks:                 []string{"acme/zeta", "acme/alpha"},
		MergeWindowCIGateRepos:         []string{"acme/zeta"},
	}
	got := settings.Env(func(s string) string { return s }).MergeWindow
	want := []DispatchAppEnvVar[string]{
		{"DISPATCH_MERGE_WINDOW_WORKER_URL", "http://merge-window.internal:8780"},
		{"DISPATCH_MERGE_WINDOW_REPOS", "acme/zeta,acme/alpha"},
		{"DISPATCH_MERGE_WINDOW_QUEUE_CAPS", "acme/alpha=4,acme/zeta=12"},
		{"DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS", "acme/alpha=10m,acme/zeta=30m"},
		{"DISPATCH_MERGE_BOT_MODES", "acme/alpha=print,acme/zeta=stage"},
		{"DISPATCH_MERGE_BOT_GROUP_SIZES", "acme/alpha=3,acme/zeta=8"},
		{"DISPATCH_MERGE_BOT_STACKS", "acme/alpha,acme/zeta"},
		{"DISPATCH_MERGE_WINDOW_CI_GATE", "acme/zeta"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("merge window environment = %#v, want %#v", got, want)
	}
}
