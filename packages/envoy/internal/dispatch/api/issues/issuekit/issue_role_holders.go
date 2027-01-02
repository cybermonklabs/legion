package issuekit

import (
	"context"
	"slices"

	ops "github.com/sjawhar/envoy/dispatchops/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

const (
	IssueRoleHolderOrderText = ops.IssueRoleHolderOrderText
	SeenIssueRoleHoldersText = ops.SeenIssueRoleHoldersText
)

type IssueRoleHolder struct {
	Role    string `json:"role" required:"true" pattern:"^[a-z][a-z0-9-]{0,31}$"`
	Session string `json:"session" required:"true"`
}

func SeenRoleHolders(ctx context.Context, s *core.Server, q core.Queryer, holders []legionkit.IssueRoleHolderSetRecord) ([]legionkit.IssueRoleHolderSetRecord, error) {
	sessions := make([]string, len(holders))
	for index, holder := range holders {
		sessions[index] = holder.Session
	}
	hidden, err := s.SessionHidden(ctx, q, sessions)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(holders, func(holder legionkit.IssueRoleHolderSetRecord) bool { return hidden(holder.Session) }), nil
}
