package policy_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
)

// TestTheProfilesGenerationAndDigestAreRead: both readers of a profiles file, the boot's
// (ParseProfiles) and the one profiles check reads the file in force with (DecodeProfiles), keep
// the file's generation and the SHA-256 of its exact bytes, in bare hex. An absent generation is
// zero; an integer literal from 0 through PostgreSQL's bigint maximum is read exactly; null, a
// negative number, a string, a fraction, an exponent and a number past the maximum are refused
// naming the field. The zero Profiles, a deployment with no file, has generation zero and no
// digest.
// If this test fails because it is brittle, delete it.
func TestTheProfilesGenerationAndDigestAreRead(t *testing.T) {
	var none policy.Profiles
	if none.Generation() != 0 || none.FileDigest() != "" {
		t.Fatalf("the zero Profiles = generation %d, digest %q; want 0 and no digest", none.Generation(), none.FileDigest())
	}
	for _, parse := range []struct {
		name string
		read func([]byte) (policy.Profiles, error)
	}{{"parse", policy.ParseProfiles}, {"decode", policy.DecodeProfiles}} {
		for _, row := range []struct {
			value string
			valid bool
			want  int64
		}{
			{"", true, 0}, {"0", true, 0}, {"1", true, 1}, {"9223372036854775807", true, 9223372036854775807},
			{"null", false, 0}, {"-1", false, 0}, {`"1"`, false, 0}, {"1.5", false, 0}, {"1e1", false, 0}, {"9223372036854775808", false, 0},
		} {
			t.Run(parse.name+"/"+row.value, func(t *testing.T) {
				text := `{"profiles":[]}`
				if row.value != "" {
					text = `{"profiles":[],"generation":` + row.value + `}`
				}
				profiles, err := parse.read([]byte(text))
				if !row.valid {
					if err == nil || !strings.Contains(err.Error(), "generation") {
						t.Fatalf("generation %s = %v, want a refusal naming generation", row.value, err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				sum := sha256.Sum256([]byte(text))
				if got, want := profiles.FileDigest(), hex.EncodeToString(sum[:]); got != want {
					t.Fatalf("file digest = %q, want the bare hex SHA-256 of the exact bytes, %q", got, want)
				}
				if profiles.Generation() != row.want {
					t.Fatalf("generation = %d, want %d", profiles.Generation(), row.want)
				}
				spaced, err := parse.read([]byte(text + "\n"))
				if err != nil || spaced.FileDigest() == profiles.FileDigest() || spaced.Generation() != row.want {
					t.Fatalf("a newline after the object: digest %q (was %q), generation %d, %v; want another digest and the same generation", spaced.FileDigest(), profiles.FileDigest(), spaced.Generation(), err)
				}
			})
		}
	}
}
