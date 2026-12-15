package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	deliverycopy "github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
)

type WorkflowDeliveryRun struct {
	Limits         daemon.Limits
	DeliveryLimits delivery.Limits
	State          daemon.WorkflowDeliveryState
}

func EncodeWorkflowDeliveryRun(l daemon.Limits, dl delivery.Limits, s daemon.WorkflowDeliveryState) []byte {
	return deliverycopy.Encode(WorkflowDeliveryRun{Limits: l, DeliveryLimits: dl, State: s})
}

func EncodeWorkflowDeliveryEvent(e daemon.WorkflowDeliveryEvent) []byte {
	return deliverycopy.Encode(e)
}

func EncodeWorkflowDeliveryStep(s daemon.WorkflowDeliveryState, effects []daemon.WorkflowDeliveryEffect) []byte {
	var w leancodec.Writer
	deliverycopy.Put(&w, s)
	deliverycopy.Put(&w, effects)
	return w.Bytes()
}

func DecodeWorkflowDeliveryStep(b []byte) (daemon.WorkflowDeliveryState, []daemon.WorkflowDeliveryEffect, error) {
	r := leancodec.NewReader(b)
	s := deliverycopy.Get[daemon.WorkflowDeliveryState](r)
	effects := deliverycopy.Get[[]daemon.WorkflowDeliveryEffect](r)
	return s, effects, r.Done()
}
