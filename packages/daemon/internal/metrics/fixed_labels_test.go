package metrics

import (
	"testing"
	"time"
)

func TestFixedLabelConstantsRecordTheirSeries(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	r.SessionConnections(SessionAgent, 2)
	r.OutboxEffect("supervise", OutboxDone)
	r.OutboxRows("supervise", OutboxDue, 2)
	r.Turn("implementer", TurnEnded, time.Second)
	r.Wake(WakeRan)
	r.PodStartStage(PodScheduled, time.Second)
	r.BootStage(BootStore, time.Second)
	r.PodStarted(PodStarted)
	r.AdmissionSlots(HolderWorking, 2)
	r.AdmissionWaiting(WaitCap, 2)
	r.IssueStranded(StrandedHeld, "planning", 2)
	r.KubeRequest(KubeLaunch, KubeTriggerLaunch, KubeGet, KubePods, 200, time.Second)
	r.GitHubAnswered(GitHubAnswer{Installation: "1", App: "implement", Caller: "outbox", Bucket: GitHubCore, Status: 200})
	requireSamples(t, r,
		`legion_session_connections{project="TEST",side="agent"} 2`,
		`legion_outbox_effects_total{kind="supervise",outcome="done",project="TEST"} 1`,
		`legion_outbox_rows{kind="supervise",project="TEST",state="due"} 2`,
		`legion_turns_total{outcome="ended",project="TEST",role="implementer"} 1`,
		`legion_wakes_total{outcome="ran",project="TEST"} 1`,
		`legion_pod_start_stage_seconds_count{project="TEST",stage="scheduled"} 1`,
		`legion_boot_stage_seconds_count{project="TEST",stage="store"} 1`,
		`legion_pod_starts_total{outcome="started",project="TEST"} 1`,
		`legion_admission_slots{holder="working",project="TEST"} 2`,
		`legion_admission_waiting{project="TEST",reason="cap"} 2`,
		`legion_issues_stranded{phase="planning",project="TEST",why="held"} 2`,
		`legion_kube_requests_total{code="200",project="TEST",purpose="launch",resource="pods",trigger="launch",verb="get"} 1`,
		`legion_github_requests_total{app="implement",bucket="core",caller="outbox",code="200",installation="1",project="TEST"} 1`,
	)
}
