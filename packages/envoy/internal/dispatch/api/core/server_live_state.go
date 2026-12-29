package core

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ServerLiveState struct {
	LiveSockets         liveSocketSet
	UpgradedLiveSockets atomic.Int64
	SocketAccess        store.AccessChanges
	LiveKinds           map[string]LiveKind

	NatsExit NatsExitWait

	LiveWriterBeforePick      func(socket *LiveSocket, takesStream bool)
	BrokerTokenCheck          func(*http.Request) error
	SocketCheckBound          time.Duration
	HeartbeatChecks           atomic.Int64
	LiveChecksAwaitingUpgrade atomic.Int64
	RoomReadsStarted          atomic.Int64
	RoomReadsAnswered         atomic.Int64
	TestHooks                 *TestHookFanout
}
