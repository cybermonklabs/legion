package workspace

import (
	"slices"
	"strings"
	"testing"
)

// A pod's shim reads the side heads of a SHA-256 repository's workspace at 64-digit commit ids,
// as jj names them there; any other width is still no commit id.
func TestASideHeadReadTakesASHA256CommitID(t *testing.T) {
	t.Parallel()
	op := strings.Repeat("e", 128)
	for _, tc := range []struct {
		id    string
		taken bool
	}{
		{id: strings.Repeat("5d", 32), taken: true},
		{id: strings.Repeat("5d", 20), taken: true},
		{id: strings.Repeat("5", 63)},
		{id: strings.Repeat("5", 65)},
	} {
		var verbs []string
		run := func(args ...string) (string, error) {
			switch {
			case slices.Contains(args, "evolog"):
				verbs = append(verbs, "evolog")
				return tc.id + " " + op + "\n", nil
			case slices.Contains(args, "op"):
				verbs = append(verbs, "op")
				return "", nil
			case slices.Contains(args, "log"):
				verbs = append(verbs, "log")
				return tc.id + "\n", nil
			}
			verbs = append(verbs, strings.Join(args, " "))
			return "", nil
		}
		_, err := ownSideHeads(jjRead{run: run, jj: "jj", dir: "/legion/workspaces/acme/proofs/proofs-42", tempDir: t.TempDir()}, nil)
		refused := err != nil && strings.Contains(err.Error(), "not a commit id")
		if tc.taken && (refused || !slices.Contains(verbs, "evolog")) {
			t.Errorf("the side head %q (%d digits): %v after %q; want it read as a commit id and its evolution read", tc.id, len(tc.id), err, verbs)
		}
		if !tc.taken && !refused {
			t.Errorf("the side head %q (%d digits): %v after %q; want it refused as no commit id", tc.id, len(tc.id), err, verbs)
		}
	}
}
