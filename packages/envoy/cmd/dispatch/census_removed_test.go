package main

import (
	"context"
	"strings"
	"testing"
)

func TestCensusWithoutStoreRefusesBeforeReadingTheDatabase(t *testing.T) {
	t.Parallel()
	for _, url := range []string{"", "not a PostgreSQL URL"} {
		var out, errOut strings.Builder
		code := census(context.Background(), newProcessIdentity(), nil, url, &out, &errOut)
		if code != 2 || out.Len() != 0 {
			t.Errorf("census with DATABASE_URL %q = %d, stdout %q; want 2 and no report", url, code, out.String())
		}
		for _, says := range []string{"census was removed", "--store is the graph store census"} {
			if !strings.Contains(errOut.String(), says) {
				t.Errorf("census with DATABASE_URL %q wrote stderr %q; want it to say %q", url, errOut.String(), says)
			}
		}
	}
}
