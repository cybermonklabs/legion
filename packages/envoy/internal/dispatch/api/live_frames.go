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

// DeliveryLiveWindow is a window by preset (7, 14, 28 or 84 days), whose end stays at the
// present, or by the exact from/to of a custom range: exactly one of Preset and the From/To pair.
type DeliveryLiveWindow struct {
	Preset *int    `json:"preset,omitempty"`
	From   *string `json:"from,omitempty"`
	To     *string `json:"to,omitempty"`
}

// DeliveryLiveView is one view a page shows. A timeline or measures view names its Window and
// Query, the query string the page would send to the GET route without from/to (search and every
// facet); a pipeline view names at most an At; a legion view names its Project and nothing else,
// since the board has no window; and a legion_issue view names its Issue and nothing else, which
// is all GET /api/v1/issues/{key}/legion reads.
type DeliveryLiveView struct {
	Kind    string              `json:"kind"`
	Window  *DeliveryLiveWindow `json:"window,omitempty"`
	Query   *string             `json:"query,omitempty"`
	At      *string             `json:"at,omitempty"`
	Project *string             `json:"project,omitempty"`
	Issue   json.RawMessage     `json:"issue,omitempty"`
}

// DeliveryLiveRevs is what a page holds, as revisions (the server's deliveryLiveRevision, in
// internal/dispatch/api) in the frame's own sections: by list and item id, by map and key, by
// count map, facet and value, and by the name of each field sent whole.
type DeliveryLiveRevs struct {
	Items  map[string]map[string]string            `json:"items"`
	Maps   map[string]map[string]string            `json:"maps"`
	Counts map[string]map[string]map[string]string `json:"counts"`
	Fields map[string]string                       `json:"fields"`
}

// DeliveryLiveRevChanges is a delta's revision changes, in DeliveryLiveRevs' shape; nil (JSON
// null) for a key that left. A field sent whole never leaves, so Fields holds no null.
type DeliveryLiveRevChanges struct {
	Items  map[string]map[string]*string            `json:"items,omitempty"`
	Maps   map[string]map[string]*string            `json:"maps,omitempty"`
	Counts map[string]map[string]map[string]*string `json:"counts,omitempty"`
	Fields map[string]string                        `json:"fields,omitempty"`
}

// LiveView is one view a subscription follows: a delivery view, by DeliveryLiveView's fields; the
// events view, by its kind alone; an agent view, which names the session it watches; or a
// backlink_count view, which names its issue (DeliveryLiveView.Issue).
type LiveView struct {
	DeliveryLiveView
	SessionID *string `json:"session_id,omitempty"`
}

// LiveSubscribe starts the subscription Sub names, following View, in place of any the socket
// already holds under Sub, of whatever kind. Resume, from a reconnecting page, is its view's kind's:
// a DeliveryLiveResume for a delivery view, an EventsLiveResume for the events view, and none for
// an agent view or a backlink_count view. It stays raw until the socket has read the view's kind,
// and is then decoded as that kind's alone, so a resume of another kind's shape is refused.
type LiveSubscribe struct {
	Type   string          `json:"type"`
	Sub    string          `json:"sub"`
	View   LiveView        `json:"view"`
	Resume json.RawMessage `json:"resume,omitempty"`
}

// DeliveryLiveResume is a reconnecting page's last applied change and its revisions: a delivery
// view's resume, from which Dispatch answers the delta.
type DeliveryLiveResume struct {
	Seq  string           `json:"seq"`
	Revs DeliveryLiveRevs `json:"revs"`
}

// EventsLiveResume is the events view's resume: the decimal id of the last event the page applied.
type EventsLiveResume struct {
	Since string `json:"since"`
}

// LiveUnsubscribe drops one subscription, of any kind.
type LiveUnsubscribe struct {
	Type string `json:"type"`
	Sub  string `json:"sub"`
}

// DeliveryLiveSnapshot is a subscription's first answer: exactly the matching GET route's body
// for the resolved window, the change position it reflects, when that change was recorded (nil
// while the log is empty), and the revision of every key the body holds.
type DeliveryLiveSnapshot struct {
	Type      string           `json:"type"`
	Sub       string           `json:"sub"`
	Seq       string           `json:"seq"`
	ChangedAt *time.Time       `json:"changed_at"`
	Body      json.RawMessage  `json:"body"`
	Revs      DeliveryLiveRevs `json:"revs"`
}

// DeliveryLiveItemChanges is one list's changes: each item new or changed, whole, in the body's
// order, and the ids of the items that left, sorted.
type DeliveryLiveItemChanges struct {
	Upsert []json.RawMessage `json:"upsert"`
	Remove []string          `json:"remove"`
}

