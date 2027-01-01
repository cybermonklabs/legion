//go:build testhooks

package testserver

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type ProjectsTestOptions struct {
	Admins                   []string
	AccessAccounts           []core.ServiceSubject
	PrivacyStores            core.PrivacyStores
	PrivateSwitch            []string
	AwaitPrivateListed       func(ctx context.Context, project string) (visibility string, err error)
	ProjectRepositoryReaders []core.ServiceSubject
	SessionMoveConsumers     []core.ServiceSubject
	SessionMoveLegacy        core.SessionMoveLegacy
	ExclusionRosterReaders   map[string]string
	PasskeyLinksAvailable    bool
	UnregisteredRestricted   func(email string) bool
	// RestrictedRemovalAvailable is the testhooks build's DISPATCH_TEST_INVITED_SIGNIN_AVAILABLE.
	RestrictedRemovalAvailable bool
}

func projectsTestInput(options ProjectsTestOptions) api.ProjectsDepsInput {
	return api.ProjectsDepsInput{
		Admins:                   options.Admins,
		AccessAccounts:           options.AccessAccounts,
		PrivacyStores:            options.PrivacyStores,
		PrivateSwitch:            options.PrivateSwitch,
		AwaitPrivateListed:       options.AwaitPrivateListed,
		ProjectRepositoryReaders: options.ProjectRepositoryReaders,
		SessionMoveConsumers:     options.SessionMoveConsumers,
		SessionMoveLegacy:        options.SessionMoveLegacy,
		ExclusionRosterReaders:   options.ExclusionRosterReaders,
		PasskeyLinksAvailable:    options.PasskeyLinksAvailable,
		UnregisteredRestricted:   options.UnregisteredRestricted,

		RestrictedRemovalAvailable: options.RestrictedRemovalAvailable,
	}
}
