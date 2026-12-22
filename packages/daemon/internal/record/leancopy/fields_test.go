package leancopy

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// copiedFields is each field of record.CloseFacts that Cores/Close/Rules.lean's Facts carries, in
// Go's order: the inputs the close's judge reads. Guarantee 7b's third statement rests on it: none
// of them is the issue's own status, so a person's close of the issue is no input of the judge.
var copiedFields = []string{"Repo", "Merge", "Merges", "Renames", "Entered", "EnteredGeneration", "Beneath", "OpenChildren",
	"PullRequests", "Read", "Generation", "Production", "ProductionOn", "Defects", "OpenChange", "NextChangeFollows",
	"NextChangeFollowsRepo", "Told", "Unmerged", "Carried"}

// judgeFields is copiedFields as the judge's Facts names them: Issue.NextChangeFollows and its
// repository are Rules.Facts' followsNumber and followsRepo.
var judgeFields = []string{"Repo", "Merge", "Merges", "Renames", "Entered", "EnteredGeneration", "Beneath", "OpenChildren",
	"PullRequests", "Read", "Generation", "Production", "ProductionOn", "Defects", "OpenChange", "FollowsNumber",
	"FollowsRepo", "Told", "Unmerged", "Carried"}

// uncopied is each field of typ, in order, that want does not name, and whether its fields are want
// in order.
func uncopied(typ reflect.Type, want []string) ([]string, bool) {
	var names, extra []string
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		names = append(names, name)
		if !slices.Contains(want, name) {
			extra = append(extra, name)
		}
	}
	return extra, slices.Equal(names, want)
}

// TestCloseFactsFields holds record.CloseFacts, and the Facts the judge reads, to the copied fields:
// a field added to the facts, such as the issue's status, fails it until the judge reads it and the
// third statement is read again.
func TestCloseFactsFields(t *testing.T) {
	t.Parallel()
	if extra, same := uncopied(reflect.TypeFor[record.CloseFacts](), copiedFields); !same {
		t.Errorf("record.CloseFacts has the fields the judge does not read %q, or not copiedFields in order", extra)
	}
	if extra, same := uncopied(reflect.TypeFor[Facts](), judgeFields); !same {
		t.Errorf("leancopy.Facts has the fields the judge does not read %q, or not judgeFields in order", extra)
	}
	t.Run("control", func(t *testing.T) {
		type withStatus struct {
			Repo                  string
			Merge                 record.Merge
			Merges                []record.Merge
			Renames               struct{}
			Entered               struct{}
			EnteredGeneration     uint64
			Beneath, OpenChildren []string
			PullRequests          []record.HeldPullRequest
			Read                  *record.CheckRead
			Generation            uint64
			Production            []record.ProductionCheck
			ProductionOn          bool
			Defects               []record.Defect
			OpenChange            bool
			NextChangeFollows     int
			NextChangeFollowsRepo string
			Told                  []string
			IssueDone             bool
		}
		if extra, same := uncopied(reflect.TypeFor[withStatus](), copiedFields); same || !slices.Equal(extra, []string{"IssueDone"}) {
			t.Fatalf("facts with an issue's done gave %q (same %v), want IssueDone named", extra, same)
		}
	})
}
