package contracts

import "testing"

func TestSelfDependentCheckNamesEveryCheckDispatchPosts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"Dispatch verification", true},
		{"Legion verification", true},
		{"legion-verdict", true},
		{"Legion merge order", true},
		{"merge-window", true},
		{"merge-bot", true},
		{"ci-ok", false},
		{"Dispatch Verification", false},
	} {
		if got := SelfDependentCheck(tc.name); got != tc.want {
			t.Errorf("SelfDependentCheck(%q) = %t, want %t", tc.name, got, tc.want)
		}
	}
}
