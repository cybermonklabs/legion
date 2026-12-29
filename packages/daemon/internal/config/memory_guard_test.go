package config

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

var memoryGuardKinds = []struct {
	name  string
	block func(*MemoryGuardConfig) *MemoryGuardPodConfig
}{
	{"issue_pods", func(c *MemoryGuardConfig) *MemoryGuardPodConfig { return &c.IssuePods }},
	{"controller_pod", func(c *MemoryGuardConfig) *MemoryGuardPodConfig { return &c.ControllerPod }},
}

func memoryGuardBlock(kind, members string) string {
	return "    memory_guard: {" + kind + ": {" + members + "}}\n"
}

func loadMemoryGuard(t *testing.T, block string) MemoryGuardConfig {
	t.Helper()
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+block), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation of %q: %v", block, err)
	}
	return cfg.Runtime.Kubernetes.MemoryGuard
}

func TestMemoryGuardIsOnAtTheDefaultsWhenTheFileSetsNoBlock(t *testing.T) {
	issue := MemoryGuardPodConfig{
		Enabled: true, ActPercent: shimwire.MemoryGuardIssueActDefault, FloorPercent: shimwire.MemoryGuardFloorDefault,
		WaitSeconds: shimwire.MemoryGuardWaitDefault, IntervalMilliseconds: shimwire.MemoryGuardIntervalDefault,
	}
	controller := issue
	controller.ActPercent = shimwire.MemoryGuardControllerActDefault
	controller.WaitSeconds = shimwire.MemoryGuardControllerWaitDefault
	if issue != (MemoryGuardPodConfig{Enabled: true, ActPercent: 75, FloorPercent: 10, WaitSeconds: 5, IntervalMilliseconds: 100}) {
		t.Fatalf("the wire's issue pod defaults are %+v, want on at 75/10/5/100", issue)
	}
	if controller != (MemoryGuardPodConfig{Enabled: true, ActPercent: 85, FloorPercent: 10, WaitSeconds: 1, IntervalMilliseconds: 100}) {
		t.Fatalf("the wire's controller pod defaults are %+v, want on at 85/10/1/100", controller)
	}
	if earlier := shimwire.MemoryGuardIssueEarlierActDefault; earlier != 85 {
		t.Fatalf("the wire's act share for an issue pod launcher that does not act again after a give-up is %d, want 85", earlier)
	}
	want := MemoryGuardConfig{IssuePods: issue, ControllerPod: controller}
	if got := loadMemoryGuard(t, ""); got != want {
		t.Fatalf("memory_guard = %+v, want both kinds on at the wire's defaults %+v", got, want)
	}
	if DefaultMemoryGuard() != want {
		t.Fatalf("DefaultMemoryGuard() = %+v, want %+v", DefaultMemoryGuard(), want)
	}
	for _, block := range []string{
		"    memory_guard: {}\n",
		memoryGuardBlock("issue_pods", ""),
		memoryGuardBlock("controller_pod", ""),
		"    memory_guard: {issue_pods: {}, controller_pod: {}}\n",
	} {
		if got := loadMemoryGuard(t, block); got != want {
			t.Fatalf("memory_guard of %q = %+v, want the defaults %+v", block, got, want)
		}
	}
}

func TestMemoryGuardANullPodKindBlockIsTheDefaults(t *testing.T) {
	for _, kind := range memoryGuardKinds {
		for _, block := range []string{
			"    memory_guard: {" + kind.name + ": }\n",
			"    memory_guard: {" + kind.name + ": null}\n",
			"    memory_guard:\n      " + kind.name + ":\n",
			"    memory_guard:\n      " + kind.name + ": ~\n",
		} {
			if got := loadMemoryGuard(t, block); got != DefaultMemoryGuard() {
				t.Fatalf("memory_guard of %q = %+v, want the defaults %+v", block, got, DefaultMemoryGuard())
			}
		}
	}
}

