// Package delivery turns the frames that Envoy's listener sends to one session into messages for its
// host, confirms each frame only when the host has shown it and the session's records hold it, and
// keeps the inbox that the session's socket serves.
package delivery

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The relay frame headers and reply words of the listener, copied from internal/bus, which links
// nats.go. A parity test holds them to bus.
const (
	HeaderSubject      = "Envoy-Subject"
	HeaderStreamSeq    = "Envoy-Stream-Seq"
	HeaderStreamID     = "Envoy-Stream-Id"
	HeaderGap          = "Envoy-Gap"
	HeaderGapStreamID  = "Envoy-Gap-Stream-Id"
	HeaderGapStreamSeq = "Envoy-Gap-Stream-Seq"
	HeaderProbe        = "Envoy-Probe"

	ReplyReceived = "received"
	ReplyProgress = "progress"
	ReplyDone     = "done"
	ReplyNak      = "nak"

	ConsumerAckWait     = 60 * time.Second
	PublishDedupePrefix = "publish."
	DispatchTopicPrefix = "notifications.dispatch."
)

// The bounds of delivery, copied from internal/beside and packages/envoy-client. A parity test holds
// them to their sources.
const (
	HoldEvery         = ConsumerAckWait / 3
	RecentMost        = 50
	NamesKept         = 7 * 24 * time.Hour
	LedgerLimit       = 20_000
	PicturesMost      = 8
	PictureMostBytes  = 3_750_000
	PicturesMostBytes = 7 << 20
	PicturesWait      = 30 * time.Second
	ActorLegion       = "legion"
)

// LedgerKept is how long a handled message stays a repeat: the delivery duplicate window.
const LedgerKept = contracts.DeliveryDuplicateWindow

// GapText tells the agent that the stream lost messages while the session was away.
const GapText = "The notification stream no longer holds some messages published to this session while it was away: " +
	"messages older than 72 hours may be missing. More messages can be lost in the same way until this session takes its next one " +
	"or starts again after a stop. Look in Dispatch, in GitHub or with the sender for what you wait for."

// The kinds of the records that delivery keeps in the session's store.
const (
	KindDelivered = "delivered"
	KindGap       = "gap"
	KindNames     = "names"
)
