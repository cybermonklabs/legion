package core

import (
	"net/http"
	"sync/atomic"
	"time"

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

	LiveWriterBeforePick      func(socket *LiveSocket, takesStream bool) `json:"-" dispatch:"private"`
	BrokerTokenCheck          func(*http.Request) error                  `json:"-" dispatch:"private"`
	SocketCheckBound          time.Duration                              `json:"-" dispatch:"private"`
	HeartbeatChecks           atomic.Int64                               `json:"-" dispatch:"private"`
	LiveChecksAwaitingUpgrade atomic.Int64                               `json:"-" dispatch:"private"`
	RoomReadsStarted          atomic.Int64                               `json:"-" dispatch:"private"`
	RoomReadsAnswered         atomic.Int64                               `json:"-" dispatch:"private"`
	Hooks                     ServerHooks                                `json:"-" dispatch:"private"`
}
