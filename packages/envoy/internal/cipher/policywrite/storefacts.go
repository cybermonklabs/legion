package policywrite

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// StoredSecret is what the secret store holds for one credential name, read from its live listing.
type StoredSecret struct {
	// Owner is the secret's owner tag, which the creation rule reads.
	Owner string
	// StoreID is the address the secret is kept at and Type its secret type, each in the form a
	// credential row records. Both are "" for a secret the policy's tag rules refuse.
	StoreID, Type string
	// Proxy is the proxy kind the secret's own tag names, "" where it names none: with one, no
	// profile of the credential is served without that proxy.
	Proxy string
	// SupersededBy is the credential that has taken this secret's name over, by the secret's own tag,
	// and "" for a secret that keeps its name (policy.TagSupersededBy).
	SupersededBy string
	// AppID reads the App id the stored value names, "" where it names none. It reads the value, so
	// it is asked only for a change that writes an App id.
	AppID func(ctx context.Context) (string, error)
}

// StoredCredential answers the stored secret of a credential name. A name the store does not hold
// answers found false.
type StoredCredential func(ctx context.Context, credential string) (secret StoredSecret, found bool, err error)

// StoredSecretOf is the StoredCredential of a deployment: what loader's store lists for the name at
// the moment it is asked, and never a copy, with the App id read from the value through values.
func StoredSecretOf(loader policy.Loader, values secretstore.Reader) StoredCredential {
	return func(ctx context.Context, credential string) (StoredSecret, bool, error) {
		lookup, err := loader.LoadOne(ctx, credential)
		if err != nil {
			return StoredSecret{}, false, err
		}
		if lookup.Reason == policy.ReasonAbsent {
			return StoredSecret{}, false, nil
		}
		secretType, address, _, err := policy.ParseTypeSource(lookup.Secret.Source)
		if err != nil {
			return StoredSecret{}, false, err
		}
		return StoredSecret{
			Owner:   cmp.Or(lookup.Secret.Owner, lookup.Owner),
			StoreID: address, Type: secretType, Proxy: lookup.Secret.Proxy, SupersededBy: lookup.SupersededBy(),
			AppID: func(ctx context.Context) (string, error) {
				if !policy.ActsAsGitHubApp(secretType) {
					return "", nil
				}
				value, err := values.Read(ctx, address, secretstore.ReadOptions{})
				if errors.Is(err, secretstore.ErrValueNotText) {
					return "", nil
				}
				if err != nil {
					return "", err
				}
				value, _ = policy.TrimLineEnding(value)
				return secrets.GitHubAppID(secretType, value), nil
			},
		}, true, nil
	}
}

// confirmReads is what one confirmation read before its transaction, for the check inside it to use again.
type confirmReads struct {
	groups  record.Groups
	grouped bool                  // whether groups was read
	secrets map[string]storedRead // by credential name
}

type storedRead struct {
	secret StoredSecret
	found  bool
}

// keptReads marks a context that keeps what groups and storedSecret read.
type keptReads struct{}

// keepingReads has the check inside a confirmation's transaction use what the check before it read, so that
// it asks neither the secret store nor another connection of the pool (underTheHeadsLock).
func keepingReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, keptReads{}, &confirmReads{secrets: map[string]storedRead{}})
}

// storedSecret is the stored secret of a credential that a change writes a row of. A confirmation reads it
// once, before its transaction (keepingReads). Under the head's lock that read is the answer, and one that
// is missing there is an error: the store takes no lock of this transaction, so a second read would prove
// no more, and every decision would wait for it.
func (s *Service) storedSecret(ctx context.Context, credential string) (StoredSecret, bool, error) {
	var kept map[string]storedRead
	if reads, held := ctx.Value(keptReads{}).(*confirmReads); held {
		kept = reads.secrets
	}
	if read, held := kept[credential]; held {
		return read.secret, read.found, nil
	}
	if !readsGroups(ctx) {
		return StoredSecret{}, false, errors.New("it was not read before the policy head was locked")
	}
	if s.StoredSecret == nil {
		return StoredSecret{}, false, errors.New("the write path cannot read the secret store")
	}
	secret, found, err := s.StoredSecret(ctx, credential)
	if err != nil || kept == nil {
		return secret, found, err
	}
	if read := secret.AppID; read != nil {
		id, known := "", false
		secret.AppID = func(ctx context.Context) (string, error) {
			if known {
				return id, nil
			}
			if !readsGroups(ctx) {
				return "", errors.New("its App id was not read before the policy head was locked")
			}
			value, err := read(ctx)
			if err == nil {
				id, known = value, true
			}
			return value, err
		}
	}
	kept[credential] = storedRead{secret: secret, found: found}
	return secret, found, nil
}

