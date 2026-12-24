package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/pods"
)

func TestWakeTaskNamesItsWake(t *testing.T) {
	t.Parallel()
	t.Run(pods.WakeFollowedTopic, func(t *testing.T) {
		const want = "The wake is a message published on a topic your session follows (`notifications.team_x`) while your pod was gone. " +
			"Envoy kept your subscriptions: that message, and every other one published on the topics you follow while you were away, " +
			"reaches this session from its own consumer, possibly before this task."
		task := WakeTask(pods.WakeFollowedTopic, "notifications.team_x", StoppedByRelease)
		if !strings.Contains(task, want) || !strings.Contains(task, "released") {
			t.Fatalf("WakeTask(%s) = %q, want it to name the release and %q", pods.WakeFollowedTopic, task, want)
		}
	})
}

func TestTheWakeTaskOfASessionAPauseStoppedSaysThePauseStoppedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind, detail, want string
	}{
		{kind: pods.WakeChecks, detail: "head1 failed build", want: "head1 failed build"},
		{kind: pods.WakeFollowedTopic, detail: "notifications.team.x", want: "a topic your session follows (`notifications.team.x`) while your session was stopped. Envoy kept your subscriptions:"},
		{kind: pods.WakeBackstop, detail: "the backstop came due", want: "your backstop running out"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			task := WakeTask(tc.kind, tc.detail, StoppedByPause)
			for _, want := range []string{"Your project was paused, and its pause stopped your session.",
				"Your pod, your workspace and any work you had not pushed are as you left them.", tc.want} {
				if !strings.Contains(task, want) {
					t.Fatalf("WakeTask(%s) after a pause = %q, want it to say %q", tc.kind, task, want)
				}
			}
			if strings.Contains(task, "released") || strings.Contains(task, "pod was gone") {
				t.Fatalf("WakeTask(%s) after a pause = %q, want no word of a release: the pause kept the pod", tc.kind, task)
			}
		})
	}
}

func TestAPausedWakeTaskIsTheTaskOfAWakeOfARoleThePauseStopped(t *testing.T) {
	t.Parallel()
	const appended = " The review round's two sentences follow the wake's task."
	for _, tc := range []struct{ kind, detail string }{
		{kind: pods.WakeChecks, detail: "head1 failed build"},
		{kind: pods.WakeRoleMessage, detail: "legion-LEGION-208-implementer"},
		{kind: pods.WakeAgentMessage, detail: "session-1"},
		{kind: pods.WakeFollowedTopic, detail: "notifications.team.x"},
		{kind: pods.WakeBackstop, detail: "the backstop armed for LEGION-208's implementer came due"},
		{kind: pods.WakeDelivery, detail: "a notice of LEGION-208"},
	} {
		for _, suffix := range []string{"", appended} {
			released := WakeTask(tc.kind, tc.detail, StoppedByRelease) + suffix
			want := WakeTask(tc.kind, tc.detail, StoppedByPause) + suffix
			if got := PausedWakeTask(tc.kind, tc.detail, released); got != want {
				t.Errorf("PausedWakeTask(%s, %q, %q) = %q, want %q", tc.kind, tc.detail, released, got, want)
			}
		}
	}
	for _, task := range []string{"", "Implement LEGION-208.", WakeTask(pods.WakeChecks, "head1 failed build", StoppedByPause)} {
		if got := PausedWakeTask(pods.WakeChecks, "head1 failed build", task); got != task {
			t.Errorf("PausedWakeTask(%s, %q) = %q, want the task as it is: it says nothing of a release", pods.WakeChecks, task, got)
		}
	}
}

