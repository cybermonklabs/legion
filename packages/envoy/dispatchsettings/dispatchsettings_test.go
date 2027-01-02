package dispatchsettings

import "testing"

func TestStateURLRefusesAHostHoldingTheBindingsSeparators(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"http://a,BB=x", "http://legion,acme.example", "http://legion=acme.example:13370"} {
		if stateURL, refusal := StateURL(raw); refusal == "" {
			t.Errorf("StateURL(%q) = %q, want a refusal: a binding to it would read as more than one entry", raw, stateURL)
		}
	}
	if stateURL, refusal := StateURL("http://legion-legion.legion.svc:13370/"); refusal != "" || stateURL != "http://legion-legion.legion.svc:13370" {
		t.Errorf("StateURL of a plain host = %q, %q; want it taken without its trailing slash", stateURL, refusal)
	}
}
