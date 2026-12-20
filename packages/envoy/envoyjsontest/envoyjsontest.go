// Package envoyjsontest reads the fixture set of envoy.json cases
// (packages/contracts/fixtures/envoy-json) that two readers of envoy.json's envoy key are held to:
// cmd/natstail's own reader and Dispatch's config.Load. Each case is a directory holding an
// envoy.json and a want.json, the NATS URLs and the refusals that file gives as a user's file.
// Both readers' tests read the set through this one reader, which decodes want.json strictly, so
// a key that one of them would skip fails the case for both.
package envoyjsontest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// set is the fixture set, from the repository root.
const set = "packages/contracts/fixtures/envoy-json"

// Case is one case of the fixture set.
type Case struct {
	// Name is the case's directory.
	Name string `json:"-"`
	// File is the case's envoy.json.
	File []byte `json:"-"`
	// NatsURLs are the NATS URLs the file gives, where Issues is empty.
	NatsURLs []string `json:"natsUrls"`
	// Issues are the refusals of the file, in the order the reader gives them.
	Issues []string `json:"issues"`
}

// Cases reads every case of the fixture set, found from the repository root: under Bazel the root
// of the test's runfiles (testcheckout.Runfile), which holds the files the target declares and no
// other; under go test the checkout's root, the directory above the test's package that holds
// .git or .jj.
func Cases(t testing.TB) []Case {
	t.Helper()
	root := testcheckout.Runfile("")
	if root == "" {
		root = checkoutRoot(t)
	}
	directory := filepath.Join(root, set)
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read the envoy.json fixture set: %v", err)
	}
	var cases []Case
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		c := Case{Name: entry.Name()}
		if c.File, err = os.ReadFile(filepath.Join(directory, c.Name, "envoy.json")); err != nil {
			t.Fatalf("case %s: %v", c.Name, err)
		}
		want, err := os.ReadFile(filepath.Join(directory, c.Name, "want.json"))
		if err != nil {
			t.Fatalf("case %s: %v", c.Name, err)
		}
		decoder := json.NewDecoder(bytes.NewReader(want))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&c); err != nil {
			t.Fatalf("case %s: want.json: %v", c.Name, err)
		}
		cases = append(cases, c)
	}
	if len(cases) == 0 {
		t.Fatalf("the envoy.json fixture set %s holds no case", directory)
	}
	return cases
}

// checkoutRoot is the directory above the test's package that holds .git or .jj.
func checkoutRoot(t testing.TB) string {
	t.Helper()
	here := testcheckout.Dir(t)
	for directory := here; ; {
		for _, marker := range []string{".git", ".jj"} {
			if _, err := os.Stat(filepath.Join(directory, marker)); err == nil {
				return directory
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no repository root above %s", here)
		}
		directory = parent
	}
}
