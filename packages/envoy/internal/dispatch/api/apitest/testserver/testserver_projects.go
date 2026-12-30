//go:build testhooks

package testserver

import (
	"cmp"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/accesslist"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type projectsTestOptions struct {
	Admins                   []string
	AccessAccounts           []core.ServiceSubject
	AccessList               *accesslist.Keeper
	PrivacyStores            core.PrivacyStores
	ProjectRepositoryReaders []core.ServiceSubject
	SessionMoveConsumers     []core.ServiceSubject
	ExclusionRosterReaders   map[string]string
}

func projectsTestInput(options projectsTestOptions) api.ProjectsDepsInput {
	return api.ProjectsDepsInput{
		Admins:                   options.Admins,
		AccessAccounts:           options.AccessAccounts,
		AccessList:               cmp.Or(options.AccessList, accesslist.Without(errors.New("this test server was given none"))),
		PrivacyStores:            options.PrivacyStores,
		ProjectRepositoryReaders: options.ProjectRepositoryReaders,
		SessionMoveConsumers:     options.SessionMoveConsumers,
		ExclusionRosterReaders:   options.ExclusionRosterReaders,
	}
}
