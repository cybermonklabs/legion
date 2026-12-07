package main

//ci:reads packages/daemon/internal/sim/capacity/testdata/sources/** TestCapacitySourcesReadsTheManifestStrictly runs `capacity sources` over the fixture window, capacity input and arrival manifest there, and holds what it writes to the expected event-source manifest beside them

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sourcesFixtures is the capacity package's event-source fixtures, read from this package's
// directory.
const sourcesFixtures = "../../internal/sim/capacity/testdata/sources"

// `legion-sim capacity sources` reads its arrival manifest as capacity.ReadManifest does: the
// fixture's manifest gives the expected event-source manifest byte for byte, with its sha256
// printed as the event_source_manifest_digest, and the same manifest with its `n` removed or with a
// member the manifest does not declare is refused, naming the member, with no file written.
func TestCapacitySourcesReadsTheManifestStrictly(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	manifest, err := os.ReadFile(filepath.Join(sourcesFixtures, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	sources := func(t *testing.T, manifest []byte) (string, int, string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "manifest.json")
		if err := os.WriteFile(path, manifest, 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "event-sources.json")
		said, code := runLegionSimFailing(t, binary, "capacity", "sources", "--window", filepath.Join(sourcesFixtures, "window.json"),
			"--capacity-input", filepath.Join(sourcesFixtures, "capacity-input.json.gz"), "--manifest", path, "--commit", "fixture", "--out", out)
		return said, code, out
	}

	t.Run("the fixture's manifest", func(t *testing.T) {
		said, code, out := sources(t, manifest)
		if code != 0 {
			t.Fatalf("`legion-sim capacity sources` exited %d:\n%s", code, said)
		}
		want, err := os.ReadFile(filepath.Join(sourcesFixtures, "event-sources.json"))
		if err != nil {
			t.Fatal(err)
		}
		if got := []byte(readFile(t, out)); !bytes.Equal(got, want) {
			t.Fatal("`legion-sim capacity sources` wrote another manifest than testdata/sources/event-sources.json")
		}
		sum := sha256.Sum256(want)
		if !strings.Contains(said, "event_source_manifest_digest: "+hex.EncodeToString(sum[:])) {
			t.Errorf("`legion-sim capacity sources` printed no digest of what it wrote:\n%s", said)
		}
	})

	for _, row := range []struct {
		name, says string
		manifest   []byte
	}{
		{"n removed", `n is missing`, bytes.Replace(manifest, []byte("  \"n\": 4,\n"), nil, 1)},
		{"an unknown member", `"unknown"`, bytes.Replace(manifest, []byte("{\n"), []byte("{\n  \"unknown\": true,\n"), 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if bytes.Equal(row.manifest, manifest) {
				t.Fatal("the case changed nothing")
			}
			said, code, out := sources(t, row.manifest)
			if code == 0 || !strings.Contains(said, row.says) {
				t.Errorf("`legion-sim capacity sources` over a manifest with %s exited %d saying\n%s\nwant a refusal naming %s", row.name, code, said, row.says)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("`legion-sim capacity sources` wrote %s from a manifest it refuses", out)
			}
		})
	}
}
