package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (r *outbox) operatorNotice(ctx context.Context, row record.OutboxRow, notice record.OperatorNotice) error {
	if r.notices == nil {
		return errors.New("operator notice executor has no Envoy publisher")
	}
	evidence, err := store.ReadOnly(ctx, r.pool, "read operator notice", func(ctx context.Context, tx pgx.Tx) (record.OperatorNoticeEvidence, error) {
		return notice.Read(ctx, tx, r.dispatchProject, row.Issue)
	})
	if err != nil {
		return err
	}
	role := claim.OperatorToken(strings.ToLower(r.dispatchProject))
	message := fmt.Sprintf("Operator fault on %s: %s", evidence.Issue, evidence.Kind)
	if evidence.Reason != "" {
		message += "\n\n" + evidence.Reason
	}
	// Envoy's keep expires. Leave the row in PostgreSQL until Envoy stores it for a live holder.
	err = r.publish(ctx, notify.RoleTopicPrefix+role, message, evidence, record.OutboxPublishKey(row.ID, row.CreatedAt))
	if errors.Is(err, notify.ErrNoHolder) || errors.Is(err, notify.ErrHolderUnresponsive) {
		return routineWaiting{wait.Errorf("the operator notice for %s waits for a live holder of %s: %w", row.Issue, role, err)}
	}
	return err
}
