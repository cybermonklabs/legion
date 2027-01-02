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

func takes(l *topicList, n nativeclient.SessionNews) []nativeclient.TopicChange {
	l.takes(n)
	return l.changes()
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
	if l.takes(nativeclient.SessionNews{ListWasAsked: true}); l.isDue() || l.isSettled() {
		t.Fatalf("before the service has a list the command wants to change it: %v, and is settled: %v", l.isDue(), l.isSettled())
	}
	ids := wantsChanges(t, "asked for all topics", l.whole(), "follow "+pushes, "follow "+agents, "follow "+rawCI)
	if l.isSettled() {
		t.Error("the list is settled before any answer")
	}
	saved := listOf(pushes)
	saved.LeavesOut = map[string][]string{pushes: {native.SessionTopicGapCiEvents, "a_later_word"}}
	wantsChanges(t, "after the answer", takes(l, nativeclient.SessionNews{List: saved, Answered: ids, Refused: []nativeclient.TopicRefusal{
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
	ids := wantsChanges(t, "at the start", takes(l, nativeclient.SessionNews{List: listOf(dropped, pushes)}), "follow "+team, "end "+dropped)
	wantsChanges(t, "when the same list comes again", takes(l, nativeclient.SessionNews{List: listOf(dropped, pushes)}))
	if l.isSettled() {
		t.Error("the list is settled before the changes have their answer")
	}
	l.takes(nativeclient.SessionNews{List: listOf(pushes, team), Answered: ids})
	if !l.isSettled() {
		t.Error("the list is not settled after the answer")
	}
	wantsReport(t, "after the answer", l, []string{pushes, team}, nil)
	l.takes(nativeclient.SessionNews{
		List: listOf(dropped), TakenOff: []nativeclient.TopicNotice{{Topic: pushes, Reason: nativeclient.ChangedElsewhere}, {Topic: team, Reason: nativeclient.ChangedElsewhere}},
		TakenOn: []nativeclient.TopicNotice{{Topic: dropped, Reason: nativeclient.ChangedElsewhere}},
	})
	if l.isSettled() || !l.isDue() {
		t.Errorf("after another copy's change the list is settled: %v, and wants a change: %v", l.isSettled(), l.isDue())
	}
	wantsChanges(t, "after another copy's change", l.changes(), "follow "+pushes, "follow "+team, "end "+dropped)

	same := newTopicList([]string{pushes})
	wantsChanges(t, "with the same list", takes(same, nativeclient.SessionNews{List: listOf(pushes)}))
	if !same.isSettled() {
		t.Error("a list that needs no change is not settled")
	}
}

func TestTopicList_ATopicThatTheServiceEndedStaysEnded(t *testing.T) {
	t.Parallel()
	const closed = "notifications.dispatch.issue.OPS.>"
	l := newTopicList([]string{pushes, closed})
	saved := listOf(pushes)
	saved.TakenOff = map[string]string{closed: native.SessionTopicReasonPrivateProject}
	wantsChanges(t, "at a start", takes(l, nativeclient.SessionNews{List: saved}))
	wantsReport(t, "at a start", l, []string{pushes}, map[string]string{closed: "private project"})

	l = newTopicList([]string{pushes, closed})
	l.takes(nativeclient.SessionNews{List: listOf(pushes, closed)})
	wantsChanges(t, "while the command runs", takes(l, nativeclient.SessionNews{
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
	wantsChanges(t, "after such an answer", l.changes())

	_, ids = saysOf(takes(l, nativeclient.SessionNews{List: listOf(pushes, dropped)}))
	wantsChanges(t, "when Envoy has answered an end and keeps the topic", takes(l, nativeclient.SessionNews{List: listOf(pushes, dropped), Answered: ids}))
	l.takes(nativeclient.SessionNews{List: listOf(pushes)})
	wantsChanges(t, "when such a topic has gone and comes again", takes(l, nativeclient.SessionNews{List: listOf(pushes, dropped)}), "end "+dropped)
}

func TestTopicList_AChangeBeforeTheWholeListIsWaitedForNoMore(t *testing.T) {
	t.Parallel()
	l := newTopicList([]string{pushes, team})
	l.whole()
	_, ids := saysOf(l.whole())
	l.takes(nativeclient.SessionNews{List: listOf(pushes, team), Answered: ids})
	if !l.isSettled() {
		t.Error("the list is not settled, though Envoy has answered each change of the newest whole list")
	}
}

func TestTopicList_AWholeListIsNoReasonForAnyOtherChange(t *testing.T) {
	l := newTopicList([]string{pushes})
	l.takes(nativeclient.SessionNews{List: listOf(pushes, dropped)})
	wantsChanges(t, "as the whole list", l.whole(), "follow again "+pushes)
	wantsChanges(t, "until Envoy has answered it", l.changes())
}

func TestTopicList_ATopicThatAnotherCopyChangedBeforeTheAnswerIsChangedAgain(t *testing.T) {
	t.Parallel()
	elsewhere := func(topic string) []nativeclient.TopicNotice {
		return []nativeclient.TopicNotice{{Topic: topic, Reason: nativeclient.ChangedElsewhere}}
	}
	l := newTopicList([]string{pushes, team})
	_, ids := saysOf(l.whole())
	ids = wantsChanges(t, "once another copy has ended a topic that Envoy had taken", takes(l, nativeclient.SessionNews{
		List: listOf(pushes, dropped), Answered: ids, TakenOff: elsewhere(team), TakenOn: elsewhere(dropped),
	}), "follow "+team, "end "+dropped)
	ids = wantsChanges(t, "once another copy has followed a topic that Envoy had ended", takes(l, nativeclient.SessionNews{
		List: listOf(pushes, team, dropped), Answered: ids, TakenOn: elsewhere(dropped),
	}), "end "+dropped)
	wantsChanges(t, "once the list is its own", takes(l, nativeclient.SessionNews{List: listOf(pushes, team), Answered: ids}))
	wantsReport(t, "once the list is its own", l, []string{pushes, team}, nil)
}

func TestTopicList_ARefusedTopicThatIsFollowedLaterIsRefusedNoMore(t *testing.T) {
	t.Parallel()
	l := newTopicList([]string{pushes, team})
	_, ids := saysOf(l.whole())
	l.takes(nativeclient.SessionNews{List: listOf(pushes), Answered: ids, Refused: []nativeclient.TopicRefusal{{Topic: team, Reason: native.SessionTopicReasonPrivateProject}}})
	wantsReport(t, "after the refusal", l, []string{pushes}, map[string]string{team: "private project"})
	l.takes(nativeclient.SessionNews{List: listOf(pushes, team)})
	wantsReport(t, "once the topic is followed", l, []string{pushes, team}, nil)
	wantsChanges(t, "once another copy has ended it", takes(l, nativeclient.SessionNews{
		List: listOf(pushes), TakenOff: []nativeclient.TopicNotice{{Topic: team, Reason: nativeclient.ChangedElsewhere}},
	}), "follow "+team)
}

func TestTopicList_AChangeThatTheLibraryMakesWaitsForItsAnswerToo(t *testing.T) {
	t.Parallel()
	l := newTopicList([]string{pushes, team})
	_, ids := saysOf(l.whole())
	wantsChanges(t, "while Envoy takes a topic later", takes(l, nativeclient.SessionNews{
		List: listOf(pushes), Answered: ids, Changes: []nativeclient.TopicChange{{ID: "later", Topic: team}},
	}))
	if l.isSettled() {
		t.Error("the list is settled while a topic still waits for its answer")
	}
	l.takes(nativeclient.SessionNews{List: listOf(pushes, team), Answered: []string{"later"}})
	if !l.isSettled() {
		t.Error("the list is not settled after the last answer")
	}
	wantsReport(t, "after the last answer", l, []string{pushes, team}, nil)
}

func TestCheckTopics_NamesTheTopicsThatDoNotFit(t *testing.T) {
	t.Parallel()
	long := func(c string) string { return "notifications.team." + strings.Repeat(c, 30_000) }
	if err := CheckTopics([]string{long("a"), long("b"), pushes}); err != nil {
		t.Errorf("a list below the limit is refused: %v", err)
	}
	err := CheckTopics([]string{pushes, long("a"), long("b"), long("c"), team})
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
