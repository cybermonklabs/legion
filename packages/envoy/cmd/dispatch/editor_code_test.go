package main

import "testing"

func TestTheInstancesFitBesideGosMemoryLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		memory, goLimit  int64
		processors, want int
	}{
		{24 << 30, 18 << 30, 9, 6},
		{24 << 30, 18 << 30, 2, 2},
		{8 << 30, 6 << 30, 9, 4},
		{2 << 30, 1536 << 20, 9, 1},
		{1 << 30, 768 << 20, 9, 0},
		{0, 1 << 62, 9, 6},
	} {
		got, err := editorInstances(row.memory, row.goLimit, row.processors)
		if got != row.want || (err != nil) != (row.want == 0) {
			t.Errorf("memory %d, Go's limit %d, %d processors: %d instances, %v, want %d", row.memory, row.goLimit, row.processors, got, err, row.want)
		}
	}
}
