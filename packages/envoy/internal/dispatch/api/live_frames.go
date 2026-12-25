package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"reflect"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// packages/contracts/src/dispatch-api-live.ts defines the Live* and DeliveryLive* frame types
// that an open page and Dispatch send over GET /ws/live, the page's live socket. A page
// subscribes to views by kind. A delivery view is answered a snapshot (the matching
// GET route's body and a revision per key), then only deltas: list items by id, map entries by
// key, counts two levels deep, and the other fields whole. The events view is the event feed,
// event by event, and the agent view one session's live conversation.

// The three delivery-hub views a page can subscribe to, by the GET route each mirrors. The first
// answers the Delivery page's body; the second is the Legion board of one project
// (legion_board.go), and the third one issue's Legion state (legion_issue.go). Neither Legion view
// has a window: each shows what the daemon's state says now.
const (
	deliveryLiveTimeline = "timeline"
	legionBoardView      = "legion"
	legionIssueView      = "legion_issue"
)

const (
	liveEventsView = "events"
	liveAgentView  = "agent"
)

// DeliveryLiveWindow is live.DeliveryLiveWindow: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveWindow = live.DeliveryLiveWindow

// DeliveryLiveView is live.DeliveryLiveView: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveView = live.DeliveryLiveView

// DeliveryLiveRevs is live.DeliveryLiveRevs: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveRevs = live.DeliveryLiveRevs

// DeliveryLiveRevChanges is live.DeliveryLiveRevChanges: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveRevChanges = live.DeliveryLiveRevChanges

// LiveView is live.LiveView: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveView = live.LiveView

// LiveSubscribe is live.LiveSubscribe: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveSubscribe = live.LiveSubscribe

// DeliveryLiveResume is live.DeliveryLiveResume: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveResume = live.DeliveryLiveResume

// EventsLiveResume is live.EventsLiveResume: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type EventsLiveResume = live.EventsLiveResume

// LiveUnsubscribe is live.LiveUnsubscribe: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveUnsubscribe = live.LiveUnsubscribe

// DeliveryLiveSnapshot is live.DeliveryLiveSnapshot: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveSnapshot = live.DeliveryLiveSnapshot

// DeliveryLiveItemChanges is live.DeliveryLiveItemChanges: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveItemChanges = live.DeliveryLiveItemChanges

// DeliveryLiveDelta is live.DeliveryLiveDelta: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveDelta = live.DeliveryLiveDelta

type DeliveryLiveFreshness struct {
	Type      string                         `json:"type"`
	Freshness delivery.DeliveryFreshnessView `json:"freshness"`
	Stale     []string                       `json:"stale"`
}

// LiveEventsStart is live.LiveEventsStart: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveEventsStart = live.LiveEventsStart

// LiveEventFrame is live.LiveEventFrame: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveEventFrame = live.LiveEventFrame

type LiveAgentFrame struct {
	Type   string          `json:"type"`
	Sub    string          `json:"sub"`
	Event  string          `json:"event"`
	Data   json.RawMessage `json:"data"`
	timing agentFrameTiming
}

// LiveEnded is live.LiveEnded: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveEnded = live.LiveEnded

const liveEndedBehind = "behind"

const liveEndedDropped = "dropped"

func liveEnded(sub, reason string) LiveEnded {
	return LiveEnded{Type: "ended", Sub: sub, Reason: reason}
}

// LiveError is live.LiveError: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveError = live.LiveError

// LiveHeartbeat is live.LiveHeartbeat: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveHeartbeat = live.LiveHeartbeat

var liveHeartbeat = LiveHeartbeat{Type: "heartbeat"}

type viewReads int

const (
	viewReadsDelivery viewReads = iota + 1
	viewReadsLegion
)

func (r viewReads) refusal(err error) (code, message string, refused bool) {
	var answered *apiError
	switch {
	case r == viewReadsDelivery && errors.Is(err, delivery.ErrNoSettings):
		return apicode.DeliveryNotConfigured.V1Name(), deliveryNotConfigured(apiV2), true
	case r == viewReadsLegion && errors.Is(err, legion.ErrNoSettings):
		return apicode.LegionNotConfigured.V1Name(), legionNotConfigured(apiV2), true
	case errors.As(err, &answered):
		return answered.code.V1Name(), answered.message, true
	}
	return "", "", false
}

