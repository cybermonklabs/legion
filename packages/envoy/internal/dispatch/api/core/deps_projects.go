package core

import (
	"context"
	"time"
)

// AwaitPrivate waits until what a switch of project to private waits for has confirmed its newest switch, until until
// and a few seconds of its own, and says what the project is then. For a private project, unlisted says that Envoy's
// list of private projects does not confirm that switch, and unheld that the project's session database does not.
type AwaitPrivate func(ctx context.Context, project string, until time.Time) (visibility string, unlisted, unheld error)

type ProjectsDeps struct {
	Admins                   []string
	AccessAccounts           []ServiceSubject
	PrivacyStores            PrivacyStores
	PrivateSwitch            []string
	PrivateSwitchUnavailable bool
	AwaitPrivate             AwaitPrivate
	ProjectRepositoryReaders []ServiceSubject
	SessionMoveConsumers     []ServiceSubject
	SessionMoveLegacy        SessionMoveLegacy
	ExclusionRosterReaders   map[string]string
}
