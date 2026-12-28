package policy

import (
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// DecodeExact reads raw, one JSON value called name in a refusal, into into. It refuses a name into's
// type does not declare, one written in another case, and one written twice in an object, at any depth
// and inside a value into keeps as raw JSON, each with its path. Such a name is a limit its author
// believes is in force: read past, a misspelled repositories is no list of repositories, which is
// every repository of the installation. An empty name is a whole document, whose paths start inside it.
//
// The profiles file is read otherwise (decodeProfiles): it takes a name in any case and the last of
// two, as every release has.
func DecodeExact(name string, raw []byte, into any) error {
	err := jsonv2.Unmarshal(raw, into, json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false),
		jsonv2.RejectUnknownMembers(true), jsonv2.MatchCaseInsensitiveNames(false), jsontext.AllowDuplicateNames(false))
	path := func(pointer jsontext.Pointer) string {
		if name == "" || pointer == "" {
			return cmp.Or(name, dotted(pointer))
		}
		return name + "." + dotted(pointer)
	}
	in := func(pointer jsontext.Pointer) string {
		if at := path(pointer); at != "" {
			return " in " + at
		}
		return ""
	}
	var semantic *jsonv2.SemanticError
	var syntactic *jsontext.SyntacticError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &syntactic) && errors.Is(err, jsontext.ErrDuplicateName):
		return fmt.Errorf("field %q is written twice%s", syntactic.JSONPointer.LastToken(), in(syntactic.JSONPointer.Parent()))
	case errors.As(err, &semantic) && errors.Is(err, jsonv2.ErrUnknownName):
		return fmt.Errorf("unknown field %q%s", semantic.JSONPointer.LastToken(), in(semantic.JSONPointer.Parent()))
	case errors.As(err, &semantic):
		return fmt.Errorf("%s is not a %s%s", cmp.Or(path(semantic.JSONPointer), "the document"), semantic.GoType, because(semantic.Err))
	default:
		return fmt.Errorf("not one JSON value%s: %w", in(""), err)
	}
}

// decodeColumn reads raw, one JSON column of a profile row, into into (DecodeExact). An empty raw is
// the column's null, and leaves into as it is.
func decodeColumn(column string, raw json.RawMessage, into any) error {
	if len(raw) == 0 {
		return nil
	}
	return DecodeExact(column, raw, into)
}

// TokenRepositories is the repositories GitHub itself holds a token of row's profile to, and whether
// the profile's own release hands that token to the session, as one behind no proxy kind does. There
// are none for a profile with no list, whose token reaches every repository of its installations, for
// one that binds an App and serves no token, and for a row nobody can read, which is served to nobody.
func TokenRepositories(row policyrev.ProfileRow, credential policyrev.CredentialAttributes) (repositories []string, released bool) {
	if row.BindingAppID != "" {
		return nil, false
	}
	github, err := scopeOfRow(row)
	if err != nil || github == nil {
		return nil, false
	}
	// With no declared kind to find, a row that names one answers an error.
	kind, err := row.Kind(credential.Legacy[TagProxy], nil)
	return github.read().Repositories, kind == nil && err == nil
}

// NarrowedRepositories is those of listed, a profile's repositories, that a token narrowed to target
// reaches, as listed writes them: all of them for no target, those of its account for a target that
// names an account alone, and otherwise each one it names. A name matches without regard to case, as
// GitHub matches one. It is nil for a target that names an account or a repository listed does not
// hold. The decision on a grant and the scope its token is minted with (requests' gitHubScope) both
// come from here, so no token reaches a repository its grant was not decided at.
func NarrowedRepositories(listed []string, target record.Target) []string {
	if target.Account == "" {
		return listed
	}
	var narrowed []string
	if len(target.Repositories) == 0 {
		for _, repository := range listed {
			if owner, _, _ := githubname.SplitEntry(repository); owner == target.Account {
				narrowed = append(narrowed, repository)
			}
		}
		return narrowed
	}
	for _, entry := range target.Entries() {
		at := slices.IndexFunc(listed, func(repository string) bool { return strings.EqualFold(repository, entry) })
		if at < 0 {
			return nil
		}
		narrowed = append(narrowed, listed[at])
	}
	slices.Sort(narrowed)
	return slices.Compact(narrowed)
}

// CanonicalProfileRow is row as the conversion writes one: its GitHub scope in the one form the
// broker serves a scope in (GitHubBlock.read), the default value written, and an absent allow written
// null. A row a person writes is stored in that form, so a default left out and one written out are
// one row to the profile's fingerprint and to the check that a change changes something. It refuses a
// name no column knows (DecodeExact).
//
// It holds the names of PrivateKind alone, and leaves its text as it is. A kind not written in full is
// refused where it is read (policyrev.ProfileRow.Kind), and completing one here would store a limit
// its author never wrote.
func CanonicalProfileRow(row policyrev.ProfileRow) (policyrev.ProfileRow, error) {
	var github *GitHubBlock
	var allow []proxyrules.Allow
	var private *proxyrules.Kind
	if err := decodeColumn("github", row.GitHub, &github); err != nil {
		return row, err
	}
	if err := decodeColumn("allow", row.Allow, &allow); err != nil {
		return row, err
	}
	if err := decodeColumn("private_kind", row.PrivateKind, &private); err != nil {
		return row, err
	}
	var err error
	if row.GitHub, err = json.Marshal(github.read()); err != nil {
		return row, fmt.Errorf("github: %w", err)
	}
	if row.Allow, err = json.Marshal(allow); err != nil {
		return row, fmt.Errorf("allow: %w", err)
	}
	return row, nil
}
