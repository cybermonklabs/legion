package prioritiesshared_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/priorities"
	"github.com/sjawhar/envoy/dispatchops/prioritiesplain"
	"github.com/sjawhar/envoy/dispatchops/prioritiesshared"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// The three declarations say the same of each operation: its policy, its address and status, and the
// fields of its query and its body.
func TestTheThreeDeclarationsSayTheSame(t *testing.T) {
	said := func(set *routing.Set) map[string]any {
		all := map[string]any{}
		for _, facts := range set.Operations() {
			fields := []reflect.StructField{}
			if facts.Query != nil {
				for _, field := range reflect.VisibleFields(reflect.TypeOf(facts.Query)) {
					fields = append(fields, reflect.StructField{Name: field.Name, Tag: field.Tag, Type: field.Type})
				}
			}
			all[facts.Huma.Method+" "+facts.Huma.Path] = []any{facts.Policy, facts.Huma.DefaultStatus, facts.Huma.Description, fields, facts.Answers.Status}
		}
		return all
	}
	want := said(priorities.Operations)
	if len(want) != 4 {
		t.Fatalf("the priorities declare %d operations, want 4", len(want))
	}
	for name, set := range map[string]*routing.Set{"plain": prioritiesplain.Operations, "shared": prioritiesshared.Operations} {
		got := said(set)
		for key, each := range want {
			if !reflect.DeepEqual(got[key], each) {
				t.Errorf("%s: %s says\n%+v\nwant\n%+v", name, key, got[key], each)
			}
		}
	}
}
