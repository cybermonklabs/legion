package statekit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
)

type ProjectsDeps struct {
	Admins                   []string
	AccessAccounts           []sightkit.ServiceSubject
	PrivacyStores            sightkit.PrivacyStores
	PrivateSwitch            []string
	AwaitPrivateListed       func(ctx context.Context, project string) (visibility string, err error)
	ProjectRepositoryReaders []sightkit.ServiceSubject
	SessionMoveConsumers     []sightkit.ServiceSubject
	SessionMoveLegacy        sightkit.SessionMoveLegacy
	ExclusionRosterReaders   map[string]string
}
