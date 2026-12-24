package specform

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestAnAddressOfAMachineWithNoPathIsReadAsAPerson(t *testing.T) {
	read := func(t *testing.T, body string) []Finding {
		t.Helper()
		extracted, err := ExtractDocument("spec.md", 1, ":::requirement{#honest}\n"+body+"\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		return check(Context{}, Input{Texts: extracted.Texts, Proposed: extracted.Terms})
	}
	person := func(findings []Finding) (Finding, bool) {
		for _, finding := range findings {
			if finding.Rule == rulePerson {
				return finding, true
			}
		}
		return Finding{}, false
	}
	const address = "deploy@build.example.com"
	for _, form := range []string{
		"scp report.txt deploy@build.example.com:",
		"rsync -a dist/ deploy@build.example.com:",
		"scp deploy@build.example.com:?.log .",
		"ssh deploy@build.example.com",
		"sftp deploy@build.example.com",
	} {
		findings := read(t, "Legion runs `"+form+"` before each build.")
		found, ok := person(findings)
		if !ok {
			t.Errorf("%s in code font: %v, want a person", form, findings)
			continue
		}
		refusal := Message(ActRequest, findings, len(findings), "").Refusal
		line := fmt.Sprintf("- %s %s in %s: %s.", found.Kind, found.Node, found.Where, found.Detail)
		if !slices.Contains(strings.Split(refusal, "\n"), line) {
			t.Errorf("%s: the refusal\n%s\ndoes not hold the line %q of the finding", form, refusal, line)
		}
	}
	for _, named := range []string{
		"Dispatch sends each answer to ada@example.com at once.",
		"Dispatch mails one person: ada@example.com: she approves each change.",
	} {
		if findings := read(t, named); !func() bool { _, ok := person(findings); return ok }() {
			t.Errorf("control %q: %v, want a person", named, findings)
		}
	}
	for _, fixed := range []string{"Legion runs `scp report.txt " + address + ":~/` before each build.", "Legion runs `scp " + address + ":./?.log .` before each build.",
		"Legion runs `ssh -l deploy build.example.com` before each build."} {
		if findings := read(t, fixed); len(findings) > 0 {
			t.Errorf("%q: %v, want no finding", fixed, findings)
		}
	}
}