func TestMemoryGuardTakesEachKeyFromTheFile(t *testing.T) {
	for _, kind := range memoryGuardKinds {
		for _, tc := range []struct {
			name, members string
			edit          func(*MemoryGuardPodConfig)
			issueActSet   bool
		}{
			{"enabled", "enabled: true", func(*MemoryGuardPodConfig) {}, false},
			{"act_percent", "act_percent: 70", func(c *MemoryGuardPodConfig) { c.ActPercent = 70 }, true},
			{"floor_percent", "floor_percent: 25", func(c *MemoryGuardPodConfig) { c.FloorPercent = 25 }, false},
			{"wait_seconds", "wait_seconds: 12", func(c *MemoryGuardPodConfig) { c.WaitSeconds = 12 }, false},
			{"interval_milliseconds", "interval_milliseconds: 400", func(c *MemoryGuardPodConfig) { c.IntervalMilliseconds = 400 }, false},
			{
				"every key", "enabled: true, act_percent: 90, floor_percent: 5, wait_seconds: 30, interval_milliseconds: 1000",
				func(c *MemoryGuardPodConfig) {
					*c = MemoryGuardPodConfig{Enabled: true, ActPercent: 90, FloorPercent: 5, WaitSeconds: 30, IntervalMilliseconds: 1000}
				},
				true,
			},
		} {
			t.Run(kind.name+" "+tc.name, func(t *testing.T) {
				want := DefaultMemoryGuard()
				tc.edit(kind.block(&want))
				if kind.name == "issue_pods" {
					want.IssuePodsActPercentSet = tc.issueActSet
				}
				if got := loadMemoryGuard(t, memoryGuardBlock(kind.name, tc.members)); got != want {
					t.Fatalf("memory_guard = %+v, want %+v", got, want)
				}
			})
		}
	}
}

func TestMemoryGuardIssuePodsIsUnchangedByAnyControllerPodValue(t *testing.T) {
	issue := MemoryGuardPodConfig{Enabled: true, ActPercent: 70, FloorPercent: 20, WaitSeconds: 9, IntervalMilliseconds: 250}
	const issueMembers = "enabled: true, act_percent: 70, floor_percent: 20, wait_seconds: 9, interval_milliseconds: 250"
	for _, tc := range []struct {
		name, members string
		want          MemoryGuardPodConfig
	}{
		{"off", "enabled: false", MemoryGuardPodConfig{Enabled: false, ActPercent: 85, FloorPercent: 10, WaitSeconds: 1, IntervalMilliseconds: 100}},
		{"act_percent", "act_percent: 90", MemoryGuardPodConfig{Enabled: true, ActPercent: 90, FloorPercent: 10, WaitSeconds: 1, IntervalMilliseconds: 100}},
		{"floor_percent", "floor_percent: 50", MemoryGuardPodConfig{Enabled: true, ActPercent: 85, FloorPercent: 50, WaitSeconds: 1, IntervalMilliseconds: 100}},
		{"wait_seconds", "wait_seconds: 60", MemoryGuardPodConfig{Enabled: true, ActPercent: 85, FloorPercent: 10, WaitSeconds: 60, IntervalMilliseconds: 100}},
		{"interval_milliseconds", "interval_milliseconds: 5000", MemoryGuardPodConfig{Enabled: true, ActPercent: 85, FloorPercent: 10, WaitSeconds: 1, IntervalMilliseconds: 5000}},
		{
			"every key", "enabled: false, act_percent: 50, floor_percent: 1, wait_seconds: 1, interval_milliseconds: 50",
			MemoryGuardPodConfig{Enabled: false, ActPercent: 50, FloorPercent: 1, WaitSeconds: 1, IntervalMilliseconds: 50},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, layout := range []struct {
				block  string
				issue  MemoryGuardPodConfig
				actSet bool
			}{
				{memoryGuardBlock("controller_pod", tc.members), DefaultMemoryGuard().IssuePods, false},
				{"    memory_guard: {issue_pods: {" + issueMembers + "}, controller_pod: {" + tc.members + "}}\n", issue, true},
				{"    memory_guard: {controller_pod: {" + tc.members + "}, issue_pods: {" + issueMembers + "}}\n", issue, true},
			} {
				want := MemoryGuardConfig{IssuePods: layout.issue, ControllerPod: tc.want, IssuePodsActPercentSet: layout.actSet}
				if got := loadMemoryGuard(t, layout.block); got != want {
					t.Fatalf("memory_guard of %q = %+v, want %+v", layout.block, got, want)
				}
			}
		})
	}
}

