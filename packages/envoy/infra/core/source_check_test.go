package core_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/infra/core"
)

func TestListenerConfigRendersItsSourceCheckOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		config := core.ListenerConfig{MachineID: "source-check", Port: 9020, SourceCheck: enabled}
		env, err := config.Env([]string{"nats://127.0.0.1:4222"})
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(env, "ENVOY_LISTENER_SOURCE_CHECK=true"); got != enabled {
			t.Errorf("enabled %t: environment %v", enabled, env)
		}
	}
}
