package policygate

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// shownTotals are the totals that are printed as they are. Each counts what the settings, the profiles file, the secret
// store or the conversion holds. Any other one can change with the sessions that the database records, and
// who reads the output may not learn how many there are, nor whether there is one.
var shownTotals = []string{
	"credentials", "profiles", "policies", "stored credentials", "moved credentials", "credential rows",
	"proxy kinds", "floors", "groups", "GitHub installation repositories", "judge_enabled",
}

// comparedTotals are printed as 1, which says that the comparison was made. The gate's own callers and the
// callers of the settings make each of them, whatever is recorded.
var comparedTotals = []string{requestsRoute, "app-operations", "decisions", "by-name cases", "authority cases"}

// accountOfSettings is the sort of a principal that is an account the settings name. It is the only one
// whose name is printed.
const accountOfSettings = "an account of the settings"

// principalSort is what is printed of a requester: what sort of caller it is, and nothing that tells it
// from another of the sort.
func principalSort(r policy.Requester) string {
	var sort string
	switch {
	case r.Service != "":
		sort = "service"
	case r.Person || r.Operator != "":
		sort = "person"
	case r.Restricted:
		return "another restricted login"
	default:
		return "another login"
	}
	if r.Restricted {
		return "a restricted " + sort
	}
	return "a " + sort
}

// Printed is r as it may be printed: it does not tell whether the records hold a session, a person or a live
// grant that both sides treat alike, how many, or whose. A total that is in neither list above is left out,
// and the cases of a profile are 1. A difference names the sort of its principal. One that was expected, or
// that a control made, names only its App and profile: nobody has to act on it, and its other parts can be
// those of one recorded session. Equal entries are then one. The exit code is the same as r's.
func (r Report) Printed() Report {
	r.Sources = maps.Clone(r.Sources)
	for name, n := range r.Sources {
		switch {
		case slices.Contains(shownTotals, name):
		case slices.Contains(comparedTotals, name):
			r.Sources[name] = min(n, 1)
		default:
			delete(r.Sources, name)
		}
	}
	r.ProfileCases, r.ExpectedCases = anyCases(r.ProfileCases), anyCases(r.ExpectedCases)
	r.Differences, r.ExpectedDifferences = printedDifferences(r.Differences, true), printedDifferences(r.ExpectedDifferences, false)
	r.Controls = slices.Clone(r.Controls)
	for i := range r.Controls {
		r.Controls[i].Differences = printedDifferences(r.Controls[i].Differences, false)
	}
	return r
}

func anyCases(cases map[string]Count) map[string]Count {
	cases = maps.Clone(cases)
	for name, n := range cases {
		cases[name] = min(n, 1)
	}
	return cases
}

func printedDifferences(differences []Difference, whole bool) []Difference {
	if differences == nil {
		return nil
	}
	byText := make(map[string]Difference, len(differences))
	for _, d := range differences {
		switch {
		case !whole:
			d = Difference{Gate: d.Gate, Case: Case{Credential: d.Case.Credential, Profile: d.Case.Profile}, Expected: d.Expected}
		case d.Case.sort != accountOfSettings:
			d.Case.Principal = d.Case.sort
		}
		text, err := json.Marshal(d)
		if err != nil {
			panic(err) // A difference holds strings, booleans and lists of them.
		}
		byText[string(text)] = d
	}
	printed := make([]Difference, 0, len(byText))
	for _, text := range slices.Sorted(maps.Keys(byText)) {
		printed = append(printed, byText[text])
	}
	return printed
}
