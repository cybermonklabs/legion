package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestAnIssueFeedExcludesAStopNotice: issue.stopped is a type Dispatch writes, so contracts lists
// it and an event feed's exclude_types takes it, leaving the notice out and every other event in.
// Before contracts listed it, the feed refused the value with 400 INVALID_QUERY.
func TestAnIssueFeedExcludesAStopNotice(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	root := rig.issueIn(t, brokerTestProject, "", "in_progress", "legion")
	child := rig.issueIn(t, brokerTestProject, root, "in_progress", "legion")
	rig.moveAsPerson(t, root, "backlog")

	feed := "/api/v1/issues/" + child + "/events"
	read := func(target string) []pagedEvent {
		t.Helper()
		response := rig.asPerson(t, http.MethodGet, target, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		}
		return decodeBody[[]pagedEvent](t, response)
	}
	whole := read(feed)
	notices := slices.DeleteFunc(slices.Clone(whole), func(event pagedEvent) bool {
		return event.Type != contracts.DispatchIssueStopped
	})
	if len(notices) != 1 || len(whole) < 2 {
		t.Fatalf("premise: the feed of %s holds %d stop notices among %d events after the stop of %s, want 1 among others: %+v",
			child, len(notices), len(whole), root, whole)
	}
	target := feed + "?exclude_types=" + contracts.DispatchIssueStopped
	if got, want := read(target), withoutTypes(whole, contracts.DispatchIssueStopped); !slices.Equal(got, want) {
		t.Errorf("GET %s answers\n\t%+v\nwant the feed without its stop notice:\n\t%+v", target, got, want)
	}
}
