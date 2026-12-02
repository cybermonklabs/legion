package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The record a woken role reads: WakeTask for each wake and each stop, and the retells a cancel and
// a release's record make of a wake's start (CancelledWakeTask, PausedWakeTask, ReleasedWakeTask,
// TakenOverWakeTask). These rows read no database. The wakes themselves are in wake_test.go.

// R6: every wake's task names the wake and what it was about as its fields, so the woken agent's
// first turn reads why its pod came back without reading anything else. A message stored for the
// woken session reaches it for 72 hours after it was stored (stored_for).
func TestWakeTaskNamesItsWake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind, detail string
		want         texts.PodWakeRecord
	}{
		{kind: pods.WakeAgentMessage, detail: "session-1",
			want: texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake, Issue: "LEGION-208"}, Wake: pods.WakeAgentMessage, Session: "session-1",
				StoredReachesSession: true, StoredFor: (72 * time.Hour).String(), RefusedSenderSendsAgain: true}},
		{kind: pods.WakeFollowedTopic, detail: "notifications.team_x",
			want: texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake, Issue: "LEGION-208"}, Wake: pods.WakeFollowedTopic, Topic: "notifications.team_x",
				SubscriptionsKept: true, FollowedFromOwnConsumer: true, FollowedMayComeFirst: true}},
		{kind: pods.WakeBackstop, detail: "implementer",
			want: texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake, Issue: "LEGION-208"}, Wake: pods.WakeBackstop, ArmedFor: "implementer"}},
		{kind: "other", detail: "what it was about",
			want: texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake, Issue: "LEGION-208"}, Wake: "other", Detail: "what it was about"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			if got := PodWake("LEGION-208", tc.kind, tc.detail); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("PodWake(%s) = %+v, want %+v", tc.kind, got, tc.want)
			}
			read := readTaskOf(t, WakeTask("LEGION-208", tc.kind, tc.detail, StoppedByRelease))
			if read.fields["kind"] != string(texts.PodWake) || read.fields["wake"] != tc.kind || read.fields["stopped_by"] != texts.StoppedByRelease {
				t.Fatalf("the wake's task names %v, want kind %s, wake %s and stopped_by %s", read.fields, texts.PodWake, tc.kind, texts.StoppedByRelease)
			}
		})
	}
}

// Decision 16 of dispatch://INFRA-3759: a wake of a session a project's pause stopped says so,
// as the field stopped_by: pause, where a release's wake says stopped_by: release; the pod, the
// workspace and the unpushed work are as the session left them, which the reader's prompt says of
// that word. The fields about what woke it stay as they are for a release's wake.
func TestTheWakeTaskOfASessionAPauseStoppedSaysThePauseStoppedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind, detail string
		key, want    string
	}{
		{kind: pods.WakeRoleMessage, detail: "legion-LEGION-208-implementer", key: "topic", want: notify.RoleTopicPrefix + "legion-LEGION-208-implementer"},
		{kind: pods.WakeAgentMessage, detail: "session-1", key: "session", want: "session-1"},
		{kind: pods.WakeFollowedTopic, detail: "notifications.team.x", key: "topic", want: "notifications.team.x"},
		{kind: pods.WakeBackstop, detail: "implementer", key: "armed_for", want: "implementer"},
		{kind: "other", detail: "what it was about", key: "detail", want: "what it was about"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			paused := readTaskOf(t, WakeTask("LEGION-208", tc.kind, tc.detail, StoppedByPause))
			released := readTaskOf(t, WakeTask("LEGION-208", tc.kind, tc.detail, StoppedByRelease))
			if paused.fields["stopped_by"] != texts.StoppedByPause || released.fields["stopped_by"] != texts.StoppedByRelease {
				t.Fatalf("stopped_by after a pause = %q and after a release = %q, want %q and %q",
					paused.fields["stopped_by"], released.fields["stopped_by"], texts.StoppedByPause, texts.StoppedByRelease)
			}
			if paused.fields["wake"] != tc.kind || paused.fields[tc.key] != tc.want {
				t.Fatalf("the wake's task after a pause names %v, want wake %s and %s %q", paused.fields, tc.kind, tc.key, tc.want)
			}
			delete(paused.fields, "stopped_by")
			delete(released.fields, "stopped_by")
			if !reflect.DeepEqual(paused.fields, released.fields) {
				t.Fatalf("the wake's task after a pause names %v, and after a release %v: want them to differ in stopped_by alone", paused.fields, released.fields)
			}
		})
	}
}

