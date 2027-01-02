package sightkit

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestACarriedPassIsSeenBesideThePassItRepeats(t *testing.T) {
	t.Parallel()
	as := func(viewer model.Viewer) context.Context {
		lazy := &LazyViewer{Viewer: viewer}
		lazy.Read.Store(true)
		return context.WithValue(t.Context(), RequestViewerKey{}, lazy)
	}
	const from, to, next = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccccccccccccccccccccc"
	pass := func(id, issue, commit, carriedFrom string, seq int64) displaymodel.CheckResult {
		var result displaymodel.CheckResult
		result.ID, result.IssueKey, result.CommitSHA, result.Verdict, result.Run, result.EventSeq = id, issue, commit, "pass", "make check", &seq
		if carriedFrom != "" {
			result.CarriedFrom = &carriedFrom
		}
		return result
	}
	shown, hidden := pass("shown", "SEEN-1", from, "", 1), pass("hidden", "HID-1", from, "", 2)
	reworded := pass("reworded", "SEEN-1", from, "", 1)
	reworded.Run = "make other"
	otherSurface, otherControl := pass("other surface", "SEEN-1", from, "", 1), pass("other control", "SEEN-1", from, "", 1)
	otherSurface.Surface, otherControl.NegativeControl = "browser", "Broke another rule."
	carried, again := pass("carried", "SEEN-1", to, from, 3), pass("again", "SEEN-1", next, to, 4)
	for name, test := range map[string]struct {
		results  []displaymodel.CheckResult
		withheld []string
	}{
		"beside a pass that the viewer sees":                {[]displaymodel.CheckResult{again, carried, shown}, nil},
		"beside one that they see and one that they do not": {[]displaymodel.CheckResult{again, carried, hidden, shown}, []string{"hidden"}},
		"beside a pass that they do not see":                {[]displaymodel.CheckResult{again, carried, hidden}, []string{"again", "carried", "hidden"}},
		"beside a pass with another run":                    {[]displaymodel.CheckResult{again, carried, reworded}, []string{"again", "carried"}},
		"beside a pass with another surface":                {[]displaymodel.CheckResult{again, carried, otherSurface}, []string{"again", "carried"}},
		"beside a pass with another negative control":       {[]displaymodel.CheckResult{again, carried, otherControl}, []string{"again", "carried"}},
		"without the pass":                                  {[]displaymodel.CheckResult{again, carried}, []string{"again", "carried"}},
		"without the pass that the pass it repeats repeats": {[]displaymodel.CheckResult{again, carried, pass("other", "SEEN-1", next, "", 5)}, []string{"again", "carried"}},
	} {
		if withheld := slices.Sorted(maps.Keys(WithheldResults(as(model.Viewer{Person: "dan@example.com", Sees: []string{"SEEN"}, AnyPrivate: true}), test.results))); !slices.Equal(withheld, test.withheld) {
			t.Errorf("%s, the results %v are withheld, want %v", name, withheld, test.withheld)
		}
		if withheld := WithheldResults(as(model.Viewer{Open: true, All: true}), test.results); len(withheld) != 0 {
			t.Errorf("%s, a viewer who sees every project misses %v", name, withheld)
		}
	}
}
