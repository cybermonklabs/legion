package policywrite

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// privateKind reads the proxy kind a written profile row is held to and holds it to what the
// resolver cannot know: that the kind is one proxyrules reads, that its ways suit the credential
// the profile is of, and that a profile does not lose the kind that limits where its credential
// goes. The resolver's own refusals — a kind nobody holds, a kind of another profile, a tag that
// disagrees, a kind not written in full — are turned into problems here and never repeated.
//
// It answers the row with its kind written as this store holds it, so that two files of the same
// meaning are one revision: JSONB answers a row's keys in its own order, and a file may write
// them in another.
func (s *Service) privateKind(row policyrev.ProfileRow, credential policyrev.CredentialRow, live index) (policyrev.ProfileRow, []Problem) {
	// A binding profile serves no credential, so it is held to no kind and asks the resolver for
	// none (policyrev.ProfileRow.Kind).
	if row.BindingAppID != "" {
		if len(row.PrivateKind) != 0 {
			return row, []Problem{problem("profile", row.Name, ReasonPrivateKindInvalid,
				"it binds App operations and holds a proxy kind of its own, and a binding profile serves no credential")}
		}
		return row, nil
	}
	sourceTag := credential.Attributes.Legacy[policy.TagProxy]
	// The credential's tag wins over the row's string (policy.ProfileKind), and the conversion
	// writes the kind it resolves into the row it stores (cedarconvert's addProfile). So a row
	// that names no kind of its own, under a credential whose tag names one, is stored as the
	// conversion would write it: here, before the row is read strictly, so that the identity, the
	// no-change test, the scope report and the export all see the row this store holds. A row
	// that names another kind than the tag is refused below, as the profiles file refuses it.
	if row.ProxyKind == "" && len(row.PrivateKind) == 0 && sourceTag != "" {
		row.ProxyKind = sourceTag
	}
	kind, err := row.Kind(sourceTag, s.kinds().Kinds())
	if err != nil {
		return row, []Problem{problem("profile", row.Name, reasonOfKindError(err), "%s", err.Error())}
	}
	if problems := s.keptItsKind(row, kind, credential, live); len(problems) != 0 {
		return row, problems
	}
	if kind == nil || len(row.PrivateKind) == 0 {
		return row, nil
	}
	if err := proxyrules.Validate(proxyrules.Rules{Kinds: []proxyrules.Kind{*kind}}); err != nil {
		return row, []Problem{problem("profile", row.Name, ReasonPrivateKindInvalid, "%s", err.Error())}
	}
	secretType := credentialType(credential)
	if way, ok := policy.WayOf(*kind, secretType); !ok {
		return row, []Problem{problem("profile", row.Name, ReasonPrivateKindWay,
			"a %s credential goes into a call by way %s, which this profile's own kind does not hold", secretType, wayNamed(way))}
	}
	written, err := policyrev.EncodePrivateKind(*kind)
	if err != nil {
		return row, []Problem{problem("profile", row.Name, ReasonPrivateKindInvalid, "%s", err.Error())}
	}
	row.PrivateKind = written
	return row, nil
}

// keptItsKind refuses a change that takes the proxy kind off a profile and puts none in its
// place, whether that kind was the row's own or one the profiles file declares. The converted
// permit of a proxied profile leaves out the test for project channels, because the proxy holds
// them (cedarconvert's principal condition), so a profile that lost its proxy would be released
// bare and would have lost that limit with it: the rules from before the conversion refuse exactly
// that case.
//
// A live row whose kind cannot be resolved was behind one that nobody can read now, such as a kind
// the profiles file stopped declaring. It is served to nobody, and its repair must name a kind: a
// repair that named none would release the credential bare, which it never was.
func (s *Service) keptItsKind(row policyrev.ProfileRow, kind *proxyrules.Kind, credential policyrev.CredentialRow, live index) []Problem {
	held, ok := live.profiles[row.Name]
	if !ok || kind != nil {
		return nil
	}
	was, err := held.Kind(credential.Attributes.Legacy[policy.TagProxy], s.kinds().Kinds())
	if err != nil {
		return []Problem{problem("profile", row.Name, ReasonPrivateKindRemoved,
			"the proxy kind it is behind cannot be read (%s), and this change leaves it behind none: its credential would be released with no limit on where it goes. Name the kind it is to be behind", err)}
	}
	if was == nil {
		return nil
	}
	return []Problem{problem("profile", row.Name, ReasonPrivateKindRemoved,
		"its last row is behind the proxy kind %s, and this change leaves it behind none: its credential would be released with no limit on where it goes. Keep that kind, or name another that its credential is already served behind", was.Name)}
}

// recreatedProblems is the rule of keptItsKind for a profile that was removed: written again under its
// name for the same credential, it stays behind a proxy kind if the last row it had was behind one.
// Otherwise a removal and a second change would release what one change may not. The name of a
// profile that another credential held says nothing about this one.
func (s *Service) recreatedProblems(ctx context.Context, p *proposal, live index) ([]Problem, error) {
	next := rowIndex(p.next)
	bare := map[string]policyrev.ProfileRow{}
	for _, row := range p.change.Put.Profiles {
		credential, held := next.credentials[row.Credential]
		if _, isLive := live.profiles[row.Name]; isLive || !held || row.BindingAppID != "" {
			continue
		}
		kind, err := row.Kind(credential.Attributes.Legacy[policy.TagProxy], s.kinds().Kinds())
		if err != nil {
			return []Problem{problem("profile", row.Name, reasonOfKindError(err), "%s", err.Error())}, nil
		}
		if kind == nil {
			bare[row.Name] = row
		}
	}
	if len(bare) == 0 {
		return nil, nil
	}
	past, err := store.ReadLastProfileRows(ctx, s.policyRows(ctx), slices.Sorted(maps.Keys(bare)))
	if err != nil {
		return nil, err
	}
	removed := index{profiles: map[string]policyrev.ProfileRow{}}
	for _, row := range past {
		if row.Credential == bare[row.Name].Credential {
			removed.profiles[row.Name] = row
		}
	}
	var problems []Problem
	for _, name := range slices.Sorted(maps.Keys(removed.profiles)) {
		problems = append(problems, s.keptItsKind(bare[name], nil, next.credentials[bare[name].Credential], removed)...)
	}
	return problems, nil
}

// reasonOfKindError is the rule the resolver's refusal belongs to, so that a reader is told which
// of them refused rather than only that something about the kind was wrong.
func reasonOfKindError(err error) string {
	switch {
	case errors.Is(err, policyrev.ErrKindMissing):
		return ReasonKindMissing
	case errors.Is(err, policyrev.ErrKindAmbiguous):
		return ReasonKindAmbiguous
	default:
		return ReasonPrivateKindInvalid
	}
}

// credentialType is the secret type of a credential row, as its legacy tag holds it and its kind
// says otherwise.
func credentialType(credential policyrev.CredentialRow) string {
	if secretType := credential.Attributes.Legacy[policy.TagType]; secretType != "" {
		return secretType
	}
	return credential.Attributes.Kind
}

func wayNamed(way string) string {
	if way == "" {
		return "of none"
	}
	return fmt.Sprintf("%q", way)
}
