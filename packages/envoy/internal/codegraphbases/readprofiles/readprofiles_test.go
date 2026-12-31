package readprofiles

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

func TestParseReadsEachEntryInOrder(t *testing.T) {
	t.Parallel()
	for value, want := range map[string][]Entry{
		"":                     nil,
		"   ":                  nil,
		"example=EXAMPLE_READ": {{1, "example", "EXAMPLE_READ"}},
		" partner = PARTNER_READ , other=OTHER_READ,example=EXAMPLE_READ ": {
			{1, "partner", "PARTNER_READ"}, {2, "other", "OTHER_READ"}, {3, "example", "EXAMPLE_READ"},
		},
	} {
		got, err := Parse(value)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("Parse(%q) = %v, %v; want %v", value, got, err, want)
		}
	}
}

func TestParseRefusesOneProfileForTwoOwners(t *testing.T) {
	t.Parallel()
	for value, entries := range map[string]string{
		"example=EXAMPLE_READ,partner=EXAMPLE_READ":                    "entries 1 and 2",
		" example = EXAMPLE_READ , partner = EXAMPLE_READ ":            "entries 1 and 2",
		"example=EXAMPLE_READ,partner=PARTNER_READ,other=EXAMPLE_READ": "entries 1 and 3",
	} {
		if got, err := Parse(value); err == nil || !strings.Contains(err.Error(), entries+" name the same profile") {
			t.Errorf("Parse(%q) = %v, %v; want a refusal saying that %s name the same profile", value, got, err, entries)
		}
	}
}

func TestParseRefusalNamesTheEntryAndEchoesNoValue(t *testing.T) {
	t.Parallel()
	const pasted, login, profile = "pasted:marker/7f3e", "pasted-marker-7f3e", "PASTED_MARKER_7F3E"
	for _, row := range []struct{ value, marker, entry string }{
		{pasted + "=EXAMPLE_READ", pasted, "entry 1"},
		{"example=EXAMPLE_READ," + pasted + "=PARTNER_READ", pasted, "entry 2"},
		{"example=EXAMPLE_READ," + strings.ToUpper(login) + "=PARTNER_READ", strings.ToUpper(login), "entry 2"},
		{"example=EXAMPLE_READ," + login + "=", login, "entry 2"},
		{login + "=EXAMPLE_READ,partner=PARTNER_READ," + login + "=OTHER_READ", login, "entry 3"},
		{"example=" + profile + ",partner=" + profile, profile, "entries 1 and 2"},
	} {
		got, err := Parse(row.value)
		if err == nil || !strings.Contains(err.Error(), row.entry) || strings.Contains(err.Error(), row.marker) {
			t.Errorf("Parse(%q) = %v, %v; want a refusal naming %s, without %q", row.value, got, err, row.entry, row.marker)
		}
	}
}

func TestParseRefusesAMalformedEntry(t *testing.T) {
	t.Parallel()
	for value, naming := range map[string]string{
		"=EXAMPLE_READ":                         "owner=PROFILE",
		"example=":                              "owner=PROFILE",
		"EXAMPLE_READ":                          "owner=PROFILE",
		"example=EXAMPLE_READ,,other=OTHER":     "owner=PROFILE",
		"example=EXAMPLE_READ,":                 "owner=PROFILE",
		"Example=EXAMPLE_READ":                  "lower case",
		"-example=EXAMPLE_READ":                 "lower case",
		"exa/mple=EXAMPLE_READ":                 "lower case",
		"example=EXAMPLE_READ,example=OTHER":    "entry 2 names the owner of entry 1 again",
		"example=EXAMPLE_READ, example = OTHER": "entry 2 names the owner of entry 1 again",
	} {
		if got, err := Parse(value); err == nil || !strings.Contains(err.Error(), naming) {
			t.Errorf("Parse(%q) = %v, %v; want a refusal naming %q", value, got, err, naming)
		}
	}
}

func TestOwnerIsTheRepositoryOwnerInLowerCase(t *testing.T) {
	t.Parallel()
	for repo, want := range map[string]string{
		"github.com/example/sandbox": "example",
		"github.com/Example/Sandbox": "example",
		"github.com/example":         "",
		"github.com//sandbox":        "",
		"gitlab.com/example/sandbox": "",
		"example/sandbox":            "",
	} {
		if got := Owner(repo); got != want {
			t.Errorf("Owner(%q) = %q, want %q", repo, got, want)
		}
	}
}

// Each refused source breaks one condition of ValidSource and meets the others, so dropping any one
// condition lets its row through.
func TestValidSourceIsALowerCaseGitHubRepository(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{
		"github.com/example/sandbox",
		"github.com/ex-ample_1/a.b-c_d",
		"github.com/example/.github",
		"github.com/example/...",
		"github.com/" + strings.Repeat("a", 39) + "/" + strings.Repeat("b", 100),
	} {
		if !ValidSource(repo) {
			t.Errorf("ValidSource(%q) = false, want true", repo)
		}
	}
	for repo, lacks := range map[string]string{
		"example/sandbox":                                    "the github.com host",
		"github.com/Example/sandbox":                         "lower case",
		"github.com/example/Sandbox":                         "lower case",
		"github.com/-example/sandbox":                        "a GitHub login",
		"github.com//sandbox":                                "a GitHub login",
		"github.com/" + strings.Repeat("a", 40) + "/sandbox": "a GitHub login",
		"github.com/example/sand/box":                        "one GitHub repository name",
		"github.com/example":                                 "one GitHub repository name",
		"github.com/example/..":                              "one GitHub repository name",
		"github.com/example/sandbox.git":                     "no .git suffix",
	} {
		if ValidSource(repo) {
			t.Errorf("ValidSource(%q) = true, want false: it lacks %s", repo, lacks)
		}
	}
}

// Dispatch's startup holds a source to ValidSource alone, with no codegraphbases.ValidRepo beside
// it, so every source ValidSource accepts must be a repository the store accepts.
func TestValidSourceAcceptsNoRepositoryTheStoreRefuses(t *testing.T) {
	t.Parallel()
	owners := []string{"example", "a", "0", "ex-ample", "ex_ample", "-example", "ex.ample", "", "Example", strings.Repeat("a", 39), strings.Repeat("a", 40)}
	names := []string{
		"sandbox", "a", "0", ".github", "_a", "-a", "a..b", ".", "..", "...", "....", ".git", "a.git", "a.gitx",
		"", "a/b", "a b", "Sandbox", strings.Repeat("b", 100), strings.Repeat("b", 101),
	}
	accepted := 0
	for _, owner := range owners {
		for _, name := range names {
			repo := "github.com/" + owner + "/" + name
			if !ValidSource(repo) {
				continue
			}
			accepted++
			if err := codegraphbases.ValidateRepo(repo); err != nil {
				t.Errorf("ValidSource(%q) = true, but the store refuses it: %v", repo, err)
			}
		}
	}
	if accepted == 0 {
		t.Fatal("ValidSource accepted no candidate, so the check compared nothing")
	}
}
