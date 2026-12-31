package core

import "context"

type ProjectsDeps struct {
	Admins                   []string
	AccessAccounts           []ServiceSubject
	PrivacyStores            PrivacyStores
	PrivateSwitch            []string
	AwaitPrivateListed       func(ctx context.Context, project string) (visibility string, err error)
	ProjectRepositoryReaders []ServiceSubject
	SessionMoveConsumers     []ServiceSubject
	ExclusionRosterReaders   map[string]string
}
