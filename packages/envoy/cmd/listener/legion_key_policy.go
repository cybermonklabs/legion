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

const legionRegistryRefusal = "only a Legion daemon's own broker token may write the Legion agent registry"
