package crossingscan_test

import (
	"testing"

	"github.com/sjawhar/envoy/crossingscan"
)

func TestImporterEligibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		root, file string
		want       bool
	}{
		{"packages/envoy", "packages/envoy/_dir/a.go", true},
		{"packages/envoy", "packages/envoy/_dir/a_test.go", true},
		{"packages/envoy", "packages/envoy/_dir/_a.go", false},
		{"packages/envoy", "packages/envoy/.dir/a.go", false},
		{"packages/envoy", "packages/envoy/testdata/a.go", false},
		{"packages/envoy", "packages/envoy/node_modules/a.go", false},
		{"packages/envoy", "tools/other/_fixtures/a.go", false},
		{"packages/envoy", "packages/envoy-other/_dir/a.go", false},
		{"packages/envoy", "tools/other/a.go", true},
		{"packages/envoy", "tools/link.go", true},
		{"packages/envoy", "tools/_fixtures/link.go", false},
		{"packages/envoy", "tools/moves/registry/20261227000000-map/link.go", true},
		{"packages/envoy", "packages/envoy", false},
		{"", "packages/envoy/_dir/a.go", false},
		{".", "tools/other/_dir/a.go", true},
		{"_root", "_root/_dir/a.go", true},
		{"packages/envoy", "packages/envoy/a.txt", false},
	} {
		t.Run(tc.root+"/"+tc.file, func(t *testing.T) {
			t.Parallel()
			if got := crossingscan.ImporterEligibility(tc.root)(tc.file); got != tc.want {
				t.Fatalf("ImporterEligibility(%q)(%q) = %t; want %t", tc.root, tc.file, got, tc.want)
			}
		})
	}
}
