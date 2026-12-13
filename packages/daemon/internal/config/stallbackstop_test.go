package config

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// backstopFile is minimalFile with the key under test, written so each case names only its own
// roles.
func backstopFile(t *testing.T, body string) string {
	t.Helper()
	return writeConfigFile(t, minimalFile+"controller: daemon\n"+body)
}

// The backstop must leave room for local work, one daemon outage and worker recovery.
func TestTheStallBackstopDefaultsToTwiceTheRolesOwnBound(t *testing.T) {
	cfg, err := Load(backstopFile(t, ""), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.WorkerStallBackstops != nil {
		t.Fatalf("worker_stall_backstop_hours = %v, want none named", cfg.WorkerStallBackstops)
	}
	for role, want := range map[claim.Role]struct{ backstop, ladder time.Duration }{
		claim.RoleArchitect:   {129 * time.Minute, 129 * time.Minute},
		claim.RolePlanner:     {129 * time.Minute, 129 * time.Minute},
		claim.RoleImplementer: {8 * time.Hour, 309 * time.Minute},
		claim.RoleTester:      {129 * time.Minute, 129 * time.Minute},
		claim.RoleReviewer:    {8 * time.Hour, 309 * time.Minute},
		claim.RoleMerger:      {129 * time.Minute, 129 * time.Minute},
		claim.RoleController:  {129 * time.Minute, 129 * time.Minute},
	} {
		if got := cfg.StallBackstopFor(role); got != want.backstop {
			t.Errorf("StallBackstopFor(%s) = %s, want %s", role, got, want.backstop)
		}
		if got := cfg.StallLadderFor(role); got != want.ladder {
			t.Errorf("StallLadderFor(%s) = %s, want %s", role, got, want.ladder)
		}
	}
}

// Explicit bounds can extend the ladder without changing roles omitted from the mapping.
func TestTheStallBackstopTakesAPerRoleBound(t *testing.T) {
	cfg, err := Load(backstopFile(t, "worker_stall_backstop_hours:\n  implementer: 6\n  controller: 2.5\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.StallBackstopFor(claim.RoleImplementer); got != 6*time.Hour {
		t.Errorf("the implementer's bound = %s, want 6h", got)
	}
	if got := cfg.StallBackstopFor(claim.RoleController); got != 150*time.Minute {
		t.Errorf("the controller's bound = %s, want 2h30m", got)
	}
	if want := 2 * StallCallBoundLong; cfg.StallBackstopFor(claim.RoleReviewer) != want {
		t.Errorf("the reviewer's bound = %s, want twice its own bound, %s", cfg.StallBackstopFor(claim.RoleReviewer), want)
	}
}

// 0 is the backstop off for that role, and it is the one value below the role's ladder the file
// may set: no sweep acts on a role whose bound is 0, so nothing of the ladder is in its way.
func TestAZeroStallBackstopSwitchesTheRoleOff(t *testing.T) {
	cfg, err := Load(backstopFile(t, "worker_stall_backstop_hours: {tester: 0, implementer: 0}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer} {
		if got := cfg.StallBackstopFor(role); got != 0 {
			t.Errorf("StallBackstopFor(%s) = %s, want the backstop off", role, got)
		}
	}
	if want := 129 * time.Minute; cfg.StallBackstopFor(claim.RoleMerger) != want {
		t.Errorf("the merger's bound = %s, want its own %s: 0 is one role's answer, not the file's", cfg.StallBackstopFor(claim.RoleMerger), want)
	}
}

// A bound below the role's whole ladder is refused with the arithmetic in the message, because
// the daemon would end a turn the plugin it backs up is still recovering. The ladder's own length
// passes: that is the first bound at which nothing of the plugin's is left to run.
func TestAStallBackstopBelowTheLadderIsRefusedWithItsArithmetic(t *testing.T) {
	_, err := Load(backstopFile(t, "worker_stall_backstop_hours: {implementer: 4}\n"), noEnv)
	if err == nil {
		t.Fatal("Load accepted a backstop below the implementer's complete ladder")
	}

	ladder := 309 * time.Minute
	cfg, err := Load(backstopFile(t, "worker_stall_backstop_hours: {implementer: 5.15}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load of the ladder's own length: %v", err)
	}
	if got := cfg.StallBackstopFor(claim.RoleImplementer); got != ladder {
		t.Fatalf("the implementer's bound = %s, want the ladder %s accepted", got, ladder)
	}
}

// The floor covers a call the worker judges by its own declared deadline, not only one it judges
// by the role's bound: the host clamps a declared deadline to an hour (R6), so a working call
// can legitimately run that hour and the grace over it before the worker's own ladder takes its
// first step. A deployment that shortens the bound below the hour has shortened nothing of that,
// and the floor it leaves is still the hour's.
func TestTheStallBackstopFloorCoversACallsOwnDeclaredDeadline(t *testing.T) {
	env := envMap(map[string]string{"LEGION_STALL_CALL_BOUND_MS": "1800000"})
	floor := 129 * time.Minute

	_, err := Load(backstopFile(t, "worker_stall_backstop_hours: {tester: 1}\n"), env)
	if err == nil {
		t.Fatal("Load accepted a backstop below the declared-deadline floor and daemon wait")
	}

	cfg, err := Load(backstopFile(t, ""), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer} {
		if got := cfg.StallLadderFor(role); got != floor {
			t.Errorf("StallLadderFor(%s) = %s, want the hour the host clamps a declared deadline to, %s", role, got, floor)
		}
		// Twice a half-hour bound is below that floor, so the default every role the file leaves
		// out runs on is the floor itself: a default below it would end a turn the file is
		// refused for ending.
		if got := cfg.StallBackstopFor(role); got != floor {
			t.Errorf("StallBackstopFor(%s) = %s, want the floor %s: twice this bound is below it", role, got, floor)
		}
	}
}

// LEGION_STALL_CALL_BOUND_MS of 0 is the worker's call watch switched off, not a bound of zero:
// no call is judged overdue and no step of the recovery ladder runs, so there is no ladder for
// the daemon's bound to stay above and nothing of the worker's to finish first. Both the
// backstop's default and its floor are reckoned from the role's own default bound, exactly as
// though the deployment had set no bound at all — otherwise a deployment that asked the worker
// to stop acting would have asked the daemon to end turns before a legitimate call finishes.
func TestAZeroedStallCallBoundIsTheWorkersWatchOffAndNotABoundOfZero(t *testing.T) {
	env := envMap(map[string]string{"LEGION_STALL_CALL_BOUND_MS": "0"})
	cfg, err := Load(backstopFile(t, ""), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for role, want := range map[claim.Role]struct{ backstop, ladder time.Duration }{
		claim.RoleImplementer: {8 * time.Hour, 309 * time.Minute},
		claim.RoleReviewer:    {8 * time.Hour, 309 * time.Minute},
		claim.RoleTester:      {129 * time.Minute, 129 * time.Minute},
		claim.RoleController:  {129 * time.Minute, 129 * time.Minute},
	} {
		if got := cfg.StallBackstopFor(role); got != want.backstop {
			t.Errorf("StallBackstopFor(%s) = %s with the worker's watch off, want the role's own %s", role, got, want.backstop)
		}
		if got := cfg.StallLadderFor(role); got != want.ladder {
			t.Errorf("StallLadderFor(%s) = %s with the worker's watch off, want the role's own %s", role, got, want.ladder)
		}
	}

	// The floor is the role's own too, so a file that would have been refused with the watch on
	// is refused with it off.
	_, err = Load(backstopFile(t, "worker_stall_backstop_hours: {implementer: 4}\n"), env)
	if err == nil {
		t.Fatal("Load accepted a backstop below the role's floor with the worker's watch off")
	}
}

// The floor is the ladder the worker will actually run, so it reads the deployment's own
// LEGION_STALL_* numbers where it sets them: one LEGION_STALL_CALL_BOUND_MS is every role's, as
// the daemon copies one name from its own environment to every session, so a bound that clears
// the default ladder can still be below the deployment's own.
func TestTheStallBackstopFloorReadsTheEnvironmentsBound(t *testing.T) {
	env := envMap(map[string]string{
		"LEGION_STALL_CALL_BOUND_MS":  "21600000",
		"LEGION_STALL_CALL_GRACE_MS":  "600000",
		"LEGION_STALL_STEP_MS":        "180000",
		"LEGION_STALL_NOT_A_LIMIT_MS": "1",
	})
	_, err := Load(backstopFile(t, "worker_stall_backstop_hours: {tester: 5}\n"), env)
	if err == nil {
		t.Fatal("Load accepted a backstop below the configured ladder")
	}

	// The same numbers move the default every role the file leaves out runs on, the
	// implementer's included: the variable replaces the role's own default for every role alike,
	// and the default is twice it.
	cfg, err := Load(backstopFile(t, ""), env)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer, claim.RoleController} {
		if got, want := cfg.StallBackstopFor(role), 12*time.Hour; got != want {
			t.Errorf("StallBackstopFor(%s) = %s, want twice the environment's own bound, %s", role, got, want)
		}
		if got, want := cfg.StallLadderFor(role), 7*time.Hour+16*time.Minute; got != want {
			t.Errorf("StallLadderFor(%s) = %s, want the environment's own ladder %s", role, got, want)
		}
	}

	// A value the worker's own plugin would refuse — not a whole number of milliseconds, or
	// below zero — is the default there and here, since the default is what that worker runs on.
	bad := envMap(map[string]string{"LEGION_STALL_CALL_BOUND_MS": "soon", "LEGION_STALL_STEP_MS": "-1"})
	cfg, err = Load(backstopFile(t, ""), bad)
	if err != nil {
		t.Fatalf("Load with unreadable numbers: %v", err)
	}
	if got, want := cfg.StallBackstopFor(claim.RoleTester), 129*time.Minute; got != want {
		t.Errorf("StallBackstopFor(tester) = %s, want the plugin's complete default ladder %s", got, want)
	}
}

// Each number of the refusal that is made from the operator's own, the bound the file names and
// the three LEGION_STALL_*_MS, is printed only where its text holds no token's run (tokenShaped),
// which a number of many digits or a decimal of many places can hold (36000000000 milliseconds is
// 10000h0m0s): otherwise the bound is named by its key alone, each LEGION_STALL_*_MS by its
// variable, and the ladder they add up to as their sum (keyWithDuration, durationShown).
func TestTheStallBackstopRefusalNamesANumberOfATokensRunByItsKeyOrVariable(t *testing.T) {
	for _, tc := range []struct {
		name, body, hidden, key string
		env                     map[string]string
	}{
		{name: "a bound of many places", body: "worker_stall_backstop_hours: {implementer: 1.0123456789}\n",
			hidden: "1h0m44.", key: "worker_stall_backstop_hours.implementer"},
		{name: "a grace of many digits", body: "worker_stall_backstop_hours: {implementer: 6}\n", env: map[string]string{"LEGION_STALL_CALL_GRACE_MS": "36000000000"},
			hidden: "10000h", key: "LEGION_STALL_CALL_GRACE_MS"},
		{name: "a call bound of many digits", body: "worker_stall_backstop_hours: {tester: 5}\n", env: map[string]string{"LEGION_STALL_CALL_BOUND_MS": "36000000000"},
			hidden: "10000h", key: "LEGION_STALL_CALL_BOUND_MS"},
		{name: "a step of many digits", body: "worker_stall_backstop_hours: {tester: 5}\n", env: map[string]string{"LEGION_STALL_STEP_MS": "36000000000"},
			hidden: "10000h", key: "LEGION_STALL_STEP_MS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(backstopFile(t, tc.body), envMap(tc.env))
			if err == nil {
				t.Fatal("Load accepted a backstop below the ladder")
			}
			if shown := err.Error(); !strings.Contains(shown, tc.key) || strings.Contains(shown, tc.hidden) || strings.Contains(shown, "36000000000") || strings.Contains(shown, "1.0123456789") {
				t.Fatalf("Load = %q, want %s named without the token-shaped number", shown, tc.key)
			}
		})
	}
}

// One LEGION_STALL_*_MS is read from the set of strings the plugin's own reader takes it from
// and no other (`packages/pi-shared/src/stall-limits.ts`, integerSetting): the daemon's floor
// must be computed from the bound the worker is actually running on, and a reader of another
// grammar reads another bound. Every expectation below is what `Number.isInteger(Number(raw))
// && Number(raw) >= 0` answers for that string.
func TestStallMillisecondsReadsThePluginsOwnSetOfStrings(t *testing.T) {
	const none = -1
	for _, tc := range []struct {
		raw  string
		want time.Duration // none where the plugin's default stands
	}{
		{"5", 5 * time.Millisecond},
		{"0", 0},
		{"007", 7 * time.Millisecond},
		{"1800000", 30 * time.Minute},
		// The three strings the two grammars divide on: strconv.Atoi refuses each, and the
		// plugin takes each.
		{" 5 ", 5 * time.Millisecond},
		{"0x10", 16 * time.Millisecond},
		{"1.44e7", 4 * time.Hour},
		// The rest of what Number reads.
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
		// What Number answers NaN for, or no whole number of 0 or more: each is the plugin's
		// default, and so this reader's.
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
		// The one string the two read differently, and the reason: the daemon cannot hold a
		// number of milliseconds a time.Duration has no room for.
		{"1e21", none},
		// The same line drawn through a based literal, which is read as a 64-bit integer
		// before it is a number at all: the largest a Duration holds (maxStallMilliseconds,
		// 0x8637bd05af6) is taken, the next one up and the largest literal ParseUint reads
		// at all leave the plugin's default standing.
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

// What the key refuses before anything else is read.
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

// The reader takes a LEGION_STALL_CALL_BOUND_MS of up to maxStallMilliseconds, which it
// documents as the largest number of milliseconds a time.Duration holds, so every value it
// takes must carry through the two sums this package computes from it. Before 68c0726e it did
// not: the ladder adds the grace and two step gaps to a bound already at the Duration's own
// ceiling, and StallBackstopFor doubles that bound, so both wrapped.
//
// The wrap inverts the two things this key exists for. A negative ladder is a floor every named
// bound clears, so the refusal that stops a daemon ending a turn its worker's plugin is still
// recovering accepts any bound at all; and a negative default is a bound every claim's recorded
// last step is already past, so the sweep would end the turn of every claim in one, at once,
// for ever. Measured at 9714c8241407: with the bound at the reader's own maximum the ladder is
// -2562047h38m16.855551616s and the default backstop is -1.551616ms, and
// `worker_stall_backstop_hours: {implementer: 0.5}` loads with `Config OK` (INFRA-1274, the
// tester's round at 9714c8241407).
//
// Whatever the remedy — a saturating sum, or a reader bound that leaves the ladder room — the
// property is the same: a bound the reader takes never yields a ladder or a default below the
// ones the shipped numbers give.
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
				if ladder < 129*time.Minute {
					t.Errorf("StallLadderFor(%s) = %s, want at least the shipped ladder, 2h9m", role, ladder)
				}
				backstop := cfg.StallBackstopFor(role)
				if backstop < ladder {
					t.Errorf("StallBackstopFor(%s) = %s, want at least that role's own ladder, %s",
						role, backstop, ladder)
				}
			}
			// And the floor still refuses what it exists to refuse.
			if _, err := Load(backstopFile(t, "worker_stall_backstop_hours: {implementer: 0.5}\n"), env); err == nil {
				t.Error("a half-hour backstop bound loaded, want the floor's refusal")
			}
		})
	}
}

