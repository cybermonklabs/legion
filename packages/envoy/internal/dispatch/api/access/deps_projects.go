package access

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type ProjectsDepsInput struct {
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
