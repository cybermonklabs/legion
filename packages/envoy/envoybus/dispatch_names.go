package envoybus

import (
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	DispatchMergeBotRunnerDurable string        = bus.DispatchMergeBotRunnerDurable
	StreamIDMetadataKey           string        = bus.StreamIDMetadataKey
	WebhookRedeliveryBucket       string        = bus.WebhookRedeliveryBucket
	PrivateProjectsBucket         string        = bus.PrivateProjectsBucket
	PrivateProjectsSyncedKey      string        = bus.PrivateProjectsSyncedKey
	SessionBucket                 string        = bus.SessionBucket
	KnownSessionBucket            string        = bus.KnownSessionBucket
	RoleClaimBucket               string        = bus.RoleClaimBucket
	CIStateBucketMaxAge           time.Duration = bus.CIStateBucketMaxAge
	DefaultDrainTimeout           time.Duration = bus.DispatchDrainTimeout
)

var (
	ErrNoStreamID           error = bus.ErrNoStreamID
	ErrDurableExists        error = bus.ErrDurableExists
	ErrRemoteNATS           error = bus.ErrRemoteNATS
	ErrSubscriptionHeld     error = bus.ErrSubscriptionHeld
	ErrInvalidKey           error = bus.ErrInvalidKey
	ErrInvalidSubject       error = bus.ErrInvalidSubject
	ErrConsumerNotFound     error = bus.ErrDispatchConsumerNotFound
	ErrConnectionClosed     error = bus.ErrDispatchConnectionClosed
	ErrReconnectBufExceeded error = bus.ErrDispatchReconnectBufExceeded
	ErrTimeout              error = bus.ErrDispatchTimeout
)
