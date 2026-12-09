package raw

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The pods of these tests, by the UID a launch's incarnation names each by.
const (
	podA = "00000000-0000-4000-8000-000000000011"
	podB = "00000000-0000-4000-8000-000000000012"
	podC = "00000000-0000-4000-8000-000000000013"
	podD = "00000000-0000-4000-8000-000000000014"
	podE = "00000000-0000-4000-8000-000000000015"
	podF = "00000000-0000-4000-8000-000000000016"
	podG = "00000000-0000-4000-8000-000000000017"
	podH = "00000000-0000-4000-8000-000000000018"
	podI = "00000000-0000-4000-8000-000000000019"
	podJ = "00000000-0000-4000-8000-000000000020"
)

// The four lines of a successful teardown of an issue's pod: the idle release and the release of
// a pod no role can use as legion-v19.57.3, legion-v20.42.5 and legion-v22.14.1 write them
// (daemon/outbox.go, releaseIssue), and the same two as the later releases word them.
const (
	idleReleaseLine    = "outbox: released the idle pod of an issue; its roles resume in the same sessions at the next wake"
	noRoleReleaseLine  = "outbox: released the pod of an issue no role can use; the release suspended no role, so no session is waiting for a wake"
	idleReleaseLong    = "outbox: released the idle pod of an issue, whose workspace held no unpushed commit on a working copy or a bookmark and no working-copy change; its roles resume in the same sessions at the next wake"
	noRoleReleaseLater = "outbox: released the pod of an issue no role can use; the release suspended no role, and a role that a pause or an earlier release stopped comes back at its own next wake, in a new pod"
)

