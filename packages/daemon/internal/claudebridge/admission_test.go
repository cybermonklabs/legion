package claudebridge

import "testing"

func TestActorAdmissionRefusesNewClaudeInboxInputWhileClosed(t *testing.T) {
	b := &bridge{turn: "existing-turn", actorAdmission: true}
	answer := make(chan InboxAnswer, 1)
	b.setActorAdmission(admissionRequest{id: "close", command: "close", answer: answer})
	if got := <-answer; !got.OK || got.Admission == nil || !got.Admission.Closed || !got.Admission.TurnRunning {
		t.Fatalf("close did not preserve the running turn: %+v", got)
	}
	b.deliver(delivery{id: "waiting-mail", content: "wake", answer: answer})
	if got := <-answer; got.OK || got.ID != "waiting-mail" || len(b.queue) != 0 {
		t.Fatalf("closed admission took an inbox delivery: %+v, queued %d", got, len(b.queue))
	}
	b.turn = ""
	b.setActorAdmission(admissionRequest{id: "status", command: "status", answer: answer})
	if got := <-answer; !got.OK || got.Admission == nil || !got.Admission.Closed || got.Admission.TurnRunning {
		t.Fatalf("status did not confirm that no turn can start: %+v", got)
	}
	b.setActorAdmission(admissionRequest{id: "open", command: "open", answer: answer})
	if got := <-answer; !got.OK || got.Admission == nil || got.Admission.Closed {
		t.Fatalf("open did not release the turn fence: %+v", got)
	}
}