// rowKind is the kind a credential row records for a secret of this type. The two types of a GitHub
// App are one kind, as the conversion writes them; which it is stays in the row's type tag.
func rowKind(secretType string) string {
	if policy.ActsAsGitHubApp(secretType) {
		return policy.TypeGitHubApp
	}
	return secretType
}

// storeFacts holds a person's file to the secret store. Where a credential's secret is kept, its
// type and the App it names are facts of the store and not policy: a person who could write them
// would point their own row at another owner's key, and nobody else would be asked, since the
// change touches their own credential alone.
//
// A row the revision holds keeps each fact, or takes what the store says now, so that the owner of
// a secret that really moved can bring its row up to date. A new row takes them from the stored
// secret of its name: a file that leaves one out is written with the store's, and one that names
// another is refused. A refusal names the field and no value of the store's: for a row the revision
// holds, it is answered before the author's right to the credential is known.
//
// A new credential takes no name that another credential's profile has, unless its stored secret says
// that this other one superseded it. The name would mean the profile where a person withholds it and the
// credential where its own profiles are decided, so the withheld credential would be released. A profile
// takes no credential's name for the same reason (ReasonProfileNameIsCredential).
func (s *Service) storeFacts(ctx context.Context, p *proposal, live index) ([]Problem, error) {
	var problems []Problem
	proposed := rowIndex(p.next).profiles
	for i, row := range p.change.Put.Credentials {
		held, exists := live.credentials[row.Name]
		secretType := row.Attributes.Legacy[policy.TagType]
		if exists && row.StoreID == held.StoreID && row.Attributes.Kind == held.Attributes.Kind &&
			row.Attributes.AppID == held.Attributes.AppID && secretType == held.Attributes.Legacy[policy.TagType] {
			continue
		}
		stored, found, err := s.storedSecret(ctx, row.Name)
		if err != nil {
			return nil, fmt.Errorf("read the stored secret of %s: %w", row.Name, err)
		}
		if !exists && !s.hooks.SkipStoredOwnerCheck {
			// Whose secret it is comes first, and created refuses a row that fails it. An author who
			// may not create the row would otherwise learn from this rule's answer whether a guess
			// of where another owner's key is kept was right.
			groups, err := s.groups(ctx)
			if err != nil {
				return nil, err
			}
			may, err := s.mayCreate(ctx, groups, row, stored, found, record.CanonicalLogin(p.change.Author))
			if err != nil {
				return nil, err
			}
			if !may {
				if p.notCreated == nil {
					p.notCreated = map[string]bool{}
				}
				p.notCreated[row.Name] = true
				continue
			}
		}
		if found && stored.StoreID == "" && !exists {
			problems = append(problems, problem("credential", row.Name, ReasonCredentialStoreFact,
				"its stored secret is one that Cipher refuses, so no row can be written from it"))
			continue
		}
		if profile, named := proposed[row.Name]; !exists && named && profile.Credential != row.Name && stored.SupersededBy != profile.Credential {
			problems = append(problems, problem("credential", row.Name, ReasonProfileNameIsCredential,
				"a profile of another credential has this name, and a name that is both means one row or the other, by the action asked: keep the secret under another name, or tag it superseded-by that credential"))
			continue
		}
		is := func(value string) func() (string, error) { return func() (string, error) { return value, nil } }
		for _, fact := range []struct {
			field, was string
			row        *string
			now        func() (string, error)
		}{
			{"store_id", held.StoreID, &row.StoreID, is(stored.StoreID)},
			{"kind", held.Attributes.Kind, &row.Attributes.Kind, is(rowKind(stored.Type))},
			{policy.TagType, held.Attributes.Legacy[policy.TagType], &secretType, is(stored.Type)},
			{"app_id", held.Attributes.AppID, &row.Attributes.AppID, func() (string, error) { return stored.AppID(ctx) }},
		} {
			if exists && *fact.row == fact.was {
				continue
			}
			now := ""
			if found {
				if now, err = fact.now(); err != nil {
					return nil, fmt.Errorf("read the stored secret of %s: %w", row.Name, err)
				}
			}
			if !exists && *fact.row == "" {
				*fact.row = now
			}
			switch {
			case !exists && now == "" && fact.field == "app_id" && policy.ActsAsGitHubApp(stored.Type):
				problems = append(problems, problem("credential", row.Name, ReasonCredentialStoreFact,
					"app_id cannot be read: the stored value names no GitHub App"))
			case !found || *fact.row != now:
				problems = append(problems, problem("credential", row.Name, ReasonCredentialStoreFact,
					"%s is a fact of the secret store and not of policy: leave it as it is, or write what the store holds now", fact.field))
			}
		}
		row.Attributes.Legacy = maps.Clone(row.Attributes.Legacy)
		if row.Attributes.Legacy == nil {
			row.Attributes.Legacy = map[string]string{}
		}
		if secretType != "" {
			row.Attributes.Legacy[policy.TagType] = secretType
		}
		if !exists {
			switch tag := row.Attributes.Legacy[policy.TagProxy]; {
			case tag == "" && stored.Proxy != "":
				row.Attributes.Legacy[policy.TagProxy] = stored.Proxy
			case tag != stored.Proxy:
				problems = append(problems, problem("credential", row.Name, ReasonCredentialStoreFact,
					"the proxy tag of a new credential is the one its stored secret has: leave it out"))
			}
		}
		p.change.Put.Credentials[i] = row
	}
	if len(problems) == 0 {
		p.next = applyChange(p.base, p.change)
	}
	return problems, nil
}

