// packages/envoy/internal/cipher/secrets/metadata.go
// What a release learns of a type secret's value without minting from it. A session's release of
// a name behind the airlock hands the session placeholders and no value, so it needs to know which
// slots the value would fill and nothing else: each minter answers that through a Metadata method
// beside its Mint, which makes every refusal its Mint makes before it asks an upstream for a
// token, and asks no upstream for a credential. The airlock's proxy mints the value itself when it
// first carries a call of the grant (requests' AirlockValues).
package secrets

import (
	"sync"
	"time"
)

// Installation is one GitHub App installation a release selected for an account in effect: the
// account as GitHub names it (its login, or an enterprise's slug, or the login a
// github-installations minter stored) and the installation's id. Neither is a secret. It travels
// beside the token or the placeholder of that installation's slot, so what spends the slot knows
// which installation it spends: an account name is no substitute, since one account can hold more
// than one installation and an account's name can change.
type Installation struct {
	Account string
	ID      int64
}

// Metadata is what a minter's Metadata answers for one release: what the release would mint,
// without minting it.
type Metadata struct {
	// Installations is, for a github-app, github-app-kms or github-installations profile of
	// installation tokens, each installation the release would mint or serve a token of, in account
	// order, as Mint selects them; nil for every other type and for an App's own JSON Web Token.
	Installations []Installation
	// Accounts and LeftOut are Minted's: every account those installations are on, lowercased and
	// sorted, and for each of them every entry the cut of the profile's permissions to what the
	// installation holds leaves out.
	Accounts []string
	LeftOut  map[string][]string
	// Azure is an azure-login value's tenant and client ids, read from the stored value alone
	// (ParseValue): the projected token the release would carry is not read. It is zero for every
	// other type.
	Azure AzureLoginValue
	// CheckMints says the release's provider check cannot be made from this metadata: a github-app
	// or github-app-kms profile of installation tokens whose scope names repositories, since GitHub
	// says whether an installation reaches a repository only by answering a token request for it
	// (its 422). Such a release mints once, as Mint mints, and hands the value it minted on rather
	// than discarding it (requests' HandedValues).
	CheckMints bool
	// Listed is the App's installations listing, every page of it, where a GitHub App's metadata
	// read (GitHubApp.Metadata, MetadataKMS) listed them from GitHub for this release, and nil where
	// it answered from the listing it held or listed nothing. A release whose check must mint hands
	// it to that mint (MintRequest.Listed), so the one release lists the App's installations once.
	Listed *InstallationListing
}

// InstallationListingLife is how long a GitHub App's metadata read (GitHubApp.Metadata,
// MetadataKMS) answers from an App's installations listing before it lists them again: ten
// minutes. A listing read exactly this long ago is read again. A release that needs an
// installation the held listing does not show, of an account in effect, lists them again at once,
// whatever the listing's age (GitHubApp.Metadata, MetadataKMS), so an App installed on a new
// account is seen at that account's first release.
const InstallationListingLife = 10 * time.Minute

// InstallationListings holds the last installations listing of each GitHub App that
// GitHubApp.Metadata or MetadataKMS read, by App id, for InstallationListingLife: the one metadata
// cache of the process, which every copy of the minter shares through the pointer, as it shares
// its Retry. It holds one listing per App the broker serves, replaced at each read, and no
// credential: a listing names installations, accounts and permissions. Its zero value is ready to
// use, and a nil one holds nothing, so every metadata read lists the App's installations.
type InstallationListings struct {
	mu   sync.Mutex
	apps map[string]installationListing
}

// installationListing is one App's listing and the moment it was read.
type installationListing struct {
	read          time.Time
	installations []githubInstallation
}

// InstallationListing is one GitHub App's installations listing, every page of it, as
// GitHubApp.Metadata or MetadataKMS read it from GitHub for one release (Metadata.Listed), for that
// release's mint to take (MintRequest.Listed). It names installations, accounts and permissions,
// and no credential, and only the GitHub App minters (Mint, MintKMS) read it.
type InstallationListing struct {
	appID         string
	installations []githubInstallation
}

// of is the listing l holds of appID's installations, and false for none: a nil listing, or one of
// another App.
func (l *InstallationListing) of(appID string) ([]githubInstallation, bool) {
	if l == nil || l.appID != appID {
		return nil, false
	}
	return l.installations, true
}

// held is appID's listing while it is younger than InstallationListingLife at now, and false
// once it is that old or for an App with none.
func (l *InstallationListings) held(appID string, now time.Time) ([]githubInstallation, bool) {
	if l == nil {
		return nil, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	listing, ok := l.apps[appID]
	if !ok || !now.Before(listing.read.Add(InstallationListingLife)) {
		return nil, false
	}
	return listing.installations, true
}

// keep holds installations as appID's listing, read at read, in place of the one held before.
// The slice is never written to after this: every reader selects from it and copies what it
// keeps.
func (l *InstallationListings) keep(appID string, read time.Time, installations []githubInstallation) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.apps == nil {
		l.apps = map[string]installationListing{}
	}
	l.apps[appID] = installationListing{read: read, installations: installations}
}
