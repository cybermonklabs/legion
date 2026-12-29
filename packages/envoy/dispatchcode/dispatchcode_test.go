package dispatchcode

import "testing"

func TestKnownAcceptsCredentialProbeCodes(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"BROKER_TOKEN_NOT_ACTIVE",
		"ORIGIN_REFUSED",
		"PROJECT_NOT_FOUND",
		"UNAUTHORIZED",
	} {
		t.Run(name, func(t *testing.T) {
			if !Known(name) {
				t.Errorf("Known(%q) = false, want true", name)
			}
		})
	}
	for _, name := range []string{"", "MADE_UP_REFUSAL_7QX2", "made-up refusal", "unauthorized"} {
		if Known(name) {
			t.Errorf("Known(%q) = true, want false", name)
		}
	}
}
