package testmodels

import "testing"

func TestSamplesByModelsDepth(t *testing.T) {
	for _, tc := range []struct {
		depth string
		want  int
	}{{"", 8}, {"ci", 8}, {"deep", 60}, {"sim", 60}} {
		t.Run("depth="+tc.depth, func(t *testing.T) {
			t.Setenv("MODELS_DEPTH", tc.depth)
			if got := Samples(t, 8, 60); got != tc.want {
				t.Fatalf("MODELS_DEPTH=%q: samples=%d, want %d", tc.depth, got, tc.want)
			}
		})
	}
}
