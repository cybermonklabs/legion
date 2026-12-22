package config

import (
	"slices"
	"testing"
)

// `controller_p0` is obsolete: under dispatch_token_broker the daemon publishes the registered
// controller's session at every start, whatever the key says. A file that still sets it, true or
// false, under the broker or beside the shared token, loads with the one warning that names it
// obsolete; a file that leaves it out loads with no such warning; and a value that is no boolean is
// still refused naming the key, as every boolean key's is.
func TestControllerP0IsObsoleteAndWarnsWhereAFileSetsIt(t *testing.T) {
	broker := kubernetesWith(dispatchTokenLine, brokerOn) + exchangeAudienceBlock
	for name, tc := range map[string]struct {
		body    string
		warning bool
	}{
		"left out under the broker":     {body: broker},
		"left out beside the shared":    {body: minimalFile},
		"true under the broker":         {body: broker + "controller_p0: true\n", warning: true},
		"false under the broker":        {body: broker + "controller_p0: false\n", warning: true},
		"true beside the shared token":  {body: minimalFile + "controller_p0: true\n", warning: true},
		"false beside the shared token": {body: minimalFile + "controller_p0: false\n", warning: true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, tc.body), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if warned := slices.Contains(cfg.Warnings, controllerP0Obsolete); warned != tc.warning {
				t.Fatalf("warnings %q hold the obsolete controller_p0 warning = %t, want %t", cfg.Warnings, warned, tc.warning)
			}
		})
	}

	const refusal = "controller_p0 must be true or false"
	_, err := LoadForValidation(writeConfigFile(t, broker+"controller_p0: yes please\n"), noEnv)
	if err == nil || err.Error() != refusal {
		t.Fatalf("LoadForValidation error = %v, want %q", err, refusal)
	}
}
