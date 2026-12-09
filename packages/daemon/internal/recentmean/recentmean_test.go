package recentmean

import "testing"

// Recent of a series that holds five or more entries is the integer mean of its last five.
func TestRecent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		xs   []int
		want int
	}{
		{xs: []int{1, 2, 3, 4, 5, 6}, want: 4},
		{xs: []int{10, 20, 30, 40, 50}, want: 30},
	} {
		if got := Recent(c.xs); got != c.want {
			t.Errorf("Recent(%v) = %d, want %d", c.xs, got, c.want)
		}
	}
}
