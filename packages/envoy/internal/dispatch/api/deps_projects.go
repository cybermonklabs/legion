package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/accesslist"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type ProjectsDepsInput struct {
	// Admins and AccessAccounts are DISPATCH_ADMINS and DISPATCH_ACCESS_ACCOUNTS; see Deps.
	Admins         []string
	AccessAccounts []core.ServiceSubject
	// AccessList is the server's Keeper. See Deps.
	AccessList *accesslist.Keeper
	// PrivacyStores is the configured service-account-to-store list. See Deps.
	PrivacyStores   core.PrivacyStores
	PrivateSwitch   bool
	PrivateSwitches core.PrivateSwitches
	RowRules        core.RowRules
	// ProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS. See
	// Deps.ProjectRepositoryReaders.
	ProjectRepositoryReaders []core.ServiceSubject
	// SessionMoveConsumers is DISPATCH_SESSION_MOVE_CONSUMERS. See Deps.SessionMoveConsumers.
	SessionMoveConsumers   []core.ServiceSubject
	ExclusionRosterReaders map[string]string
}
