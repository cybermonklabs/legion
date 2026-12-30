//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type ProjectsTestOptions struct {
	Admins                   []string
	AccessAccounts           []core.ServiceSubject
	PrivacyStores            core.PrivacyStores
	PrivateSwitch            bool
	PrivateSwitches          core.PrivateSwitches
	RowRules                 core.RowRules
	ProjectRepositoryReaders []core.ServiceSubject
	SessionMoveConsumers     []core.ServiceSubject
	ExclusionRosterReaders   map[string]string
}

func projectsTestInput(options ProjectsTestOptions) api.ProjectsDepsInput {
	return api.ProjectsDepsInput{
		Admins:                   options.Admins,
		AccessAccounts:           options.AccessAccounts,
		PrivacyStores:            options.PrivacyStores,
		PrivateSwitch:            options.PrivateSwitch,
		PrivateSwitches:          options.PrivateSwitches,
		RowRules:                 options.RowRules,
		ProjectRepositoryReaders: options.ProjectRepositoryReaders,
		SessionMoveConsumers:     options.SessionMoveConsumers,
		ExclusionRosterReaders:   options.ExclusionRosterReaders,
	}
}
