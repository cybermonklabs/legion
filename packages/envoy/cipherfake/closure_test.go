package cipherfake_test

import (
	"go/build"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

// The fake, its account session and its program reach none of the broker's implementation, so a program tested against
// them is not built with the broker. depguard sees a package's own imports alone, and this follows
// them.
func TestTheFakeReachesNoneOfTheBroker(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	root := filepath.Dir(testcheckout.Dir(t))
	// What a client of the broker is built with: its wire, and how it names the accounts it trusts.
	allowed := []string{"internal/cipher/wire", "internal/cipher/oauthwire", "internal/cipher/exchange"}
	reachedFrom := map[string]string{"cipherfake": "", "cipherfake/accountsession": "", "cmd/cipher-fake": ""}
	for waiting := slices.Sorted(maps.Keys(reachedFrom)); len(waiting) > 0; waiting = waiting[1:] {
		at := waiting[0]
		read, err := build.ImportDir(filepath.Join(root, at), 0)
		if err != nil {
			t.Fatalf("read the imports of %s: %v", at, err)
		}
		for _, path := range read.Imports {
			path, ours := strings.CutPrefix(path, module)
			if _, reached := reachedFrom[path]; !ours || reached {
				continue
			}
			reachedFrom[path] = at
			waiting = append(waiting, path)
			if path == "ciphertest" || strings.HasPrefix(path, "internal/cipher/") && !slices.Contains(allowed, path) {
				t.Errorf("%s imports %s", at, path)
			}
		}
	}
	for _, path := range allowed[:2] {
		if _, reached := reachedFrom[path]; !reached {
			t.Fatalf("UNKNOWN: of the %d packages read none imports %s", len(reachedFrom), path)
		}
	}
}
