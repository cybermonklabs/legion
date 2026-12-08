package record

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// AggregateApprover is not a person, group, or shared approver. The colon keeps it
// disjoint from both legacy GitHub logins and email logins.
const AggregateApprover = "broker:per-key"

// AggregateActor records the broker's assembly of already-approved constituents.
// It grants no authority to decide a constituent.
const AggregateActor = "broker:aggregate"

const keyedHeader = "agent-secrets-record/v2\n"

// KindReach is the frozen hosts and headers of the kind a requested name uses.
// Order and spelling are retained, as in request_secrets.airlock_kind.
type KindReach struct {
	Hosts   []string `json:"hosts"`
	Headers []string `json:"headers"`
}

// FrozenAuthority contains no credential value. Source includes the frozen type
// prefix when applicable; ProfileDigest is empty for an unprofiled stored value.
type FrozenAuthority struct {
	Source            string     `json:"source"`
	ProfileDigest     string     `json:"profile_digest"`
	Kind              *KindReach `json:"kind"`
	Target            Target     `json:"target"`
	GitHubAppField    bool       `json:"github_app_field"`
	GitHubAppReadOnly *bool      `json:"github_app_read_only"`
}

func (a FrozenAuthority) Equal(b FrozenAuthority) bool {
	if a.Source != b.Source || a.ProfileDigest != b.ProfileDigest || !a.Target.Equal(b.Target) || a.GitHubAppField != b.GitHubAppField || (a.GitHubAppReadOnly == nil) != (b.GitHubAppReadOnly == nil) {
		return false
	}
	if a.GitHubAppReadOnly != nil && *a.GitHubAppReadOnly != *b.GitHubAppReadOnly {
		return false
	}
	if a.Kind == nil || b.Kind == nil {
		return a.Kind == nil && b.Kind == nil
	}
	return slices.Equal(a.Kind.Hosts, b.Kind.Hosts) && slices.Equal(a.Kind.Headers, b.Kind.Headers)
}

func cleanField(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if ReasonRefuses(r) {
			return false
		}
	}
	return true
}

func (a FrozenAuthority) validate() error {
	if a.Source == "" || !cleanField(a.Source) || a.ProfileDigest != "" && !ValidID(a.ProfileDigest) {
		return errors.New("invalid frozen source or profile digest")
	}
	if a.Target.Account == "" && len(a.Target.Repositories) != 0 {
		return errors.New("repositories without a target account")
	}
	locations := a.Target.Locations()
	if err := validateLocations(locations); err != nil {
		return fmt.Errorf("frozen target: %w", err)
	}
	if !a.Target.Equal((AuthorizationDetail{Locations: locations}).Target()) {
		return errors.New("frozen target is not sorted and unique")
	}
	if a.GitHubAppField != (a.GitHubAppReadOnly != nil) {
		return errors.New("inconsistent legacy GitHub narrowing")
	}
	if a.Kind != nil {
		if len(a.Kind.Hosts) == 0 || len(a.Kind.Headers) == 0 {
			return errors.New("empty kind reach")
		}
		for _, words := range [][]string{a.Kind.Hosts, a.Kind.Headers} {
			for i, word := range words {
				if word == "" || !cleanField(word) || slices.Contains(words[:i], word) {
					return errors.New("invalid or duplicate kind reach")
				}
			}
		}
	}
	return nil
}

// KeyBinding freezes deterministic policy separately from a model's result.
// Automatic companions have an empty Approver; approval keys name their own owner.
type KeyBinding struct {
	Name      string          `json:"name"`
	Decision  string          `json:"decision"`
	Approver  string          `json:"approver"`
	Authority FrozenAuthority `json:"authority"`
}

// KeyRequest is the stable request/page record. Its keys cover the original
// signed object's names exactly. Later decisions never change this record.
type KeyRequest struct {
	Request         string       `json:"request"`
	Approver        string       `json:"approver"`
	Enrollment      Enrollment   `json:"enrollment"`
	LifetimeSeconds int          `json:"lifetime_seconds"`
	RulesVersion    string       `json:"rules_version"`
	ExpiresAt       time.Time    `json:"expires_at"`
	Keys            []KeyBinding `json:"keys"`
}

// ScopedKey is a decision on exactly one key, not a credential. The actor and
// terminal outcome are appended as credential_request_events, as for v1.
type ScopedKey struct {
	Request         string          `json:"request"`
	Parent          string          `json:"parent"`
	Name            string          `json:"name"`
	Approver        string          `json:"approver"`
	LifetimeSeconds int             `json:"lifetime_seconds"`
	Authority       FrozenAuthority `json:"authority"`
}

type ScopedReference struct {
	Name     string `json:"name"`
	RecordID string `json:"record_id"`
}

type AutomaticKey struct {
	Name      string          `json:"name"`
	Authority FrozenAuthority `json:"authority"`
}

// Aggregate binds all required positive decisions and the original automatic
// companions. It is the only v2 record that can back a grant.
type Aggregate struct {
	Request         string            `json:"request"`
	Parent          string            `json:"parent"`
	Approver        string            `json:"approver"`
	LifetimeSeconds int               `json:"lifetime_seconds"`
	Keys            []ScopedReference `json:"keys"`
	Automatic       []AutomaticKey    `json:"automatic"`
}

// KeyedBody is a tagged union. Exactly the payload selected by Mode is present.
// V1 Body and its canonical bytes remain independent and unchanged.
type KeyedBody struct {
	Mode      string      `json:"mode"`
	Request   *KeyRequest `json:"request,omitempty"`
	Scoped    *ScopedKey  `json:"scoped,omitempty"`
	Aggregate *Aggregate  `json:"aggregate,omitempty"`
}

