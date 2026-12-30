package core

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ProjectControllerChangedEvent = "project.controller_changed"
	RoleHoldersChangedEvent       = "issue.role_holders_changed"
	AgentMarkEvent                = "user_agent_state.updated"
)

var unreadPriorities = map[string]string{"advances": `[]`, "advances_revision": `0`}

type IssueRoleHolderRecord struct {
	Role       string    `json:"role"`
	Session    string    `json:"session"`
	RecordedAt time.Time `json:"recorded_at"`
}

func SeenRoleHolders(holders []IssueRoleHolderRecord, sees func(session string) bool) []IssueRoleHolderRecord {
	if !slices.ContainsFunc(holders, func(holder IssueRoleHolderRecord) bool { return !sees(holder.Session) }) {
		return holders
	}
	return slices.DeleteFunc(slices.Clone(holders), func(holder IssueRoleHolderRecord) bool { return !sees(holder.Session) })
}

func SeesEveryWriter(ctx context.Context, q store.Queryer) (bool, error) {
	if ViewerHidesRows(ctx) && !ViewerFrom(ctx).Open {
		return false, nil
	}
	misses, err := CallerMissesProject(ctx, q)
	return err == nil && !misses, err
}

func AgentsOwn(writer model.Actor, agent string) bool {
	return writer.Kind == "session" && writer.ID == agent
}
