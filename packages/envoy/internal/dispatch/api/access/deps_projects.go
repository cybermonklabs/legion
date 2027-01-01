package access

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
	// Outsider reports whether email is an outsider's: an address outside the Workspace under
	// Google sign-in with a domain, whom a sign-in with no registration makes a restricted member,
	// and the removal of whose full registration ends every login (access.RemoveRegistration).
	Outsider func(email string) bool
}