// DeliveryLiveDelta is every later answer: only what differs from what the page holds. Set
// replaces fields whole, window among them whenever it moved, and never window alone; Maps and
// Counts carry a key's new value, or null when it left.
type DeliveryLiveDelta struct {
	Type      string                                `json:"type"`
	Sub       string                                `json:"sub"`
	Seq       string                                `json:"seq"`
	ChangedAt *time.Time                            `json:"changed_at"`
	Set       map[string]json.RawMessage            `json:"set"`
	Items     map[string]DeliveryLiveItemChanges    `json:"items"`
	Maps      map[string]map[string]json.RawMessage `json:"maps"`
	Counts    map[string]map[string]map[string]*int `json:"counts"`
	Revs      DeliveryLiveRevChanges                `json:"revs"`
}

// DeliveryLiveFreshness goes to every subscriber when the freshness row's verdict changes, and to
// a subscription right after its first answer, so a page that was not subscribed at a change still
// learns it; never otherwise. It carries the freshness object and the sources past their threshold
// ("prs", "runs", "ci", "events").
type DeliveryLiveFreshness struct {
	Type      string                         `json:"type"`
	Freshness delivery.DeliveryFreshnessView `json:"freshness"`
	Stale     []string                       `json:"stale"`
}

// LiveEventsStart opens every events subscription, before any LiveEventFrame: Since is the decimal
// id the subscription starts after, the page's resume clamped to the feed's head, or the head when
// the page sent none. ReplayComplete is true when the page resumed from an id at or below the
// head: the subscription replays every event after it before it goes live, so the page missed
// nothing and owes no refresh for the gap. A subscription that names no resume, and one whose
// resume is above the head (an id of a log this one replaced), was replayed nothing it missed and
// says false.
type LiveEventsStart struct {
	Type           string `json:"type"`
	Sub            string `json:"sub"`
	Since          string `json:"since"`
	ReplayComplete bool   `json:"replay_complete"`
}

// LiveEventFrame is one event of the feed: its decimal id and the event's own JSON encoding, byte
// for byte, which is what a page reads every event as.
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

// liveBacklinkFrameCount is a backlink_count frame's count member: on the first frame (sent) the
// reader's stored count, a number, or null where none is stored; on a notice no member, which
// omitzero leaves out (IsZero).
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

// liveBacklinkCount is sub's frame for issue: its first, which carries first, the reader's stored
// count of the issue, or, where first is nil, a notice, which carries no count.
func liveBacklinkCount(sub, issue string, first *refs.StoredBacklinkCount) LiveBacklinkCount {
	frame := LiveBacklinkCount{Type: liveBacklinkCountView, Sub: sub, Issue: issue}
	if first != nil {
		frame.Count = liveBacklinkFrameCount{sent: true, stored: *first}
	}
	return frame
}

// LiveEnded says Dispatch ended the subscription Sub: it fell behind or lost frames ("behind"), as
// an agent view does when Dispatch's connection to the sessions is lost while it is open, or when
// its session stops answering while the view holds its frames for a replay; or the relay dropped
// its viewer ("dropped"). The page subscribes it again at once.
type LiveEnded struct {
	Type   string `json:"type"`
	Sub    string `json:"sub"`
	Reason string `json:"reason"`
}

const liveEndedBehind = "behind"

const liveEndedDropped = "dropped"

func liveEnded(sub, reason string) LiveEnded {
	return LiveEnded{Type: "ended", Sub: sub, Reason: reason}
}

// LiveError refuses a frame or a subscription, by the code the matching GET route would answer
// (INVALID_QUERY, DELIVERY_NOT_CONFIGURED, the board's INVALID_PROJECT, PROJECT_NOT_FOUND and
// LEGION_NOT_CONFIGURED, and one issue's NOT_FOUND, a legion_issue view's and a backlink_count
// view's), the socket's own (INVALID_FRAME, TOO_MANY_SUBSCRIPTIONS) or an agent view's
// (OAUTH_SCOPE_REQUIRED, SESSION_ID_INPUT, STREAM_UNAVAILABLE). Sub names the subscription it
// refuses, and is empty for a frame Dispatch could not read a sub from.
type LiveError struct {
	Type    string `json:"type"`
	Sub     string `json:"sub,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// LiveHeartbeat goes out beside the socket's control ping, which the browser does not expose to
// the page. Once Dispatch has measured a round trip, the frame carries the latest positive sample.
type LiveHeartbeat struct {
	Type        string  `json:"type"`
	RoundTripMS float64 `json:"round_trip_ms,omitempty"`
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
