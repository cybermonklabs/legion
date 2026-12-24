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

const (
	deliveryLiveTimeline = "timeline"
	deliveryLiveMeasures = "measures"
	deliveryLivePipeline = "pipeline"
	legionBoardView      = "legion"
	legionIssueView      = "legion_issue"
)

const (
	liveEventsView = "events"
	liveAgentView  = "agent"
)

type (
	DeliveryLiveWindow      = live.DeliveryLiveWindow
	DeliveryLiveView        = live.DeliveryLiveView
	DeliveryLiveRevs        = live.DeliveryLiveRevs
	DeliveryLiveRevChanges  = live.DeliveryLiveRevChanges
	LiveView                = live.LiveView
	LiveSubscribe           = live.LiveSubscribe
	DeliveryLiveResume      = live.DeliveryLiveResume
	EventsLiveResume        = live.EventsLiveResume
	LiveUnsubscribe         = live.LiveUnsubscribe
	DeliveryLiveSnapshot    = live.DeliveryLiveSnapshot
	DeliveryLiveItemChanges = live.DeliveryLiveItemChanges
	DeliveryLiveDelta       = live.DeliveryLiveDelta
	LiveEventsStart         = live.LiveEventsStart
	LiveEnded               = live.LiveEnded
	LiveError               = live.LiveError
	LiveHeartbeat           = live.LiveHeartbeat
)

// DeliveryLiveFreshness goes to every subscriber when the freshness row's verdict changes, and to
// a subscription right after its first answer, so a page that was not subscribed at a change still
// learns it; never otherwise. It carries the freshness object and the sources past their threshold
// ("prs", "runs", "ci", "events").
type DeliveryLiveFreshness struct {
	Type      string                         `json:"type"`
	Freshness delivery.DeliveryFreshnessView `json:"freshness"`
	Stale     []string                       `json:"stale"`
}

// LiveEventFrame is one event of the feed: its decimal id and the event's own JSON encoding, byte
// for byte, which is what a page reads every event as. It encodes as live.LiveEventFrame, and is
// no alias of it because the socket's queue reads the frame's epoch and position in it.
type LiveEventFrame struct {
	Type  string          `json:"type"`
	Sub   string          `json:"sub"`
	ID    string          `json:"id"`
	Event json.RawMessage `json:"event"`

	epoch     <-chan struct{}
	position  int64
	createdAt time.Time
}

// LiveAgentFrame is one message of a session's agent stream: Event names it ("responder",
// "replay" or "frame"), and Data is the session's own JSON. Only live output gets a relay stamp.
type LiveAgentFrame struct {
	Type   string          `json:"type"`
	Sub    string          `json:"sub"`
	Event  string          `json:"event"`
	Data   json.RawMessage `json:"data"`
	timing agentFrameTiming
}

const liveEndedBehind = "behind"

const liveEndedDropped = "dropped"

func liveEnded(sub, reason string) LiveEnded {
	return LiveEnded{Type: "ended", Sub: sub, Reason: reason}
}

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

type deliveryLiveClasses struct {
	body        reflect.Type
	lists       []string
	maps        []string
	counts      []string
	whole       map[string][]string
	withChanges []string
	out         []string

	reads     viewReads
	unownedP0 bool
	parse     func(spec *deliveryLiveSpec, view DeliveryLiveView) *LiveError
	read      func(h *deliveryHub, ctx context.Context, spec deliveryLiveSpec, now time.Time, into *deliveryViewRead) (any, error)
}

var deliveryLiveKinds = map[string]deliveryLiveClasses{
	deliveryLiveTimeline: {
		body:        reflect.TypeFor[deliveryTimelineWithMeasures](),
		lists:       []string{"prs", "runs", "session_groups"},
		maps:        []string{"issue_titles", "session_titles", "session_pr_counts", "components"},
		counts:      []string{"facet_counts", "color_counts"},
		whole:       map[string][]string{"waiting": nil, "measures": {"computed_at", "window", "freshness"}},
		withChanges: []string{"window"},
		out:         []string{"freshness"},
		reads:       viewReadsDelivery,
		unownedP0:   true,
		parse:       parseDeliveryWindowView,
		read:        (*deliveryHub).readDeliveryView,
	},
	deliveryLiveMeasures: {
		body:        reflect.TypeFor[deliveryMeasuresResponse](),
		whole:       map[string][]string{"measures": nil, "flags_source": nil, "unowned_p0": nil, "targets": nil, "status": nil},
		withChanges: []string{"window"},
		out:         []string{"computed_at", "freshness"},
		reads:       viewReadsDelivery,
		unownedP0:   true,
		parse:       parseDeliveryWindowView,
		read:        (*deliveryHub).readDeliveryView,
	},
	deliveryLivePipeline: {
		body: reflect.TypeFor[deliveryPipelineResponse](),
		whole: map[string][]string{
			"days": nil, "pr_checks": nil, "staging_e2e": nil, "staging_apply": nil, "production_apply": nil,
			"merge_to_production": nil, "opened_to_merge": nil, "targets": nil,
		},
		out:   []string{"computed_at", "freshness"},
		reads: viewReadsDelivery,
		parse: parsePipelineLiveView,
		read:  (*deliveryHub).readPipelineView,
	},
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
