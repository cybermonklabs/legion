package api

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func TestProjectionReadsKeepTheWalkAtACut(t *testing.T) {
	t.Parallel()
	present := context.Background()
	cut := asof.WithCut(present, asof.CutAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)))
	for _, read := range []struct {
		name       string
		ctx        context.Context
		projection bool
	}{
		{"present", present, true},
		{"at a cut", cut, false},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			if got := readsPresentProjection(read.ctx); got != read.projection {
				t.Errorf("readsPresentProjection = %t, want %t", got, read.projection)
			}
			s := &server{}
			want := listingWalk
			if read.projection {
				want = listingResolved
			}
			if got := s.listingSource(read.ctx, true); got != want {
				t.Errorf("listingSource with advances = %d, want %d", got, want)
			}
			if got := s.listingSource(read.ctx, false); got != listingWalk {
				t.Errorf("listingSource without advances = %d, want the walk", got)
			}
		})
	}
}
