package question

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAnAskListingCanKeepToThePersonTheAsksWaitOn(t *testing.T) {
	rows := []map[string]any{
		{"id": "a1", "issue_key": "FERRY-7", "state": "open", "question": "Which day does the winter timetable start?", "waiting_on_person": "ana@example.com"},
		{"id": "a2", "issue_key": "FERRY-8", "state": "open", "question": "Which berth takes the night ferry?", "waiting_on_person": "ben@example.com"},
	}
	a := newAnswer(nil, Request{Words: "which asks wait on ana", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)})
	offered, held := a.listingQuestions(rows, true)[pickWaitingOn]
	if !held {
		t.Fatalf("an ask listing offers no %s question", pickWaitingOn)
	}
	var options map[string]string
	if err := json.Unmarshal(offered.Criteria, &options); err != nil {
		t.Fatal(err)
	}
	for _, person := range []string{"any", "ana@example.com", "ben@example.com"} {
		if _, offered := options[person]; !offered {
			t.Errorf("the %s question offers %v, want %s among them", pickWaitingOn, options, person)
		}
	}
	l := a.shapeListing(decisions{pickShape: {Choice: shapeList}, pickStatus: {Choice: "any"}, pickWaitingOn: {Choice: "ana@example.com"},
		pickSpan: {Choice: "none"}, pickGroup: {Choice: "none"}}, true, "", "")
	kept, err := l.chain.Run(rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || kept[0]["id"] != "a1" {
		t.Errorf("the listing keeps %+v, want the one ask that waits on ana", kept)
	}
	if l.countable {
		t.Error("a listing limited by the person an ask waits on says the server can count it")
	}
	whole := fmt.Sprintf("%+v", l)
	if !strings.Contains(whole, "wait on ana@example.com") {
		t.Errorf("the listing says %s, want the words of the limit in it", whole)
	}
}

func TestAnOpenAskIsAddressedToItsPersonWhileOthersMayAnswerIt(t *testing.T) {
	ben := "ben@example.com"
	k := askRead{ID: "a02", Question: "Is the column order saved for each person?", State: "open", CreatedAt: "2026-11-18T08:30:00Z", WaitingOnPerson: &ben}
	words := k.whole("DEMO-7", "Planner of DEMO-7", time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC))
	if !strings.Contains(words, "addressed to ben@example.com, though Dispatch takes an answer from other people too") || strings.Contains(words, "waiting on") {
		t.Errorf("the open ask reads %q; want it addressed to ben, with others free to answer it", words)
	}
}

func TestAnAskSaysWhetherAnyoneHasAnsweredIt(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	open := askRead{ID: "a03", Question: "May the cutover wait for the window?", State: "open", CreatedAt: "2026-11-18T08:30:00Z"}
	if words := open.whole("BIG-1203", "Planner of BIG-1203", now); !strings.Contains(words, ", open, and nobody has answered it yet:") || strings.Contains(words, "answered by") {
		t.Errorf("the open ask reads %q; want it to say that nobody has answered it yet", words)
	}
	var answered askRead
	if err := json.Unmarshal([]byte(`{"id":"a03","question":"May the cutover wait for the window?","state":"answered","created_at":"2026-11-18T08:30:00Z",
		"answer":{"user":"ana@example.com","at":"2026-11-18T10:00:00Z","selected":["Wait"]}}`), &answered); err != nil {
		t.Fatal(err)
	}
	if words := answered.whole("BIG-1203", "Planner of BIG-1203", now); !strings.Contains(words, "answered by ana@example.com at ") || strings.Contains(words, "nobody has answered") {
		t.Errorf("the answered ask reads %q; want who answered it and when, and not that nobody has", words)
	}
}
