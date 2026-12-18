package leancopy

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// copiedFields is each field of record.CloseFacts that Cores/Close/Types.lean's CloseFacts copies,
// in Go's order: the inputs the close core reads. Guarantee 7b's third statement rests on it: none
// of them is the issue's own status, so a person's close of the issue is no input of the judge.
var copiedFields = []string{"Repo", "Merge", "Merges", "Renames", "Entered", "Beneath", "OpenChildren", "PullRequests",
	"Read", "Generation", "Production", "ProductionOn", "Defects", "OpenChange"}

// uncopied is each field of typ, in order, that copiedFields does not name, and whether its fields
// are copiedFields in order.
func uncopied(typ reflect.Type) ([]string, bool) {
	var names, extra []string
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		names = append(names, name)
		if !slices.Contains(copiedFields, name) {
			extra = append(extra, name)
		}
	}
	return extra, slices.Equal(names, copiedFields)
}

// TestCloseFactsFields holds record.CloseFacts, and the Facts the copy reads, to the copied fields:
// a field added to the facts, such as the issue's status, fails it until the copy reads it and the
// third statement is read again.
func TestCloseFactsFields(t *testing.T) {
	t.Parallel()
	for _, typ := range []reflect.Type{reflect.TypeFor[record.CloseFacts](), reflect.TypeFor[Facts]()} {
		if extra, same := uncopied(typ); !same {
			t.Errorf("%s has the fields the copy does not read %q, or not copiedFields in order", typ, extra)
		}
	}
	t.Run("control", func(t *testing.T) {
		type withStatus struct {
			Repo                  string
			Merge                 record.Merge
			Merges                []record.Merge
			Renames               struct{}
			Entered               struct{}
			Beneath, OpenChildren []string
			PullRequests          []record.HeldPullRequest
			Read                  *record.CheckRead
			Generation            uint64
			Production            []record.ProductionCheck
			ProductionOn          bool
			Defects               []record.Defect
			OpenChange            bool
			IssueDone             bool
		}
		if extra, same := uncopied(reflect.TypeFor[withStatus]()); same || !slices.Equal(extra, []string{"IssueDone"}) {
			t.Fatalf("facts with an issue's done gave %q (same %v), want IssueDone named", extra, same)
		}
	})
}
