package config

import "testing"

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
