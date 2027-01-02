package issuekit

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

const (
	IssueRoleHolderOrderText = "holders, Legion's six roles in workflow order and then each other role, a " +
		"role the issue's plan defines, by name, [] when no session "
	SeenIssueRoleHoldersText = IssueRoleHolderOrderText + "that the caller may see holds a role"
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
