package policy

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// namePattern is an uppercase name a session asks for: an environment variable's name. Its slug,
// the secret's name under the prefix, is its lowercase form with each underscore a hyphen.
var namePattern = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)

// labelPattern is one label of a dotted name: a lowercase letter, then lowercase letters, digits
// and single hyphens, the last of which is no hyphen.
var labelPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// MaxDottedName is the most characters a dotted name holds.
const MaxDottedName = 200

// ReasonNameKindMismatch: the first label of a dotted name is not the kind its secret's proxy tag
// names (TagProxy) or, for a profile, the kind its source's proxy tag names, or else its own proxy
// string. The first label of a dotted name is its kind, so github.legion is behind the kind
// github. A name behind no such kind takes no kind rule, the kind of its own that a file of no
// kinds serves a proxy block behind (policyrev.PrivateKindName) included, and an uppercase name has
// no label. Its detail names the label and the kind.
const ReasonNameKindMismatch = "name-kind-mismatch"

// ErrNameInvalid is a name no secret under the prefix can carry, so no lookup is made for it. Each
// refusal wraps it with the rule the name breaks, and never with the name or a part of it: a name
// is where a person who pasted a value in its place puts it.
var ErrNameInvalid = errors.New("not an agent secret name")

// The rules a name breaks, each ErrNameInvalid: errNameForm for a name of neither form, and the
// three rules of a dotted name (ParseDotted).
var (
	errNameForm     = fmt.Errorf("%w: it is neither an uppercase name (uppercase letters, digits and single underscores, starting with a letter) nor a dotted name (two or more labels joined by dots)", ErrNameInvalid)
	errDottedLabels = fmt.Errorf("%w: a dotted name is two or more labels joined by dots", ErrNameInvalid)
	errDottedLength = fmt.Errorf("%w: a dotted name is at most %d characters", ErrNameInvalid, MaxDottedName)
	errDottedLabel  = fmt.Errorf("%w: each label of a dotted name is lowercase letters, digits and single hyphens, starting with a letter and not ending in a hyphen", ErrNameInvalid)
)

// Dotted is a dotted name read into its labels: Kind, the first, which is the kind a proxy tag on
// its secret names (ReasonNameKindMismatch); Namespace, the second; and Rest, the labels after
// them, nil for a name of two labels.
type Dotted struct {
	Kind, Namespace string
	Rest            []string
}

// ParseDotted reads name as a dotted name: two or more labels (labelPattern) joined by ".", in
// MaxDottedName characters at most, such as github.legion or datadog.acme.read. Any other name is
// ErrNameInvalid, wrapped with the rule it breaks: fewer than two labels, more than MaxDottedName
// characters, or a label that is empty, holds an underscore or an uppercase letter, starts with a
// digit or a hyphen, or holds a hyphen at its end or two in a row.
func ParseDotted(name string) (Dotted, error) {
	if err := dottedFault(name); err != nil {
		return Dotted{}, err
	}
	kind, rest, _ := strings.Cut(name, ".")
	namespace, rest, more := strings.Cut(rest, ".")
	dotted := Dotted{Kind: kind, Namespace: namespace}
	if more {
		dotted.Rest = strings.Split(rest, ".")
	}
	return dotted, nil
}

// String is d as the name ParseDotted read it from: its labels joined by ".".
func (d Dotted) String() string {
	if len(d.Rest) == 0 {
		return d.Kind + "." + d.Namespace
	}
	return d.Kind + "." + d.Namespace + "." + strings.Join(d.Rest, ".")
}

// dottedFault is the rule name breaks as a dotted name, one of ParseDotted's three refusals, and
// nil for a dotted name. The length is weighed before the labels, so no label of a long text
// pasted as a name is matched.
func dottedFault(name string) error {
	switch {
	case !isDotted(name):
		return errDottedLabels
	case utf8.RuneCountInString(name) > MaxDottedName:
		return errDottedLength
	}
	for label := range strings.SplitSeq(name, ".") {
		if !labelPattern.MatchString(label) {
			return errDottedLabel
		}
	}
	return nil
}

