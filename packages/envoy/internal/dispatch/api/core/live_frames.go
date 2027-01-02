package core

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"reflect"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const legionIssueView = "legion_issue"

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

// DeliveryLiveDelta is live.DeliveryLiveDelta: move 20261207223504-dispatch-live-frames put the declaration there.
//
//go:fix inline
type DeliveryLiveDelta = live.DeliveryLiveDelta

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

func liveReadRefusal(err error) (code apicode.Code, message string, refused bool) {
	var answered *apicode.Refused
	if errors.As(err, &answered) {
		return answered.Code, answered.Message, true
	}
	return code, "", false
}

type deliveryLiveClasses struct {
	Body  reflect.Type `json:"-" dispatch:"private"`
	whole []string
	parse func(spec *deliveryLiveSpec, view DeliveryLiveView) *dispatchwire.LiveError
	read  func(h *DeliveryHub, ctx context.Context, spec deliveryLiveSpec) (any, error)
}

var DeliveryLiveKinds = map[string]deliveryLiveClasses{
	legionIssueView: {
		Body:  reflect.TypeFor[LegionIssueResponse](),
		whole: []string{"issue", "project", "configured", "state", "read", "runs_revision"},
		parse: parseLegionIssueLiveView,
		read:  (*DeliveryHub).readLegionIssueView,
	},
}

func (spec deliveryLiveSpec) classes() deliveryLiveClasses {
	return DeliveryLiveKinds[spec.kind]
}

func deliveryLiveRevision(encoded []byte) string {
	hash := fnv.New64a()
	_, _ = hash.Write(encoded)
	return hex.EncodeToString(hash.Sum(nil))
}
