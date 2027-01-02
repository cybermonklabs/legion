package core

import (
	"context"
	"reflect"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
)

type deliveryLiveClasses struct {
	Body  reflect.Type `json:"-" dispatch:"private"`
	whole map[string][]string
	out   []string
	parse func(spec *deliveryLiveSpec, view DeliveryLiveView) *dispatchwire.LiveError
	read  func(h *DeliveryHub, ctx context.Context, spec deliveryLiveSpec, now time.Time, into *deliveryViewRead) (any, error)
}

var DeliveryLiveKinds = map[string]deliveryLiveClasses{
	LegionBoardView: {
		Body: reflect.TypeFor[LegionBoardResponse](),
		whole: map[string][]string{
			"project": nil, "header": nil, "columns": nil, "telemetry": {"window"}, "settings": nil,
		},
		out:   []string{"computed_at"},
		parse: parseLegionLiveView,
		read:  (*DeliveryHub).readLegionBoardView,
	},
	legionIssueView: {
		Body: reflect.TypeFor[LegionIssueResponse](),
		whole: map[string][]string{
			"issue": nil, "project": nil, "configured": nil, "state": nil, "read": nil, "runs_revision": nil,
		},
		parse: parseLegionIssueLiveView,
		read:  (*DeliveryHub).readLegionIssueView,
	},
}

func (spec deliveryLiveSpec) classes() deliveryLiveClasses {
	return DeliveryLiveKinds[spec.kind]
}
