package follow

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const (
	pushes  = "notifications.github.acme.app.>"
	team    = "notifications.team.builds"
	agents  = "notifications.agent.>"
	rawCI   = "notifications.ci.>"
	dropped = "notifications.team.old"
)

func listOf(topics ...string) *nativeclient.SavedList { return &nativeclient.SavedList{Topics: topics} }

func saysOf(changes []nativeclient.TopicChange) (says, ids []string) {
	for _, c := range changes {
		word := "follow "
		if c.Ends {
			word = "end "
		}
		if c.WasFollowed {
			word += "again "
		}
		says, ids = append(says, word+c.Topic), append(ids, c.ID)
	}
	return says, ids
}

func wantsChanges(t *testing.T, when string, changes []nativeclient.TopicChange, want ...string) (ids []string) {
	t.Helper()
	says, ids := saysOf(changes)
	if !slices.Equal(says, want) {
		t.Errorf("%s the command says %q, want %q", when, says, want)
	}
	return ids
}

func wantsReport(t *testing.T, when string, l *topicList, followed []string, not map[string]string) {
	t.Helper()
	report := l.report("program_a_b_c")
	if !strings.HasPrefix(report, "following as program_a_b_c\n") {
		t.Errorf("%s the report does not begin with the program's name:\n%s", when, report)
	}
	yes, no, _ := strings.Cut(report, "\nnot followed\n")
	for _, topic := range followed {
		if !strings.Contains(yes, "\n  "+topic) || strings.Contains(no, "  "+topic+":") {
			t.Errorf("%s the report does not name %s as followed alone:\n%s", when, topic, report)
		}
	}
	for topic, why := range not {
		_, line, is := strings.Cut("\n"+no, "\n  "+topic+": ")
		line, _, _ = strings.Cut(line, "\n")
		if !is || !strings.Contains(line, why) {
			t.Errorf("%s the report does not say %q of %s:\n%s", when, why, topic, report)
		}
	}
	if (no != "") != (len(not) != 0) {
		t.Errorf("%s the report names as not followed:\n%s\nwant %v", when, no, not)
	}
}

func TestTopicList_AFirstStartGivesTheWholeCommandLine(t *testing.T) {
	t.Parallel()
	l := newTopicList([]string{pushes, agents, rawCI, pushes})
	if changes := l.takes(nativeclient.SessionNews{ListWasAsked: true}); changes != nil || l.isSettled() {
		t.Fatalf("before the service has a list the command says %v, and is settled: %v", changes, l.isSettled())
	}
	ids := wantsChanges(t, "asked for all topics", l.whole(), "follow "+pushes, "follow "+agents, "follow "+rawCI)
	if l.isSettled() {
		t.Error("the list is settled before any answer")
	}
	saved := listOf(pushes)
	saved.LeavesOut = map[string][]string{pushes: {native.SessionTopicGapCiEvents, "a_later_word"}}
	wantsChanges(t, "after the answer", l.takes(nativeclient.SessionNews{List: saved, Answered: ids, Refused: []nativeclient.TopicRefusal{
		{Topic: agents, Reason: native.SessionTopicReasonPrivateLane}, {Topic: rawCI, Reason: native.SessionTopicReasonRawCi, Instead: "notifications.github.acme.app.ci.>"},
	}}))
	if !l.isSettled() || l.isEmpty() {
		t.Errorf("settled %v, empty %v", l.isSettled(), l.isEmpty())
	}
	wantsReport(t, "after the answer", l, []string{pushes}, map[string]string{agents: "mail", rawCI: "notifications.github.acme.app.ci.>"})
	_, leaves, _ := strings.Cut(l.report("program_a_b_c"), pushes+"\n    leaves out: ")
	leaves, _, _ = strings.Cut(leaves, "\n")
	if !strings.Contains(leaves, "CI events") || !strings.Contains(leaves, "a_later_word") {
		t.Errorf("the report says that %s leaves out %q", pushes, leaves)
	}
}

func TestTopicList_ARestartChangesTheServicesListOnce(t *testing.T) {
	t.Parallel()
	l := newTopicList([]string{pushes, team})
	ids := wantsChanges(t, "at the start", l.takes(nativeclient.SessionNews{List: listOf(dropped, pushes)}), "follow "+team, "end "+dropped)
	wantsChanges(t, "when the same list comes again", l.takes(nativeclient.SessionNews{List: listOf(dropped, pushes)}))
	if l.isSettled() {
		t.Error("the list is settled before the changes have their answer")
	}
	l.takes(nativeclient.SessionNews{List: listOf(pushes, team), Answered: ids})
	if !l.isSettled() {
		t.Error("the list is not settled after the answer")
	}
	wantsReport(t, "after the answer", l, []string{pushes, team}, nil)
	wantsChanges(t, "when another copy changes the list", l.takes(nativeclient.SessionNews{
		List: listOf(dropped), TakenOff: []nativeclient.TopicNotice{{Topic: pushes, Reason: "changed_elsewhere"}, {Topic: team, Reason: "changed_elsewhere"}},
		TakenOn: []nativeclient.TopicNotice{{Topic: dropped, Reason: "changed_elsewhere"}},
	}))
	wantsReport(t, "after another copy's change", l, []string{dropped}, map[string]string{pushes: "another copy", team: "another copy"})

	same := newTopicList([]string{pushes})
	wantsChanges(t, "with the same list", same.takes(nativeclient.SessionNews{List: listOf(pushes)}))
	if !same.isSettled() {
		t.Error("a list that needs no change is not settled")
	}
}

