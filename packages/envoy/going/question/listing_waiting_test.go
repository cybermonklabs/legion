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
