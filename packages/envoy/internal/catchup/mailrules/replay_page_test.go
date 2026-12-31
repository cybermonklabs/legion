package mailrules

import "testing"

func TestReplayCopiesNeverHoldUpOrdinaryMail(t *testing.T) {
	copies := make([]ReplayPageCopy, 20)
	for i := range copies {
		copies[i] = ReplayPageCopy{Receipt: ReplayReceipt{GivenAt: 1, Session: "a", Seq: uint64(i + 1)}, AnswerBytes: 10}
	}
	page := PageDecision{AnswerBytes: 1048561, More: true}
	got, err := AddReplayCopies(page, copies)
	if err != nil || len(got) != 1 || !page.More || page.AnswerBytes != 1048561 {
		t.Fatalf("got %v, %v; page %+v", got, err, page)
	}
	got, err = AddReplayCopies(PageDecision{}, copies)
	if err != nil || len(got) != 16 {
		t.Fatalf("replay bound: %d, %v", len(got), err)
	}
	copies[0].AnswerBytes = -1
	if _, err := AddReplayCopies(page, copies); err == nil {
		t.Fatal("negative encoded cost accepted")
	}
}
