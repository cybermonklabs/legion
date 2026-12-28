package policy

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policyrev"
)

// HeadIdentityVersion is the identity_version this binary writes, and the newest it reads.
const HeadIdentityVersion = 1

// HeadIdentity is the nine-member identity_version 1 object. Bigints are exact decimal strings;
// the validation members are both null without an observation matching this revision. This is
// the object logged on adoption and printed by policy-head, not a digest recomputed by its reader.
type HeadIdentity struct {
	IdentityVersion     int     `json:"identity_version"`
	Revision            string  `json:"revision"`
	SnapshotDigest      string  `json:"snapshot_digest"`
	ProfileGeneration   string  `json:"profile_generation"`
	ProfileFileDigest   string  `json:"profile_file_digest"`
	ConfigurationDigest string  `json:"configuration_digest"`
	DescriptorVersion   int     `json:"descriptor_version"`
	ValidatedRevision   *string `json:"validated_revision"`
	ValidatedAt         *string `json:"validated_at"`
}

// headIdentityMembers are HeadIdentity's members, in declared order.
var headIdentityMembers = []string{"identity_version", "revision", "snapshot_digest", "profile_generation", "profile_file_digest",
	"configuration_digest", "descriptor_version", "validated_revision", "validated_at"}

// NewHeadIdentity copies the stored identity, freezing the validation pair at this read. A later
// validation of the same revision must not rewrite an adoption line.
func NewHeadIdentity(head policyrev.Head) HeadIdentity {
	identity := HeadIdentity{IdentityVersion: HeadIdentityVersion, Revision: head.RevisionString(), SnapshotDigest: head.SnapshotDigest,
		ProfileGeneration: strconv.FormatInt(head.ProfileGeneration, 10), ProfileFileDigest: head.ProfileFileDigest,
		ConfigurationDigest: head.ConfigurationDigest, DescriptorVersion: head.DescriptorVersion}
	if head.Revision != 0 && head.ValidatedRevision == head.Revision && !head.ValidatedAt.IsZero() {
		revision, at := head.RevisionString(), head.ValidatedAt.UTC().Format(time.RFC3339Nano)
		identity.ValidatedRevision, identity.ValidatedAt = &revision, &at
	}
	return identity
}

// Canonical is the shared RFC 8785 serialization, with exactly this type's nine members.
func (identity HeadIdentity) Canonical() ([]byte, error) { return CanonicalJSON(identity) }

