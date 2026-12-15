//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var workflowDeliveryCodec = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowDeliveryLink",
	"Daemon.workflowDeliveryState_get_put", "Daemon.workflowDeliveryEvent_get_put",
	"Daemon.workflowDeliveryEffect_get_put", "Daemon.workflowDeliveryRun_get_put")

var workflowNoticeIdentity = leanlink.NewTheorems("../../lean", "Cores.Core",
	"Core.workflowNoticeSubject_slash_collision")

func TestLean_workflowNoticeSubject_slash_collision(t *testing.T) {
	workflowNoticeIdentity.Check(t, "Core.workflowNoticeSubject_slash_collision")
}

func TestLean_workflowDeliveryState_get_put(t *testing.T) {
	workflowDeliveryCodec.Check(t, "Daemon.workflowDeliveryState_get_put")
}
func TestLean_workflowDeliveryEvent_get_put(t *testing.T) {
	workflowDeliveryCodec.Check(t, "Daemon.workflowDeliveryEvent_get_put")
}
func TestLean_workflowDeliveryEffect_get_put(t *testing.T) {
	workflowDeliveryCodec.Check(t, "Daemon.workflowDeliveryEffect_get_put")
}
func TestLean_workflowDeliveryRun_get_put(t *testing.T) {
	workflowDeliveryCodec.Check(t, "Daemon.workflowDeliveryRun_get_put")
}
