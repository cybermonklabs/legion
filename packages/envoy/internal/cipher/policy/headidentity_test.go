package policy_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

func TestTheHeadIdentityHasExactlyNineCanonicalMembers(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.FixedZone("offset", 3600))
	head := policyrev.Head{Revision: 9223372036854775807, ProfileGeneration: 9223372036854775807, SnapshotDigest: "snapshot", ProfileFileDigest: "file", ConfigurationDigest: "configuration", DescriptorVersion: 1, ValidatedRevision: 9223372036854775807, ValidatedAt: at}
	for _, matching := range []bool{true, false} {
		if !matching {
			head.ValidatedRevision--
		}
		identity := policy.NewHeadIdentity(head)
		data, err := identity.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(data, &members); err != nil {
			t.Fatal(err)
		}
		if len(members) != 9 {
			t.Fatalf("identity has %d members: %s", len(members), data)
		}
		want := `{"configuration_digest":"configuration","descriptor_version":1,"identity_version":1,"profile_file_digest":"file","profile_generation":"9223372036854775807","revision":"9223372036854775807","snapshot_digest":"snapshot","validated_at":`
		if matching {
			want += `"2026-12-06T11:00:00Z","validated_revision":"9223372036854775807"}`
		} else {
			want += `null,"validated_revision":null}`
		}
		if string(data) != want {
			t.Fatalf("identity = %s, want %s", data, want)
		}
		if strings.Contains(string(data), "Snapshot") {
			t.Fatal("identity leaked a stored snapshot member")
		}
	}
}