// ParseHeadIdentity reads data as the identity Canonical writes, in any JSON layout: one object of
// exactly the nine members, each named once and of its type. identity_version and
// descriptor_version are integers from 1, and an identity_version newer than HeadIdentityVersion
// is refused as newer before its members are read, since a newer object may hold others. revision,
// profile_generation and validated_revision are base-10 strings from 0 through
// 9223372036854775807, PostgreSQL's bigint range, with no sign and no leading zero, the digests
// are strings, validated_at is an RFC 3339 UTC time as NewHeadIdentity writes it, and the
// validation pair is both null or both set. Each error names the member and never its value.
func ParseHeadIdentity(data []byte) (HeadIdentity, error) {
	if !jsontext.Value(data).IsValid(jsontext.AllowDuplicateNames(true)) {
		return HeadIdentity{}, errors.New("is not JSON")
	}
	if jsontext.Value(data).Kind() != '{' {
		return HeadIdentity{}, errors.New("is not one JSON object")
	}
	var object map[string]jsontext.Value
	if err := jsonv2.Unmarshal(data, &object); err != nil {
		return HeadIdentity{}, errors.New("names a member more than once")
	}
	var identity HeadIdentity
	if raw, held := object["identity_version"]; held {
		version, ok := VersionMember(raw)
		if !ok {
			return HeadIdentity{}, errors.New("identity_version is not a version, an integer from 1")
		}
		if version > HeadIdentityVersion {
			return HeadIdentity{}, fmt.Errorf("identity_version %d is newer than identity_version %d, the newest this binary reads: compare it with the image that wrote it", version, HeadIdentityVersion)
		}
		identity.IdentityVersion = version
	}
	for _, name := range slices.Sorted(maps.Keys(object)) {
		if !slices.Contains(headIdentityMembers, name) {
			return HeadIdentity{}, fmt.Errorf("holds %s, which is no member of the identity", name)
		}
	}
	for _, name := range headIdentityMembers {
		if _, held := object[name]; !held {
			return HeadIdentity{}, fmt.Errorf("has no %s, a member of the identity", name)
		}
	}
	var ok bool
	if identity.DescriptorVersion, ok = VersionMember(object["descriptor_version"]); !ok {
		return HeadIdentity{}, errors.New("descriptor_version is not a version, an integer from 1")
	}
	for _, member := range []struct {
		name  string
		field *string
	}{{"revision", &identity.Revision}, {"profile_generation", &identity.ProfileGeneration}} {
		if *member.field, ok = bigintString(object[member.name]); !ok {
			return HeadIdentity{}, fmt.Errorf("%s is not a base-10 string from 0 through 9223372036854775807", member.name)
		}
	}
	for _, member := range []struct {
		name  string
		field *string
	}{{"snapshot_digest", &identity.SnapshotDigest}, {"profile_file_digest", &identity.ProfileFileDigest}, {"configuration_digest", &identity.ConfigurationDigest}} {
		if *member.field, ok = jsonString(object[member.name]); !ok {
			return HeadIdentity{}, fmt.Errorf("%s is not a string", member.name)
		}
	}
	revision, at := object["validated_revision"], object["validated_at"]
	if revision.Kind() != 'n' {
		text, ok := bigintString(revision)
		if !ok {
			return HeadIdentity{}, errors.New("validated_revision is not null or a base-10 string from 0 through 9223372036854775807")
		}
		identity.ValidatedRevision = &text
	}
	if at.Kind() != 'n' {
		text, ok := jsonString(at)
		if parsed, err := time.Parse(time.RFC3339Nano, text); !ok || err != nil || parsed.UTC().Format(time.RFC3339Nano) != text {
			return HeadIdentity{}, errors.New("validated_at is not null or an RFC 3339 UTC time, as policy-head writes it")
		}
		identity.ValidatedAt = &text
	}
	if (identity.ValidatedRevision == nil) != (identity.ValidatedAt == nil) {
		return HeadIdentity{}, errors.New("validated_revision and validated_at are not both null or both set")
	}
	return identity, nil
}

// VersionMember is raw as a version member, an identity's identity_version or descriptor_version
// and a descriptor file's descriptor_version alike: an integer from 1, written with no sign,
// fraction, exponent or leading zero, that an int32 holds, as descriptor_version's column does.
func VersionMember(raw jsontext.Value) (int, bool) {
	if raw.Kind() != '0' {
		return 0, false
	}
	value, ok := canonicalDecimal(string(raw))
	if !ok || value < 1 || value > math.MaxInt32 {
		return 0, false
	}
	return int(value), true
}

// bigintString is raw as a bigint member: a JSON string holding a canonical decimal.
func bigintString(raw jsontext.Value) (string, bool) {
	text, ok := jsonString(raw)
	if !ok {
		return "", false
	}
	if _, ok := canonicalDecimal(text); !ok {
		return "", false
	}
	return text, true
}

// jsonString is raw as a JSON string.
func jsonString(raw jsontext.Value) (string, bool) {
	var text string
	if raw.Kind() != '"' || jsonv2.Unmarshal(raw, &text) != nil {
		return "", false
	}
	return text, true
}

// canonicalDecimal is text as strconv.FormatInt writes a value from 0 through
// 9223372036854775807: 0, or digits with no leading zero, and no sign.
func canonicalDecimal(text string) (int64, bool) {
	if text == "" || len(text) > 1 && text[0] == '0' {
		return 0, false
	}
	for _, c := range []byte(text) {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	value, err := strconv.ParseInt(text, 10, 64)
	return value, err == nil
}