func TestMemoryGuardEnabledFalseTurnsTheGuardOff(t *testing.T) {
	for _, kind := range memoryGuardKinds {
		t.Run(kind.name, func(t *testing.T) {
			want := DefaultMemoryGuard()
			off := kind.block(&want)
			off.Enabled, off.ActPercent = false, 70
			if kind.name == "issue_pods" {
				want.IssuePodsActPercentSet = true
			}
			if got := loadMemoryGuard(t, memoryGuardBlock(kind.name, "enabled: false, act_percent: 70")); got != want {
				t.Fatalf("memory_guard = %+v, want %s off with the file's act share and the other kind on at the defaults: %+v", got, kind.name, want)
			}
		})
	}
}

func TestMemoryGuardAnIssuePodLauncherThatDoesNotActAfterAGiveUpGets85UnlessTheFileSetsTheShare(t *testing.T) {
	for _, tc := range []struct {
		name, block   string
		act           int
		actSet        bool
		controllerAct int
	}{
		{"every other member of issue_pods", memoryGuardBlock("issue_pods", "enabled: true, floor_percent: 25, wait_seconds: 12, interval_milliseconds: 400"), 75, false, 85},
		{"issue_pods turned off", memoryGuardBlock("issue_pods", "enabled: false"), 75, false, 85},
		{"a null act share", memoryGuardBlock("issue_pods", "act_percent: null"), 75, false, 85},
		{"the default's 75 written out", memoryGuardBlock("issue_pods", "act_percent: 75"), 75, true, 85},
		{"an act share of 90", memoryGuardBlock("issue_pods", "act_percent: 90"), 90, true, 85},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := loadMemoryGuard(t, tc.block)
			if got.IssuePods.ActPercent != tc.act || got.IssuePodsActPercentSet != tc.actSet {
				t.Fatalf("memory_guard of %q settles the issue pods' act share on %d, set by the file %t, want %d and %t",
					tc.block, got.IssuePods.ActPercent, got.IssuePodsActPercentSet, tc.act, tc.actSet)
			}
			controller := DefaultMemoryGuard().ControllerPod
			controller.ActPercent = tc.controllerAct
			if got.ControllerPod != controller {
				t.Fatalf("memory_guard of %q settles controller_pod on %+v, want %+v", tc.block, got.ControllerPod, controller)
			}
		})
	}
}

