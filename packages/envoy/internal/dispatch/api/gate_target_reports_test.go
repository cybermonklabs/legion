package api

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestGatePreservesGroupTargetSelectors(t *testing.T) {
	t.Parallel()
	makeCheck := func(id string, attrs pmdoc.BlockValues) displaymodel.CheckBlock {
		return docs.CheckBlockOf(&pmdoc.Node{Type: "check", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id), Block: attrs}})
	}
	checks := []displaymodel.CheckBlock{
		makeCheck("staging-test", pmdoc.BlockValues{"ci_target": "//pkg:test", "ci_test": "TestSpec", "ci_repo": "acme/widgets"}),
		makeCheck("other-repo", pmdoc.BlockValues{"ci_target": "//pkg:test", "ci_repo": "acme/gadgets"}),
		makeCheck("after-merge", pmdoc.BlockValues{"ci_target": "//pkg:test", "when": "after_merge"}),
		makeCheck("job", pmdoc.BlockValues{"ci_check": "ci"}),
	}
	want := []mergebot.GroupTargetCheck{{ID: "staging-test", Target: "//pkg:test", Test: "TestSpec"}}
	if got := groupTargetChecks(checks, "acme/widgets"); !reflect.DeepEqual(got, want) {
		t.Fatalf("group target selectors = %+v, want %+v", got, want)
	}
}
