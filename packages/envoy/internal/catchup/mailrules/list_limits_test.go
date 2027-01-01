package mailrules

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWaitingTopicsShareTheStoredListLimit(t *testing.T) {
	var waiting []WaitingTopic
	for i := range 16 {
		waiting = append(waiting, WaitingTopic{Topic: fmt.Sprintf("notifications.%02d.%s", i, strings.Repeat("x", 3978)), Since: 77})
	}
	standing := List{LogID: "l", Name: 1, WriteID: "list", Kind: "list", TopicList: TopicList{Waiting: waiting}}
	before := cloneTopics(standing.TopicList)
	for _, size := range []int{14, 15} {
		topic := "notifications." + strings.Repeat("y", size)
		got := ChangeList(ListFacts{LogID: "l", Current: &standing, LastWrite: "list", AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 1}, BaseWrite: "list", Add: []string{topic}}, []TopicVerdict{{Topic: topic}})
		if size == 14 {
			if !got.Write || got.Status != "stored" || !reflect.DeepEqual(got.List.Topics, []string{topic}) || !reflect.DeepEqual(got.List.Waiting, waiting) {
				t.Fatalf("exact joint bound: %+v", got)
			}
		} else if got.Write || got.Status != "list_too_large" || got.List != nil {
			t.Fatalf("waiting topics did not refuse the entire change: %+v", got)
		}
		if !reflect.DeepEqual(standing.TopicList, before) {
			t.Fatal("the change mutated the standing list")
		}
	}
}

func TestAWholeListRefusesWaitingTopicsWithoutRoom(t *testing.T) {
	var topics []string
	var verdicts []TopicVerdict
	for i := range 16 {
		topic := fmt.Sprintf("notifications.%02d.%s", i, strings.Repeat("x", 3978))
		topics = append(topics, topic)
		verdicts = append(verdicts, TopicVerdict{Topic: topic, Later: i%2 != 0})
	}
	last := "notifications." + strings.Repeat("y", 14)
	tooLarge := "notifications." + strings.Repeat("z", 15)
	later := "notifications.wait"
	topics = append(topics, tooLarge, last, later)
	verdicts = append(verdicts, TopicVerdict{Topic: tooLarge, Later: true}, TopicVerdict{Topic: last, Later: true}, TopicVerdict{Topic: later, Later: true})
	got := ChangeList(ListFacts{LogID: "l", AllSlicesPlaced: true, At: 123}, ListChange{Start: true, Whole: true, Add: topics}, verdicts)
	if !got.Write || got.Status != "stored" || got.List == nil {
		t.Fatalf("the whole list was refused: %+v", got)
	}
	var followed, deferred []string
	var waiting []WaitingTopic
	for i, topic := range topics[:16] {
		if i%2 == 0 {
			followed = append(followed, topic)
		} else {
			deferred = append(deferred, topic)
			waiting = append(waiting, WaitingTopic{topic, 123})
		}
	}
	deferred = append(deferred, last)
	waiting = append(waiting, WaitingTopic{last, 123})
	wantRefused := []TopicRefusal{{tooLarge, "list_full", ""}, {later, "list_full", ""}}
	if !reflect.DeepEqual(got.List.Topics, followed) || !reflect.DeepEqual(got.List.Waiting, waiting) || !reflect.DeepEqual(got.Later, deferred) || !reflect.DeepEqual(got.Refused, wantRefused) {
		t.Fatalf("whole-list admission ignored input order or waiting capacity: %+v", got)
	}
}

func TestAWholeListKeepsAFollowedTopicThatWaits(t *testing.T) {
	for _, tc := range []struct {
		name      string
		standing  List
		afterMove bool
		kept      bool
	}{
		{name: "list", standing: List{Kind: "list"}, kept: true},
		{name: "handover", standing: List{Kind: "handover"}, kept: true},
		{name: "own_end", standing: List{Kind: "session_end"}},
		{name: "before_the_move", standing: List{Kind: "list", BeforeMove: true}},
		{name: "first_after_the_move", standing: List{Kind: "list"}, afterMove: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.standing.LogID, tc.standing.Name, tc.standing.WriteID, tc.standing.Topics = "l", 5, "standing", []string{"followed", "gone"}
			facts := ListFacts{LogID: "l", Current: &tc.standing, LastWrite: "standing", AllSlicesPlaced: true, At: 9, WholeWanted: &WholeWanted{Above: LogPosition{"l", 8}, Since: 7}, BaseLost: true, FirstAfterMove: tc.afterMove}
			got := ChangeList(facts, ListChange{Base: &LogPosition{"l", 8}, BaseWrite: "lost", LastWrite: "standing", Start: true, Whole: true, Add: []string{"followed", "new", "followed", "new"}}, []TopicVerdict{{Topic: "followed", Later: true}, {Topic: "new", Later: true}})
			topics, waiting := []string(nil), []WaitingTopic{{"followed", 9}, {"new", 9}}
			if tc.kept {
				topics, waiting = []string{"followed"}, waiting[1:]
			}
			if got.Status != "stored" || !reflect.DeepEqual(got.List.Topics, topics) || !reflect.DeepEqual(got.List.Waiting, waiting) || !reflect.DeepEqual(got.Later, []string{"followed", "new"}) {
				t.Fatalf("the waiting topics were stored as %+v, later %v", got.List.TopicList, got.Later)
			}
		})
	}
}