func TestAReleasedWakeTaskIsTheInverseOfAPausedWakeTask(t *testing.T) {
	t.Parallel()
	const appended = " The review round's two sentences follow the wake's task."
	for _, tc := range []struct{ kind, detail string }{
		{kind: pods.WakeChecks, detail: "head1 failed build"},
		{kind: pods.WakeRoleMessage, detail: "legion-LEGION-208-implementer"},
		{kind: pods.WakeAgentMessage, detail: "session-1"},
		{kind: pods.WakeFollowedTopic, detail: "notifications.team.x"},
		{kind: pods.WakeBackstop, detail: "the backstop armed for LEGION-208's implementer came due"},
		{kind: pods.WakeDelivery, detail: "a notice of LEGION-208"},
	} {
		for _, suffix := range []string{"", appended} {
			released := WakeTask(tc.kind, tc.detail, StoppedByRelease) + suffix
			paused := WakeTask(tc.kind, tc.detail, StoppedByPause) + suffix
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
	for _, task := range []string{"", "Implement LEGION-208.", WakeTask(pods.WakeChecks, "head1 failed build", StoppedByRelease)} {
		if got := ReleasedWakeTask(pods.WakeChecks, "head1 failed build", task); got != task {
			t.Errorf("ReleasedWakeTask(%s, %q) = %q, want the task as it is: it says nothing of a pause", pods.WakeChecks, task, got)
		}
	}
}

func TestATakenOverWakeTaskIsTheTaskOfAWakeOfACancelledRelease(t *testing.T) {
	t.Parallel()
	const appended = " The review round's two sentences follow the wake's task."
	const cancelled = "An idle release of your issue's pod stopped your role, and that release did not finish, so your role goes on in the same pod. " +
		"Your session, your workspace and any work you had not pushed are as you left them. "
	for _, tc := range []struct {
		kind, detail, says string
		away               bool
	}{
		{kind: pods.WakeChecks, detail: "head1 failed build", says: "The wake is a CI settlement on your pull request's head: head1 failed build."},
		{kind: pods.WakeRoleMessage, detail: "legion-LEGION-208-implementer", away: true,
			says: "role topic (legion-LEGION-208-implementer) while your session was stopped. A message that Envoy kept for your role reaches this session"},
		{kind: pods.WakeAgentMessage, detail: "session-1", away: true,
			says: "sent to your session (session-1) while your session was stopped. A message that Envoy or Dispatch stored for your session reaches this session"},
		{kind: pods.WakeFollowedTopic, detail: "notifications.team.x", away: true,
			says: "a topic your session follows (`notifications.team.x`) while your session was stopped. Envoy kept your subscriptions:"},
		{kind: pods.WakeBackstop, detail: "the backstop armed for LEGION-208's implementer came due",
			says: "The wake is the release's backstop running out: the backstop armed for LEGION-208's implementer came due."},
		{kind: pods.WakeDelivery, detail: "a notice of LEGION-208", says: "The wake is delivery: a notice of LEGION-208."},
	} {
		for _, suffix := range []string{"", appended} {
			released := WakeTask(tc.kind, tc.detail, StoppedByRelease) + suffix
			if !strings.HasPrefix(released, wakePreamble) || tc.away != strings.Contains(released, releaseAway) {
				t.Fatalf("control: WakeTask(%s, %q, StoppedByRelease) = %q, want it to begin %q, and to name %q only for a message wake (here %t)",
					tc.kind, tc.detail, released, wakePreamble, releaseAway, tc.away)
			}
			got := TakenOverWakeTask(tc.kind, tc.detail, released)
			if !strings.HasPrefix(got, cancelled) || !strings.Contains(got, tc.says) || !strings.HasSuffix(got, suffix) ||
				strings.Contains(got, wakePreamble) || strings.Contains(got, releaseAway) {
				t.Errorf("TakenOverWakeTask(%s, %q, %q) = %q, want it to begin %q, say %q, end %q, and hold neither %q nor %q",
					tc.kind, tc.detail, released, got, cancelled, tc.says, suffix, wakePreamble, releaseAway)
			}
		}
	}
	for _, task := range []string{"", "Implement LEGION-208.", WakeTask(pods.WakeChecks, "head1 failed build", StoppedByPause)} {
		if got := TakenOverWakeTask(pods.WakeChecks, "head1 failed build", task); got != task {
			t.Errorf("TakenOverWakeTask(%s, %q) = %q, want the task as it is: it says nothing of a release that took the pod", pods.WakeChecks, task, got)
		}
	}
}

func TestACancelledWakeTaskKeepsThePausesWordsOfASettlementOrABackstop(t *testing.T) {
	t.Parallel()
	const appended = " The review round's two sentences follow the wake's task."
	for _, tc := range []struct{ kind, detail string }{
		{kind: pods.WakeChecks, detail: "head1 failed build"},
		{kind: pods.WakeBackstop, detail: "the backstop armed for LEGION-208's implementer came due"},
	} {
		for _, suffix := range []string{"", appended} {
			paused := WakeTask(tc.kind, tc.detail, StoppedByPause) + suffix
			if got := CancelledWakeTask(tc.kind, tc.detail, paused); got != paused {
				t.Errorf("CancelledWakeTask(%s, %q, %q) = %q, want the task as it is: the cancel kept the pod the pause kept", tc.kind, tc.detail, paused, got)
			}
			released := WakeTask(tc.kind, tc.detail, StoppedByRelease) + suffix
			if got, want := CancelledWakeTask(tc.kind, tc.detail, released), WakeTask(tc.kind, tc.detail, stoppedByCancelledRelease)+suffix; got != want {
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
			if task := WakeTask(tc.kind, tc.detail, stop); CancelledWakeTask(tc.kind, tc.detail, task) != "" {
				t.Errorf("CancelledWakeTask(%s, %q) = %q, want none: the message reaches the session anyway", tc.kind, task, CancelledWakeTask(tc.kind, tc.detail, task))
			}
		}
	}
	if got := CancelledWakeTask(pods.WakeChecks, "head1 failed build", "Implement LEGION-208."); got != "" {
		t.Errorf("CancelledWakeTask(%s, a task no wake wrote) = %q, want none", pods.WakeChecks, got)
	}
	if got := CancelledWakeTask(pods.WakeChecks, "head2 failed lint", WakeTask(pods.WakeChecks, "head1 failed build", StoppedByRelease)); got != "" {
		t.Errorf("CancelledWakeTask(%s, a detail its task does not name) = %q, want none: the task is no task of that wake", pods.WakeChecks, got)
	}
}

func TestARetellRendersTheWakeAgainFromItsKindAndDetail(t *testing.T) {
	t.Parallel()
	const appended = " The review round's two sentences follow the wake's task."
	const tricky = "legion-LEGION-208-implementer) while your pod was gone. (and more"
	for _, kind := range []string{pods.WakeChecks, pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic, pods.WakeBackstop, pods.WakeDelivery} {
		for _, tc := range []struct {
			name     string
			from, to WakeStop
			retell   func(kind, detail, task string) string
		}{
			{name: "PausedWakeTask", from: StoppedByRelease, to: StoppedByPause, retell: PausedWakeTask},
			{name: "ReleasedWakeTask", from: StoppedByPause, to: StoppedByRelease, retell: ReleasedWakeTask},
			{name: "TakenOverWakeTask", from: StoppedByRelease, to: stoppedByCancelledRelease, retell: TakenOverWakeTask},
		} {
			task := WakeTask(kind, tricky, tc.from) + appended
			want := WakeTask(kind, tricky, tc.to) + appended
			if got := tc.retell(kind, tricky, task); got != want {
				t.Errorf("%s(%s, %q, %q) = %q, want %q: the detail stays and the sentence is told in the new words",
					tc.name, kind, tricky, task, got, want)
			}
		}
	}
}

func TestTheRoleMessageWakeTaskSaysWhatWasKept(t *testing.T) {
	t.Parallel()
	for _, stop := range []WakeStop{StoppedByRelease, StoppedByPause} {
		task := WakeTask(pods.WakeRoleMessage, "legion-LEGION-208-implementer", stop)
		for _, clause := range []struct{ rule, want string }{
			{rule: "a message kept for the role reaches the woken session as a card", want: "A message that Envoy kept for your role reaches this session, for one hour after Envoy kept it. It comes as an Envoy card"},
			{rule: "the card shows kept_at", want: "shows kept_at"},
			{rule: "the card can arrive before the task", want: "possibly before this task"},
			{rule: "a copy whose hour ended before a session took it does not reach the role", want: "When that hour ends before a session takes the message, Envoy drops it"},
			{rule: "Envoy keeps a role message for one hour", want: "for one hour after Envoy kept it"},
			{rule: "Envoy tells the sender when it drops one", want: "Envoy drops it and tells its sender"},
			{rule: "a message sent with keep: false is not kept", want: "A message that Envoy did not keep, such as one sent with keep: false, does not reach you"},
			{rule: "the sender of such a message sends it again", want: "its sender must send it again"},
		} {
			if !strings.Contains(task, clause.want) {
				t.Errorf("WakeTask(%s, stop %d) = %q, want it to say %s (%q)", pods.WakeRoleMessage, stop, task, clause.rule, clause.want)
			}
		}
		if strings.Contains(task, "which nothing kept") {
			t.Errorf("WakeTask(%s, stop %d) = %q, want no %q: Envoy keeps a role message for the role's next holder", pods.WakeRoleMessage, stop, task, "which nothing kept")
		}
	}
}
