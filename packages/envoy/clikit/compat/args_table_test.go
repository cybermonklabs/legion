package compat_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/clikit/compat"
)

func withSelector(t *testing.T) *compat.Catalogue {
	t.Helper()
	catalogue := head(t).Clone()
	view := catalogue.Command("item", "view")
	view.Arguments = []clikit.Argument{{Name: "ITEM", Binding: "item id", Description: "The item.", Selector: "self"}}
	view.Flags = append(view.Flags, compat.Flag{Name: "self", Type: "bool", Default: "false"})
	return catalogue
}

// TestCheckTableParsesEachFormAsTheRuntimeDoes is triage row T25 (parent 130): a new form is a whole
// call only when the head's flags parse it with their types and its operands meet the runtime's
// selector rule (exactly one of ITEM and --self).
func TestCheckTableParsesEachFormAsTheRuntimeDoes(t *testing.T) {
	t.Parallel()
	catalogue := withSelector(t)
	for _, tc := range []struct {
		form  string
		fails bool
	}{
		{"demo item view", true},
		{"demo item view X --self", true},
		{"demo item view X Y", true},
		{"demo item list --limit=abc", true},
		{"demo item list --limit abc", true},
		{"demo item list -l abc", true},
		{"demo item list --state=gone", true},
		{"demo item view X", false},
		{"demo item view --self", false},
		{"demo item list --limit=5 --state closed", false},
		{"demo item create --title T --draft", false},
	} {
		t.Run(tc.form, func(t *testing.T) {
			t.Parallel()
			report := compat.CheckTable(catalogue, table(compat.Row{Old: "demo old", Class: compat.Retired, New: []string{tc.form}}))
			if report.Failed() != tc.fails {
				t.Errorf("failed %t, want %t:\n%s", report.Failed(), tc.fails, report.Text(nil))
			}
		})
	}
}

// TestTableOfKeepsTheChangesARowNames is triage row T28 (parent 130): a migration row of the head's
// catalogue that names a breaking change lets the release diff pass; the same row without the name
// fails it.
func TestTableOfKeepsTheChangesARowNames(t *testing.T) {
	t.Parallel()
	release := head(t)
	for _, named := range []bool{true, false} {
		now := release.Clone()
		list := now.Command("item", "list")
		list.Flags = slices.DeleteFunc(slices.Clone(list.Flags), func(flag compat.Flag) bool { return flag.Name == "state" })
		text := `{"old":"demo item list --state S","class":"retired","new":["demo item list"]}`
		if named {
			text = `{"old":"demo item list --state S","class":"retired","new":["demo item list"],"names":["flag-removed \"item list\" --state"]}`
		}
		var row clikit.MigrationRow
		if err := json.Unmarshal([]byte(text), &row); err != nil {
			t.Fatal(err)
		}
		now.Migration = []clikit.MigrationRow{row}
		results := compat.Compare(now, compat.TableOf(now), []compat.Release{{Name: "r1", Catalogue: release}})
		if results.Failed() == named {
			t.Errorf("row names the change %t: failed %t:\n%s", named, results.Failed(), results.Text())
		}
		if named && !strings.Contains(results.Text(), "--state") {
			t.Errorf("the diff does not show the named change:\n%s", results.Text())
		}
	}
}
