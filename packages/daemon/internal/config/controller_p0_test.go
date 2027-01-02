package config

import (
	"slices"
	"strings"
	"testing"
)

func TestControllerP0IsOffUnlessTheFileTurnsItOn(t *testing.T) {
	broker := strings.Replace(actorsBase, dispatchTokenLine, brokerOn, 1)
	for name, tc := range map[string]struct {
		body    string
		on      bool
		warning bool
	}{
		"left out":                      {body: broker},
		"false":                         {body: broker + "controller_p0: false\n"},
		"true under the broker":         {body: broker + "controller_p0: true\n", on: true},
		"true beside the shared token":  {body: minimalFile + "controller_p0: true\n", on: true, warning: true},
		"false beside the shared token": {body: minimalFile + "controller_p0: false\n"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if cfg.ControllerP0 != tc.on {
				t.Fatalf("ControllerP0 = %t, want %t", cfg.ControllerP0, tc.on)
			}
			if warned := slices.Contains(cfg.Warnings, controllerP0WithoutBroker); warned != tc.warning {
				t.Fatalf("warnings %q hold the controller_p0 warning = %t, want %t", cfg.Warnings, warned, tc.warning)
			}
		})
	}

	const refusal = "controller_p0 must be true or false"
	_, err := LoadForValidation(writeConfigFile(t, broker+"controller_p0: yes please\n"), noEnv)
	if err == nil || err.Error() != refusal {
		t.Fatalf("LoadForValidation error = %v, want %q", err, refusal)
	}
}
