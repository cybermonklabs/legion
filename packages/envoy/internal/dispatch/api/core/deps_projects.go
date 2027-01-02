package core

import "context"

type ProjectsDeps struct {
	Admins                   []string
	AccessAccounts           []ServiceSubject
	PrivacyStores            PrivacyStores
	PrivateSwitchUnavailable bool
	AwaitPrivateListed       func(ctx context.Context, project string) (visibility string, err error)
	ProjectRepositoryReaders []ServiceSubject
	SessionMoveConsumers     []ServiceSubject
	SessionMoveLegacy        SessionMoveLegacy
	ExclusionRosterReaders   map[string]string
}
