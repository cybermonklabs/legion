package config

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func backstopFile(t *testing.T, body string) string {
	t.Helper()
	return writeConfigFile(t, minimalFile+"controller: daemon\n"+body)
}

func TestTheStallBackstopDefaultsToTwiceTheRolesOwnBound(t *testing.T) {
	cfg, err := Load(backstopFile(t, ""), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.WorkerStallBackstops != nil {
		t.Fatalf("worker_stall_backstop_hours = %v, want none named", cfg.WorkerStallBackstops)
	}
	shortLadder := StallCallBound + StallCallGrace + 2*StallStep
	longLadder := StallCallBoundLong + StallCallGrace + 2*StallStep
	for role, want := range map[claim.Role]struct{ backstop, ladder time.Duration }{
		claim.RoleArchitect:   {2 * StallCallBound, shortLadder},
		claim.RolePlanner:     {2 * StallCallBound, shortLadder},
		claim.RoleImplementer: {2 * StallCallBoundLong, longLadder},
		claim.RoleTester:      {2 * StallCallBound, shortLadder},
		claim.RoleReviewer:    {2 * StallCallBoundLong, longLadder},
		claim.RoleMerger:      {2 * StallCallBound, shortLadder},
		claim.RoleController:  {2 * StallCallBound, shortLadder},
	} {
		if got := cfg.StallBackstopFor(role); got != want.backstop {
			t.Errorf("StallBackstopFor(%s) = %s, want twice the role's bound, %s", role, got, want.backstop)
		}
		if got := cfg.StallLadderFor(role); got != want.ladder {
			t.Errorf("StallLadderFor(%s) = %s, want %s", role, got, want.ladder)
		}
	}
}

func TestTheStallBackstopTakesAPerRoleBound(t *testing.T) {
	cfg, err := Load(backstopFile(t, "worker_stall_backstop_hours:\n  implementer: 6\n  controller: 1.5\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.StallBackstopFor(claim.RoleImplementer); got != 6*time.Hour {
		t.Errorf("the implementer's bound = %s, want 6h", got)
	}
	if got := cfg.StallBackstopFor(claim.RoleController); got != 90*time.Minute {
		t.Errorf("the controller's bound = %s, want 1h30m", got)
	}
	if want := 2 * StallCallBoundLong; cfg.StallBackstopFor(claim.RoleReviewer) != want {
		t.Errorf("the reviewer's bound = %s, want twice its own bound, %s", cfg.StallBackstopFor(claim.RoleReviewer), want)
	}
}

func TestAZeroStallBackstopSwitchesTheBackstopOffForThatRole(t *testing.T) {
	cfg, err := Load(backstopFile(t, "worker_stall_backstop_hours: {tester: 0, implementer: 0}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer} {
		if got := cfg.StallBackstopFor(role); got != 0 {
			t.Errorf("StallBackstopFor(%s) = %s, want the backstop off", role, got)
		}
	}
	if want := 2 * StallCallBound; cfg.StallBackstopFor(claim.RoleMerger) != want {
		t.Errorf("the merger's bound = %s, want twice its own bound %s: 0 is one role's answer, not the file's", cfg.StallBackstopFor(claim.RoleMerger), want)
	}
}

func TestAStallBackstopBelowTheLadderIsRefusedWithItsArithmetic(t *testing.T) {
	_, err := Load(backstopFile(t, "worker_stall_backstop_hours: {implementer: 4}\n"), noEnv)
	want := "worker_stall_backstop_hours.implementer (4h0m0s) is below the whole stall ladder the implementer's own plugin runs (4h0m0s + 5m0s + 2 × 2m0s = 4h9m0s, where the first number is the 4h0m0s bound a call no deadline judges runs on): the daemon's backstop would end a turn the plugin it backs up is still recovering; set 0 to switch the backstop off for that role"
	if err == nil || err.Error() != want {
		t.Fatalf("Load = %v, want %q", err, want)
	}

	ladder := StallCallBoundLong + StallCallGrace + 2*StallStep
	cfg, err := Load(backstopFile(t, "worker_stall_backstop_hours: {implementer: 4.15}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load of the ladder's own length: %v", err)
	}
	if got := cfg.StallBackstopFor(claim.RoleImplementer); got != ladder {
		t.Fatalf("the implementer's bound = %s, want the ladder %s accepted", got, ladder)
	}
}

func TestTheStallBackstopFloorCoversACallsOwnDeclaredDeadline(t *testing.T) {
	env := envMap(map[string]string{"LEGION_STALL_CALL_BOUND_MS": "1800000"})
	floor := StallDeclaredDeadlineCap + StallCallGrace + 2*StallStep

	_, err := Load(backstopFile(t, "worker_stall_backstop_hours: {tester: 1}\n"), env)
	want := "worker_stall_backstop_hours.tester (1h0m0s) is below the whole stall ladder the tester's own plugin runs (1h0m0s + 5m0s + 2 × 2m0s = 1h9m0s, where the first number is the hour the host clamps a call's own declared deadline to, longer here than the 30m0s bound a call no deadline judges runs on): the daemon's backstop would end a turn the plugin it backs up is still recovering; set 0 to switch the backstop off for that role"
	if err == nil || err.Error() != want {
		t.Fatalf("Load = %v, want %q", err, want)
	}

	cfg, err := Load(backstopFile(t, ""), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer} {
		if got := cfg.StallLadderFor(role); got != floor {
			t.Errorf("StallLadderFor(%s) = %s, want the hour the host clamps a declared deadline to, %s", role, got, floor)
		}
		if got := cfg.StallBackstopFor(role); got != floor {
			t.Errorf("StallBackstopFor(%s) = %s, want the floor %s: twice this bound is below it", role, got, floor)
		}
	}
}

func TestAZeroedStallCallBoundIsTheWorkersWatchOffAndNotABoundOfZero(t *testing.T) {
	env := envMap(map[string]string{"LEGION_STALL_CALL_BOUND_MS": "0"})
	cfg, err := Load(backstopFile(t, ""), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for role, want := range map[claim.Role]struct{ backstop, ladder time.Duration }{
		claim.RoleImplementer: {2 * StallCallBoundLong, StallCallBoundLong + StallCallGrace + 2*StallStep},
		claim.RoleReviewer:    {2 * StallCallBoundLong, StallCallBoundLong + StallCallGrace + 2*StallStep},
		claim.RoleTester:      {2 * StallCallBound, StallCallBound + StallCallGrace + 2*StallStep},
		claim.RoleController:  {2 * StallCallBound, StallCallBound + StallCallGrace + 2*StallStep},
	} {
		if got := cfg.StallBackstopFor(role); got != want.backstop {
			t.Errorf("StallBackstopFor(%s) = %s with the worker's watch off, want the role's own %s", role, got, want.backstop)
		}
		if got := cfg.StallLadderFor(role); got != want.ladder {
			t.Errorf("StallLadderFor(%s) = %s with the worker's watch off, want the role's own %s", role, got, want.ladder)
		}
	}

	_, err = Load(backstopFile(t, "worker_stall_backstop_hours: {implementer: 4}\n"), env)
	want := "worker_stall_backstop_hours.implementer (4h0m0s) is below the whole stall ladder the implementer's own plugin runs (4h0m0s + 5m0s + 2 × 2m0s = 4h9m0s, where the first number is the 4h0m0s bound a call no deadline judges runs on): the daemon's backstop would end a turn the plugin it backs up is still recovering; set 0 to switch the backstop off for that role"
	if err == nil || err.Error() != want {
		t.Fatalf("Load with the worker's watch off = %v, want %q", err, want)
	}
}

func TestTheStallBackstopFloorReadsTheEnvironmentsBound(t *testing.T) {
	env := envMap(map[string]string{
		"LEGION_STALL_CALL_BOUND_MS":  "21600000",
		"LEGION_STALL_CALL_GRACE_MS":  "600000",
		"LEGION_STALL_STEP_MS":        "180000",
		"LEGION_STALL_NOT_A_LIMIT_MS": "1",
	})
	_, err := Load(backstopFile(t, "worker_stall_backstop_hours: {tester: 5}\n"), env)
	want := "worker_stall_backstop_hours.tester (5h0m0s) is below the whole stall ladder the tester's own plugin runs (6h0m0s + 10m0s + 2 × 3m0s = 6h16m0s, where the first number is the 6h0m0s bound a call no deadline judges runs on): the daemon's backstop would end a turn the plugin it backs up is still recovering; set 0 to switch the backstop off for that role"
	if err == nil || err.Error() != want {
		t.Fatalf("Load = %v, want %q", err, want)
	}

	cfg, err := Load(backstopFile(t, ""), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer, claim.RoleController} {
		if got, want := cfg.StallBackstopFor(role), 12*time.Hour; got != want {
			t.Errorf("StallBackstopFor(%s) = %s, want twice the environment's own bound, %s", role, got, want)
		}
		if got, want := cfg.StallLadderFor(role), 6*time.Hour+16*time.Minute; got != want {
			t.Errorf("StallLadderFor(%s) = %s, want the environment's own ladder %s", role, got, want)
		}
	}

	bad := envMap(map[string]string{"LEGION_STALL_CALL_BOUND_MS": "soon", "LEGION_STALL_STEP_MS": "-1"})
	cfg, err = Load(backstopFile(t, ""), bad)
	if err != nil {
		t.Fatalf("Load with unreadable numbers: %v", err)
	}
	if got, want := cfg.StallBackstopFor(claim.RoleTester), 2*StallCallBound; got != want {
		t.Errorf("StallBackstopFor(tester) = %s, want twice the plugin's own default %s", got, want)
	}
}

func TestTheStallBackstopRefusalNamesANumberOfATokensRunByItsKeyOrVariable(t *testing.T) {
	const tail = "): the daemon's backstop would end a turn the plugin it backs up is still recovering; set 0 to switch the backstop off for that role"
	for _, tc := range []struct {
		name, body, want string
		env              map[string]string
	}{
		{name: "a bound of many places", body: "worker_stall_backstop_hours: {implementer: 1.0123456789}\n",
			want: "worker_stall_backstop_hours.implementer is below the whole stall ladder the implementer's own plugin runs (4h0m0s + 5m0s + 2 × 2m0s = 4h9m0s, where the first number is the 4h0m0s bound a call no deadline judges runs on" + tail},
		{name: "a grace of many digits", body: "worker_stall_backstop_hours: {implementer: 6}\n", env: map[string]string{"LEGION_STALL_CALL_GRACE_MS": "36000000000"},
			want: "worker_stall_backstop_hours.implementer (6h0m0s) is below the whole stall ladder the implementer's own plugin runs (4h0m0s + LEGION_STALL_CALL_GRACE_MS + 2 × 2m0s = their sum, where the first number is the 4h0m0s bound a call no deadline judges runs on" + tail},
		{name: "a call bound of many digits", body: "worker_stall_backstop_hours: {tester: 5}\n", env: map[string]string{"LEGION_STALL_CALL_BOUND_MS": "36000000000"},
			want: "worker_stall_backstop_hours.tester (5h0m0s) is below the whole stall ladder the tester's own plugin runs (LEGION_STALL_CALL_BOUND_MS + 5m0s + 2 × 2m0s = their sum, where the first number is the LEGION_STALL_CALL_BOUND_MS bound a call no deadline judges runs on" + tail},
		{name: "a step of many digits", body: "worker_stall_backstop_hours: {tester: 5}\n", env: map[string]string{"LEGION_STALL_STEP_MS": "36000000000"},
			want: "worker_stall_backstop_hours.tester (5h0m0s) is below the whole stall ladder the tester's own plugin runs (1h0m0s + 5m0s + 2 × LEGION_STALL_STEP_MS = their sum, where the first number is the 1h0m0s bound a call no deadline judges runs on" + tail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(backstopFile(t, tc.body), envMap(tc.env))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Load = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestStallMillisecondsReadsThePluginsOwnSetOfStrings(t *testing.T) {
	const none = -1
	for _, tc := range []struct {
		raw  string
		want time.Duration
	}{
		{"5", 5 * time.Millisecond},
		{"0", 0},
		{"007", 7 * time.Millisecond},
		{"1800000", 30 * time.Minute},
		{" 5 ", 5 * time.Millisecond},
		{"0x10", 16 * time.Millisecond},
		{"1.44e7", 4 * time.Hour},
		{"0X10", 16 * time.Millisecond},
		{"0o17", 15 * time.Millisecond},
		{"0b101", 5 * time.Millisecond},
		{"1e3", time.Second},
		{"1E3", time.Second},
		{"1e+3", time.Second},
		{"2.0", 2 * time.Millisecond},
		{"0.0", 0},
		{"5.", 5 * time.Millisecond},
		{"+5", 5 * time.Millisecond},
		{"-0", 0},
		{"\n7\t", 7 * time.Millisecond},
		{"\u00a05\u00a0", 5 * time.Millisecond},
		{"\v5", 5 * time.Millisecond},
		{"", none},
		{"   ", none},
		{".5", none},
		{"5.5", none},
		{"1e-3", none},
		{"-1", none},
		{"1_000", none},
		{"Infinity", none},
		{"-Infinity", none},
		{"NaN", none},
		{"nan", none},
		{"inf", none},
		{"soon", none},
		{"5 5", none},
		{"0x", none},
		{"0xzz", none},
		{"1n", none},
		{"1e21", none},
		{"0x8637bd05af6", time.Duration(maxStallMilliseconds) * time.Millisecond},
		{"0x8637bd05af7", none},
		{"0xFFFFFFFFFFFFFFFF", none},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got, ok := stallMilliseconds(tc.raw)
			if tc.want == none {
				if ok {
					t.Fatalf("stallMilliseconds(%q) = %s, want the plugin's own default left standing", tc.raw, got)
				}
				return
			}
			if !ok || got != tc.want {
				t.Fatalf("stallMilliseconds(%q) = %s, %t, want %s", tc.raw, got, ok, tc.want)
			}
		})
	}
}

func TestStallBackstopRefusals(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"not a mapping", "worker_stall_backstop_hours: 6\n",
			"worker_stall_backstop_hours must be a mapping of a role to the hours the daemon's backstop waits, e.g. {implementer: 6, tester: 0}"},
		{"an unknown role", "worker_stall_backstop_hours: {coder: 6}\n",
			`worker_stall_backstop_hours names "coder", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller)`},
		{"a role named twice", "worker_stall_backstop_hours: {tester: 2, tester: 3}\n",
			"worker_stall_backstop_hours names tester twice"},
		{"a value that is no number", "worker_stall_backstop_hours: {tester: soon}\n",
			"worker_stall_backstop_hours.tester must be a number of hours, or 0 to switch the backstop off for that role"},
		{"a negative bound", "worker_stall_backstop_hours: {tester: -1}\n",
			"worker_stall_backstop_hours.tester must be 0 (the backstop off for that role) or a positive number of hours"},
		{"a bound past the timer bound", "worker_stall_backstop_hours: {tester: 1000}\n",
			"worker_stall_backstop_hours.tester must be at most 596"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(backstopFile(t, tc.body), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Load = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestEveryBoundTheReaderTakesLeavesAPositiveLadderAndDefault(t *testing.T) {
	for _, raw := range []string{"9223372036854", "0x8637bd05af6", "4611686018428"} {
		t.Run(raw, func(t *testing.T) {
			env := envMap(map[string]string{"LEGION_STALL_CALL_BOUND_MS": raw})
			cfg, err := Load(backstopFile(t, ""), env)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				ladder := cfg.StallLadderFor(role)
				if ladder < StallCallBound+StallCallGrace+2*StallStep {
					t.Errorf("StallLadderFor(%s) = %s, want at least the ladder the shipped numbers give, %s",
						role, ladder, StallCallBound+StallCallGrace+2*StallStep)
				}
				backstop := cfg.StallBackstopFor(role)
				if backstop < ladder {
					t.Errorf("StallBackstopFor(%s) = %s, want at least that role's own ladder, %s",
						role, backstop, ladder)
				}
			}
			if _, err := Load(backstopFile(t, "worker_stall_backstop_hours: {implementer: 0.5}\n"), env); err == nil {
				t.Error("a half-hour backstop bound loaded, want the floor's refusal")
			}
		})
	}
}