// A role's launch names the pod its process runs in by the pod's UID, in the incarnation
// `<pod UID>/<generation>` of every recorded release's `supervise: launched` line. So an issue's
// pod lives from the first launch the record shows in it to the outbox's line of its teardown, or
// to the first launch in another pod, which replaced it, and every role launched in it between
// the two shares that one lifetime. The idle release suspends the pod's roles before its teardown,
// and a release that does not finish leaves them in the same pod, so no suspension ends a lifetime.
// A release that writes a pod's start beside each launch (`supervise: started a role's process in
// its issue pod`) gives the same lifetimes, in whichever order the two lines of one start are read.
func TestAPodLivesFromItsFirstLaunchToItsTeardownOrItsReplacement(t *testing.T) {
	t.Parallel()
	launched := func(at, issue, role string, generation int, pod string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"supervise: launched","claim":"legion-acme-acme-%s-%s","generation":%d,"incarnation":"%s/%d","resumed":%t}`,
			at, issue, role, generation, pod, generation, generation > 1)
	}
	started := func(at, issue, role string, generation int) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"supervise: started a role's process in its issue pod","claim":"legion-acme-acme-%s-%s","generation":%d,"pod":"legion-acme-acme-%s"}`,
			at, issue, role, generation, issue)
	}
	suspended := func(at, issue, role string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"supervise: suspended","claim":"legion-acme-acme-%s-%s","by":"released","reason":"the issue's pod has been idle for the release period"}`,
			at, issue, role)
	}
	created := func(issue string) string {
		return fmt.Sprintf(`{"id":1%s,"seq":1,"issue_key":"ACME-%s","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:05:00Z","payload":{"key":"ACME-%s","project":"ACME","status":"todo","rank":"a%s","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
			issue, issue, issue, issue)
	}
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			// ACME-1, under a release that names its pods by its launches alone: two roles start
			// in one pod; its idle release suspends both, does not finish, and the planner goes
			// on in the same pod; the next release finishes; the planner comes back in a new pod,
			// which a release of a pod no role can use takes down; and it comes back again.
			launched("09:30:00", "1", "architect", 1, podA),
			launched("09:40:00", "1", "planner", 1, podA),
			suspended("10:10:00", "1", "architect"),
			suspended("10:10:00.5", "1", "planner"),
			launched("10:11:00", "1", "planner", 2, podA),
			suspended("10:30:00", "1", "planner"),
			`{"time":"2001-03-05T10:30:05Z","level":"INFO","msg":"`+idleReleaseLine+`","issue":"ACME-1","tree":"ACME-1","generation":1,"bundle":0}`,
			launched("10:45:00", "1", "planner", 3, podB),
			`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"`+noRoleReleaseLine+`","issue":"ACME-1","tree":"ACME-1","generation":1,"sandbox":"legion-acme-acme-1","claims":"architect=released planner=released"}`,
			launched("11:10:00", "1", "planner", 4, podC),
			// ACME-2: the daemon replaces its pod with no teardown line, and the launch in the
			// new pod ends the old one's lifetime.
			launched("09:30:00", "2", "implementer", 1, podD),
			launched("10:20:00", "2", "implementer", 2, podE),
			// ACME-3, under a release that writes each start beside its launch: two roles start
			// in one pod, the idle release takes it down, and the planner comes back in another.
			launched("09:30:00", "3", "architect", 1, podF),
			started("09:30:00.0001", "3", "architect", 1),
			launched("09:50:00", "3", "planner", 1, podF),
			started("09:50:00.0001", "3", "planner", 1),
			`{"time":"2001-03-05T10:40:00Z","level":"INFO","msg":"`+idleReleaseLong+`","issue":"ACME-3","tree":"ACME-3","generation":1}`,
			launched("11:05:00", "3", "planner", 2, podG),
			started("11:05:00.0001", "3", "planner", 2),
			// ACME-4: the start line of a process read ahead of its launch, then another role's
			// launch in the same pod.
			started("09:30:00", "4", "architect", 1),
			launched("09:30:00", "4", "architect", 1, podH),
			launched("10:00:00", "4", "planner", 1, podH),
			// ACME-5, under a later release: the release of a pod no role can use takes its pod
			// down, and its implementer comes back later in a new pod.
			launched("09:30:00", "5", "implementer", 1, podI),
			started("09:30:00.0001", "5", "implementer", 1),
			`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"`+noRoleReleaseLater+`","issue":"ACME-5","tree":"ACME-5","generation":1,"sandbox":"legion-acme-acme-5","claims":"implementer=failed"}`,
			launched("10:30:00", "5", "implementer", 2, podJ),
			started("10:30:00.0001", "5", "implementer", 2),
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(created("1")),
		RawEventsDir + "/ACME-2.jsonl": jsonLines(created("2")),
		RawEventsDir + "/ACME-3.jsonl": jsonLines(created("3")),
		RawEventsDir + "/ACME-4.jsonl": jsonLines(created("4")),
		RawEventsDir + "/ACME-5.jsonl": jsonLines(created("5")),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	at := func(clock string) string { return "2001-03-05T" + clock + "Z" }
	span := func(pod, start, end string, released bool) window.PodSpan {
		out := window.PodSpan{Pod: pod, Start: mustAt(t, at(start)), Released: released}
		if end != "" {
			out.End = mustAt(t, at(end))
		}
		return out
	}
	for _, row := range []struct {
		issue string
		want  []window.PodSpan
	}{
		{"ACME-1", []window.PodSpan{
			span(podA, "09:30:00", "10:30:05", true),
			span(podB, "10:45:00", "11:00:00", true),
			span(podC, "11:10:00", "", false),
		}},
		{"ACME-2", []window.PodSpan{
			span(podD, "09:30:00", "10:20:00", false),
			span(podE, "10:20:00", "", false),
		}},
		{"ACME-3", []window.PodSpan{
			span(podF, "09:30:00", "10:40:00", true),
			span(podG, "11:05:00", "", false),
		}},
		{"ACME-4", []window.PodSpan{
			span(podH, "09:30:00", "", false),
		}},
		{"ACME-5", []window.PodSpan{
			span(podI, "09:30:00", "10:00:00", true),
			span(podJ, "10:30:00", "", false),
		}},
	} {
		issue := w.Issues[row.issue]
		if issue == nil {
			t.Errorf("the window holds no %s", row.issue)
			continue
		}
		if got := issue.Timeline.Pods; !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s's pods are\n  %+v\nwant\n  %+v", row.issue, got, row.want)
		}
	}
}