func TestR1StallBackstopFloor(t *testing.T) {
	for _, row := range []struct {
		name   string
		role   claim.Role
		hours  string
		env    map[string]string
		want   time.Duration
		accept bool
	}{
		{name: "short role old default refused", role: claim.RoleTester, hours: "2", accept: false},
		{name: "short role at floor", role: claim.RoleTester, hours: "2.15", want: 129 * time.Minute, accept: true},
		{name: "long role old floor refused", role: claim.RoleImplementer, hours: "4.15", accept: false},
		{name: "long role at floor", role: claim.RoleImplementer, hours: "5.15", want: 309 * time.Minute, accept: true},
		{name: "custom role old floor refused", role: "checker", hours: "2", accept: false},
		{name: "custom role at floor", role: "checker", hours: "2.15", want: 129 * time.Minute, accept: true},
		{name: "declared deadline still wins", role: claim.RoleTester, hours: "2.15", env: map[string]string{"LEGION_STALL_CALL_BOUND_MS": "1800000"}, want: 129 * time.Minute, accept: true},
		{name: "zero call bound preserves long role", role: claim.RoleReviewer, hours: "5.15", env: map[string]string{"LEGION_STALL_CALL_BOUND_MS": "0"}, want: 309 * time.Minute, accept: true},
		{name: "disabled daemon backstop", role: "checker", hours: "0", want: 0, accept: true},
		{name: "configured role below extended floor", role: "checker", hours: "6.5", env: map[string]string{"LEGION_STALL_CALL_BOUND_MS": "21600000", "LEGION_STALL_CALL_GRACE_MS": "600000", "LEGION_STALL_STEP_MS": "180000"}, accept: false},
		{name: "configured role above floor", role: "checker", hours: "7.5", env: map[string]string{"LEGION_STALL_CALL_BOUND_MS": "21600000", "LEGION_STALL_CALL_GRACE_MS": "600000", "LEGION_STALL_STEP_MS": "180000"}, want: 450 * time.Minute, accept: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := "roles: {checker: {type: testing, prompt_file: checker.md, model: checker-model}}\nworker_stall_backstop_hours: {" + string(row.role) + ": " + row.hours + "}\n"
			cfg, err := Load(backstopFile(t, body), envMap(row.env))
			if !row.accept {
				if err == nil {
					t.Fatal("Load accepted a bound below the role's complete ladder")
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := cfg.StallBackstopFor(row.role); got != row.want {
				t.Errorf("StallBackstopFor(%s) = %s, want %s", row.role, got, row.want)
			}
		})
	}
}

func TestR1StallLadderHourSaturates(t *testing.T) {
	for _, row := range []struct {
		name  string
		bound time.Duration
		grace time.Duration
		step  time.Duration
		want  time.Duration
	}{
		{"hour alone reaches the ceiling", time.Duration(math.MaxInt64) - 30*time.Minute, 0, 0, time.Duration(math.MaxInt64)},
		{"hour and grace reach the ceiling", time.Duration(math.MaxInt64) - 65*time.Minute, 10 * time.Minute, 0, time.Duration(math.MaxInt64)},
		{"hour and recovery gaps reach the ceiling", time.Duration(math.MaxInt64) - 65*time.Minute, 0, 3 * time.Minute, time.Duration(math.MaxInt64)},
		{"large finite ladder", time.Duration(math.MaxInt64) - 2*time.Hour, 5 * time.Minute, 2 * time.Minute, time.Duration(math.MaxInt64) - 51*time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			cfg := Config{StallLimits: StallLimits{CallBound: &row.bound, CallGrace: row.grace, Step: row.step}}
			if got := cfg.StallLadderFor(claim.RoleTester); got != row.want {
				t.Errorf("StallLadderFor(tester) = %s, want %s", got, row.want)
			}
			if got := cfg.StallBackstopFor(claim.RoleTester); got < row.want {
				t.Errorf("StallBackstopFor(tester) = %s, below its ladder %s", got, row.want)
			}
		})
	}
}