// isDotted reports whether name, a name of either form, is of the dotted one: an uppercase name
// holds no dot.
func isDotted(name string) bool {
	return strings.Contains(name, ".")
}

// kindMismatch reports whether name breaks the kind rule (ReasonNameKindMismatch) behind kind, the
// kind a proxy tag or a profile's proxy string names and "" for none, and answers name's first
// label: a dotted name's first label is its kind, an uppercase name has no label, and a name behind
// no kind takes no kind rule.
func kindMismatch(name, kind string) (label string, mismatch bool) {
	label, _, dotted := strings.Cut(name, ".")
	return label, dotted && kind != "" && label != kind
}

// SlugToName is the name a session asks for the secret whose name under the prefix is slug. A slug
// that holds an underscore is a dotted name's, each underscore a dot (github_legion is
// github.legion), and any other slug an uppercase name's, uppercased with each hyphen an
// underscore (deel-api-key is DEEL_API_KEY); no uppercase name's slug holds an underscore, so a
// slug gives one name. It answers a text for every slug, which is a name only where NameToSlug
// maps it back to slug: a slug that holds an uppercase letter or a dot, two hyphens in a row, or
// a label of a dotted name that labelPattern refuses gives back no name, so no secret is taken for
// the one its slug would fold onto.
func SlugToName(slug string) string {
	if strings.Contains(slug, "_") {
		return strings.ReplaceAll(slug, "_", ".")
	}
	return strings.ToUpper(strings.ReplaceAll(slug, "-", "_"))
}

// NameToSlug is the secret's name under the prefix for name, SlugToName's inverse: an uppercase
// name's slug (namePattern), or a dotted name's (ParseDotted), its labels joined by underscores.
// Any other name is ErrNameInvalid: with the rule of a dotted name it breaks where it holds a dot,
// and otherwise naming both forms.
func NameToSlug(name string) (string, error) {
	switch {
	case namePattern.MatchString(name):
	case isDotted(name):
		if err := dottedFault(name); err != nil {
			return "", err
		}
	default:
		return "", errNameForm
	}
	return slugOf(name), nil
}

// NameOfSlug is the name a session asks for the secret whose name under the prefix is slug, and
// whether slug is the slug of a secret at all: ok is false where NameToSlug maps the name
// SlugToName gives back to another slug, so name is a text for no secret, which the policy load
// refuses as ReasonNameMalformed.
func NameOfSlug(slug string) (name string, ok bool) {
	name = SlugToName(slug)
	back, err := NameToSlug(name)
	return name, err == nil && back == slug
}

// DisplayName is the name a session asks for the secret whose whole store name is id, under
// prefix, of either form, or id itself when its name under the prefix gives back none
// (NameOfSlug; the broker refuses such a secret as name-malformed). Every store's names map back
// to a name the same way, from the prefix alone.
func DisplayName(prefix, id string) string {
	if name, ok := NameOfSlug(strings.TrimPrefix(id, prefix)); ok {
		return name
	}
	return id
}

// slugOf is the slug of name, a name of either form: a dotted name's with each dot an underscore,
// and an uppercase name's lowercased with each underscore a hyphen.
func slugOf(name string) string {
	if isDotted(name) {
		return strings.ReplaceAll(name, ".", "_")
	}
	return strings.ReplaceAll(strings.ToLower(name), "_", "-")
}

// sameName reports whether the broker takes a and b for one name. It looks a name up by its text, and
// folds a text onto another in two places: the slug a secret is stored under (slugOf) has no case and
// takes a hyphen for an underscore, and the kind of its own a profile is served behind
// (policyrev.PrivateKindName) has no case and leaves out a character no name holds. NameToSlug takes one
// text of each such pair at most, and a row of the policy store can hold any. An uppercase name and a
// dotted one are two names in both places, so github.acme is not GITHUB_ACME.
func sameName(a, b string) bool {
	return a == b || slugOf(a) == slugOf(b) || policyrev.PrivateKindName(a) == policyrev.PrivateKindName(b)
}
