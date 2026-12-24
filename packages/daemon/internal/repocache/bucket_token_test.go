package repocache

import (
	"context"
	"testing"

	"cloud.google.com/go/compute/metadata"
)

// A production bucket takes its tokens from the metadata server even where the process's first
// probe of it (metadata.OnGCE, which keeps its first answer for the life of the process) found
// none, as a pod's first probe can lose to a DNS answer not yet ready at its start: the cache asks
// the metadata client that read its account's email for each token (metadataTokens), never OnGCE.
// The probe here runs with no GCE_METADATA_HOST and a context already ended, so it answers false
// wherever the test runs, and the bucket then opens and lists through the metadata server that
// GCE_METADATA_HOST names from then on.
//
//nolint:paralleltest // it sets GCE_METADATA_HOST for the whole process (t.Setenv).
func TestABucketTakesTokensAfterTheProcesssFirstMetadataProbeFoundNone(t *testing.T) {
	t.Setenv("GCE_METADATA_HOST", "")
	probe, cancel := context.WithCancel(context.Background())
	cancel()
	if metadata.OnGCEWithContext(probe) {
		t.Fatal("UNKNOWN: metadata.OnGCE answered true to a probe that cannot reach any metadata server: an earlier call in this process (google.ComputeTokenSource makes one) kept a first answer of its own, so this test proves nothing; no cache code may ask OnGCE")
	}
	rig := openRig(t, productionMode)
	if listed := rig.list(t); len(listed) != 0 {
		t.Fatalf("an empty bucket listed %v", listed)
	}
}