func validKeyApprover(s string) bool {
	_, judge := JudgeLogin(s)
	return s != "" && s != AggregateApprover && !judge && s == CanonicalLogin(s) && cleanField(s)
}

func orderedName(name, previous string) bool {
	return name != "" && name > previous && cleanField(name)
}

// Validate checks the mode's exact shape. Signature and signed-name coverage are
// checked by ChainVerifier against the original request's creation time.
func (b KeyedBody) Validate() error {
	switch b.Mode {
	case "request":
		if b.Request == nil || b.Scoped != nil || b.Aggregate != nil {
			return errors.New("request mode needs only a request payload")
		}
		r := b.Request
		if r.Approver != AggregateApprover || r.Request == "" || !cleanField(r.Request) || !ValidLifetime(r.LifetimeSeconds) || r.ExpiresAt.IsZero() || r.ExpiresAt.Location() != time.UTC || r.ExpiresAt.Nanosecond() != 0 || !cleanField(r.RulesVersion) {
			return errors.New("invalid keyed request terms")
		}
		if r.Enrollment.Kind == "" || r.Enrollment.Kind == "-" || r.Enrollment.RuntimeID == "" || !cleanField(r.Enrollment.Kind) || !cleanField(r.Enrollment.RuntimeID) || !cleanField(r.Enrollment.Operator) || r.Enrollment.Slot != "" && (r.Enrollment.Kind != "pod" || !ValidSlot(r.Enrollment.Slot)) {
			return errors.New("invalid keyed enrollment")
		}
		previous, approvals := "", 0
		for _, k := range r.Keys {
			if !orderedName(k.Name, previous) {
				return errors.New("request keys must be sorted and unique")
			}
			previous = k.Name
			if err := k.Authority.validate(); err != nil {
				return err
			}
			switch k.Decision {
			case "automatic":
				if k.Approver != "" {
					return errors.New("automatic companion has an approver")
				}
			case "approval":
				if !validKeyApprover(k.Approver) {
					return errors.New("invalid scoped approver")
				}
				approvals++
			default:
				return errors.New("invalid deterministic keyed decision")
			}
		}
		if approvals == 0 {
			return errors.New("keyed request needs an approval key")
		}
	case "scoped-key":
		if b.Scoped == nil || b.Request != nil || b.Aggregate != nil {
			return errors.New("scoped-key mode needs only a scoped payload")
		}
		k := b.Scoped
		if !ValidID(k.Parent) || k.Request == "" || !cleanField(k.Request) || !orderedName(k.Name, "") || !validKeyApprover(k.Approver) || !ValidLifetime(k.LifetimeSeconds) {
			return errors.New("invalid scoped key terms")
		}
		return k.Authority.validate()
	case "aggregate":
		if b.Aggregate == nil || b.Request != nil || b.Scoped != nil {
			return errors.New("aggregate mode needs only an aggregate payload")
		}
		a := b.Aggregate
		if !ValidID(a.Parent) || a.Request == "" || !cleanField(a.Request) || a.Approver != AggregateApprover || !ValidLifetime(a.LifetimeSeconds) || len(a.Keys) == 0 {
			return errors.New("invalid aggregate terms")
		}
		previous := ""
		ids := make(map[string]bool, len(a.Keys))
		for _, k := range a.Keys {
			if !orderedName(k.Name, previous) || !ValidID(k.RecordID) || ids[k.RecordID] {
				return errors.New("aggregate keys must have sorted unique names and distinct record ids")
			}
			previous = k.Name
			ids[k.RecordID] = true
		}
		previous, approved := "", 0
		for _, k := range a.Automatic {
			if !orderedName(k.Name, previous) {
				return errors.New("automatic companions must be sorted and unique")
			}
			previous = k.Name
			if err := k.Authority.validate(); err != nil {
				return err
			}
			for approved < len(a.Keys) && a.Keys[approved].Name < k.Name {
				approved++
			}
			if approved < len(a.Keys) && a.Keys[approved].Name == k.Name {
				return errors.New("name is both automatic and approved")
			}
		}
	default:
		return errors.New("unknown keyed record mode")
	}
	return nil
}

// Canonical is a v2 header, one compact JSON object in declared struct-field
// order, and a final newline. No unknown, duplicate, or inapplicable field has a
// second encoding: ParseKeyedBody requires byte-for-byte reproduction.
func (b KeyedBody) Canonical() (string, error) {
	if err := b.Validate(); err != nil {
		return "", err
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	return keyedHeader + string(raw) + "\n", nil
}

func (b KeyedBody) ID() (string, error) {
	canonical, err := b.Canonical()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:]), nil
}

func ParseKeyedBody(canonical string) (KeyedBody, error) {
	raw, ok := strings.CutPrefix(canonical, keyedHeader)
	if !ok || !strings.HasSuffix(raw, "\n") {
		return KeyedBody{}, errors.New("canonical keyed body: bad header or terminator")
	}
	var body KeyedBody
	decoder := json.NewDecoder(strings.NewReader(strings.TrimSuffix(raw, "\n")))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		return KeyedBody{}, fmt.Errorf("canonical keyed body: %w", err)
	}
	back, err := body.Canonical()
	if err != nil {
		return KeyedBody{}, err
	}
	if back != canonical {
		return KeyedBody{}, errors.New("canonical keyed body: does not round-trip")
	}
	return body, nil
}

func VerifyKeyedBodyReproducesID(canonical, recordID string) (KeyedBody, error) {
	body, err := ParseKeyedBody(canonical)
	if err != nil {
		return KeyedBody{}, err
	}
	sum := sha256.Sum256([]byte(canonical))
	if hex.EncodeToString(sum[:]) != recordID {
		return KeyedBody{}, ErrBodyIDMismatch
	}
	return body, nil
}
