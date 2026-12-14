//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var codec = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Workflow.Codec", Names: []string{
	"Workflow.state_get_put", "Workflow.pullRequest_get_put", "Workflow.task_get_put",
	"Workflow.lineStep_get_put", "Workflow.run_get_put", "Workflow.row_get_put", "Workflow.applied_get_put",
	"Workflow.owed_get_put", "Workflow.event_get_put", "Workflow.report_get_put", "Workflow.effect_get_put",
	"Workflow.owe_get_put", "Workflow.handoff_get_put", "Workflow.notice_get_put", "Workflow.refusal_get_put",
	"Workflow.workPoint_get_put",
}}

func TestLean_state_get_put(t *testing.T)       { codec.Check(t, "Workflow.state_get_put") }
func TestLean_pullRequest_get_put(t *testing.T) { codec.Check(t, "Workflow.pullRequest_get_put") }
func TestLean_task_get_put(t *testing.T)        { codec.Check(t, "Workflow.task_get_put") }
func TestLean_lineStep_get_put(t *testing.T)    { codec.Check(t, "Workflow.lineStep_get_put") }
func TestLean_run_get_put(t *testing.T)         { codec.Check(t, "Workflow.run_get_put") }
func TestLean_row_get_put(t *testing.T)         { codec.Check(t, "Workflow.row_get_put") }
func TestLean_applied_get_put(t *testing.T)     { codec.Check(t, "Workflow.applied_get_put") }
func TestLean_owed_get_put(t *testing.T)        { codec.Check(t, "Workflow.owed_get_put") }
func TestLean_event_get_put(t *testing.T)       { codec.Check(t, "Workflow.event_get_put") }
func TestLean_report_get_put(t *testing.T)      { codec.Check(t, "Workflow.report_get_put") }
func TestLean_effect_get_put(t *testing.T)      { codec.Check(t, "Workflow.effect_get_put") }
func TestLean_owe_get_put(t *testing.T)         { codec.Check(t, "Workflow.owe_get_put") }
func TestLean_handoff_get_put(t *testing.T)     { codec.Check(t, "Workflow.handoff_get_put") }
func TestLean_notice_get_put(t *testing.T)      { codec.Check(t, "Workflow.notice_get_put") }
func TestLean_refusal_get_put(t *testing.T)     { codec.Check(t, "Workflow.refusal_get_put") }
func TestLean_workPoint_get_put(t *testing.T)   { codec.Check(t, "Workflow.workPoint_get_put") }