// deliveryLiveClasses is everything the hub knows of one view kind: how a delta sends its body's
// fields, and what the hub does differently for it — what it reads, and the two functions that
// read a subscription and an answer. A kind's behaviour is declared here and nowhere else, so the
// hub's shared code branches on no kind's name and a new kind is one entry rather than a line in
// each of its files. What a view names beside its kind is its parse's to read and refuse, but for
// a project: the shared gate (parseDeliveryLiveView) refuses one on every kind that reads no
// project's daemon (the timeline) before that kind's parse runs. An existing kind's parse ignores
// an `issue` member of any type, as it always did, and only legion_issue's reads one.
type deliveryLiveClasses struct {
	body        reflect.Type
	lists       []string
	maps        []string
	counts      []string
	whole       map[string][]string
	withChanges []string
	// out are never in a delta: computed_at moves on every compute, and freshness goes out as
	// its own frame.
	out []string

	// reads is what the view's answer is read from (viewReads).
	reads viewReads
	// parse reads a subscribed view's own fields into its spec, or refuses it: what the matching
	// GET route reads of a query, including the key one view of this kind is held under.
	parse func(spec *deliveryLiveSpec, view DeliveryLiveView) *LiveError
	// read is the kind's own read and compute, outside the hub's lock: it fills the parts of the
	// read its kind holds and answers the body, which the caller encodes by these classes. It
	// records its compute, from its last database read to its answer, in into.times.compute, and
	// the caller times the rest of the call as the recompute's read (deliveryRecomputeTimes).
	read func(h *deliveryHub, ctx context.Context, spec deliveryLiveSpec, now time.Time, into *deliveryViewRead) (any, error)
}

// deliveryLiveKinds is each view kind's classes. The timeline's waiting entries have no id, and
// are few, so they are sent whole.
var deliveryLiveKinds = map[string]deliveryLiveClasses{
	deliveryLiveTimeline: {
		body:        reflect.TypeFor[delivery.DeliveryTimelineResponse](),
		lists:       []string{"prs", "runs", "session_groups"},
		maps:        []string{"issue_titles", "session_titles", "session_pr_counts", "components"},
		counts:      []string{"facet_counts", "color_counts"},
		whole:       map[string][]string{"waiting": nil},
		withChanges: []string{"window"},
		out:         []string{"freshness"},
		reads:       viewReadsDelivery,
		parse:       parseDeliveryWindowView,
		read:        (*deliveryHub).readDeliveryView,
	},
	// The Legion board is one project's small, whole picture, so every field of it but its
	// computed_at is sent whole: its fourteen columns are a fixed order rather than a list a page
	// merges by id (the page's applyDelta sorts each list it knows, which a column order would
	// have to be taught), and the header, the settings the daemon reports and the event store's
	// numbers each move as a block.
	//
	// The telemetry's revision leaves out its window, as the body's computed_at is left out of
	// every delta: the window is the seven days up to the read, so it moves with the clock on
	// every recompute, and a revision that kept it would send the numbers on each of them though
	// none of them moved. A telemetry block that is sent for anything else carries the window of
	// the recompute that sent it.
	legionBoardView: {
		body: reflect.TypeFor[legionBoardResponse](),
		whole: map[string][]string{
			"project": nil, "header": nil, "columns": nil, "telemetry": {"window"}, "settings": nil,
		},
		out:   []string{"computed_at"},
		reads: viewReadsLegion,
		parse: parseLegionLiveView,
		read:  (*deliveryHub).readLegionBoardView,
	},
	legionIssueView: {
		body: reflect.TypeFor[legionIssueResponse](),
		whole: map[string][]string{
			"issue": nil, "project": nil, "configured": nil, "state": nil, "read": nil, "runs_revision": nil,
		},
		reads: viewReadsLegion,
		parse: parseLegionIssueLiveView,
		read:  (*deliveryHub).readLegionIssueView,
	},
}

func (spec deliveryLiveSpec) classes() deliveryLiveClasses {
	return deliveryLiveKinds[spec.kind]
}

func deliveryLiveRevision(encoded []byte) string {
	hash := fnv.New64a()
	_, _ = hash.Write(encoded)
	return hex.EncodeToString(hash.Sum(nil))
}
