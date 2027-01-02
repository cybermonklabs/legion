//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type ProjectsTestOptions struct {
	Admins                   []string
	AccessAccounts           []core.ServiceSubject
	PrivacyStores            core.PrivacyStores
	PrivateSwitch            []string
	PrivateSwitchUnavailable bool
	AwaitPrivate             core.AwaitPrivate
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
		AwaitPrivate:             options.AwaitPrivate,
		ProjectRepositoryReaders: options.ProjectRepositoryReaders,
		SessionMoveConsumers:     options.SessionMoveConsumers,
		SessionMoveLegacy:        options.SessionMoveLegacy,
		ExclusionRosterReaders:   options.ExclusionRosterReaders,
	}
}