// retoldWakes are the wakes the retells of a wake's task are tried on, with the sentences the queue
// appends after a reviewer's wake task, which every retell keeps.
var retoldWakes = []struct{ kind, detail string }{
	{kind: pods.WakeChecks, detail: "head1 failed build"},
	{kind: pods.WakeRoleMessage, detail: "legion-LEGION-208-implementer"},
	{kind: pods.WakeAgentMessage, detail: "session-1"},
	{kind: pods.WakeFollowedTopic, detail: "notifications.team.x"},
	{kind: pods.WakeBackstop, detail: "implementer"},
	{kind: pods.WakeDelivery, detail: "a notice of LEGION-208"},
}

const appendedToWakeTask = "\nThe review round's two sentences follow the wake's task."

// A woken role's wake record is true (dispatch://INFRA-3589), against decision 12 of
// dispatch://INFRA-3759: a cancel of an idle release made while the project is paused keeps a wake
// that the release let run, and the release took no pod. The kept start's task becomes the task
// WakeTask writes for a session the pause stopped: the same wake and detail under stopped_by:
// pause, with the sentences the queue appended after it, such as a reviewer's review round. A task
// that does not name the release as what stopped the session is left as it is.
func TestAPausedWakeTaskIsTheTaskOfAWakeOfARoleThePauseStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range retoldWakes {
		for _, suffix := range []string{"", appendedToWakeTask} {
			released := WakeTask("LEGION-208", tc.kind, tc.detail, StoppedByRelease) + suffix
			want := WakeTask("LEGION-208", tc.kind, tc.detail, StoppedByPause) + suffix
			if got := PausedWakeTask(tc.kind, tc.detail, released); got != want {
				t.Errorf("PausedWakeTask(%s, %q, %q) = %q, want %q", tc.kind, tc.detail, released, got, want)
			}
		}
	}
	for _, task := range []string{"", "Implement LEGION-208.", WakeTask("LEGION-208", pods.WakeChecks, "head1 failed build", StoppedByPause)} {
		if got := PausedWakeTask(pods.WakeChecks, "head1 failed build", task); got != task {
			t.Errorf("PausedWakeTask(%s, %q) = %q, want the task as it is: it says nothing of a release", pods.WakeChecks, task, got)
		}
	}
}