// unconvertedProblems refuses a row that puts a credential of a kind that no conversion has moved
// into the policy store. The profiles file and the secret's tags still decide such a credential, so
// its policies would decide nothing. The kind is the one the row is written with,
// which storeFacts has held to the secret store's. A row that keeps the kind its revision has is not
// moved by this change, and a new one its author may not create is refused for that alone.
func unconvertedProblems(p *proposal, live index) []Problem {
	kindOf := func(row policyrev.CredentialRow) string {
		return cmp.Or(row.Attributes.Legacy[policy.TagType], row.Attributes.Kind)
	}
	var problems []Problem
	for _, row := range p.change.Put.Credentials {
		held, exists := live.credentials[row.Name]
		if policy.ActsAsGitHubApp(kindOf(row)) || p.notCreated[row.Name] || exists && kindOf(row) == kindOf(held) {
			continue
		}
		problems = append(problems, problem("credential", row.Name, ReasonCredentialNotConverted,
			"the policy store decides GitHub Apps alone, and this credential is none: the profiles file and the tags of its stored secret decide it"))
	}
	return problems
}

const proxyTagWords = "the proxy tag says which proxy every profile of the credential is behind, and no change of a person moves it: leave it as it is"

// proxyFloor holds a credential's proxy tag to the one its row has. The tag says that no profile of
// the credential is served without that proxy, so a person who could write it would lift that limit.
// The row keeps it also where the secret store's own tag has changed since: whoever may write that
// tag is not whom the row was reviewed by.
//
// It runs after the profiles' own checks, which name the profile a new tag breaks.
func proxyFloor(change policyrev.PolicyChange, live index) []Problem {
	var problems []Problem
	for _, row := range change.Put.Credentials {
		held, exists := live.credentials[row.Name]
		if exists && row.Attributes.Legacy[policy.TagProxy] != held.Attributes.Legacy[policy.TagProxy] {
			problems = append(problems, problem("credential", row.Name, ReasonCredentialStoreFact, "%s", proxyTagWords))
		}
	}
	return problems
}
