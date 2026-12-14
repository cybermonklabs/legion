package api

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// childTodoBodies are set_child_todo's answers the record of this entry's number is taken from:
// one child that runs, and one for each word `why.state` can carry.
func childTodoBodies() []any {
	bodies := []any{ChildTodoResponse{Issue: "LEGION-209", Status: "todo", Running: true}}
	for _, state := range []WhyState{WhyClaimStopped, WhyWaiting, WhyBlocked, WhyUnlisted} {
		bodies = append(bodies, ChildTodoResponse{Issue: "LEGION-209", Status: "todo", Why: &WhyView{State: state, Reason: "It waits on LEGION-300, which is not done."}})
	}
	return bodies
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: childTodoReplacesReleaseContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/children/todo": reflect.TypeFor[ChildRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerChildTodo: {roots: typesOf(ChildTodoResponse{}), bodies: childTodoBodies()},
			}
		},
	})
}

// child-todo.json is set_child_todo's answer for a child a blocker holds.
func TestChildTodoAnswerGolden(t *testing.T) {
	golden(t, "child-todo.json", ChildTodoResponse{Issue: "LEGION-209", Status: "todo",
		Why: &WhyView{State: WhyBlocked, Reason: "It waits on LEGION-300, which is not done."}})
}

// An entry retires an answer whose every route an entry removes: the answer leaves Answers(),
// which the shape gates read, and stays in answerRows(), which answers.json and the entry
// fixtures compose. An entry that retires an answer and leaves a route of it served, or retires an
// answer the tables hold no row of, is refused, so no route can still write a retired answer.
func TestAnEntryRetiresAnAnswerWhoseEveryRouteItRemoves(t *testing.T) {
	const route = "POST /legion/v1/every-table"
	added := contractEntry{id: 20990909090901, slug: "retire-added",
		answers:         []Answer{{ID: everyTableAnswer, Routes: []string{route}, Since: 20990909090901}},
		identityAnswers: []AnswerID{everyTableAnswer}}
	retire := func(removed map[string]int, ids ...AnswerID) contractEntry {
		return contractEntry{id: 20990909090902, slug: "retire-it", removedRoutes: removed, retiredAnswers: ids}
	}

	built, err := buildContractRegistry([]contractEntry{added, retire(map[string]int{route: 20990909090902}, everyTableAnswer)}, "")
	if err != nil {
		t.Fatalf("build the registry of an entry that removes the route of the answer it retires: %v", err)
	}
	if slices.ContainsFunc(built.live, func(answer Answer) bool { return answer.ID == everyTableAnswer }) {
		t.Errorf("the live answers hold the retired %s", everyTableAnswer)
	}
	if !slices.ContainsFunc(built.answers, func(answer Answer) bool { return answer.ID == everyTableAnswer }) {
		t.Errorf("the rows lost the retired %s, which answers.json and the entry fixtures still compose", everyTableAnswer)
	}

	for _, tc := range []struct {
		name  string
		entry contractEntry
		names string
	}{
		{name: "a route of the answer still served", entry: retire(nil, everyTableAnswer), names: route},
		{name: "an answer no row holds", entry: retire(nil, "no-such-answer"), names: "no-such-answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := buildContractRegistry([]contractEntry{added, tc.entry}, ""); err == nil || !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("buildContractRegistry = %v, want a refusal naming %s", err, tc.names)
			}
		})
	}
}

// The shape gate holds every live answer to its record at this daemon's own contract and holds a
// retired answer to none: with the record of a live answer taken away it reports that answer, and
// over the records as built it reports nothing of wave-release, which this build retired.
func TestTheShapeGateHoldsALiveAnswerToItsRecordAndNotARetiredOne(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten; run the suite again without -update")
	}
	records := recordsByKey(shapeRecordsOfBuild(t, packageEntryFixtures))
	served := servedShapes(t, callerKinds[0])
	own := []int{DaemonAPIVersion()}
	for _, problem := range allShapeProblems(records, served, own) {
		if strings.Contains(problem, "wave-release") {
			t.Errorf("the gate holds the retired wave-release to a record: %s", problem)
		}
	}
	without := make(map[shapeKey]contractShape, len(records))
	for key, record := range records {
		if key != (shapeKey{contract: DaemonAPIVersion(), answer: AnswerChildTodo}) {
			without[key] = record
		}
	}
	problems := allShapeProblems(without, served, own)
	if !slices.ContainsFunc(problems, func(problem string) bool {
		return strings.Contains(problem, string(AnswerChildTodo)+" answer has no record")
	}) {
		t.Fatalf("the gate reported %q with the record of the live %s taken away, want it named", problems, AnswerChildTodo)
	}
}
