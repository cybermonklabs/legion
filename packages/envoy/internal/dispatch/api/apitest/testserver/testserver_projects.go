//go:build testhooks

package testserver

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type ProjectsTestOptions struct {
	Admins                   []string
	AccessAccounts           []core.ServiceSubject
	PrivacyStores            core.PrivacyStores
	PrivateSwitch            []string
	PrivateSwitchUnavailable bool
	AwaitPrivateListed       func(ctx context.Context, project string, until time.Time) (visibility string, revision int64, err error)
	AwaitPrivateHeld         func(ctx context.Context, project string, until time.Time) (visibility string, revision int64, err error)
	ProjectRepositoryReaders []core.ServiceSubject
	SessionMoveConsumers     []core.ServiceSubject
	SessionMoveLegacy        core.SessionMoveLegacy
	ExclusionRosterReaders   map[string]string
}

func projectsTestInput(options ProjectsTestOptions) access.ProjectsDepsInput {
	return access.ProjectsDepsInput{
		Admins:                   options.Admins,
		AccessAccounts:           options.AccessAccounts,
		PrivacyStores:            options.PrivacyStores,
		PrivateSwitch:            options.PrivateSwitch,
		PrivateSwitchUnavailable: options.PrivateSwitchUnavailable,
		AwaitPrivateListed:       options.AwaitPrivateListed,
		AwaitPrivateHeld:         options.AwaitPrivateHeld,
		ProjectRepositoryReaders: options.ProjectRepositoryReaders,
		SessionMoveConsumers:     options.SessionMoveConsumers,
		SessionMoveLegacy:        options.SessionMoveLegacy,
		ExclusionRosterReaders:   options.ExclusionRosterReaders,
	}
}
