package main

import (
	"strings"
	"testing"
)

func TestCIVerifySettingIsOnOrOffAndRefusesAnythingElse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value string
		on    bool
	}{
		{value: "", on: false},
		{value: "off", on: false},
		{value: "on", on: true},
	} {
		on, err := ciVerifySetting(row.value)
		if err != nil || on != row.on {
			t.Errorf("ciVerifySetting(%q) = %v, %v; want %v", row.value, on, err, row.on)
		}
	}
	for _, value := range []string{"1", "true", "ON", "yes"} {
		if on, err := ciVerifySetting(value); err == nil || on || !strings.Contains(err.Error(), ciVerifyEnv) {
			t.Errorf("ciVerifySetting(%q) = %v, %v; want a refusal naming %s", value, on, err, ciVerifyEnv)
		}
	}
}
