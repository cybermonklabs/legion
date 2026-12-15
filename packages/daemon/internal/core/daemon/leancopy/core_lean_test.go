//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var workflowNoticeIdentity = leanlink.NewTheorems("../../lean", "Cores.Core",
	"Core.workflowNoticeSubject_slash_collision")

func TestLean_workflowNoticeSubject_slash_collision(t *testing.T) {
	workflowNoticeIdentity.Check(t, "Core.workflowNoticeSubject_slash_collision")
}
