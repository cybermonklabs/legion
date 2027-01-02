package conversations

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
	dispatchenvoy "github.com/cybermonklabs/legion/dispatch/internal/envoy"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func keptRoleAttempt(target, sessionID, state string) bool {
	return sessionID == "" && state == model.DeliveryStateQueued && strings.HasPrefix(target, "role:")
}

type KeptRoleReplier struct{ target, holder string }

func (k KeptRoleReplier) Takes(target, sessionID, state, session string) bool {
	return k.holder != "" && k.holder == session && k.target == target && keptRoleAttempt(target, sessionID, state)
}

func (s *Server) KeptRoleHolder(ctx context.Context, target string) (KeptRoleReplier, error) {
	role := routeRole(target)
	if role == "" {
		return KeptRoleReplier{}, nil
	}
	if s.Deps.Envoy == nil {
		return KeptRoleReplier{}, core.Errorf(apicode.EnvoyUnavailable, "%s", listenerNotConfiguredText)
	}
	holder, err := s.Deps.Envoy.Role(ctx, role)
	if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
		return KeptRoleReplier{}, nil
	}
	if err != nil {
		refusal := core.Errorf(apicode.EnvoyUnavailable, "the Envoy listener did not say who holds %s", role)
		return KeptRoleReplier{}, core.DependencyRefusal(ctx, err, refusal, func() {
			s.Log().WarnContext(ctx, "dispatch: the Envoy listener did not say who holds a role",
				append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", core.RouteName(ctx), "role", role}, apirefusal.LogFields(err)...)...)
		})
	}
	if holder.State != dispatchenvoy.StateLive {
		return KeptRoleReplier{}, nil
	}
	return KeptRoleReplier{target: target, holder: holder.SessionID}, nil
}

func (s *Server) keptMentionReplier(ctx context.Context, commentID string, attempt int, target *string) (KeptRoleReplier, error) {
	if _, err := uuid.Parse(commentID); err != nil || !core.FitsIntegerColumn(attempt) {
		return KeptRoleReplier{}, nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select target, coalesce(session_id, ''), state
		from comment_deliveries
		where comment_id = $1 and attempt = $2 and ($3::text is null or target = $3)
	`, commentID, attempt, target)
	if err != nil {
		return KeptRoleReplier{}, err
	}
	type row struct{ target, sessionID, state string }
	found, err := pgx.CollectRows(rows, func(scanned pgx.CollectableRow) (row, error) {
		var r row
		return r, scanned.Scan(&r.target, &r.sessionID, &r.state)
	})
	if err != nil {
		return KeptRoleReplier{}, err
	}
	if len(found) != 1 || !keptRoleAttempt(found[0].target, found[0].sessionID, found[0].state) {
		return KeptRoleReplier{}, nil
	}
	return s.KeptRoleHolder(ctx, found[0].target)
}
