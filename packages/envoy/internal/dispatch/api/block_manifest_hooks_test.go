//go:build testhooks

package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func init() {
	manifestAsOf = func(t *testing.T, version int) []byte {
		t.Helper()
		manifest, err := pmdoc.ManifestAsOfForTest(version)
		if err != nil {
			t.Fatal(err)
		}
		return manifest
	}
	useManifestAsOf = func(t *testing.T, version int) (restore func()) {
		t.Helper()
		restore, err := pmdoc.UseManifestForTest(manifestAsOf(t, version))
		if err != nil {
			t.Fatal(err)
		}
		return restore
	}
	createStaged = func(*testing.T) (restore func()) { return pmdoc.CreateStagedForTest() }
}
