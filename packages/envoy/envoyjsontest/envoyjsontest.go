// Package envoyjsontest reads the fixture set of envoy.json cases
// (packages/contracts/fixtures/envoy-json) that two readers of envoy.json's envoy key are held to:
// cmd/natstail's own reader and Dispatch's config.Load. Each case is a directory holding an
// envoy.json and a want.json, the NATS URLs and the refusals that file gives as a user's file.
// Both readers' tests read the set through this one reader, which decodes want.json strictly (an
// unknown key, or anything after its one value, fails the case), so a key that one of them would
// skip fails the case for both.
package envoyjsontest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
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

// Cases reads every case of the fixture set, from the repository root
// (testcheckout.RepositoryRoot).
func Cases(t testing.TB) []Case {
	t.Helper()
	directory := filepath.Join(testcheckout.RepositoryRoot(t), set)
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
		if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
			t.Fatalf("case %s: want.json holds more than one JSON value", c.Name)
		}
		cases = append(cases, c)
	}
	if len(cases) == 0 {
		t.Fatalf("the envoy.json fixture set %s holds no case", directory)
	}
	return cases
}
