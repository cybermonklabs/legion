package record

import "time"

const OutboxKindCloseWaitOverdue OutboxKind = "close_wait_overdue"

const CloseWaitOverdueAfter = 24 * time.Hour

type CloseWaitOverdue struct {
	Issue    string    `json:"issue"`
	Merge    string    `json:"merge"`
	MergedAt time.Time `json:"mergedAt"`
}

func (CloseWaitOverdue) OutboxKind() OutboxKind { return OutboxKindCloseWaitOverdue }

func (w CloseWaitOverdue) Key() string { return "close-wait-overdue:" + w.Issue + ":" + w.Merge }