func TestANewSessionsLaterTopicsRemainUnstored(t *testing.T) {
	var topics []string
	var verdicts []TopicVerdict
	for i := range 16 {
		topic := fmt.Sprintf("notifications.%02d.%s", i, strings.Repeat("x", 3978))
		topics = append(topics, topic)
		verdicts = append(verdicts, TopicVerdict{Topic: topic})
	}
	last := "notifications." + strings.Repeat("y", 14)
	topics = append(topics, last, "notifications.wait")
	verdicts = append(verdicts, TopicVerdict{Topic: last}, TopicVerdict{Topic: "notifications.wait", Later: true})
	got := ChangeList(ListFacts{LogID: "l", AllSlicesPlaced: true, NewSession: true, At: 123}, ListChange{Start: true, Whole: true, NewSession: true, Add: topics}, verdicts)
	if !got.Write || got.Status != "stored" || !got.NewSession || len(got.List.Waiting) != 0 || !reflect.DeepEqual(got.Later, []string{"notifications.wait"}) || len(got.Refused) != 0 {
		t.Fatalf("a new session stored a waiting topic: %+v", got)
	}
}

func TestAChangeFitsAfterItsRefusedWaitingTopicIsRemoved(t *testing.T) {
	var waiting []WaitingTopic
	for i := range 16 {
		waiting = append(waiting, WaitingTopic{Topic: fmt.Sprintf("notifications.%02d.%s", i, strings.Repeat("x", 3978)), Since: 77})
	}
	kept := "notifications." + strings.Repeat("y", 14)
	added := "notifications.new"
	standing := List{LogID: "l", Name: 1, WriteID: "list", Kind: "list", TopicList: TopicList{Topics: []string{kept}, Waiting: waiting}}
	before := cloneTopics(standing.TopicList)
	got := ChangeList(ListFacts{LogID: "l", Current: &standing, LastWrite: "list", AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 1}, BaseWrite: "list", Add: []string{added, waiting[0].Topic}}, []TopicVerdict{{Topic: added}, {Topic: waiting[0].Topic, Reason: "no_right"}})
	if !got.Write || got.Status != "stored" || got.List == nil {
		t.Fatalf("a temporary overflow refused a change that fits: %+v", got)
	}
	if !reflect.DeepEqual(got.List.Topics, []string{kept, added}) || !reflect.DeepEqual(got.List.Waiting, waiting[1:]) || !reflect.DeepEqual(got.Refused, []TopicRefusal{{waiting[0].Topic, "no_right", ""}}) {
		t.Fatalf("the change did not finish all topic judgments: %+v", got)
	}
	if !reflect.DeepEqual(standing.TopicList, before) {
		t.Fatal("the change mutated the standing list")
	}
}

func TestAWholeListOf40000TopicsTakesLessThanTwoSeconds(t *testing.T) {
	const limit = 2 * time.Second
	asked, old := make([]string, 40000), make([]string, 10000)
	for i := range asked {
		asked[i] = fmt.Sprintf("t%d", i)
	}
	for i := range old {
		old[i] = fmt.Sprintf("old%d", i)
	}
	for _, reason := range []string{"", "no_right"} {
		verdicts := make([]TopicVerdict, 0, len(asked)+len(old))
		for _, topic := range asked {
			verdicts = append(verdicts, TopicVerdict{Topic: topic, Reason: reason})
		}
		for _, topic := range old {
			verdicts = append(verdicts, TopicVerdict{Topic: topic})
		}
		began := time.Now()
		got := ChangeList(ListFacts{LogID: "l", AllSlicesPlaced: true, OldTopics: old}, ListChange{Start: true, Whole: true, Add: asked, Saved: asked}, verdicts)
		if took := time.Since(began); took > limit {
			t.Errorf("the reason %q: %v", reason, took)
		}
		if got.Status != "stored" || len(got.List.Topics)+len(got.Refused) != len(asked)+len(old) {
			t.Errorf("the reason %q: %s with %d topics and %d refusals", reason, got.Status, len(got.List.Topics), len(got.Refused))
		}
	}
}
