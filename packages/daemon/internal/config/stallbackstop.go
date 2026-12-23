package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const stallBackstopKey = "worker_stall_backstop_hours"

// StallLimits are the three numbers of the worker's own stall watch as this daemon's environment
// sets them, which it passes on to every session it starts (internal/daemon's
// stallLimitVariables): the grace over a call's own declared deadline, the bound for a call no
// deadline judges, and the gap between the recovery ladder's steps. Each is read from the same
// set of strings the plugin reads it from (`packages/pi-shared/src/stall-limits.ts`,
// integerSetting; stallMilliseconds): a whole number of milliseconds of 0 or more, and the
// plugin's own default for a variable the deployment leaves out or writes badly, which is the
// default the plugin would then run on.
//
// The daemon holds them for one purpose: its backstop bound must stay above the whole ladder a
// working plugin runs, and the file is refused for a bound below it (checkStallBackstops). They
// are no legion.yaml key, so no settings block carries them (api's settingsExcluded).
type StallLimits struct {
	CallBound *time.Duration
	CallGrace time.Duration
	Step      time.Duration
}

// CallBoundFor is the bound the daemon reckons role's backstop from: the deployment's one value
// for every role where it set one, and the role's own default (StallCallBoundFor) where it set
// none — or where it set 0.
//
// 0 is not a bound of zero. It is the worker's call watch switched off for that worker: no call
// is judged overdue by the bound, so nothing is told and no step of the recovery ladder runs
// (`packages/pi-shared/src/stall-limits.ts`, the header over StallLimits). Reckoning the
// daemon's own numbers from that zero would make an implementer's backstop nine minutes, and
// nine minutes is a bound on healthy work: the Design sentence the backstop's floor comes from —
// its bound is set above the worker's whole ladder, so a working plugin always finishes first —
// is read for its purpose and not its arithmetic, and with the watch off there is no step of the
// plugin's for the daemon to finish after. All a nine-minute backstop could reach is a healthy
// worker in a legitimate long call. A deployment that switches the worker's watch off has asked
// the worker to stop acting; it has not asked the daemon to start ending healthy turns. So both
// the backstop's default and its floor read the role's own default bound here, exactly as though
// the deployment had set no bound at all.
func (l StallLimits) CallBoundFor(role claim.Role) time.Duration {
	if l.CallBound != nil && *l.CallBound > 0 {
		return *l.CallBound
	}
	return StallCallBoundFor(role)
}

func resolveStallLimits(env func(string) string) StallLimits {
	limits := StallLimits{CallGrace: StallCallGrace, Step: StallStep}
	if bound, ok := stallMilliseconds(env("LEGION_STALL_CALL_BOUND_MS")); ok {
		limits.CallBound = &bound
	}
	if grace, ok := stallMilliseconds(env("LEGION_STALL_CALL_GRACE_MS")); ok {
		limits.CallGrace = grace
	}
	if step, ok := stallMilliseconds(env("LEGION_STALL_STEP_MS")); ok {
		limits.Step = step
	}
	return limits
}

const maxStallMilliseconds = math.MaxInt64 / int64(time.Millisecond)

func stallMilliseconds(value string) (time.Duration, bool) {
	ms, ok := jsNumber(value)
	if !ok || ms != math.Trunc(ms) || ms < 0 || ms > float64(maxStallMilliseconds) {
		return 0, false
	}
	return time.Duration(ms) * time.Millisecond, true
}

func jsNumber(raw string) (float64, bool) {
	s := strings.TrimFunc(raw, jsSpace)
	if s == "" {
		return 0, false
	}
	if len(s) > 2 && s[0] == '0' {
		if base := jsBase(s[1]); base != 0 {
			digits, err := strconv.ParseUint(s[2:], base, 64)
			if err != nil || digits > uint64(maxStallMilliseconds) {
				return 0, false
			}
			return float64(digits), true
		}
	}
	if !jsDecimal(s) {
		return 0, false
	}
	value, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return value, true
}

