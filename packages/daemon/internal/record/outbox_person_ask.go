package record

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type PersonAsk struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
	Urgency  string   `json:"urgency,omitempty"`
	Episode  string   `json:"episode"`
}

func (PersonAsk) OutboxKind() OutboxKind { return OutboxKindPersonAsk }

// RequestKey keeps the same Dispatch ask when a retry gets a new outbox row.
func (ask PersonAsk) RequestKey(issue string) string {
	return fmt.Sprintf("legion-person-ask-%x", sha256.Sum256([]byte(issue+"\x00"+ask.Episode)))
}

func (ask PersonAsk) validate(issue string) error {
	if !claim.IsIssueKey(issue) || strings.TrimSpace(ask.Question) == "" || strings.TrimSpace(ask.Episode) == "" {
		return fmt.Errorf("a person ask needs an issue key, a question and an episode")
	}
	return nil
}

// EnqueuePersonAsk marks the episode in the producer's transaction so a repeat cannot
// queue another ask even after the outbox deletes the delivered row.
func EnqueuePersonAsk(ctx context.Context, records Store, tx pgx.Tx, issue string, ask PersonAsk, now time.Time) error {
	row, err := NewOutboxRow(issue, ask, now)
	if err != nil {
		return err
	}
	fresh, err := records.MarkProcessed(ctx, tx, string(OutboxKindPersonAsk), issue+":"+ask.Episode)
	if err != nil || !fresh {
		return err
	}
	return records.Enqueue(ctx, tx, row)
}
