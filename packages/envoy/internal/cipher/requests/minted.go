package requests

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// MintedGrants reads one minted kind's grants from the table the kind keeps them in: by the
// placeholder's hash, for a proxy connection that presents it, and by id, for the proxy's read of
// its values. Each answers oauthstore.ErrMintedGrantNotLive for a grant no row holds and for one
// whose end the database's clock has passed.
type MintedGrants interface {
	MintedByPlaceholder(ctx context.Context, sha256Hex string) (oauthstore.MintedGrant, error)
	MintedByID(ctx context.Context, id string) (oauthstore.MintedGrant, error)
}

// MintedTokens mints a minted grant's access token for this broker pod, bound to the pod key whose
// RFC 7638 thumbprint jkt is, and ending with the grant. It answers
// oauthstore.ErrMintedGrantNotLive for a grant that has ended since it was read. *oauth.Provider is
// one.
type MintedTokens interface {
	MintGrantToken(ctx context.Context, grant oauthstore.MintedGrant, jkt string) (string, error)
}

// MintedKind is one capability the broker mints and holds behind a rules entry of kind dpop.
type MintedKind struct {
	// Name is the airlock name its grants hold: the profile whose dpop proxy block binds the
	// kind's host, and the variable a command finds the placeholder in.
	Name string
	// Word is the kind's word: its grants' placeholders open with placeholder.MintedPrefix(Word),
	// and their ids on the wire and in the proxy's lines with Word and a colon.
	Word string
	// Grants is the table the kind keeps its grants in.
	Grants MintedGrants
	// Entry is the digest of the kind's dpop entry under set and of the private destination
	// (config.MintedEntryDigest), and whether set serves the kind at all. It is read off the set
	// each connection and each read of values captured, never kept, since a profile generation this
	// process switches to can change or drop the entry. A grant made under another digest, by a
	// broker with another entry or destination on the same database, is no grant of this broker's,
	// and "" serves no grant; a kind set does not serve is one this broker does not have.
	Entry func(set *policy.Set) (digest string, served bool)
}

// entry is Entry, serving nothing for a kind this broker has no word, no grants or no entry of.
func (kind *MintedKind) entry(set *policy.Set) (digest string, served bool) {
	if kind == nil || kind.Grants == nil || kind.Entry == nil {
		return "", false
	}
	return kind.Entry(set)
}

// grantOfAnotherEntry is the refusal of a minted grant made under another entry digest than its
// kind's on this broker (oauthstore.MintedGrant.EntryDigest against MintedKind.Entry):
// another dpop block or another private destination, which would send the grant's token somewhere
// the broker that granted it would not; and of every grant of a kind this broker serves under no
// digest. It is ErrGrantNotLive to errors.Is, so the proxy answers it 407 GRANT_NOT_LIVE, with
// nothing forwarded, as it answers an ended grant, but in words of its own: ErrGrantNotLive's
// words, "grant is expired, revoked, or its session ended", say nothing true of a live grant this
// broker will not serve, and the command and a CI step's public log read the answer whole. It
// names no digest, profile or destination.
//
// The grant is refused, not ended: its row stays, and a pod whose digest is the grant's still
// serves it. A CI run's token is spent once, so ending the grant here would end its requests on
// the pods that agree with the grant too. During a roll that changes the block or the destination,
// pods of the old digest and of the new refuse each other's grants, in both directions, until the
// grant ends; the command takes the 407 as final, and its next attempt is granted under the digest
// of the pod it asks.
type grantOfAnotherEntry struct{}

func (grantOfAnotherEntry) Error() string {
	return "the grant is refused by this broker: it was made under another dpop block or private destination than this broker's, and it stays live for a broker of its own"
}

// Is makes the refusal ErrGrantNotLive to errors.Is, which every reader of a grant's refusal
// answers by: the proxy's 407 GRANT_NOT_LIVE with Cipher-Proxy-Forwarded: false, and the command's
// reading of that as final.
func (grantOfAnotherEntry) Is(target error) bool {
	return target == ErrGrantNotLive
}

// mintedKindOfPlaceholder is the kind whose placeholder presented is, and whether it is a minted
// grant's placeholder at all: one whose text after placeholder.Prefix holds a hyphen, which no
// placeholder of a secret's release does. A minted placeholder whose word no kind of this broker
// has answers ok with a nil kind, so it is refused rather than read as a release's.
func (m *Machine) mintedKindOfPlaceholder(presented string) (kind *MintedKind, ok bool) {
	rest, prefixed := strings.CutPrefix(presented, placeholder.Prefix)
	if !prefixed {
		return nil, false
	}
	word, _, minted := strings.Cut(rest, "-")
	if !minted {
		return nil, false
	}
	return m.mintedKind(word), true
}

