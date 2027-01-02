package access

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

type ProjectsDepsInput struct {
	Admins                   []string
	AccessAccounts           []core.ServiceSubject
	PrivacyStores            core.PrivacyStores
	PrivateSwitch            []string
	AwaitPrivateListed       func(ctx context.Context, project string) (visibility string, err error)
	ProjectRepositoryReaders []core.ServiceSubject
	SessionMoveConsumers     []core.ServiceSubject
	SessionMoveLegacy        core.SessionMoveLegacy
	ExclusionRosterReaders   map[string]string
}
