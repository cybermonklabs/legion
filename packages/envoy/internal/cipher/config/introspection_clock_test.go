// packages/envoy/internal/cipher/config/introspection_clock_test.go
// BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE, the local stack's clock for an introspection
// answer's valid_for: read as the path it names, and refused in a cluster as the proxy chain's
// clock file is (proxy_chain_test.go).
package config

import (
	"strings"
	"testing"
)

// TestTheIntrospectionClockFileIsReadAndRefusedInACluster: the setting is read as the path it
// names, trimmed. A broker that KUBERNETES_SERVICE_HOST says runs in a cluster refuses to start
// with it, naming it and that variable, as it refuses BROKER_PROXY_TEST_CLOCK_OFFSET_FILE
// (TestTheProxyTestSettingsAreRefusedInACluster), and starts there without it.
func TestTheIntrospectionClockFileIsReadAndRefusedInACluster(t *testing.T) {
	const setting = "BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE"
	e := poolEnv()
	e[setting] = " /tmp/stack/introspection-clock-offset "
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load with %s outside a cluster: %v", setting, err)
	}
	if cfg.IntrospectionTestClockOffsetFile != "/tmp/stack/introspection-clock-offset" {
		t.Errorf("IntrospectionTestClockOffsetFile = %q; want the path", cfg.IntrospectionTestClockOffsetFile)
	}
	e["KUBERNETES_SERVICE_HOST"] = "34.118.224.1"
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), setting) || !strings.Contains(err.Error(), "KUBERNETES_SERVICE_HOST") {
		t.Errorf("Load with %s in a cluster = %v; want a refusal naming it and KUBERNETES_SERVICE_HOST", setting, err)
	}
	delete(e, setting)
	if _, err := Load(env(e)); err != nil {
		t.Errorf("Load in a cluster without %s: %v", setting, err)
	}
}
