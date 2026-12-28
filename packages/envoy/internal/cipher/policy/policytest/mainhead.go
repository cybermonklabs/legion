package policytest

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// MainDescriptorVersion is the descriptor version the release before the policy store writes
// (policy/configuration.go at 7e8390595397), which every head it committed carries. The earlier
// release below is that one.
const MainDescriptorVersion = 2

// mainSource is one source of a snapshot in the form the earlier release digests it
// (policy.sourceMetadata at 7e8390595397). It is written out here, not borrowed from this build,
// so a member this build adds to its own form is one that release's digest does not cover.
type mainSource struct {
	ID              string            `json:"id"`
	Source          string            `json:"source"`
	Tags            map[string]string `json:"tags"`
	KeyReference    string            `json:"key_reference"`
	OnKey           *bool             `json:"on_key"`
	HasCurrentValue bool              `json:"has_current_value"`
	Unfilled        bool              `json:"unfilled"`
	Created         time.Time         `json:"created"`
	Duplicates      []string          `json:"duplicates,omitempty"`
}

// CommitMainHead commits to st, through the store's own commit, the head the earlier release
// leaves on a database it served: descriptor version 2, no conversion, profiles' generation and
// file.
//
// Its snapshot digest is the earlier release's (policy/revision.go:144-149 at 7e8390595397): the
// canonical digest of the profiles generation, the file's digest, the version-2 configuration
// digest and the sources, those four alone. It is computed here and not by this build's revision
// candidate, whose identity can hold a member that release's does not, which would hide the very
// fault of a build that digests its head otherwise than it does.
//
// probe is a head this build committed, with no policy source, over the same store listing,
// profiles file and configuration: its sources are the listing as a load observes it, and its
// other members are the unconverted snapshot, which the earlier release's are but for the
// descriptor, here that release's version-2 one, and the cedar member it does not write.
func CommitMainHead(ctx context.Context, t testing.TB, st *store.Store, probe policyrev.Head, configuration policy.Configuration, profiles policy.Profiles) policyrev.Head {
	t.Helper()
	candidate := MainCandidate(t, probe, configuration, profiles)
	head, err := st.CommitPolicyRevision(ctx, candidate)
	if err != nil {
		t.Fatalf("commit the earlier release's head: %v", err)
	}
	if head.Revision != 1 || head.SnapshotDigest != candidate.SnapshotDigest || head.DescriptorVersion != MainDescriptorVersion || head.ProfileGeneration != profiles.Generation() {
		t.Fatalf("the earlier release's head committed as revision %d, version %d, generation %d, digest %s; want revision 1 of an empty database, version %d, generation %d, digest %s",
			head.Revision, head.DescriptorVersion, head.ProfileGeneration, head.SnapshotDigest, MainDescriptorVersion, profiles.Generation(), candidate.SnapshotDigest)
	}
	return head
}

// MainCandidate is the revision the earlier release writes for profiles over probe's listing and
// configuration: its first one (CommitMainHead), and the one of a routine raise to profiles, whose
// digest differs from the head's by the generation and the file alone. A build that serves an
// unconverted store as that release does commits exactly this at such a raise.
func MainCandidate(t testing.TB, probe policyrev.Head, configuration policy.Configuration, profiles policy.Profiles) policyrev.Candidate {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(probe.Snapshot, &members); err != nil {
		t.Fatalf("read the probe's snapshot: %v", err)
	}
	var sources map[string]*mainSource
	if err := json.Unmarshal(members["sources"], &sources); err != nil || len(sources) == 0 {
		t.Fatalf("the probe's head records the sources %s (%v); the earlier release's digest is of the listing, so a head with none proves nothing", members["sources"], err)
	}
	descriptor, configurationDigest, err := configuration.DescriptorOf(MainDescriptorVersion)
	if err != nil {
		t.Fatalf("the version-%d descriptor: %v", MainDescriptorVersion, err)
	}
	members["descriptor"] = json.RawMessage(descriptor)
	delete(members, "cedar")
	snapshot, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	_, digest, err := policy.CanonicalDigest(struct {
		Generation    string                 `json:"profile_generation"`
		File          string                 `json:"profile_file_digest"`
		Configuration string                 `json:"configuration_digest"`
		Sources       map[string]*mainSource `json:"sources"`
	}{strconv.FormatInt(profiles.Generation(), 10), profiles.FileDigest(), configurationDigest, sources})
	if err != nil {
		t.Fatal(err)
	}
	return policyrev.Candidate{
		SnapshotDigest: digest, ProfileGeneration: profiles.Generation(), ProfileFileDigest: profiles.FileDigest(),
		ConfigurationDigest: configurationDigest, DescriptorVersion: MainDescriptorVersion, Snapshot: snapshot,
		Full: true, Started: time.Now(),
	}
}
