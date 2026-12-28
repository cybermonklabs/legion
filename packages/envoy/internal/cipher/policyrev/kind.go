package policyrev

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

var (
	// ErrKindMissing: the row names a kind that it does not hold and the profiles file does not
	// declare, so nothing says where its credential may go.
	ErrKindMissing = errors.New("the profile's proxy kind is neither in its row nor declared")
	// ErrKindAmbiguous: the row, its credential's proxy tag and the profiles file do not agree on
	// one kind that is this profile's.
	ErrKindAmbiguous = errors.New("the profile's proxy kind is ambiguous")
	// ErrKindInvalid: the row's own kind is not one complete kind as EncodePrivateKind writes it.
	ErrKindInvalid = errors.New("the profile's private proxy kind is invalid")
)

// PrivateKindName is the name of the kind of its own that the profile of name is served behind where
// a profiles file of no kinds gives it a proxy block: one lowercase word, as every kind's name is
// (proxyrules.Validate), and another one for each name a profile may hold, of either form
// (policy.NameToSlug), so no two profiles share a kind. A letter is itself lowercased, but q; an
// underscore is x; and q, x, each digit, a dot and a hyphen are q and one letter after it (qq, qx,
// qa for 0 to qj for 9, qk for a dot and ql for a hyphen), so DEEL_API_KEY is deelxapixkey, TOKEN_2
// is tokenxqc and github.a-b is githubqkaqlb. No uppercase name holds a dot or a hyphen, so no
// dotted name's kind is an uppercase name's. A character no name holds, which only a file
// policy.DecodeProfiles reads may give a name, is left out.
func PrivateKindName(name string) string {
	var b strings.Builder
	b.Grow(len(name) + 2)
	for _, c := range name {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		switch {
		case c == 'q' || c == 'x':
			b.WriteByte('q')
			b.WriteRune(c)
		case c >= 'a' && c <= 'z':
			b.WriteRune(c)
		case c == '_':
			b.WriteByte('x')
		case c >= '0' && c <= '9':
			b.WriteByte('q')
			b.WriteRune('a' + c - '0')
		case c == '.':
			b.WriteString("qk")
		case c == '-':
			b.WriteString("ql")
		}
	}
	return b.String()
}

// EncodePrivateKind is kind as ProfileRow.PrivateKind holds it. Every field is written, and the
// headers are the effective ones, so no default of a later binary changes a stored rule. A nil
// allow, any method and path, is written null, and an empty one, no path, is written [].
func EncodePrivateKind(kind proxyrules.Kind) (json.RawMessage, error) {
	kind.Headers = append([]string{}, kind.HeaderNames()...)
	kind.Variables = append([]string{}, kind.Variables...)
	if err := proxyrules.Validate(proxyrules.Rules{Kinds: []proxyrules.Kind{kind}}); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKindInvalid, err)
	}
	if err := proxyrules.CheckKind(kind); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKindInvalid, err)
	}
	return json.Marshal(kind)
}

// Kind is the proxy kind the profile is held to, or nil for a profile behind no proxy. It is the
// row's own PrivateKind, or the kind of declared that ProxyKind names. An error is never a profile
// without limits: its credential goes nowhere.
//
// sourceTag is the proxy tag of the row's credential, "" for none, which says where the credential
// may go whatever the profile says; it names a declared kind alone. declared is the kinds the
// profiles file declares (policy.Profiles.Kinds), never those it makes from proxy blocks, which go
// when the profile's entry leaves the file. The kind's own allow is not the profile's: Allow
// narrows either kind, and neither holds the other. A profile with a BindingAppID serves no
// credential, so it has no kind to ask for.
func (r ProfileRow) Kind(sourceTag string, declared []proxyrules.Kind) (*proxyrules.Kind, error) {
	ambiguous := func(why string) error {
		return fmt.Errorf("%w: profile %s names the kind %q, and %s", ErrKindAmbiguous, r.Name, r.ProxyKind, why)
	}
	private := r.PrivateKind
	if bytes.Equal(bytes.TrimSpace(private), []byte("null")) {
		private = nil
	}
	i := slices.IndexFunc(declared, func(k proxyrules.Kind) bool { return k.Name == r.ProxyKind })
	switch {
	case sourceTag != "" && sourceTag != r.ProxyKind:
		return nil, ambiguous(fmt.Sprintf("its credential's proxy tag names %q", sourceTag))
	case len(private) == 0 && r.ProxyKind == "":
		return nil, nil
	case len(private) == 0 && i < 0:
		return nil, fmt.Errorf("%w: profile %s names %q", ErrKindMissing, r.Name, r.ProxyKind)
	case len(private) == 0:
		return &declared[i], nil
	case sourceTag != "":
		return nil, ambiguous("its credential's proxy tag names it too, which no tag does for a private kind")
	case i >= 0:
		return nil, ambiguous("the profiles file declares it, while the row holds its own")
	}
	kind, err := decodePrivateKind(private)
	if err != nil {
		return nil, fmt.Errorf("profile %s: %w", r.Name, err)
	}
	if own := PrivateKindName(r.Name); kind.Name != r.ProxyKind || kind.Name != own {
		return nil, ambiguous(fmt.Sprintf("its row holds one named %q, where its own is %q", kind.Name, own))
	}
	return &kind, nil
}

// decodePrivateKind refuses anything but what EncodePrivateKind writes for the same kind, up to
// the order of its keys and its white space. A key that is absent, unknown or in another case
// would otherwise read as a default, and an absent allow as any method and path.
func decodePrivateKind(raw json.RawMessage) (proxyrules.Kind, error) {
	var kind proxyrules.Kind
	if err := json.Unmarshal(raw, &kind); err != nil {
		return kind, fmt.Errorf("%w: %w", ErrKindInvalid, err)
	}
	whole, err := EncodePrivateKind(kind)
	if err != nil {
		return kind, err
	}
	var held, want any
	if err := json.Unmarshal(raw, &held); err != nil {
		return kind, fmt.Errorf("%w: %w", ErrKindInvalid, err)
	}
	if err := json.Unmarshal(whole, &want); err != nil {
		return kind, fmt.Errorf("%w: %w", ErrKindInvalid, err)
	}
	if !reflect.DeepEqual(held, want) {
		return kind, fmt.Errorf("%w: a field is missing, unknown or not written in full", ErrKindInvalid)
	}
	return kind, nil
}
