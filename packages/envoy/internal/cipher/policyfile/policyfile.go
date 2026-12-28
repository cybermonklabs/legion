// Package policyfile defines the JSON exchanged by Cipher's policy writers and readers.
package policyfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

const Format = "cipher-policy/1"

// File holds policy rows to put and keys to remove, or the rows exported at a revision.
type File struct {
	// The file format this file is written in, which is cipher-policy/1.
	Format string `json:"format"`
	// The policy revision these rows were exported at, a decimal string; absent in a file
	// proposing a change, which names its base revision on the change itself.
	Revision string `json:"revision,omitempty"`
	// The credential rows to write, each replacing the row of that name.
	Credentials []policyrev.CredentialRow `json:"credentials,omitempty"`
	// The profile rows to write, each replacing the row of that name. Cipher's own record of
	// what a profile was converted from is never carried here, in either direction.
	Profiles []policyrev.ProfileRow `json:"profiles,omitempty"`
	// The Cedar policies to write, each replacing the policy of that id.
	Policies []Policy `json:"policies,omitempty"`
	// The rows to take away, by key.
	Remove Remove `json:"remove,omitzero"`
}

// Policy leaves the effect and affected credentials to the write service to derive.
type Policy struct {
	// The policy's id, which its author chooses and no later change may alter.
	ID string `json:"id"`
	// The policy itself, in Cedar. The write path reads its effect and the credentials its
	// resource scope covers from this text, so neither is written here.
	Text string `json:"text"`
}

// Remove names the rows a change takes away, by key, beside the rows it writes.
type Remove struct {
	// The credentials to take away, by name.
	Credentials []string `json:"credentials,omitempty"`
	// The profiles to take away, by name.
	Profiles []string `json:"profiles,omitempty"`
	// The Cedar policies to take away, by id.
	Policies []string `json:"policies,omitempty"`
}

// Submission is a policy file as a caller proposes it, with how it arrived.
type Submission struct {
	File
	// How the change arrived: page, command, api or file. It is recorded with the change and
	// decides nothing.
	Via string `json:"via"`
}

// Change is a proposal with the report on which the browser's decision must be based.
type Change struct {
	// The change's own id, which its confirm URL and every later read name it by.
	ID uuid.UUID `json:"id"`
	// Where the change stands: pending, applied, withdrawn or expired.
	State string `json:"state"`
	// The person who proposed it, by login; only that person may confirm it.
	Author string `json:"author,omitempty"`
	// How it arrived: page, command, api or file.
	Via string `json:"via,omitempty"`
	// The policy revision it was proposed against, a decimal string. A confirmation is refused
	// once the head has moved past it.
	BaseRevision int64 `json:"base_revision,string"`
	// The head's revision when this answer was read, a decimal string, so a reader can tell that
	// the report is stale; absent where it was not read.
	CurrentRevision int64 `json:"current_revision,string,omitempty"`
	// The revision the change committed at, a decimal string; absent until it applies.
	AppliedRevision int64 `json:"applied_revision,string,omitempty"`
	// What the change writes and takes away, exactly as it was proposed.
	File File `json:"items,omitzero"`
	// The hash of the report below, which a confirmation and every approval must carry, so that
	// nobody decides on a report they did not see.
	ReportHash string `json:"report_hash"`
	// The dry run: what the change alters, the cases it was replayed over, and the counts of each
	// source read.
	Report json.RawMessage `json:"report"`
	// Where the author confirms the change in a browser, signed in to Cipher.
	ConfirmURL string `json:"confirm_url"`
	// The owners the change still waits for, by owner: a person's email or group:<email>.
	OwnersWaiting []string `json:"owners_waiting"`
	// When the change stops being confirmable, after which its report no longer describes what
	// it read; absent where it has none.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// The approvals the change holds so far.
	Approvals []Approval `json:"approvals,omitempty"`
}

// Approval is one owner's word on a change, recorded with the report it was given on.
type Approval struct {
	// The owner this approval answers for: a person's email or group:<email>.
	Owner string `json:"owner"`
	// The person who gave it, by login, which for a group owner is the member who approved.
	Approver string `json:"approver"`
	// The hash of the report they approved on; an approval of an earlier report counts for
	// nothing.
	ReportHash string `json:"report_hash"`
	// When it was given.
	At time.Time `json:"at"`
}

// ErrChangeNotFound is the one answer a viewer gets for a change that is not theirs and for an id
// that does not exist, so neither tells them the other happened.
var ErrChangeNotFound = errors.New("policy change not found")

// Decode reads an input or export file, without the API submission's via field.
func Decode(r io.Reader) (File, error) {
	var file File
	if err := decode(r, &file); err != nil {
		return File{}, err
	}
	file.dropNullPrivateKinds()
	if err := file.validate(); err != nil {
		return File{}, err
	}
	if err := file.canonicalProfiles(); err != nil {
		return File{}, err
	}
	return file, nil
}

