package core

import (
	"context"
	"time"
)

type ProjectsDeps struct {
	Admins                   []string
	AccessAccounts           []ServiceSubject
	PrivacyStores            PrivacyStores
	PrivateSwitch            []string
	PrivateSwitchUnavailable bool
	AwaitPrivateListed       func(ctx context.Context, project string) (visibility string, err error)
	AwaitPrivateHeld         func(ctx context.Context, project string, until time.Time) (visibility string, err error)
	ProjectRepositoryReaders []ServiceSubject
	SessionMoveConsumers     []ServiceSubject
	SessionMoveLegacy        SessionMoveLegacy
	ExclusionRosterReaders   map[string]string
}