// A woken role's wake record is true (dispatch://INFRA-3589, R4): a wake of a role that a
// project's pause stopped, taken while a release that recorded the role still stood, is told the
// pause's word, and the release's record then takes the pod. The record retells that wake's start
// as the task WakeTask writes for a session the release stopped: the same wake and detail under
// stopped_by: release, with the sentences the queue appended after it, such as a reviewer's review
// round. ReleasedWakeTask is the inverse of PausedWakeTask both ways. A task that does not name
// the pause as what stopped the session is left as it is.
func TestAReleasedWakeTaskIsTheInverseOfAPausedWakeTask(t *testing.T) {
	t.Parallel()
	for _, tc := range retoldWakes {
		for _, suffix := range []string{"", appendedToWakeTask} {
			released := WakeTask("LEGION-208", tc.kind, tc.detail, StoppedByRelease) + suffix
			paused := WakeTask("LEGION-208", tc.kind, tc.detail, StoppedByPause) + suffix
			if got := ReleasedWakeTask(tc.kind, tc.detail, paused); got != released {
				t.Errorf("ReleasedWakeTask(%s, %q, %q) = %q, want %q", tc.kind, tc.detail, paused, got, released)
			}
			if got := ReleasedWakeTask(tc.kind, tc.detail, PausedWakeTask(tc.kind, tc.detail, released)); got != released {
				t.Errorf("ReleasedWakeTask(%s, PausedWakeTask(%s, %q)) = %q, want the task as it was", tc.kind, tc.kind, released, got)
			}
			if got := PausedWakeTask(tc.kind, tc.detail, ReleasedWakeTask(tc.kind, tc.detail, paused)); got != paused {
				t.Errorf("PausedWakeTask(%s, ReleasedWakeTask(%s, %q)) = %q, want the task as it was", tc.kind, tc.kind, paused, got)
			}
		}
	}
	for _, task := range []string{"", "Implement LEGION-208.", WakeTask("LEGION-208", pods.WakeChecks, "head1 failed build", StoppedByRelease)} {
		if got := ReleasedWakeTask(pods.WakeChecks, "head1 failed build", task); got != task {
			t.Errorf("ReleasedWakeTask(%s, %q) = %q, want the task as it is: it says nothing of a pause", pods.WakeChecks, task, got)
		}
	}
}

// A woken role's wake record is true (dispatch://INFRA-3589, R4): a cancel of an idle release keeps
// the wake's start of a role whose claim a close, a linger or an operator took over, and the role
// reads that start's task when the operator resumes it. The release took no pod. So the task
// becomes the same wake and detail with stopped_by: release_cancelled, which says that the release
// did not finish and the role goes on in the same pod with its session, its workspace and any work
// it had not pushed as it left them: the wake's own fields and the sentences the queue appended
// stay. A task that does not name the release as what stopped the session is left as it is.
func TestATakenOverWakeTaskIsTheTaskOfAWakeOfACancelledRelease(t *testing.T) {
	t.Parallel()
	for _, tc := range retoldWakes {
		for _, suffix := range []string{"", appendedToWakeTask} {
			released := WakeTask("LEGION-208", tc.kind, tc.detail, StoppedByRelease) + suffix
			// The control: the task the retell is given says that an idle release stopped the session
			// and took the pod, the word the retell must not keep.
			control := readTaskOf(t, released)
			if control.fields["stopped_by"] != texts.StoppedByRelease || control.fields["wake"] != tc.kind {
				t.Fatalf("control: WakeTask(%s, %q, StoppedByRelease) names %v, want wake %s and stopped_by %s", tc.kind, tc.detail, control.fields, tc.kind, texts.StoppedByRelease)
			}
			got := TakenOverWakeTask(tc.kind, tc.detail, released)
			if want := WakeTask("LEGION-208", tc.kind, tc.detail, stoppedByCancelledRelease) + suffix; got != want {
				t.Fatalf("TakenOverWakeTask(%s, %q, %q) = %q, want %q", tc.kind, tc.detail, released, got, want)
			}
			told := readTaskOf(t, got)
			if told.fields["stopped_by"] != texts.StoppedByCancelledRelease {
				t.Errorf("TakenOverWakeTask(%s, %q) names stopped_by %q, want %q", tc.kind, tc.detail, told.fields["stopped_by"], texts.StoppedByCancelledRelease)
			}
			delete(told.fields, "stopped_by")
			delete(control.fields, "stopped_by")
			if !reflect.DeepEqual(told.fields, control.fields) {
				t.Errorf("TakenOverWakeTask(%s, %q) names %v, want the wake's fields as they were, %v: the wake's own fields stay", tc.kind, tc.detail, told.fields, control.fields)
			}
		}
	}
	for _, task := range []string{"", "Implement LEGION-208.", WakeTask("LEGION-208", pods.WakeChecks, "head1 failed build", StoppedByPause)} {
		if got := TakenOverWakeTask(pods.WakeChecks, "head1 failed build", task); got != task {
			t.Errorf("TakenOverWakeTask(%s, %q) = %q, want the task as it is: it says nothing of a release that took the pod", pods.WakeChecks, task, got)
		}
	}
}

