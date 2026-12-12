package raw

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// readerState is the window of the reader-state fixture, built once for the tests that read it,
// none of which changes it.
var readerState = sync.OnceValues(func() (window.Window, error) {
	return Build(rawFixture("reader-state"), BuildOptions{})
})

func TestChildrenWaitIsReadWithoutANewNotice(t *testing.T) {
	t.Parallel()
	w, err := readerState()
	if err != nil {
		t.Fatal(err)
	}
	want := []window.Wait{{Kind: "children", Start: mustAt(t, "2001-03-05T09:00:00Z"), End: mustAt(t, "2001-03-05T11:00:00Z"), EndedBy: "gate_closed", On: []string{"ACME-2"}}}
	if got := w.Issues["ACME-1"].Timeline.Waits; !reflect.DeepEqual(got, want) {
		t.Errorf("children waits = %+v; want %+v (one measured hour)", got, want)
	}
}

func TestReadmissionNoticeDoesNotMoveAChildrenWaitOn(t *testing.T) {
	t.Parallel()
	w, err := readerState()
	if err != nil {
		t.Fatal(err)
	}
	want := []window.Wait{{Kind: "children", Start: mustAt(t, "2001-03-05T09:10:00Z"), End: mustAt(t, "2001-03-05T11:00:00Z"), EndedBy: "child_done", On: []string{"ACME-4"}, Told: true}}
	if got := w.Issues["ACME-3"].Timeline.Waits; !reflect.DeepEqual(got, want) {
		t.Errorf("renewed children wait = %+v; want %+v", got, want)
	}
}

func TestAnArchitectTurnAloneLeavesTheRecordedStartUnestablished(t *testing.T) {
	t.Parallel()
	w, err := readerState()
	if err != nil {
		t.Fatal(err)
	}
	iss := w.Issues["ACME-5"]
	if len(iss.Timeline.Segments) != 0 || len(iss.Timeline.Slots) != 0 || len(iss.Timeline.Waits) != 0 {
		t.Errorf("a turn alone fabricated admitted work, a flight-dependent link wait or a slot: %+v", iss.Timeline)
	}
	if len(iss.Timeline.Turns) != 1 || iss.Timeline.Turns[0].Role != "architect" ||
		!iss.Timeline.Turns[0].Start.Equal(mustAt(t, "2001-03-05T09:30:00Z")) {
		t.Errorf("the observed architect turn was discarded: %+v", iss.Timeline.Turns)
	}
	// This source fixture records no pod or registration for ACME-5. Neither is
	// invented to replace the missing start; other fixtures retain both when seen.
	if len(iss.Timeline.Pods) != 0 || len(iss.Gates) != 0 {
		t.Errorf("the fixture gained unobserved pod or gate facts: pods=%+v gates=%+v", iss.Timeline.Pods, iss.Gates)
	}
	if len(iss.Timeline.Workflow) != 1 || iss.Timeline.Workflow[0].State != window.WorkflowUnknown {
		t.Errorf("unestablished history was defaulted started or unstarted: %+v", iss.Timeline.Workflow)
	}
	found := false
	for _, input := range w.Unreadable {
		found = found || input.Kind == "workflow-start" && input.Subject == iss.Key
	}
	if !found {
		t.Errorf("the missing start field/interval was not reported: %+v", w.Unreadable)
	}
}

func TestASuccessfulMergeReadDoesNotRepeatItsForwardMergeConflict(t *testing.T) {
	t.Parallel()
	w := stretchWindow(t)
	iss := w.Issues["ACME-1"]
	at := func(clock string) time.Time { return mustAt(t, "2001-03-05T"+clock+":00Z") }
	iss.Timeline.Segments = []window.WorkSegment{{Phase: "implementing", Start: at("10:00"), End: at("11:00")}, {Phase: "merging", Start: at("11:00"), End: at("12:00")}}
	iss.Timeline.Moves = []window.PhaseMove{{At: at("11:00"), From: "implementing", To: "merging", Trigger: "implementation_ready"}, {At: at("12:00"), From: "merging", To: "done", Trigger: "pull_request_merged"}}
	iss.Timeline.MergeForwards = []window.MergeForwardRound{{Start: at("11:15"), End: at("11:30"), Phase: "merging"}}
	ends := StretchEnds(iss)
	if len(ends) != 1 || !ends[0].Conflict {
		t.Fatalf("historical fitting conflict lost: %+v", ends)
	}
	buildStretchReads(&w)
	if got := iss.Timeline.MergeStateReads; len(got) != 1 || got[0].Mergeable != "MERGEABLE" {
		t.Errorf("successful endpoint reads = %+v; want one MERGEABLE read, retaining historical conflict for fitting", got)
	}
}

