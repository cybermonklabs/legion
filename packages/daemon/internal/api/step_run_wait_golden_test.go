package api

import (
	"testing"
	"time"
)

func waitContractView() *WaitView {
	at := time.Date(2026, 12, 8, 23, 18, 48, 0, time.UTC)
	return &WaitView{ID: "wait-a", Issue: "LEGION-208", Generation: 1, Task: "a", Kind: "step", Position: 2, Attempt: 1,
		Claim: "legion-legion-legion-208-tester", WaitingOn: "the check result", DeclaredAt: at, WakeAt: at.Add(time.Hour),
		TakenEntry: 3, TakenDelivery: "delivery-a"}
}

func TestStepRunWaitAnswerGoldens(t *testing.T) {
	t.Parallel()
	golden(t, "wait.json", WaitResponse{Wait: waitContractView()})
	golden(t, "wait-news.json", WaitNewsResponse{Ended: true, UpdateAsk: true})
}
