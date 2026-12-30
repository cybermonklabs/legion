package api

import (
	"github.com/sjawhar/envoy/dispatchwire/live"
)

const (
	liveEventsView = "events"
	liveAgentView  = "agent"
)

// DeliveryLiveRevChanges is live.DeliveryLiveRevChanges: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveRevChanges = live.DeliveryLiveRevChanges

// LiveSubscribe is live.LiveSubscribe: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveSubscribe = live.LiveSubscribe

// LiveUnsubscribe is live.LiveUnsubscribe: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveUnsubscribe = live.LiveUnsubscribe

// LiveEventsStart is live.LiveEventsStart: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveEventsStart = live.LiveEventsStart

// LiveGitHubHeadChanged is the transient GitHub head frame of an events subscription.
type LiveGitHubHeadChanged = live.LiveGitHubHeadChanged

// LiveEnded is live.LiveEnded: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveEnded = live.LiveEnded

const liveEndedBehind = "behind"

const liveEndedDropped = "dropped"

func liveEnded(sub, reason string) LiveEnded {
	return LiveEnded{Type: "ended", Sub: sub, Reason: reason}
}
