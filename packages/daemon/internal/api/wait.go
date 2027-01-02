package api

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type WaitView struct {
	ID            string      `json:"id"`
	Issue         string      `json:"issue"`
	Generation    uint64      `json:"generation"`
	Task          string      `json:"task"`
	Kind          string      `json:"kind"`
	Position      int         `json:"position"`
	Attempt       int64       `json:"attempt"`
	Claim         claim.Token `json:"claim"`
	WaitingOn     string      `json:"waitingOn"`
	WakeAt        time.Time   `json:"wakeAt"`
	DeclaredAt    time.Time   `json:"declaredAt"`
	TakenEntry    int64       `json:"takenEntry"`
	TakenDelivery string      `json:"takenDelivery,omitempty"`
	TaskAttempt   string      `json:"taskAttempt,omitempty"`
	TaskLaunch    uint64      `json:"taskLaunch,omitempty"`
}

func WaitViewOf(run record.Run) *WaitView {
	if run.Wait == nil || run.Wait.EndedAt != nil {
		return nil
	}
	wait := run.Wait
	return &WaitView{ID: wait.ID, Issue: run.Ref.Issue(), Generation: run.Ref.Generation(),
		Task: run.Ref.Task().String(), Kind: run.Ref.Kind(), Position: run.Ref.Position(), Attempt: run.Ref.Starts(), Claim: run.Claim,
		WaitingOn: wait.WaitingOn, WakeAt: wait.WakeAt.UTC(), DeclaredAt: wait.DeclaredAt.UTC(),
		TakenEntry: wait.TakenEntry, TakenDelivery: wait.TakenDelivery}
}
