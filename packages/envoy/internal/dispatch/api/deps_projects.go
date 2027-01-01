package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type ProjectsDepsInput struct {
	Admins                   []string
	AccessAccounts           []core.ServiceSubject
	PrivacyStores            core.PrivacyStores
	PrivateSwitch            []string
	AwaitPrivateListed       func(ctx context.Context, project string) (visibility string, err error)
	ProjectRepositoryReaders []core.ServiceSubject
	SessionMoveConsumers     []core.ServiceSubject
	SessionMoveLegacy        core.SessionMoveLegacy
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
