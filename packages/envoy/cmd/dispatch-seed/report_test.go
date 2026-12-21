package main

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestRunSeedsATinyScaleUnderEachProfile holds the command to exiting 0 at minScale under each
// profile it offers, each run on a database of its own: each profile seeds two issues there,
// neither of them with a parent, so several figures of the report read no row, and such a figure
// must print a line rather than fail the run after every row is written.
//
// Negative control: with max(children) concatenated into the children-per-parent figure without
// orNone, both runs exit 1 on `children per parent: can't scan into dest[0]: cannot scan NULL into
// *string`.
func TestRunSeedsATinyScaleUnderEachProfile(t *testing.T) {
	t.Parallel()
	for _, profile := range []struct {
		name string
		args []string
	}{
		{"default", nil},
		{expertPressProfile, []string{"--profile", expertPressProfile}},
	} {
		t.Run(profile.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			args := append([]string{"--database-url", databaseURLOf(t, database),
				"--scale", fmt.Sprint(minScale), "--no-migrate"}, profile.args...)
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), args, &stdout, &stderr); code != 0 {
				t.Fatalf("dispatch-seed at --scale %v, profile %s, exited %d: %s\n%s",
					minScale, profile.name, code, stderr.String(), stdout.String())
			}
		})
	}
}
