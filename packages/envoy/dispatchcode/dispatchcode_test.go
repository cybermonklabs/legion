package dispatchcode

import "testing"

func TestKnownNamesTheCodesDispatchAnswers(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]bool{
		"PROJECT_NOT_FOUND":       true,
		"BROKER_TOKEN_NOT_ACTIVE": true,
		"NO_ROUTE":                true,
		"API_V1_ENDED":            true,
		"FORBIDDEN":               false,
		"PROBE_DUMMY_ACCESS_2847": false,
		"project_not_found":       false,
		"":                        false,
	} {
		if got := Known(code); got != want {
			t.Errorf("Known(%q) = %t, want %t", code, got, want)
		}
	}
}
