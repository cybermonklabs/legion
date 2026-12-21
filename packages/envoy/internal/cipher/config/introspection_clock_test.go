// packages/envoy/internal/cipher/config/introspection_clock_test.go
// BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE, the local stack's clock for an introspection
// answer's valid_for: read as the path it names. Its refusal in a cluster is a row of
// TestTheProxyTestSettingsAreRefusedInACluster (proxy_chain_test.go).
package config

import "testing"

// TestTheIntrospectionClockFileIsRead: the setting is read as the path it names, trimmed, by a
// broker outside a cluster.
func TestTheIntrospectionClockFileIsRead(t *testing.T) {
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
}
