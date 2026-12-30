package main

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
)

func TestTheStateSaysKeptClaimsOfTheLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kept *api.KeptVolumesView
		want string
	}{
		{"no kept volumes", nil, ""},
		{"no limit", &api.KeptVolumesView{Claims: 4}, "kept claims 4, no limit"},
		{"a limit of 0", &api.KeptVolumesView{Claims: 4, Limit: new(0), Refusals: 2},
			"kept claims 4 of limit 0; 2 new issue Sandboxes got a pod-owned disk at the limit since the daemon started"},
	} {
		if got := keptVolumesLine(tc.kept); got != tc.want {
			t.Errorf("%s: keptVolumesLine = %q, want %q", tc.name, got, tc.want)
		}
	}
}
