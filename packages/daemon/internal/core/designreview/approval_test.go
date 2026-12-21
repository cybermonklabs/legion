package designreview

import (
	"slices"
	"testing"
)

func TestApprovedDesignVersionsPreserveExactHistory(t *testing.T) {
	t.Parallel()
	v2 := Review{Version: 2, Approved: true}
	v4 := Review{Version: 4, Approved: true}
	history := []Review{{Version: 3}, v4, {Version: 3, Approved: true}, v2}
	for _, row := range []struct {
		name string
		pin  int
		want []Review
	}{
		{"missing pin does not use nearest version", 5, nil},
		{"new verdict refuses the same version", 3, nil},
		{"newer verdict leaves an earlier approval", 2, []Review{v2}},
		{"unpinned picks the newest approved version", 0, []Review{v4, v2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := ApprovedVersions(history, row.pin); !slices.Equal(got, row.want) {
				t.Fatalf("approval candidates for version %d = %+v, want %+v", row.pin, got, row.want)
			}
		})
	}
}

func TestApprovedDesignVersionsOrderEachDocumentByVersion(t *testing.T) {
	t.Parallel()
	v7 := Review{Version: 7, Approved: true}
	v9 := Review{Version: 9, Approved: true}
	v6 := Review{Version: 6, Approved: true}
	if got, want := ApprovedVersions([]Review{v7, v6, v9}, 0), []Review{v9, v7, v6}; !slices.Equal(got, want) {
		t.Fatalf("approved versions = %+v, want %+v", got, want)
	}
}