// mintedKindOfGrant is the kind whose grant grantID names and the grant's own id, and whether it
// is a minted grant's id at all: Word, a colon and the id. A secret grant's id is a uuid, which
// holds no colon. A minted id whose word no kind of this broker has answers ok with a nil kind.
func (m *Machine) mintedKindOfGrant(grantID string) (kind *MintedKind, id string, ok bool) {
	word, id, minted := strings.Cut(grantID, ":")
	if !minted {
		return nil, "", false
	}
	return m.mintedKind(word), id, true
}

func (m *Machine) mintedKind(word string) *MintedKind {
	for i := range m.Minted {
		if m.Minted[i].Word == word {
			return &m.Minted[i]
		}
	}
	return nil
}

// liveMinted is the grant read answered as AirlockConnection and AirlockValues answer it: a grant
// no row holds, or one whose end has passed, is ErrGrantNotLive; and one made under another entry
// digest than digest, the kind's (MintedKind.Entry), or any grant of a kind this broker serves
// under no digest, is grantOfAnotherEntry, before anything is minted for it.
func liveMinted(digest string, grant oauthstore.MintedGrant, err error) (oauthstore.MintedGrant, error) {
	if errors.Is(err, oauthstore.ErrMintedGrantNotLive) {
		return oauthstore.MintedGrant{}, ErrGrantNotLive
	}
	if err != nil {
		return oauthstore.MintedGrant{}, err
	}
	if digest == "" || grant.EntryDigest != digest {
		return oauthstore.MintedGrant{}, grantOfAnotherEntry{}
	}
	return grant, nil
}

// mintedConnection authenticates under set by the hash of the presented password, without
// looking in the stored-secret table. A compact password carries the same
// random tail as the application placeholder, so the proxy restores the
// application prefix only after finding the live grant.
func (m *Machine) mintedConnection(ctx context.Context, set *policy.Set, kind *MintedKind, presented, tail string) (AirlockConnection, error) {
	digest, served := kind.entry(set)
	if !served {
		return AirlockConnection{}, ErrGrantNotLive
	}
	grant, err := kind.Grants.MintedByPlaceholder(ctx, placeholder.Hash(presented))
	if grant, err = liveMinted(digest, grant, err); err != nil {
		return AirlockConnection{}, err
	}
	held := presented
	if tail != "" {
		held = placeholder.MintedPrefix(kind.Word) + tail
	}
	expires := grant.ExpiresAt
	return AirlockConnection{
		GrantID: kind.Word + ":" + grant.ID, SessionID: grant.Session, CheckRunID: checkRunOf(grant), Minted: true, Expires: &expires,
		Names:  map[string]AirlockGrantName{kind.Name: {Slots: map[string]string{SlotValue: held}}},
		Policy: m.airlockPolicyOf(set),
	}, nil
}

// checkRunOf is the check run of the CI job a minted grant was made for, read from the run its
// claims carry (oauthwire.Claims.CI), which the store read through the one reader introspection
// reads a token's run with (oauthwire.ReadClaims), and "" for a grant that carries none: the
// connection's lines then name no check run, and nothing else of the grant changes.
func checkRunOf(grant oauthstore.MintedGrant) string {
	if grant.Claims.CI == nil {
		return ""
	}
	return grant.Claims.CI.CheckRunID
}

// mintedValues is AirlockValues for a minted grant, id its uuid, under set: the grant's token, which
// this pod mints for the grant now (MintedTokens), bound to the pod's own key (MintedKey), and which
// no table and no other pod holds. Its Expires is zero: the token ends with the grant, and the
// grant's end is what the proxy's read of the connection checks on every request, so a value the
// proxy holds needs no clock of its own. It answers beside it the policy version the proxy holds
// values against, which a minted grant does not read: a policy change makes the pod mint again,
// which costs one token and changes nothing of the grant.
func (m *Machine) mintedValues(ctx context.Context, set *policy.Set, kind *MintedKind, id string) (map[string]AirlockSecret, string, error) {
	digest, served := kind.entry(set)
	if !served || m.MintedTokens == nil || m.MintedKey == "" {
		return nil, "", ErrGrantNotLive
	}
	grant, err := kind.Grants.MintedByID(ctx, id)
	if grant, err = liveMinted(digest, grant, err); err != nil {
		return nil, "", err
	}
	token, err := m.MintedTokens.MintGrantToken(ctx, grant, m.MintedKey)
	if errors.Is(err, oauthstore.ErrMintedGrantNotLive) {
		return nil, "", ErrGrantNotLive
	}
	if err != nil {
		return nil, "", err
	}
	version := ""
	if set != nil {
		version = set.ValuesVersion()
	}
	return map[string]AirlockSecret{kind.Name: {Slots: map[string]string{SlotValue: token}}}, version, nil
}
