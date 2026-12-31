package core

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"reflect"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/live"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

const (
	deliveryLiveTimeline = "timeline"
	deliveryLiveMeasures = "measures"
	deliveryLivePipeline = "pipeline"
	LegionBoardView      = "legion"
	legionIssueView      = "legion_issue"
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

// LiveView is live.LiveView: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveView = live.LiveView

// DeliveryLiveResume is live.DeliveryLiveResume: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveResume = live.DeliveryLiveResume

// EventsLiveResume is live.EventsLiveResume: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type EventsLiveResume = live.EventsLiveResume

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

// LiveEventFrame is live.LiveEventFrame: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type LiveEventFrame = live.LiveEventFrame

type LiveAgentFrame struct {
	Type   string           `json:"type"`
	Sub    string           `json:"sub"`
	Event  string           `json:"event"`
	Data   json.RawMessage  `json:"data"`
	Timing AgentFrameTiming `json:"-" dispatch:"private"`
}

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

func (r viewReads) refusal(err error) (code apicode.Code, message string, refused bool) {
	var answered *apicode.Refused
	switch {
	case r == viewReadsDelivery && errors.Is(err, delivery.ErrNoSettings):
		return apicode.DeliveryNotConfigured, deliveryNotConfigured(ApiV2), true
	case r == viewReadsLegion && errors.Is(err, legion.ErrNoSettings):
		return apicode.LegionNotConfigured, LegionNotConfigured(ApiV2), true
	case errors.As(err, &answered):
		return answered.Code, answered.Message, true
	}
	return code, "", false
}

type deliveryLiveClasses struct {
	Body        reflect.Type `json:"-" dispatch:"private"`
	lists       []string
	maps        []string
	counts      []string
	whole       map[string][]string
	withChanges []string
	out         []string

	reads     viewReads
	unownedP0 bool
	parse     func(spec *deliveryLiveSpec, view DeliveryLiveView) *dispatchwire.LiveError
	read      func(h *DeliveryHub, ctx context.Context, spec deliveryLiveSpec, now time.Time, into *deliveryViewRead) (any, error)
}

var DeliveryLiveKinds = map[string]deliveryLiveClasses{
	deliveryLiveTimeline: {
		Body:        reflect.TypeFor[deliveryTimelineWithMeasures](),
		lists:       []string{"prs", "runs", "session_groups"},
		maps:        []string{"issue_titles", "session_titles", "session_pr_counts", "components"},
		counts:      []string{"facet_counts", "color_counts"},
		whole:       map[string][]string{"waiting": nil, "measures": {"computed_at", "window", "freshness"}},
		withChanges: []string{"window"},
		out:         []string{"freshness"},
		reads:       viewReadsDelivery,
		unownedP0:   true,
		parse:       parseDeliveryWindowView,
		read:        (*DeliveryHub).readDeliveryView,
	},
	deliveryLiveMeasures: {
		Body:        reflect.TypeFor[deliveryMeasuresResponse](),
		whole:       map[string][]string{"measures": nil, "flags_source": nil, "unowned_p0": nil, "targets": nil, "status": nil},
		withChanges: []string{"window"},
		out:         []string{"computed_at", "freshness"},
		reads:       viewReadsDelivery,
		unownedP0:   true,
		parse:       parseDeliveryWindowView,
		read:        (*DeliveryHub).readDeliveryView,
	},
	deliveryLivePipeline: {
		Body: reflect.TypeFor[deliveryPipelineResponse](),
		whole: map[string][]string{
			"days": nil, "pr_checks": nil, "staging_e2e": nil, "staging_apply": nil, "production_apply": nil,
			"merge_to_production": nil, "opened_to_merge": nil, "targets": nil,
		},
		out:   []string{"computed_at", "freshness"},
		reads: viewReadsDelivery,
		parse: parsePipelineLiveView,
		read:  (*DeliveryHub).readPipelineView,
	},
	LegionBoardView: {
		Body: reflect.TypeFor[LegionBoardResponse](),
		whole: map[string][]string{
			"project": nil, "header": nil, "columns": nil, "telemetry": {"window"}, "settings": nil,
		},
		out:   []string{"computed_at"},
		reads: viewReadsLegion,
		parse: parseLegionLiveView,
		read:  (*DeliveryHub).readLegionBoardView,
	},
	legionIssueView: {
		Body: reflect.TypeFor[LegionIssueResponse](),
		whole: map[string][]string{
			"issue": nil, "project": nil, "configured": nil, "state": nil, "read": nil, "runs_revision": nil,
		},
		reads: viewReadsLegion,
		parse: parseLegionIssueLiveView,
		read:  (*DeliveryHub).readLegionIssueView,
	},
}

// LegionLiveView reports whether kind is a live view of what Dispatch recorded of Legion, which is
// served only to a subscriber who sees the project of the board or the issue that it names.
func LegionLiveView(kind string) bool { return DeliveryLiveKinds[kind].reads == viewReadsLegion }

func (spec deliveryLiveSpec) classes() deliveryLiveClasses {
	return DeliveryLiveKinds[spec.kind]
}

func deliveryLiveRevision(encoded []byte) string {
	hash := fnv.New64a()
	_, _ = hash.Write(encoded)
	return hex.EncodeToString(hash.Sum(nil))
}
