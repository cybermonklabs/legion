package dispatchsettings

import (
	"strings"
	"testing"
)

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

func TestMainFailureDocumentTakesOnlyANonzeroHyphenatedUUID(t *testing.T) {
	t.Parallel()
	const document = "f77818d5-a754-4034-bdcb-3fb928cf572a"
	for _, row := range []struct{ name, raw, want string }{
		{name: "lower case", raw: document, want: document},
		{name: "capital hex digits", raw: strings.ToUpper(document), want: document},
		{name: "the zero UUID", raw: "00000000-0000-0000-0000-000000000000"},
		{name: "no hyphens", raw: strings.ReplaceAll(document, "-", "")},
		{name: "in braces", raw: "{" + document + "}"},
		{name: "as a URN", raw: "urn:uuid:" + document},
		{name: "spaces around", raw: " " + document + " "},
		{name: "empty"},
	} {
		got, err := MainFailureDocument(row.raw)
		if row.want == "" {
			if err == nil || strings.Contains(err.Error(), document) {
				t.Errorf("%s: MainFailureDocument = %q, %v; want a refusal that does not echo the value", row.name, got, err)
			}
			continue
		}
		if err != nil || got != row.want {
			t.Errorf("%s: MainFailureDocument = %q, %v; want %q", row.name, got, err, row.want)
		}
	}
}
