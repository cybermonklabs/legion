package policy_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// descriptorV2Fixture is the configuration the two literals below describe, with each set-like
// input given unsorted and with a duplicate, so the literals pin what Resolved writes as well.
// Every member but the second prefixes and the key selection takes a value of its own, and both
// lists of the github_app field are non-empty, which is what a version-2 descriptor holds and a
// version-3 one does not.
func descriptorV2Fixture() policy.Configuration {
	return policy.Configuration{
		StoreProvider:            "memory",
		Prefix:                   "fixture/",
		SourcePrefix:             "memory:fixture/",
		RegisteredServices:       []string{"worker", "reader", "worker"},
		ServiceAccounts:          map[string]string{"KEY": "fixture-reader@fixture-project.iam.gserviceaccount.com"},
		AzureLoginSecret:         "AZURE_LOGIN",
		ProjectChecks:            true,
		UppercaseNamesOff:        true,
		ServiceEnrollers:         map[string]string{"launcher": "worker"},
		SignInOff:                true,
		GitHubAppFieldOff:        true,
		GitHubAppFieldRequesters: []string{"zeta-service", "ada@example.com"},
		GitHubAppFieldSecrets:    []string{"ZETA_KEY", "ALPHA_KEY", "ZETA_KEY"},
	}
}

// descriptorV1Inputs and descriptorV2Inputs are the inputs object of that configuration at each
// version, written out rather than computed, so a change of the member set of a version this build
// no longer writes fails here. No build in reach writes a version-1 descriptor, so its literal is
// the only record of that member set; the version-2 line a real version-2 build printed is
// recorded beside the cipherd tests (testdata/descriptor-v2-c73d1b57245.json), which read it.
const (
	descriptorV1Inputs = `{"github_app_field_off":true,` +
		`"github_app_field_requesters":["ada@example.com","zeta-service"],` +
		`"github_app_field_secrets":["ALPHA_KEY","ZETA_KEY"],` +
		`"key_selection":"","prefix":"fixture/","project_checks":true,` +
		`"registered_services":["reader","worker"],"second_prefix":"","second_source_prefix":"",` +
		`"service_accounts":{"KEY":"fixture-reader@fixture-project.iam.gserviceaccount.com"},` +
		`"service_enrollers":{"launcher":"worker"},"signin_off":true,` +
		`"source_prefix":"memory:fixture/","store_provider":"memory","uppercase_names_off":true}`
	descriptorV2Inputs = `{"azure_login_secret":"AZURE_LOGIN","github_app_field_off":true,` +
		`"github_app_field_requesters":["ada@example.com","zeta-service"],` +
		`"github_app_field_secrets":["ALPHA_KEY","ZETA_KEY"],` +
		`"key_selection":"","prefix":"fixture/","project_checks":true,` +
		`"registered_services":["reader","worker"],"second_prefix":"","second_source_prefix":"",` +
		`"service_accounts":{"KEY":"fixture-reader@fixture-project.iam.gserviceaccount.com"},` +
		`"service_enrollers":{"launcher":"worker"},"signin_off":true,` +
		`"source_prefix":"memory:fixture/","store_provider":"memory","uppercase_names_off":true}`
)

// descriptorV3Members is every member a version-3 descriptor holds: version 2's, without the two
// lists of the github_app field, which this build reads for the conversion alone.
var descriptorV3Members = []string{
	"azure_login_secret", "github_app_field_off", "key_selection", "prefix", "project_checks",
	"registered_services", "second_prefix", "second_source_prefix", "service_accounts",
	"service_enrollers", "signin_off", "source_prefix", "store_provider", "uppercase_names_off",
}

// TestDescriptorV2StillRecomputes: this build recomputes the descriptor of every version it reads,
// versions 1 and 2 among them, so a gate, a `policy-config` reader and a broker at a version-2 head
// still compute the digest that head carries. A member a later version removed stays in
// Configuration for exactly that reason (membersRemoved): a version this build no longer writes
// holds it, and dropping it from the type would leave every earlier version's digest unrecomputable.
//
// The expected bytes are written out, not computed with Inputs or DescriptorOf, so this test fails
// for a build whose member set has moved rather than agreeing with it. Its control is the same
// configuration with one requester changed: that must move the version-2 digest and that one
// member, and leave the version-3 digest alone, so a build that held the member in no version, or
// in every version, fails here.
func TestDescriptorV2StillRecomputes(t *testing.T) {
	t.Parallel()
	c := descriptorV2Fixture()
	for _, row := range []struct {
		version int
		inputs  string
	}{{1, descriptorV1Inputs}, {2, descriptorV2Inputs}} {
		want := fmt.Sprintf(`{"descriptor_version":%d,"inputs":%s}`, row.version, row.inputs)
		sum := sha256.Sum256([]byte(want))
		data, digest, err := c.DescriptorOf(row.version)
		if err != nil {
			t.Fatalf("DescriptorOf(%d): %v", row.version, err)
		}
		if string(data) != want {
			t.Fatalf("the descriptor of version %d is\n%s\nwant the bytes a build of that version wrote\n%s", row.version, data, want)
		}
		if got, expected := digest, "sha256:"+hex.EncodeToString(sum[:]); got != expected {
			t.Fatalf("the digest of version %d is %s, want %s, the hash of those bytes", row.version, got, expected)
		}
	}

	members, err := c.Inputs(policy.DescriptorVersion)
	if err != nil {
		t.Fatalf("Inputs(%d): %v", policy.DescriptorVersion, err)
	}
	if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, descriptorV3Members) {
		t.Fatalf("descriptor version %d holds %v, want %v: version 3 holds version 2's members but the two lists of the github_app field", policy.DescriptorVersion, got, descriptorV3Members)
	}

	control := c
	control.GitHubAppFieldRequesters = []string{"ada@example.com", "other-service"}
	for _, version := range []int{1, 2} {
		_, digest, err := control.DescriptorOf(version)
		if err != nil {
			t.Fatalf("the control's DescriptorOf(%d): %v", version, err)
		}
		_, was, err := c.DescriptorOf(version)
		if err != nil {
			t.Fatal(err)
		}
		if digest == was {
			t.Fatalf("the control, one requester changed, left the version %d digest %s; that version holds github_app_field_requesters, so it must move", version, digest)
		}
		before, err := c.Inputs(version)
		if err != nil {
			t.Fatal(err)
		}
		after, err := control.Inputs(version)
		if err != nil {
			t.Fatal(err)
		}
		var moved []string
		for name, value := range before {
			if other, held := after[name]; !held || !bytes.Equal(value, other) {
				moved = append(moved, name)
			}
		}
		if len(after) != len(before) || !slices.Equal(moved, []string{"github_app_field_requesters"}) {
			t.Fatalf("the control moved %v of version %d's %d members, now %d; want github_app_field_requesters alone", moved, version, len(before), len(after))
		}
	}
	_, controlDigest, err := control.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	_, digest, err := c.Descriptor()
	if err != nil {
		t.Fatal(err)
	}
	if controlDigest != digest {
		t.Fatalf("the control moved the version %d digest to %s from %s; that version holds neither list, so no change of them moves it", policy.DescriptorVersion, controlDigest, digest)
	}
}