func TestMemoryGuardRefusesEachNumberOutsideItsRangeNamingTheKey(t *testing.T) {
	for _, kind := range memoryGuardKinds {
		for _, number := range []struct {
			field    string
			min, max int
			get      func(MemoryGuardPodConfig) int
		}{
			{"act_percent", shimwire.MemoryGuardActMin, 90, func(c MemoryGuardPodConfig) int { return c.ActPercent }},
			{"floor_percent", shimwire.MemoryGuardFloorMin, shimwire.MemoryGuardFloorMax, func(c MemoryGuardPodConfig) int { return c.FloorPercent }},
			{"wait_seconds", shimwire.MemoryGuardWaitMin, shimwire.MemoryGuardWaitMax, func(c MemoryGuardPodConfig) int { return c.WaitSeconds }},
			{"interval_milliseconds", shimwire.MemoryGuardIntervalMin, shimwire.MemoryGuardIntervalMax, func(c MemoryGuardPodConfig) int { return c.IntervalMilliseconds }},
		} {
			refusal := fmt.Sprintf("runtime.kubernetes.memory_guard.%s.%s must be between %d and %d", kind.name, number.field, number.min, number.max)
			for _, value := range []int{number.min, number.max} {
				t.Run(fmt.Sprintf("%s %s at %d", kind.name, number.field, value), func(t *testing.T) {
					got := loadMemoryGuard(t, memoryGuardBlock(kind.name, fmt.Sprintf("%s: %d", number.field, value)))
					if read := number.get(*kind.block(&got)); read != value {
						t.Fatalf("%s.%s = %d, want %d", kind.name, number.field, read, value)
					}
				})
			}
			for _, value := range []int{number.min - 1, number.max + 1} {
				t.Run(fmt.Sprintf("%s %s at %d", kind.name, number.field, value), func(t *testing.T) {
					_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+memoryGuardBlock(kind.name, fmt.Sprintf("%s: %d", number.field, value))), noEnv)
					if err == nil || !strings.Contains(err.Error(), refusal) {
						t.Fatalf("LoadForValidation = %v, want the refusal %q", err, refusal)
					}
				})
			}
		}
	}
}

func TestMemoryGuardRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, block, want string
	}{
		{"an unknown member of issue_pods", memoryGuardBlock("issue_pods", "act_share: 80"), "unknown key runtime.kubernetes.memory_guard.issue_pods.act_share"},
		{"an unknown member of controller_pod", memoryGuardBlock("controller_pod", "act_share: 80"), "unknown key runtime.kubernetes.memory_guard.controller_pod.act_share"},
		{"an unknown pod kind", "    memory_guard: {controller_pods: {enabled: true}}\n", "unknown key runtime.kubernetes.memory_guard.controller_pods"},
		{"memory_guard not a mapping", "    memory_guard: true\n", "runtime.kubernetes.memory_guard must be a mapping"},
		{"issue_pods not a mapping", "    memory_guard: {issue_pods: [enabled]}\n", "runtime.kubernetes.memory_guard.issue_pods must be a mapping"},
		{"controller_pod not a mapping", "    memory_guard: {controller_pod: [enabled]}\n", "runtime.kubernetes.memory_guard.controller_pod must be a mapping"},
		{"enabled as yes", memoryGuardBlock("issue_pods", "enabled: yes"), "runtime.kubernetes.memory_guard.issue_pods.enabled must be true or false"},
		{"enabled as off", memoryGuardBlock("issue_pods", "enabled: off"), "runtime.kubernetes.memory_guard.issue_pods.enabled must be true or false"},
		{"enabled as a number", memoryGuardBlock("issue_pods", "enabled: 1"), "runtime.kubernetes.memory_guard.issue_pods.enabled must be true or false"},
		{"the controller pod's enabled as off", memoryGuardBlock("controller_pod", "enabled: off"), "runtime.kubernetes.memory_guard.controller_pod.enabled must be true or false"},
		{"a share that is no integer", memoryGuardBlock("issue_pods", "act_percent: 85.5"), "runtime.kubernetes.memory_guard.issue_pods.act_percent must be an integer"},
		{"a wait as a duration", memoryGuardBlock("issue_pods", "wait_seconds: 5s"), "runtime.kubernetes.memory_guard.issue_pods.wait_seconds must be an integer"},
		{"the controller pod's wait as a duration", memoryGuardBlock("controller_pod", "wait_seconds: 5s"), "runtime.kubernetes.memory_guard.controller_pod.wait_seconds must be an integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadForValidation(writeConfigFile(t, kubernetesFile+tc.block), noEnv)
			if err == nil {
				t.Fatalf("LoadForValidation accepted %q", tc.block)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadForValidation = %q, want it to name %q", err, tc.want)
			}
		})
	}
}