func TestAPodEndsAtUIDFencedReplacementOrAbsenceEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, msg, attrs string }{
		{"runtime replacement", "sandbox runtime: the pod of a finished update round is replaced", `"sandbox":"legion-acme-acme-1","pod":"` + podA + `","claim":"legion-acme-acme-1-architect"`},
		{"runtime replacement of an issue's pod", "sandbox runtime: the pod of a finished update round is replaced", `"sandbox":"legion-acme-acme-1","pod":"` + podA + `","issue":"ACME-1"`},
		{"absent claims pod", "supervise: the pod this issue's claims record is not there, and no update round is open over it; nothing is decided of this issue", `"issue":"ACME-1","pod":"` + podA + `"`},
		{"round replaced", "supervise: the pod of this update round is replaced and the round is over", `"issue":"ACME-1","round":"pod:` + podA + `","pod":"` + podB + `","atTheBound":false,"failedNotWaitedFor":null`},
		{"earlier release round replaced", "supervise: every worker of this update round has answered; the pod is replaced and the round is over", `"issue":"ACME-1","round":"pod:` + podA + `","pod":"` + podB + `","failedNotWaitedFor":[],"rescued":null,"unchecked":""`},
		{"round pod gone", "supervise: the pod this issue's update round was opened over is gone; the round is over", `"issue":"ACME-1","round":"pod:` + podA + `","pod":"` + podB + `"`},
		{"earlier release round pod gone", "supervise: the pod this issue's update round was opened over is gone, and the pod in its place has drifted from nothing; the round is over", `"issue":"ACME-1","round":"pod:` + podA + `","pod":"` + podB + `"`},
		{"podless round", "supervise: no claim of this issue records a pod, and the issue's Sandbox no longer holds the pod its update round was opened over", `"issue":"ACME-1","round":"pod:` + podA + `","sandboxPod":"` + podB + `"`},
		{"round lost work", "supervise: the pod of an open update round is gone; the roles that had not answered lost what they had not pushed", `"issue":"ACME-1","round":"pod:` + podA + `","pod":"` + podB + `","lost":null`},
		{"round pod gone over a kept volume", "supervise: the pod of an open update round is gone; its disk is a kept volume, so what the roles that had not answered did not push is still on it", `"issue":"ACME-1","round":"pod:` + podA + `","pod":"` + podB + `","lost":null`},
		{"round all answered", "supervise: the pod of this issue's update round is not there, and every claim of the round had answered; nothing was lost and the round is over", `"issue":"ACME-1","round":"pod:` + podA + `","pod":"` + podB + `"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			gone := func(clock string) string {
				return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":%q,%s}`, clock, row.msg, row.attrs)
			}
			launched := func(clock, uid string) string {
				return fmt.Sprintf(`{"time":"2001-03-05T%sZ","msg":"supervise: launched","claim":"legion-acme-acme-1-architect","generation":1,"incarnation":"%s/1","resumed":false}`, clock, uid)
			}
			for _, newer := range []bool{false, true} {
				lines := []string{bootLine, launched("09:30:00", podA)}
				if newer {
					lines = append(lines, launched("10:15:00", podB))
				}
				lines = append(lines, gone("10:30:00"), gone("10:45:00"))
				dir := writeRawDir(t, shortWindow(t), map[string]string{RawLogFile: jsonLines(lines...), RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:00:00", "todo", "", nil)})
				w, err := Build(dir, BuildOptions{})
				if err != nil {
					t.Fatal(err)
				}
				pods := w.Issues["ACME-1"].Timeline.Pods
				if newer {
					if len(pods) != 2 || !pods[1].End.IsZero() {
						t.Errorf("old UID closed newer pod: %+v", pods)
					}
					continue
				}
				if len(pods) != 1 || !pods[0].End.Equal(mustAt(t, "2001-03-05T10:30:00Z")) {
					t.Errorf("pod = %+v; want end 10:30, 0.5 waiting pod-hours over [10:00,12:00)", pods)
				}
			}
		})
	}
}

func stateEvent(key string, seq int, clock, status, parent string, blockers []string) string {
	links := "[]"
	if len(blockers) > 0 {
		links = fmt.Sprintf(`[%q]`, blockers[0])
	}
	return fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":%q,"project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T%sZ","payload":{"key":%q,"project":"ACME","status":%q,"rank":"a0","priority":1,"labels":["legion"],"parent":%q,"blocked_by":%s,"changed":["status"]}}`, seq, seq, key, clock, key, status, parent, links) + "\n"
}

func TestATreeWithoutRegistrationListsItsUnreadGateHistory(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"todo", "in_progress"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			dir := writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile: jsonLines(bootLine,
					`{"time":"2001-03-05T10:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", status, "", nil),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, input := range w.Unreadable {
				found = found || input.Kind == "gate-history" && input.Subject == "ACME-1" && input.Reason == "missing-registration"
			}
			if !found {
				t.Errorf("gate history not listed for tree already running at the reach: %+v", w.Unreadable)
			}
		})
	}
}
