package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type ProjectsDepsInput struct {
	// Admins and AccessAccounts are DISPATCH_ADMINS and DISPATCH_ACCESS_ACCOUNTS; see Deps.
	Admins         []string
	AccessAccounts []core.ServiceSubject
	// PrivacyStores is the configured service-account-to-store list. See Deps.
	PrivacyStores      core.PrivacyStores
	PrivateSwitch      []string
	AwaitPrivateListed func(ctx context.Context, project string) (visibility string, err error)
	// ProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS. See
	// Deps.ProjectRepositoryReaders.
	ProjectRepositoryReaders []core.ServiceSubject
	// SessionMoveConsumers is DISPATCH_SESSION_MOVE_CONSUMERS. See Deps.SessionMoveConsumers.
	SessionMoveConsumers   []core.ServiceSubject
	SessionMoveLegacy      core.SessionMoveLegacy
	ExclusionRosterReaders map[string]string
	WorkspaceAddress       func(email string) bool
	PasskeyLinksAvailable  bool
}
