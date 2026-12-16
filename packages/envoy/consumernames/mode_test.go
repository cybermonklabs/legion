package consumernames

import (
	"strings"
	"testing"
)

func TestTheModeDefaultsToFixed(t *testing.T) {
	t.Setenv(ModeEnvVar, "")
	mode, err := ModeFromEnv()
	if err != nil || mode != ModeFixed {
		t.Fatalf("ModeFromEnv with %s unset = %q, %v; want %q", ModeEnvVar, mode, err, ModeFixed)
	}
}

func TestEachModeValueParses(t *testing.T) {
	for value, want := range map[string]Mode{"fixed": ModeFixed, "fresh": ModeFresh} {
		t.Setenv(ModeEnvVar, value)
		if mode, err := ModeFromEnv(); err != nil || mode != want {
			t.Errorf("%s=%s: %q, %v; want %q", ModeEnvVar, value, mode, err, want)
		}
	}
}

func TestAnUnknownModeRefusesNamingTheVariableAndTheValue(t *testing.T) {
	for _, value := range []string{"Fresh", "fresh ", "on", "fixed,fresh"} {
		t.Setenv(ModeEnvVar, value)
		mode, err := ModeFromEnv()
		if err == nil || !strings.Contains(err.Error(), ModeEnvVar) || !strings.Contains(err.Error(), `"`+value+`"`) {
			t.Errorf("%s=%q: %q, %v; want a refusal naming the variable and the value", ModeEnvVar, value, mode, err)
		}
	}
}

// The setting check takes exactly the values a process takes at its start, refuses any other
// naming the setting and quoting the value, and refuses a value holding a seed first, naming the
// setting and never the value.
func TestTheSettingCheckTakesWhatAProcessTakesAndNeverEchoesASeed(t *testing.T) {
	t.Parallel()
	noSeed := func(string) bool { return false }
	for _, value := range []string{"", "fixed", "fresh"} {
		if err := CheckSetting("listener.consumerNames", value, noSeed); err != nil {
			t.Errorf("CheckSetting(%q) = %v, want it taken", value, err)
		}
	}
	for _, value := range []string{"Fresh", "fresh ", "on", "fixed,fresh"} {
		err := CheckSetting("listener.consumerNames", value, noSeed)
		want := `listener.consumerNames "` + value + `" must be "fixed" or "fresh" (ENVOY_CONSUMER_NAMES); leave it unset for fixed`
		if err == nil || err.Error() != want {
			t.Errorf("CheckSetting(%q) = %v, want %q", value, err, want)
		}
	}
	secret := "fresh-SUAEXAMPLE"
	err := CheckSetting("listener.consumerNames", secret, func(v string) bool { return v == secret })
	if err == nil || err.Error() != "listener.consumerNames holds an nkey seed (not echoed)" || strings.Contains(err.Error(), secret) {
		t.Errorf("a seed's refusal = %v, want the setting named and the value left out", err)
	}
}
