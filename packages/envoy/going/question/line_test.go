package question

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

func chose(option string, probability float64) agentloop.Decision {
	return agentloop.Decision{Type: "choice", Choice: option, Confidence: 1,
		Probabilities: map[string]float64{option: probability}}
}

func yesNo(noul float64) agentloop.Decision { return agentloop.Decision{Type: "noul", Noul: noul} }

func TestAWriteCountsOnlyWhenItsChoiceIsSureAndTheWordsTellTheAssistantToAct(t *testing.T) {
	change, create, nothing := &Writes{Change: true}, &Writes{Create: true}, &Writes{}
	for _, row := range []struct {
		name   string
		found  map[string]agentloop.Decision
		writes *Writes
	}{
		{"a sure change", map[string]agentloop.Decision{WritesID: chose(WritesOther, 0.9), InstructsID: yesNo(0.9)}, change},
		{"a sure new issue", map[string]agentloop.Decision{WritesID: chose(WritesNewIssue, 0.9), InstructsID: yesNo(0.9)}, create},
		{"a change at the least sure probability", map[string]agentloop.Decision{WritesID: chose(WritesOther, 0.7), InstructsID: yesNo(0.9)}, change},
		{"a change a little over the least sure probability", map[string]agentloop.Decision{WritesID: chose(WritesOther, 0.75), InstructsID: yesNo(0.9)}, change},
		{"a change under the least sure probability", map[string]agentloop.Decision{WritesID: chose(WritesOther, 0.69), InstructsID: yesNo(0.9)}, nothing},
		{"a new issue under the least sure probability", map[string]agentloop.Decision{WritesID: chose(WritesNewIssue, 0.6), InstructsID: yesNo(0.9)}, nothing},
		{"a sure change of words that tell the assistant nothing", map[string]agentloop.Decision{WritesID: chose(WritesOther, 0.9), InstructsID: yesNo(0.4)}, nothing},
		{"no write", map[string]agentloop.Decision{WritesID: chose(WritesNothing, 0.9), InstructsID: yesNo(0.9)}, nothing},
		{"a change with no probabilities and a sure confidence", map[string]agentloop.Decision{
			WritesID: {Type: "choice", Choice: WritesOther, Confidence: 0.8}, InstructsID: yesNo(0.9)}, change},
		{"a change with no probabilities and an unsure confidence", map[string]agentloop.Decision{
			WritesID: {Type: "choice", Choice: WritesOther, Confidence: 0.5}, InstructsID: yesNo(0.9)}, nothing},
		{"a change whose probabilities leave it out, with a sure confidence", map[string]agentloop.Decision{
			WritesID:    {Type: "choice", Choice: WritesOther, Confidence: 1, Probabilities: map[string]float64{WritesNothing: 1}},
			InstructsID: yesNo(0.9)}, nothing},
		{"no answer to whether the words tell the assistant to act", map[string]agentloop.Decision{WritesID: chose(WritesOther, 0.9)}, nil},
		{"no answer to what the words write", map[string]agentloop.Decision{InstructsID: yesNo(0.9)}, nil},
		{"a choice the question does not offer", map[string]agentloop.Decision{WritesID: chose("maybe", 0.9), InstructsID: yesNo(0.9)}, nil},
	} {
		got := ReadLine(row.found).Writes
		if (got == nil) != (row.writes == nil) || got != nil && *got != *row.writes {
			t.Errorf("%s: Writes = %+v, want %+v", row.name, got, row.writes)
		}
	}
}

func TestTheReadingSaysWhetherTheWordsAskOnlyWhenTheModelAnswered(t *testing.T) {
	sure := map[string]agentloop.Decision{WritesID: chose(WritesNothing, 0.9), InstructsID: yesNo(0.1)}
	if asks := ReadLine(sure).Asks; asks != nil {
		t.Errorf("with no answer to %s, Asks = %v, want nil", AsksID, *asks)
	}
	for noul, want := range map[float64]bool{0.8: true, 0.3: false} {
		found := maps.Clone(sure)
		found[AsksID] = yesNo(noul)
		if asks := ReadLine(found).Asks; asks == nil || *asks != want {
			t.Errorf("with %s at %.1f, Asks = %v, want %v", AsksID, noul, asks, want)
		}
	}
}