// DecodeSubmission reads the launcher API's input, which cannot claim to be a browser submission.
func DecodeSubmission(r io.Reader) (Submission, error) {
	var sub Submission
	if err := decode(r, &sub); err != nil {
		return Submission{}, err
	}
	sub.File.dropNullPrivateKinds()
	if err := sub.File.validate(); err != nil {
		return Submission{}, err
	}
	if err := sub.File.canonicalProfiles(); err != nil {
		return Submission{}, err
	}
	if sub.Revision != "" {
		return Submission{}, errors.New("revision belongs only in an export")
	}
	switch sub.Via {
	case "api", "command", "file":
		return sub, nil
	default:
		return Submission{}, errors.New("via must be api, command, or file")
	}
}

// dropNullPrivateKinds reads a profile whose private_kind is the JSON value null as one with no
// private kind at all, which is what null means there. A row is compared and hashed with the
// member absent (policyrev.ProfileRow omits it only while it is empty), and the store keeps none
// as SQL null, so a proposal that kept the null would differ from the row it becomes: its digest
// would move with no rule changed, and the revision it commits would not be the one the next load
// recomputes.
func (f *File) dropNullPrivateKinds() {
	for i := range f.Profiles {
		if bytes.Equal(bytes.TrimSpace(f.Profiles[i].PrivateKind), []byte("null")) {
			f.Profiles[i].PrivateKind = nil
		}
	}
}

// canonicalProfiles puts each profile in the form the conversion writes, and refuses one that names
// a field no column knows (policy.CanonicalProfileRow). The file's own read does not: a column is raw
// JSON to this package's types, which declare no name inside one.
func (f *File) canonicalProfiles() error {
	for i, row := range f.Profiles {
		canonical, err := policy.CanonicalProfileRow(row)
		if err != nil {
			return fmt.Errorf("read policy file: profiles.%d (%q): %w", i, row.Name, err)
		}
		f.Profiles[i] = canonical
	}
	return nil
}

// decode reads the one JSON object r holds into dst, each name in it written exactly and once.
func decode(r io.Reader, dst any) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("read policy file: %w", err)
	}
	if err := policy.DecodeExact("", raw, dst); err != nil {
		return fmt.Errorf("read policy file: %w", err)
	}
	return nil
}

// legacyTag is whether name is a tag a credential row carries over from the secret store, which is
// each one the conversion writes. The row holds them as a map, where a decode finds no name unknown.
func legacyTag(name string) bool {
	switch name {
	case policy.TagType, policy.TagProxy, policy.TagProxyNarrowed, policy.TagDefaultGrant, policy.TagSupersededBy, policy.TagGuidance:
		return true
	default:
		return false
	}
}

func (f File) validate() error {
	if f.Format != Format {
		return fmt.Errorf("format must be %q", Format)
	}
	if f.Revision != "" {
		n, err := strconv.ParseInt(f.Revision, 10, 64)
		if err != nil || n < 1 || strconv.FormatInt(n, 10) != f.Revision {
			return errors.New("revision must be a positive decimal revision number")
		}
	}
	for i, row := range f.Credentials {
		for _, name := range slices.Sorted(maps.Keys(row.Attributes.Legacy)) {
			if !legacyTag(name) {
				return fmt.Errorf("read policy file: unknown field %q in credentials.%d.attributes.legacy", name, i)
			}
		}
	}
	// The conversion alone records a profile's provenance, and it is evidence that a live grant
	// may keep its fingerprint, never permission for anything. A file that carried it would let
	// its author hand one profile's continuity to another, so a file naming either is refused
	// rather than silently stripped: the author meant something by it, and it cannot be had.
	for _, p := range f.Profiles {
		if p.ConvertedDigest != "" || p.ConvertedContent != "" {
			return fmt.Errorf("profile %q names converted_digest or converted_content, which only the conversion records", p.Name)
		}
	}
	return nil
}

// ForExport is the file as an owner reads it: the conversion's provenance is Cipher's own record
// of what a profile was converted from, so it is not shown and cannot be sent back.
//
// Each credential's address and App id are shown to everybody who may read the policy. The checked
// writer relies on that: it says of an edit of a held row whether it matches the store before it
// knows whose row it is (policywrite's storeFacts), which tells nobody more than this file does. A
// change that hides them here must reorder that check.
func (f File) ForExport() File {
	profiles := make([]policyrev.ProfileRow, len(f.Profiles))
	copy(profiles, f.Profiles)
	for i := range profiles {
		profiles[i].ConvertedDigest, profiles[i].ConvertedContent = "", ""
	}
	f.Profiles = profiles
	return f
}

// IsGitHubAppPolicyTag reports whether the policy store, not the secret store, owns this tag.
func IsGitHubAppPolicyTag(name string) bool {
	switch name {
	case "owner", "tier", "requesters", "dispatch-project", "project-channels", "judge", "max-grant", "admin":
		return true
	default:
		return false
	}
}
