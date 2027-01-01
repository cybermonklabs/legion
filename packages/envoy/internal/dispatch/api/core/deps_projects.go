package core

import "context"

type ProjectsDeps struct {
	Admins                   []string
	AccessAccounts           []ServiceSubject
	PrivacyStores            PrivacyStores
	PrivateSwitch            []string
	AwaitPrivateListed       func(ctx context.Context, project string) (visibility string, err error)
	ProjectRepositoryReaders []ServiceSubject
	SessionMoveConsumers     []ServiceSubject
	SessionMoveLegacy        SessionMoveLegacy
	ExclusionRosterReaders   map[string]string
	WorkspaceAddress         func(email string) bool
	PasskeyLinksAvailable    bool
	// UnregisteredRestricted reports whether a sign-in makes email, with no registration, a
	// restricted member: an address outside the Workspace under Google sign-in with a domain.
	UnregisteredRestricted func(email string) bool
	// RestrictedRemovalAvailable lets a registration's removal leave a restricted member, which
	// the production build refuses while restricted members are unavailable.
	RestrictedRemovalAvailable bool
}
