package core_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/config"
)

func TestListenerConfigRendersItsSourceCheckOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		listener := core.ListenerConfig{MachineID: "source-check", Port: 9020, SourceCheck: enabled}
		env, err := listener.Env([]string{"nats://127.0.0.1:4222"})
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(env, config.SourceCheckEnvVar+"=true"); got != enabled {
			t.Errorf("enabled %t: environment %v", enabled, env)
		}
	}
}
