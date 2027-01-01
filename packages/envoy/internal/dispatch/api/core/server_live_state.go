package core

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ServerLiveState struct {
	LiveSockets         LiveSocketSet       `json:"-" dispatch:"private"`
	SocketHandlers      duty.Work           `json:"-" dispatch:"private"`
	Subscriptions       duty.Work           `json:"-" dispatch:"private"`
	AgentSubscriptions  duty.Work           `json:"-" dispatch:"private"`
	AgentInterrupts     duty.Work           `json:"-" dispatch:"private"`
	UpgradedLiveSockets atomic.Int64        `json:"-" dispatch:"private"`
	SocketAccess        store.AccessChanges `json:"-" dispatch:"private"`
	AccessWake          <-chan struct{}     `json:"-" dispatch:"private"`
	SocketAccessRefresh duty.Work           `json:"-" dispatch:"private"`
	LiveKinds           map[string]LiveKind `json:"-" dispatch:"private"`

	NatsExit NatsExitWait `json:"-" dispatch:"private"`

	LiveSocketHooks  LiveSocketHooks           `json:"-" dispatch:"private"`
	BrokerTokenCheck func(*http.Request) error `json:"-" dispatch:"private"`
	// CredentialStandsOn is going.Server.CredentialStandsOn, for a package that going imports
	// (api/access mints a personal token under it).
	CredentialStandsOn func(ctx context.Context, tx pgx.Tx, r *http.Request) error `json:"-" dispatch:"private"`
	SocketCheckBound   time.Duration                                               `json:"-" dispatch:"private"`
	Hooks              ServerHooks                                                 `json:"-" dispatch:"private"`
}
