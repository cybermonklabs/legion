package main

import "fmt"

type legionKeyPolicy string

const (
	legionKeyObserve legionKeyPolicy = "observe"
	legionKeyEnforce legionKeyPolicy = "enforce"
)

const legionKeyPolicyEnv = "ENVOY_LEGION_KEY_POLICY"

func legionKeyPolicyFrom(getenv func(string) string) (legionKeyPolicy, error) {
	switch value := getenv(legionKeyPolicyEnv); value {
	case "", string(legionKeyObserve):
		return legionKeyObserve, nil
	case string(legionKeyEnforce):
		return legionKeyEnforce, nil
	default:
		return "", fmt.Errorf("%s is %q; set observe or enforce, or leave it empty for observe", legionKeyPolicyEnv, value)
	}
}

// legionKeyRefusal must stay a plain APIError: a CapabilityRefusal or a PublishDeniedPrefix text
// would make the daemon's outbox finish the row instead of retrying it under the same key.
const legionKeyRefusal = "dedupe_key begins legion-, which only the Legion daemon's own broker token may publish under"

type legionKeyDecision struct {
	policy  legionKeyPolicy
	verdict string
}

func decideLegionKey(policy legionKeyPolicy, daemon bool) legionKeyDecision {
	decision := legionKeyDecision{policy: legionKeyObserve, verdict: "refuse"}
	if policy == legionKeyEnforce {
		decision.policy = legionKeyEnforce
	}
	if daemon {
		decision.verdict = "allow"
	}
	return decision
}

func (d legionKeyDecision) refuses() bool {
	return d.policy == legionKeyEnforce && d.verdict == "refuse"
}
