//go:build testhooks

package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// useTheNextReleasesManifest makes the package read and write by the embedded manifest with its
// version raised by one, as the next release's build does: each element this build reads and
// creates only from that version is one it creates. restore puts this build's manifest back, and
// the test's cleanup does too should it end before.
func useTheNextReleasesManifest(t *testing.T) (restore func()) {
	t.Helper()
	var manifest map[string]any
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &manifest); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}
	version, ok := manifest["version"].(float64)
	if !ok {
		t.Fatalf("the manifest declares no version")
	}
	manifest["version"] = int(version) + 1
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}
	restore, err = pmdoc.UseManifestForTest(encoded)
	if err != nil {
		t.Fatalf("install the manifest of version %d: %v", int(version)+1, err)
	}
	testcleanup.Add(t, restore)
	return restore
}