// R3 of dispatch://INFRA-3589: a wake that comes during a release is applied again, never dropped
// in silence. A CI settlement and a backstop reach the woken role only through the wake's task,
// so a cancel that drops such a wake hands its task to the role's resume. A wake of a role that a
// project's pause stopped, taken while the release stood, names the pause, which says that the pod
// was kept. The cancel kept the pod, so the resume carries that task as it is, with the sentences
// the queue appended after it. A message wake still answers "": its message reaches the session
// anyway.
func TestACancelledWakeTaskKeepsThePausesWordsOfASettlementOrABackstop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, detail string }{
		{kind: pods.WakeChecks, detail: "head1 failed build"},
		{kind: pods.WakeBackstop, detail: "implementer"},
	} {
		for _, suffix := range []string{"", appendedToWakeTask} {
			paused := WakeTask("LEGION-208", tc.kind, tc.detail, StoppedByPause) + suffix
			if got := CancelledWakeTask(tc.kind, tc.detail, paused); got != paused {
				t.Errorf("CancelledWakeTask(%s, %q, %q) = %q, want the task as it is: the cancel kept the pod the pause kept", tc.kind, tc.detail, paused, got)
			}
			released := WakeTask("LEGION-208", tc.kind, tc.detail, StoppedByRelease) + suffix
			if got, want := CancelledWakeTask(tc.kind, tc.detail, released), WakeTask("LEGION-208", tc.kind, tc.detail, stoppedByCancelledRelease)+suffix; got != want {
				t.Errorf("CancelledWakeTask(%s, %q, %q) = %q, want %q", tc.kind, tc.detail, released, got, want)
			}
		}
	}
	for _, tc := range []struct{ kind, detail string }{
		{kind: pods.WakeRoleMessage, detail: "legion-LEGION-208-implementer"},
		{kind: pods.WakeAgentMessage, detail: "session-1"},
		{kind: pods.WakeFollowedTopic, detail: "notifications.team.x"},
	} {
		for _, stop := range []WakeStop{StoppedByRelease, StoppedByPause} {
			if task := WakeTask("LEGION-208", tc.kind, tc.detail, stop); CancelledWakeTask(tc.kind, tc.detail, task) != "" {
				t.Errorf("CancelledWakeTask(%s, %q) = %q, want none: the message reaches the session anyway", tc.kind, task, CancelledWakeTask(tc.kind, tc.detail, task))
			}
		}
	}
	if got := CancelledWakeTask(pods.WakeChecks, "head1 failed build", "Implement LEGION-208."); got != "" {
		t.Errorf("CancelledWakeTask(%s, a task no wake wrote) = %q, want none", pods.WakeChecks, got)
	}
	if got := CancelledWakeTask(pods.WakeChecks, "head1 failed build", WakeTask("LEGION-208", pods.WakeBackstop, "implementer", StoppedByRelease)); got != "" {
		t.Errorf("CancelledWakeTask(%s, the task of a backstop) = %q, want none: the task is no task of that wake", pods.WakeChecks, got)
	}
	if got := CancelledWakeTask(pods.WakeChecks, "head2 failed lint", WakeTask("LEGION-208", pods.WakeChecks, "head1 failed build", StoppedByRelease)); got != "" {
		t.Errorf("CancelledWakeTask(%s, a detail its task does not name) = %q, want none: the task is no task of that wake", pods.WakeChecks, got)
	}
}

