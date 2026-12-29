package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const stallBackstopKey = "worker_stall_backstop_hours"

type StallLimits struct {
	CallBound *time.Duration
	CallGrace time.Duration
	Step      time.Duration
}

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

func (c Config) StallLadderFor(role claim.Role) time.Duration {
	return saturatingSum(max(c.StallLimits.CallBoundFor(role), StallDeclaredDeadlineCap), c.StallLimits.CallGrace, c.StallLimits.Step, c.StallLimits.Step)
}

func (c Config) StallBackstopFor(role claim.Role) time.Duration {
	if bound, named := c.WorkerStallBackstops[role]; named {
		return bound
	}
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
			return nil, fmt.Errorf("%s: it must be a Legion role (%s)", unknownKeyAt(roleNode, key), runtime.JoinRoles(RoleConfigRoles))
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
	for _, role := range RoleConfigRoles {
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
