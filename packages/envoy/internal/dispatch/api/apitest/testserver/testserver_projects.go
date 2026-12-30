//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type projectsTestOptions struct {
	Admins                   []string
	AccessAccounts           []api.ServiceSubject
	PrivacyStores            api.PrivacyStores
	ProjectRepositoryReaders []api.ServiceSubject
	SessionMoveConsumers     []api.ServiceSubject
	ExclusionRosterReaders   map[string]string
}

func projectsTestInput(options projectsTestOptions) api.ProjectsDepsInput {
	return api.ProjectsDepsInput{
		Admins:                   options.Admins,
		AccessAccounts:           options.AccessAccounts,
		PrivacyStores:            options.PrivacyStores,
		ProjectRepositoryReaders: options.ProjectRepositoryReaders,
		SessionMoveConsumers:     options.SessionMoveConsumers,
		ExclusionRosterReaders:   options.ExclusionRosterReaders,
	}
}
