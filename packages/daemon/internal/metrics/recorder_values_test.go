package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func requireSamples(t *testing.T, r *Registry, samples ...string) {
	t.Helper()
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range samples {
		if !strings.Contains(w.Body.String(), "\n"+sample+"\n") {
			t.Errorf("missing exact sample %q", sample)
		}
	}
}

func TestCounterRecordersChangeTheirSeries(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	r.MergeForward()
	r.IssueMerged()
	r.ReviewReask()
	r.ClaimRetired()
	r.HeadMove("planning")
	r.PhaseChange("planning")
	r.Wake("ran")
	r.OutboxEffect("supervise", "done")
	r.StreamReconnect("shim")
	r.StreamDropped("hello")
	r.PodStarted("started")
	requireSamples(t, r,
		`legion_merge_forwards_total{project="TEST"} 1`,
		`legion_issues_merged_total{project="TEST"} 1`,
		`legion_review_reasks_total{project="TEST"} 1`,
		`legion_claims_retired_total{project="TEST"} 1`,
		`legion_head_moves_total{phase="planning",project="TEST"} 1`,
		`legion_phase_changes_total{project="TEST",to="planning"} 1`,
		`legion_wakes_total{outcome="ran",project="TEST"} 1`,
		`legion_outbox_effects_total{kind="supervise",outcome="done",project="TEST"} 1`,
		`legion_worker_stream_reconnects_total{kind="shim",project="TEST"} 1`,
		`legion_worker_stream_dropped_frames_total{class="hello",project="TEST"} 1`,
		`legion_pod_starts_total{outcome="started",project="TEST"} 1`,
	)
}

func TestDurationRecordersObserveSeconds(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	r.Launch("create", 2*time.Second)
	r.RoleStart("start", 2*time.Second)
	r.StepNextStart("planning", 2*time.Second)
	r.StepFirstTurn("planning", 2*time.Second)
	r.PodFirstRegistration(2 * time.Second)
	r.PodStartStage("scheduled", 2*time.Second)
	r.BootStage("store", 2*time.Second)
	r.Turn("implementer", "ended", 2*time.Second)
	r.AdmissionPass(2 * time.Second)
	r.StatePage(2 * time.Second)
	r.IntakeWait("dispatch", 2*time.Second)
	r.KubeLimiterWait("launch", 2*time.Second)
	requireSamples(t, r,
		`legion_launch_seconds_sum{kind="create",project="TEST"} 2`,
		`legion_role_start_seconds_sum{kind="start",project="TEST"} 2`,
		`legion_step_next_start_seconds_sum{phase="planning",project="TEST"} 2`,
		`legion_step_first_turn_seconds_sum{phase="planning",project="TEST"} 2`,
		`legion_pod_first_registration_seconds_sum{project="TEST"} 2`,
		`legion_pod_start_stage_seconds_sum{project="TEST",stage="scheduled"} 2`,
		`legion_boot_stage_seconds_sum{project="TEST",stage="store"} 2`,
		`legion_turn_seconds_sum{project="TEST",role="implementer"} 2`,
		`legion_turns_total{outcome="ended",project="TEST",role="implementer"} 1`,
		`legion_admission_pass_seconds_sum{project="TEST"} 2`,
		`legion_state_page_seconds_sum{project="TEST"} 2`,
		`legion_intake_wait_seconds_sum{consumer="dispatch",project="TEST"} 2`,
		`legion_kube_rate_limiter_wait_seconds_sum{limiter="client",project="TEST",purpose="launch"} 2`,
	)
}

func TestGaugeRecordersReplaceTheirValues(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	r.AdmissionCap(7)
	r.AdmissionCap(3)
	r.AdmissionSlots("working", 2)
	r.AdmissionWaiting("cap", 4)
	r.EffectGoroutines(5)
	r.OutboxRows("supervise", "due", 6)
	r.OutboxOldest("supervise", 7*time.Second)
	r.StateLag(8 * time.Second)
	r.IssueStranded("held", "planning", 9)
	r.StreamConnections("shim", 10)
	r.StreamQueue(11)
	r.SessionConnections("agent", 12)
	r.SetIntakePending("dispatch", 13)
	r.SetIntakeOldest("dispatch", 14*time.Second)
	requireSamples(t, r,
		`legion_admission_cap{project="TEST"} 3`,
		`legion_admission_slots{holder="working",project="TEST"} 2`,
		`legion_admission_waiting{project="TEST",reason="cap"} 4`,
		`legion_effect_goroutines{project="TEST"} 5`,
		`legion_outbox_rows{kind="supervise",project="TEST",state="due"} 6`,
		`legion_outbox_oldest_eligible_seconds{kind="supervise",project="TEST"} 7`,
		`legion_state_lag_seconds{project="TEST"} 8`,
		`legion_issues_stranded{phase="planning",project="TEST",why="held"} 9`,
		`legion_worker_stream_connections{kind="shim",project="TEST"} 10`,
		`legion_worker_stream_queue_frames{project="TEST"} 11`,
		`legion_session_connections{project="TEST",side="agent"} 12`,
		`legion_intake_pending{consumer="dispatch",project="TEST"} 13`,
		`legion_intake_oldest_pending_seconds{consumer="dispatch",project="TEST"} 14`,
	)
}
