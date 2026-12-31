// packages/envoy/internal/cipher/requests/airlock_slots.go
// The slots of a minted name behind the airlock, as a session's release learns them. The release
// hands the session placeholders and no value, so it calls no minter to learn which slots the value
// fills: it reads the name's type and non-secret metadata instead
// (Machine.Minters, airlockSlots). The proxy mints the value itself, once for each value generation
// of the grant on its pod, the first at the grant's first call there (AirlockValues, read by
// proxy's valuesFor), so a grant that no call uses costs no mint.
package requests

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// airlockSlots is a session's release of g, a granted name behind the airlock, served as served,
// for a session that acts for person (releasePerson), which only the userdata metadata reads. For a
// minted type it answers the slots the type's value would fill and the shape the session holds in
// its place, read from the type's metadata (Machine.Minters) with no minter called, and handled
// true. A name of no minted type is answered unhandled: its release reads the stored value as every
// release does, and takes the slots from that document's own fields (airlockSplitOf). So is a name
// whose source cannot be read, which that release refuses in its own words.
//
// The metadata read makes every refusal the type's minter makes before it asks an upstream for a
// credential, and its failure is answered as a failed mint (typeRefused): a release whose metadata
// GitHub did not answer, or answered in a form it cannot read, writes no placeholder and no
// grant.used row. GitHub says whether an installation reaches a repository the scope names only to
// a token request, so that refusal is the proxy's to answer, at the grant's first call.
func (m *Machine) airlockSlots(ctx context.Context, grantID string, checked grantRelease, g requestedSecret, served policy.Secret, person string) (released releasedName, handled bool, err error) {
	secretType, source, minted, err := m.readSource(g, served)
	if err != nil || !minted {
		return releasedName{}, false, nil
	}
	if err := m.azureApproval(g, served, secretType); err != nil {
		return releasedName{}, true, m.readFailed(grantID, checked.enrollmentID, g.name, err)
	}
	reader := m.Minters[secretType].Metadata
	if reader == nil {
		return releasedName{}, true, m.readFailed(grantID, checked.enrollmentID, g.name,
			fmt.Errorf("secret %s is a minted type %q, but this broker has no metadata reader for it", g.name, secretType))
	}
	request, scope, version, err := m.typeRequest(ctx, g, served, secretType, source, person)
	if err != nil {
		return releasedName{}, true, m.readFailed(grantID, checked.enrollmentID, g.name, err)
	}
	if err := m.checkLegacyOwnerDeadline(ctx); err != nil {
		return releasedName{}, true, err
	}
	metadata, err := reader(m.withReleaseMintSendCheck(ctx), request)
	if err != nil {
		return releasedName{}, true, m.readFailed(grantID, checked.enrollmentID, g.name, m.typeRefused(ctx, g.name, secretType, version, err))
	}
	released = releasedName{name: g.name, secretType: served.Type(), gitHubValue: gitHubValueOf(served), leftOut: metadata.LeftOut}
	if scope != nil {
		m.noteLeftOut(g.name, scope, secrets.Minted{Accounts: metadata.Accounts, LeftOut: metadata.LeftOut})
	}
	if released.split, err = metadataSplit(released.secretType, released.gitHubValue, metadata, placeholderExpiry(checked.expires, time.Now())); err != nil {
		return releasedName{}, true, fmt.Errorf("release %s behind the airlock: %w", g.name, err)
	}
	return released, true, nil
}

// placeholderDocumentLife is how long a document a session's release built from metadata says
// its placeholders last (its expires_at) for a grant that lasts until its session ends: one hour,
// the life GitHub gives an installation token, which is what a client of the minted document
// reads that field as. Such a client asks again within it, and the release it asks for mints
// nothing.
const placeholderDocumentLife = time.Hour

// placeholderExpiry is the expires_at a document built from metadata names (metadataSplit): the
// grant's end, when the placeholders in it stop opening anything, or placeholderDocumentLife from
// now for a grant with no end of its own. It is UTC to the whole second, as GitHub writes one.
func placeholderExpiry(grantEnds *time.Time, now time.Time) time.Time {
	if grantEnds != nil {
		return grantEnds.UTC().Truncate(time.Second)
	}
	return now.Add(placeholderDocumentLife).UTC().Truncate(time.Second)
}

// metadataSplit is the split of a minted type's name that a session's release learned from the
// name's type and its metadata alone (airlockSlots): the slots the proxy's own mint fills, each
// holding no value, and the shape the session holds, which is the minted document's with each
// slot's placeholder where the minted value's token would be. It reads the type and the profile's
// value form first, as airlockSplitOf does, so the slots are the ones that split of the minted
// value takes:
//
//   - an App's own JSON Web Token, a GitHub profile's bare token, and a value of every type whose
//     release is one string (google-login, google-service-account, anthropic-federation,
//     slack-login, userdata) are the value slot's placeholder alone; a bare token's slot names the
//     installation the metadata selected;
//   - a GitHub profile of installations is one slot per installation, under its account
//     (GitHubSlot), in the installations document a minter writes: each installation's
//     installation_id, the placeholder as its token, and expires as its expires_at;
//   - an azure-login is the federated token's slot, in the document its minter writes: the
//     tenant and client ids of the stored value, the placeholder as the federated token, and
//     expires as its expires_at.
func metadataSplit(secretType, gitHubValue string, metadata secrets.Metadata, expires time.Time) (airlockSplit, error) {
	switch {
	case policy.ServesGitHubTokens(secretType) && gitHubValue == githubname.ValueToken:
		split := valueSplit("")
		split.identify(gitHubValue, metadata.Installations)
		return split, nil
	case policy.ServesGitHubTokens(secretType) && gitHubValue != githubname.ValueApp:
		return installationsSplit(metadata.Installations, expires)
	case secretType == policy.TypeAzureLogin:
		return azureMetadataSplit(metadata.Azure, expires)
	default:
		return valueSplit(""), nil
	}
}

// installationsSplit renders the mint's document with empty tokens and splits it by the same
// rules as a minted value. The metadata must name at least one installation, and must not repeat
// an account key that the document's map would otherwise overwrite.
func installationsSplit(installations []secrets.Installation, expires time.Time) (airlockSplit, error) {
	if len(installations) == 0 {
		return airlockSplit{}, fmt.Errorf("%w: its metadata names no installation, which the airlock stands a placeholder in for", ErrAirlockValueShape)
	}
	document := secrets.GitHubInstallationsRelease{Installations: make(map[string]secrets.GitHubInstallationRelease, len(installations))}
	for _, installation := range installations {
		document.Installations[installation.Account] = secrets.GitHubInstallationRelease{InstallationID: installation.ID, ExpiresAt: expires}
	}
	if len(document.Installations) != len(installations) {
		return airlockSplit{}, fmt.Errorf("%w: its metadata repeats an installation owner, so one placeholder would stand for both", ErrAirlockValueShape)
	}
	value, err := document.Encode()
	if err != nil {
		return airlockSplit{}, err
	}
	return airlockSplitOf("", policy.TypeGitHubApp, githubname.ValueInstallations, value)
}

// azureMetadataSplit renders the mint's document with an empty token and applies the minted
// value's identity and slot checks.
func azureMetadataSplit(identity secrets.AzureLoginValue, expires time.Time) (airlockSplit, error) {
	value, err := (secrets.AzureLoginRelease{TenantID: identity.TenantID, ClientID: identity.ClientID, ExpiresAt: expires}).Encode()
	if err != nil {
		return airlockSplit{}, err
	}
	return airlockSplitOf("", policy.TypeAzureLogin, "", value)
}
