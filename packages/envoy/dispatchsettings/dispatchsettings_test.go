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

func TestNumberedFilesTakeACleanRelativeDirectoryAndAPatternThatNumbersANonEmptyName(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"db", "packages/envoy/internal/dispatch/store/migrations", "a.b/c"} {
		if err := CheckNumberedDir(dir); err != nil {
			t.Errorf("CheckNumberedDir(%q) = %v, want it taken", dir, err)
		}
	}
	for _, dir := range []string{"", ".", "/db", "db/", "db//m", "./db", "db/.", "..", "../db", "db/../m", `db\m`, "db\x00m"} {
		if err := CheckNumberedDir(dir); err == nil {
			t.Errorf("CheckNumberedDir(%q) took it, want a refusal", dir)
		}
	}
	pattern, err := CompileNumberPattern(`^\d{14}_`)
	if err != nil || pattern.FindString("20270102020000_two.up.sql") != "20270102020000_" || pattern.MatchString("README.md") {
		t.Errorf("CompileNumberPattern of Legion's pattern = %v, %v; want the 14 digits and underscore of a migration alone", pattern, err)
	}
	for raw, want := range map[string]string{
		"":        "is empty: want a Go regular expression",
		`(\d+`:    "is not a Go regular expression: error parsing regexp: missing closing ): `(\\d+`",
		`\d*`:     "matches an empty name: want a pattern that matches only a file's number",
		"^":       "matches an empty name: want a pattern that matches only a file's number",
		`^\d*_?$`: "matches an empty name: want a pattern that matches only a file's number",
	} {
		if _, err := CompileNumberPattern(raw); err == nil || err.Error() != want {
			t.Errorf("CompileNumberPattern(%q) = %v, want the refusal %q", raw, err, want)
		}
	}
}