// R4 of dispatch://INFRA-3589, the woken role's wake record is true: every retell changes the
// record's stopped_by line alone (retellWakeTask) and cuts no words out of any other field. A
// detail is whatever the wake names, a role token, a session, a head's settlement, and here it
// holds the very words of a stopped_by line, so a retell that cut the first such words in the task
// would change the detail and leave the field. The detail stays as it was and the field is told in
// the new word. Each kind of WakeTask, a kind still to come among them (its default), is told so by
// every retell, with what the queue appended after it kept.
func TestARetellChangesTheStoppedByLineAlone(t *testing.T) {
	t.Parallel()
	const tricky = "legion-LEGION-208-implementer\nstopped_by: release\nand more"
	for _, tc := range retoldWakes {
		for _, retelling := range []struct {
			name     string
			from, to WakeStop
			retell   func(kind, detail, task string) string
		}{
			{name: "PausedWakeTask", from: StoppedByRelease, to: StoppedByPause, retell: PausedWakeTask},
			{name: "ReleasedWakeTask", from: StoppedByPause, to: StoppedByRelease, retell: ReleasedWakeTask},
			{name: "TakenOverWakeTask", from: StoppedByRelease, to: stoppedByCancelledRelease, retell: TakenOverWakeTask},
		} {
			task := WakeTask("LEGION-208", tc.kind, tricky, retelling.from) + appendedToWakeTask
			want := WakeTask("LEGION-208", tc.kind, tricky, retelling.to) + appendedToWakeTask
			if got := retelling.retell(tc.kind, tricky, task); got != want {
				t.Errorf("%s(%s, %q, %q) = %q, want %q: the detail stays and the field is told in the new word",
					retelling.name, tc.kind, tricky, task, got, want)
			}
		}
	}
}

// A role message wake tells the woken role what Envoy kept for it (dispatch://INFRA-2846/spec
// R7), each as a field: the role topic the message was published to, that Envoy keeps a role
// message for one hour, that a kept message reaches the woken session as a card that shows
// kept_at, possibly before the wake's task, unless its hour ended before the session came back,
// that Envoy tells its sender when it drops one, and that a message sent with keep: false is not
// kept, so its sender sends it again. The task states the same fields whether an idle release or
// a project's pause stopped the session, and stopped_by names which.
func TestTheRoleMessageWakeTaskSaysWhatWasKept(t *testing.T) {
	t.Parallel()
	want := texts.PodWakeRecord{TaskHead: texts.TaskHead{Kind: texts.PodWake, Issue: "LEGION-208"}, Wake: pods.WakeRoleMessage,
		Topic: notify.RoleTopicPrefix + "legion-LEGION-208-implementer", KeptFor: time.Hour.String(), KeptCardField: "kept_at",
		KeptCardMayComeFirst: true, ExpiredDoesNotReach: true, SenderToldOfDrop: true, NotKeptWith: "keep: false", SenderSendsAgain: true}
	if got := PodWake("LEGION-208", pods.WakeRoleMessage, "legion-LEGION-208-implementer"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the role message wake = %+v, want %+v", got, want)
	}
	var fields []map[string]string
	for _, stop := range []WakeStop{StoppedByRelease, StoppedByPause} {
		read := readTaskOf(t, WakeTask("LEGION-208", pods.WakeRoleMessage, "legion-LEGION-208-implementer", stop))
		if read.fields["stopped_by"] != stop.word() || read.fields["topic"] != want.Topic || read.fields["kept_for"] != want.KeptFor ||
			read.fields["kept_card_field"] != want.KeptCardField || read.fields["not_kept_with"] != want.NotKeptWith {
			t.Fatalf("the role message wake's task, stop %d, names %v, want stopped_by %s and the facts of R7", stop, read.fields, stop.word())
		}
		delete(read.fields, "stopped_by")
		fields = append(fields, read.fields)
	}
	if !reflect.DeepEqual(fields[0], fields[1]) {
		t.Fatalf("the role message wake's task names %v after a release and %v after a pause: want them to differ in stopped_by alone", fields[0], fields[1])
	}
}
