package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"log/slog"
	"reflect"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	deliveryLiveTimeline = "timeline"
	deliveryLiveMeasures = "measures"
	deliveryLivePipeline = "pipeline"
	legionBoardView      = "legion"
	legionIssueView      = "legion_issue"
)

const (
	liveEventsView        = "events"
	liveAgentView         = "agent"
	liveBacklinkCountView = "backlink_count"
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

// LiveBacklinkCount says the stored count of what references Issue moved, under some definition
// of the count, or that the subscription Sub has just started. A subscription's first frame, sent
// once the subscription is registered with the relay, carries Count: the subscribing reader's
// stored count of the issue, as GET /api/v1/issues/{key}?referenced_by_count=stored answers it for
// that reader, or null where none is stored, so a page whose number is that count reads nothing
// more. Every later frame, a notice, carries no count member at all, so no notice can show a reader
// a number of a count it may not read: the page reads the issue again for the number. It is no
// event: it moves no cursor of the event feed.
type LiveBacklinkCount struct {
	Type  string                 `json:"type"`
	Sub   string                 `json:"sub"`
	Issue string                 `json:"issue"`
	Count liveBacklinkFrameCount `json:"count,omitzero"`
}

type liveBacklinkFrameCount struct {
	sent   bool
	stored refs.StoredBacklinkCount
}

// IsZero reports a frame that carries no count member: a notice.
func (c liveBacklinkFrameCount) IsZero() bool { return !c.sent }

// MarshalJSON writes the member a first frame carries: the number, or null where none is stored.
func (c liveBacklinkFrameCount) MarshalJSON() ([]byte, error) {
	if !c.stored.Stored {
		return []byte("null"), nil
	}
	return strconv.AppendInt(nil, int64(c.stored.Count), 10), nil
}

// UnmarshalJSON reads a member the frame carries, null or a number, so a frame decodes as a page
// reads it; a frame with no member leaves the zero value, a notice's.
func (c *liveBacklinkFrameCount) UnmarshalJSON(data []byte) error {
	var count *int
	if err := json.Unmarshal(data, &count); err != nil {
		return err
	}
	*c = liveBacklinkFrameCount{sent: true}
	if count != nil {
		c.stored = refs.StoredBacklinkCount{Count: *count, Stored: true}
	}
	return nil
}

// LogValue is the member as the relay's line names it: the number, or none.
func (c liveBacklinkFrameCount) LogValue() slog.Value {
	if !c.stored.Stored {
		return slog.StringValue("none")
	}
	return slog.IntValue(c.stored.Count)
}

func liveBacklinkCount(sub, issue string, first *refs.StoredBacklinkCount) LiveBacklinkCount {
	frame := LiveBacklinkCount{Type: liveBacklinkCountView, Sub: sub, Issue: issue}
	if first != nil {
		frame.Count = liveBacklinkFrameCount{sent: true, stored: *first}
	}
	return frame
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