func jsBase(prefix byte) int {
	switch prefix {
	case 'x', 'X':
		return 16
	case 'o', 'O':
		return 8
	case 'b', 'B':
		return 2
	}
	return 0
}

func jsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', '\u2028', '\u2029', '\ufeff':
		return true
	}
	return unicode.Is(unicode.Zs, r)
}

func jsDecimal(s string) bool {
	if s[0] == '+' || s[0] == '-' {
		s = s[1:]
	}
	if s == "Infinity" {
		return true
	}
	mantissa, exponent, exponentiated := strings.Cut(s, "e")
	if !exponentiated {
		mantissa, exponent, exponentiated = strings.Cut(s, "E")
	}
	if exponentiated {
		if exponent != "" && (exponent[0] == '+' || exponent[0] == '-') {
			exponent = exponent[1:]
		}
		if !jsDigits(exponent) {
			return false
		}
	}
	whole, fraction, dotted := strings.Cut(mantissa, ".")
	if whole == "" && fraction == "" {
		return false
	}
	if whole != "" && !jsDigits(whole) {
		return false
	}
	if dotted && fraction != "" && !jsDigits(fraction) {
		return false
	}
	return true
}

func jsDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// StallLadderFor is the whole of what a working plugin can legitimately take for role before
// anything is left for the daemon to do, and so the floor of the daemon's own backstop bound
// (checkStallBackstops): the longest a call of that worker can run unjudged, the grace over it,
// and the two gaps between the ladder's three recovery steps.
//
// The longest a call can run is the larger of two numbers, because a worker judges a call by
// whichever of them applies to it: the bound it holds a call no deadline judges to
// (StallLimits.CallBoundFor), and the hour the host clamps a declared deadline to
// (stalldefaults.go's StallDeclaredDeadlineCap). A deployment that shortens the bound to half an
// hour has not shortened the deadline a `pty` call may declare, so a floor reckoned from the
// bound alone would let the daemon end a working call an hour into its declared `timeout 3600`.
//
// The sum saturates (saturatingSum): the bound can be the largest number of milliseconds a
// Duration holds (maxStallMilliseconds), which leaves nothing of the Duration for the grace and
// the two gaps on top of it.
func (c Config) StallLadderFor(role claim.Role) time.Duration {
	return saturatingSum(max(c.StallLimits.CallBoundFor(role), StallDeclaredDeadlineCap), c.StallLimits.CallGrace, c.StallLimits.Step, c.StallLimits.Step)
}

// StallBackstopFor is how long after a claim's recorded last step the daemon ends role's turn
// itself: the bound `worker_stall_backstop_hours` names for that role, and twice the role's own
// bound (StallLimits.CallBoundFor) where the file names none, which is what the approved spec's
// Design says — the daemon's backstop bound is twice the role's, so the worker acts first
// wherever it can act at all. That is eight hours for an implementer and a reviewer and two for
// every other role and the controller, on the shipped numbers.
//
// It is never below the floor every named bound must clear (StallLadderFor), which twice the
// role's bound falls under wherever that bound is below about 35 minutes on the shipped grace
// and gaps — the ladder starts from the hour a declared deadline may run — or where a deployment
// has stretched the grace or the step gaps: a default below that floor would have the daemon do
// the very thing the file is refused for. 0 is the backstop off for that role, which only the
// file can ask for: no sweep acts on a role whose bound is 0.
//
// The doubling saturates (saturatingSum), as the ladder's own sum does: twice a bound at the
// top of what the reader takes is past what a Duration holds, and a default wrapped negative is
// one every claim's recorded last step is already past, so the sweep would end the turn of
// every claim at once.
func (c Config) StallBackstopFor(role claim.Role) time.Duration {
	if bound, named := c.WorkerStallBackstops[role]; named {
		return bound
	}
	return c.UnnamedStallBackstopFor(role)
}

