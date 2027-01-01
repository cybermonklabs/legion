package requestkit

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/threads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func BodyNamesDeliveredParty(body []text.Located) bool {
	var parties threads.Parties
	_, unroutable := threads.ReadParties(&parties, map[string]struct{}{}, body)
	return unroutable || len(parties.Targets) > 0
}

func DelegationInputOf[T any](data []byte) (any, error) {
	var input T
	if err := json.Unmarshal(data, &input); err != nil {
		return nil, core.Errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	return input, nil
}

type DelegatedDelivery struct {
	Message model.Message `json:"-" dispatch:"private"`
	Attempt int           `json:"-" dispatch:"private"`
	Session *string       `json:"-" dispatch:"private"`
	State   string        `json:"-" dispatch:"private"`
}

func DelegatedTargetOutside(ctx context.Context, q core.Queryer, lookup func(context.Context, core.Queryer, string) (string, bool, error), covers, id string) error {
	project, _, err := lookup(ctx, q, id)
	if err != nil {
		return err
	}
	if covers == "" || project == "" || project != covers {
		return core.DelegationRefusal("a referenced target does not resolve within the delegated project")
	}
	return nil
}

func (s *Server) DelegatedReplyRefusal(ctx context.Context, q core.Queryer, covers, subject, messageID string, attempt int) (*DelegatedDelivery, error) {
	id, ok := access.CanonicalID(messageID)
	if !ok {
		return nil, core.DelegationRefusal("the message does not resolve to a project or an authorized conversation delivery")
	}
	message, err := conversationkit.Of(s.Server).LoadMessage(ctx, q, "", id)
	if core.Unaddressed(err) {
		return nil, core.DelegationRefusal("the message does not resolve to a project or an authorized conversation delivery")
	}
	if err != nil {
		return nil, err
	}
	if message.IssueKey != nil {
		return nil, DelegatedTargetOutside(ctx, q, core.IssueProject, covers, *message.IssueKey)
	}
	if !core.FitsIntegerColumn(attempt) {
		refusal := core.DelegationRefusal("the conversation reply names no delivery for this subject")
		refusal.Input = "attempt"
		return nil, refusal
	}
	delivery := DelegatedDelivery{Message: message, Attempt: attempt}
	err = q.QueryRow(ctx, `
		select session_id, state from message_deliveries where message_id = $1 and attempt = $2
	`, message.ID, attempt).Scan(&delivery.Session, &delivery.State)
	if errors.Is(err, pgx.ErrNoRows) {
		refusal := core.DelegationRefusal("the conversation reply names no delivery for this subject")
		refusal.Input = "attempt"
		return nil, refusal
	}
	if err != nil {
		return nil, err
	}
	if delivery.Session != nil && *delivery.Session == subject {
		return nil, nil
	}
	return &delivery, nil
}
