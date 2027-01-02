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
	AwaitPrivateListed       func(ctx context.Context, project string, until time.Time) (visibility string, revision int64, err error)
	AwaitPrivateHeld         func(ctx context.Context, project string, until time.Time) (visibility string, revision int64, err error)
	ProjectRepositoryReaders []ServiceSubject
	SessionMoveConsumers     []ServiceSubject
	SessionMoveLegacy        SessionMoveLegacy
	ExclusionRosterReaders   map[string]string
}
