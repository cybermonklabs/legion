package core

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// A write that backs off reads its request again. Sorting and compacting the request's own slice
// cleared the places slices.Compact removed, so the second read of ["p", "p"] was ["", "p"].
func TestARequestsListReadsTheSameOnASecondTry(t *testing.T) {
	t.Parallel()
	for name, normalize := range map[string]func([]string) ([]string, error){
		"advances": normalizeIssueAdvances,
		"needs_add": func(keys []string) ([]string, error) {
			return boundedIssueKeys(apicode.BlockedByInput, "needs_add", keys)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sent := []string{"P-2", "P-1", "P-2"}
			want := []string{"P-1", "P-2"}
			for try := 1; try <= 2; try++ {
				got, err := normalize(sent)
				if err != nil {
					t.Fatalf("try %d: %v", try, err)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("try %d of %q read %q, want %q", try, []string{"P-2", "P-1", "P-2"}, got, want)
				}
			}
			if !slices.Equal(sent, []string{"P-2", "P-1", "P-2"}) {
				t.Errorf("the request's own list changed to %q", sent)
			}
		})
	}
}
