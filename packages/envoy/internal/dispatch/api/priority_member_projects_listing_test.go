package api

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func priorityProjectsListingGateFixture(t *testing.T) {
	w := newPriorityProjectsWorld(t)
	makeRLSPrivate(t, w.database, w.deps.Events, rlsHush)
	trace := &speedTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: w.database, tracer: trace, identity: headerIdentity(w.database)})
	served.priorityPageOff = true
	viewer := personViewer(t, w.database, rlsMember)
	if viewer.ReadsEveryRow() || viewer.SeesProject(rlsHush) {
		t.Fatal("fixture viewer sees the hidden parent")
	}
	ctx := store.WithViewer(context.Background(), viewer)
	walker := &server{deps: Deps{Store: storetest.Request(t, w.database)}}
	for _, row := range []struct {
		target, walking, keyed, stored, resolved string
		empty                                    bool
	}{
		{"/api/v1/issues?advances=" + w.priority + "&own=true", listingTextsV1.walk.unpaged, listingTextsV1.keyedWalk.unpaged, listingTextsV1.stored.unpaged, listingTextsV1.resolved.unpaged, false},
		{"/api/v1/issues?advances=" + w.priority + "&own=true&limit=50", listingTextsV1.walk.paged, listingTextsV1.keyedWalk.paged, listingTextsV1.stored.paged, listingTextsV1.resolved.paged, false},
		{"/api/v2/issues?advances=" + w.priority + "&own=true", listingTextsV2.walk.paged, listingTextsV2.keyedWalk.paged, listingTextsV2.stored.paged, listingTextsV2.resolved.paged, false},
		{"/api/v1/issues?advances=" + w.priority + "&own=true&limit=1&offset=100", listingTextsV1.walk.paged, listingTextsV1.keyedWalk.paged, listingTextsV1.stored.paged, listingTextsV1.resolved.paged, true},
	} {
		response, sent := listingRequestAs(t, handler, trace, rlsMember, row.target)
		if sent.sql != row.keyed {
			t.Fatalf("%s left the fast-path listing gate", row.target)
		}
		walk := viewedListingAnswer(t, ctx, walker, row.target, row.walking, sent.arguments)
		if row.empty {
			if walk.total == 0 || len(walk.keys) != 0 {
				t.Fatalf("%s did not read an empty page of matching issues: total=%d keys=%v", row.target, walk.total, walk.keys)
			}
		} else if !slices.Contains(walk.keys, w.own) {
			t.Fatalf("the walk omitted own issue %s: %v", w.own, walk.keys)
		}
		holdToAnswer(t, row.target, "served listing", "walk", servedListingAnswer(t, row.target, response.Body.Bytes()), walk)
		for _, wrong := range []string{row.stored, row.resolved} {
			control := viewedListingAnswer(t, ctx, walker, row.target, wrong, sent.arguments)
			if bytes.Equal(control.body, walk.body) || slices.Contains(control.keys, w.own) {
				t.Fatalf("off-fast-path stored-listing control did not lose own issue %s", w.own)
			}
		}
	}
}