func TestTopicList_AStartAsksForATopicThatTheServiceTookOffBefore(t *testing.T) {
	t.Parallel()
	const closed = "notifications.dispatch.issue.OPS.>"
	for reason, words := range map[string]string{
		native.SessionTopicReasonPrivateProject: "private project", native.SessionTopicReasonNoRight: "settings do not let this program follow it",
	} {
		for _, keeps := range [][]string{{pushes}, nil} {
			saved := listOf(keeps...)
			saved.TakenOff = map[string]string{closed: reason}
			atAStart := func() (*topicList, []string) {
				l := newTopicList(append(slices.Clone(keeps), closed))
				return l, wantsChanges(t, "at a start", l.takes(nativeclient.SessionNews{
					List: saved, TakenOff: []nativeclient.TopicNotice{{Topic: closed, Reason: reason}},
				}), "follow "+closed)
			}
			l, ids := atAStart()
			l.takes(nativeclient.SessionNews{List: listOf(append(slices.Clone(keeps), closed)...), Answered: ids})
			if !l.isSettled() {
				t.Errorf("with %q and %s the list is not settled once the topic is given again", keeps, reason)
			}
			wantsReport(t, "given again", l, append(slices.Clone(keeps), closed), nil)

			l, ids = atAStart()
			l.takes(nativeclient.SessionNews{List: saved, Answered: ids, Refused: []nativeclient.TopicRefusal{{Topic: closed, Reason: reason}}})
			if !l.isSettled() || l.isEmpty() != (len(keeps) == 0) {
				t.Errorf("with %q and %s: settled %v, empty %v once the topic is refused again", keeps, reason, l.isSettled(), l.isEmpty())
			}
			wantsReport(t, "still gone", l, keeps, map[string]string{closed: words})

			l, _ = atAStart()
			var all []string
			for _, topic := range append(slices.Clone(keeps), closed) {
				again := "follow "
				if slices.Contains(keeps, topic) {
					again = "follow again "
				}
				all = append(all, again+topic)
			}
			wantsChanges(t, "when the service loses the list before its answer", l.whole(), all...)
		}
	}
}

func TestTopicList_ATopicThatTheServiceEndsWhileTheCommandRunsStaysEnded(t *testing.T) {
	t.Parallel()
	const closed = "notifications.dispatch.issue.OPS.>"
	saved := listOf(pushes)
	saved.TakenOff = map[string]string{closed: native.SessionTopicReasonPrivateProject}
	l := newTopicList([]string{pushes, closed})
	l.takes(nativeclient.SessionNews{List: listOf(pushes, closed)})
	wantsChanges(t, "while the command runs", l.takes(nativeclient.SessionNews{
		List: saved, TakenOff: []nativeclient.TopicNotice{{Topic: closed, Reason: native.SessionTopicReasonPrivateProject}},
	}))
	wantsReport(t, "while the command runs", l, []string{pushes}, map[string]string{closed: "private project"})
	wantsChanges(t, "when the service has lost the list", l.whole(), "follow again "+pushes)

	l.takes(nativeclient.SessionNews{List: listOf(), TakenOff: []nativeclient.TopicNotice{{Topic: pushes, Reason: "a_later_reason"}}})
	if l.isSettled() {
		t.Error("the list is settled although the whole list has no answer")
	}
	l.takes(nativeclient.SessionNews{List: listOf(), Answered: []string{"follow-1"}})
	if !l.isSettled() || !l.isEmpty() {
		t.Errorf("settled %v, empty %v, want that no topic is left", l.isSettled(), l.isEmpty())
	}
	wantsReport(t, "at the end", l, nil, map[string]string{closed: "private project", pushes: "a_later_reason"})
}

func TestTopicList_ATopicWithoutAnyAnswerIsNamed(t *testing.T) {
	t.Parallel()
	l := newTopicList([]string{pushes, team})
	_, ids := saysOf(l.whole())
	l.takes(nativeclient.SessionNews{List: listOf(pushes), Answered: ids})
	wantsReport(t, "after an answer that passes over a topic", l, []string{pushes}, map[string]string{team: "does not say why"})
}

func TestTooLong_NamesTheTopicsThatDoNotFit(t *testing.T) {
	t.Parallel()
	long := func(c string) string { return "notifications.team." + strings.Repeat(c, 30_000) }
	if err := tooLong([]string{long("a"), long("b"), pushes}); err != nil {
		t.Errorf("a list below the limit is refused: %v", err)
	}
	err := tooLong([]string{pushes, long("a"), long("b"), long("c"), team})
	if err == nil {
		t.Fatal("a list above the limit is taken")
	}
	for topic, isNamed := range map[string]bool{pushes: false, team: false, long("c"): true} {
		if strings.Contains(err.Error(), topic) != isNamed {
			t.Errorf("the error names %.40s…: %v, want %v", topic, !isNamed, isNamed)
		}
	}
	if !strings.Contains(err.Error(), "64000") {
		t.Errorf("the error does not say how long a list may be")
	}
}