func TestNewIssuesWithoutTheAnswerToWhetherTheWordsAskAreNotYetFileOrDo(t *testing.T) {
	found := map[string]agentloop.Decision{WritesID: chose(WritesNewIssue, 0.9), InstructsID: yesNo(0.9)}
	if line, decided := FirstLine(ReadLine(found)); line != LineAsk || decided {
		t.Errorf("new issues with no answer to %s give %s (decided %v), want %s, not decided", AsksID, line, decided, LineAsk)
	}
	for noul, want := range map[float64]string{0.9: LineDo, 0.1: LineFile} {
		found[AsksID] = yesNo(noul)
		if line, decided := FirstLine(ReadLine(found)); line != want || !decided {
			t.Errorf("new issues with %s at %.1f give %s (decided %v), want %s, decided", AsksID, noul, line, decided, want)
		}
	}
}

func TestTheLineQuestionsOfferWhatReadLineReads(t *testing.T) {
	questions := LineQuestions()
	if got := slices.Sorted(maps.Keys(questions)); !slices.Equal(got, []string{AsksID, InstructsID, WritesID}) {
		t.Fatalf("LineQuestions asks %v, want %s, %s and %s", got, AsksID, InstructsID, WritesID)
	}
	var options map[string]string
	if err := json.Unmarshal(questions[WritesID].Criteria, &options); err != nil || questions[WritesID].Type != "choice" {
		t.Fatalf("%s is a %s with criteria %s (%v), want a choice", WritesID, questions[WritesID].Type, questions[WritesID].Criteria, err)
	}
	if got := slices.Sorted(maps.Keys(options)); !slices.Equal(got, []string{WritesNewIssue, WritesNothing, WritesOther}) {
		t.Errorf("%s offers %v, want %s, %s and %s", WritesID, got, WritesNewIssue, WritesNothing, WritesOther)
	}
	for _, id := range []string{InstructsID, AsksID} {
		if questions[id].Type != "noul" {
			t.Errorf("%s is a %s, want a noul", id, questions[id].Type)
		}
	}
	if asks := AsksQuestions(); len(asks) != 1 || asks[AsksID].Instructions != questions[AsksID].Instructions || asks[AsksID].Type != "noul" {
		t.Errorf("AsksQuestions is %v, want the one %s question of LineQuestions", asks, AsksID)
	}
}

func TestTheLineStateGivesTheWordsAndThePageInWords(t *testing.T) {
	for _, row := range []struct {
		page Page
		want string
	}{
		{Page{Path: "/"}, "the home page"},
		{Page{}, "the home page"},
		{Page{Project: "DEMO", Issue: "DEMO-12"}, "the page of issue DEMO-12"},
		{Page{Project: "DEMO"}, "the page of project DEMO"},
		{Page{Path: "/agents"}, "the list of agent sessions"},
		{Page{Path: "/projects/DEMO", Project: "DEMO"}, "the page of project DEMO"},
		{Page{Path: "/projects/DEMO/issues", Project: "DEMO"}, "the issue list of project DEMO"},
		{Page{Path: "/issues/DEMO-12", Project: "DEMO", Issue: "DEMO-12"}, "the page of issue DEMO-12"},
		{Page{Path: "/issues/DEMO-12/artifacts/spec-md", Project: "DEMO", Issue: "DEMO-12"}, "the document spec-md of issue DEMO-12"},
		{Page{Path: "/issues/DEMO-12/artifacts/spec-md", Issue: "DEMO-12", Block: "b-r3"}, "the document spec-md of issue DEMO-12, with its block b-r3 selected"},
		{Page{Path: "/settings/models"}, "the page /settings/models"},
	} {
		var state map[string]string
		if err := json.Unmarshal(LineState("close it", row.page), &state); err != nil {
			t.Fatal(err)
		}
		if state["request"] != "close it" || state["page"] != row.want || len(state) != 2 {
			t.Errorf("the state for %+v is %v, want the words as request and the page as %q", row.page, state, row.want)
		}
	}
}
