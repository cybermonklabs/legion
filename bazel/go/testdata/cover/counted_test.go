package cover

import (
	"slices"
	"testing"
)

func TestCommon(t *testing.T) {
	if got := Common([]int{1, 2, 3}, []int{2, 3, 4}); !slices.Equal(got, []int{2, 3}) {
		t.Fatalf("Common = %v, want [2 3]", got)
	}
}