// UnnamedStallBackstopFor is the backstop of role where `worker_stall_backstop_hours` names no
// bound for it: twice the role's own bound, and never below its ladder (StallBackstopFor). A role
// the plan of a claim's issue defines runs under it whatever the file names for a deployment role
// of that name, since such a role takes none of the settings the deployment keys by its name
// (internal/daemon's stallBackstopOf).
func (c Config) UnnamedStallBackstopFor(role claim.Role) time.Duration {
	called := c.StallLimits.CallBoundFor(role)
	return max(saturatingSum(called, called), c.StallLadderFor(role))
}

func saturatingSum(parts ...time.Duration) time.Duration {
	sum := time.Duration(0)
	for _, part := range parts {
		if part > math.MaxInt64-sum {
			return math.MaxInt64
		}
		sum += part
	}
	return sum
}

func readStallBackstops(value *yaml.Node, key string) (map[claim.Role]time.Duration, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of a role to the hours the daemon's backstop waits, e.g. {implementer: 6, tester: 0}", key)
	}
	bounds := map[claim.Role]time.Duration{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		roleNode, hoursNode := value.Content[i], value.Content[i+1]
		role := claim.Role(roleNode.Value)
		if !nameShape(roleNode.Value) {
			return nil, fmt.Errorf("%s: it must be a Legion role (%s) or a role of the deployment", unknownKeyAt(roleNode, key), runtime.JoinRoles(RoleConfigRoles))
		}
		if _, seen := bounds[role]; seen {
			return nil, fmt.Errorf("%s names %s twice", key, role)
		}
		field := key + "." + string(role)
		var hours float64
		if hoursNode.Kind != yaml.ScalarNode || (hoursNode.Tag != "!!int" && hoursNode.Tag != "!!float") || hoursNode.Decode(&hours) != nil {
			return nil, fmt.Errorf("%s must be a number of hours, or 0 to switch the backstop off for that role", field)
		}
		if hours < 0 {
			return nil, fmt.Errorf("%s must be 0 (the backstop off for that role) or a positive number of hours", field)
		}
		if hours > maxTimerSeconds/3600 {
			return nil, fmt.Errorf("%s must be at most %d", field, maxTimerSeconds/3600)
		}
		bound := time.Duration(math.Round(hours * float64(time.Hour)))
		if hours > 0 && bound <= 0 {
			return nil, fmt.Errorf("%s must be 0 (the backstop off for that role) or a positive number of hours", field)
		}
		bounds[role] = bound
	}
	return bounds, nil
}

func checkStallBackstops(cfg Config) error {
	for _, role := range cfg.OverlayRoles() {
		bound, named := cfg.WorkerStallBackstops[role]
		if !named || bound == 0 {
			continue
		}
		ladder := cfg.StallLadderFor(role)
		if bound >= ladder {
			continue
		}
		called := cfg.StallLimits.CallBoundFor(role)
		calledShown := durationShown(called, "LEGION_STALL_CALL_BOUND_MS")
		from := fmt.Sprintf("the %s bound a call no deadline judges runs on", calledShown)
		if StallDeclaredDeadlineCap > called {
			from = fmt.Sprintf("the hour the host clamps a call's own declared deadline to, longer here than the %s bound a call no deadline judges runs on", calledShown)
		}
		return fmt.Errorf("%s is below the whole stall ladder the %s's own plugin runs (%s + %s + 2 × %s = %s, where the first number is %s): the daemon's backstop would end a turn the plugin it backs up is still recovering; set 0 to switch the backstop off for that role",
			keyWithDuration(stallBackstopKey+"."+string(role), bound), role,
			durationShown(max(called, StallDeclaredDeadlineCap), "LEGION_STALL_CALL_BOUND_MS"),
			durationShown(cfg.StallLimits.CallGrace, "LEGION_STALL_CALL_GRACE_MS"),
			durationShown(cfg.StallLimits.Step, "LEGION_STALL_STEP_MS"),
			durationShown(ladder, "their sum"), from)
	}
	return nil
}
