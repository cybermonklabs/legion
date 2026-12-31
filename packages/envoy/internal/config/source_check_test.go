package config

import (
	"strings"
	"testing"
)

func TestLoadReadsTheListenerSourceCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value   string
		want    bool
		refused bool
	}{
		{value: ""}, {value: "false"}, {value: "true", want: true},
		{value: "TRUE", refused: true}, {value: "1", refused: true}, {value: "true ", refused: true},
	} {
		t.Run(row.value, func(t *testing.T) {
			t.Parallel()
			values := map[string]string{"ENVOY_MACHINE_ID": "source-check", "NATS_URLS": "nats://127.0.0.1:4222", "ENVOY_LISTENER_SOURCE_CHECK": row.value}
			service, err := LoadFrom(9020, func(key string) (string, bool) { value, ok := values[key]; return value, ok })
			if row.refused {
				if err == nil || !strings.Contains(err.Error(), "ENVOY_LISTENER_SOURCE_CHECK") {
					t.Fatalf("setting %q: got %v, want an error naming the setting", row.value, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if service.SourceCheck != row.want {
				t.Fatalf("setting %q: SourceCheck = %v, want %t", row.value, service.SourceCheck, row.want)
			}
		})
	}
}

func TestLoadLeavesTheListenerSourceCheckOffWhenUnset(t *testing.T) {
	t.Parallel()
	values := map[string]string{"ENVOY_MACHINE_ID": "source-check", "NATS_URLS": "nats://127.0.0.1:4222"}
	service, err := LoadFrom(9020, func(key string) (string, bool) { value, ok := values[key]; return value, ok })
	if err != nil {
		t.Fatal(err)
	}
	if service.SourceCheck {
		t.Fatal("the unset listener source check is enabled")
	}
}
