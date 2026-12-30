package core

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	projectControllerChanged = "project.controller_changed"
	roleHoldersChangedEvent  = "issue.role_holders_changed"
)

var unreadPriorities = map[string]string{"advances": `[]`, "advances_revision": `0`}

type issueRoleHolderRecord struct {
	Role       string    `json:"role"`
	Session    string    `json:"session"`
	RecordedAt time.Time `json:"recorded_at"`
}

func seenRoleHolders(holders []issueRoleHolderRecord, sees func(session string) bool) []issueRoleHolderRecord {
	if !slices.ContainsFunc(holders, func(holder issueRoleHolderRecord) bool { return !sees(holder.Session) }) {
		return holders
	}
	return slices.DeleteFunc(slices.Clone(holders), func(holder issueRoleHolderRecord) bool { return !sees(holder.Session) })
}

func seesEveryWriter(ctx context.Context, q store.Queryer) (bool, error) {
	if ViewerHidesRows(ctx) && !ViewerFrom(ctx).Open {
		return false, nil
	}
	misses, err := CallerMissesProject(ctx, q)
	return err == nil && !misses, err
}

func agentsOwn(writer model.Actor, agent string) bool {
	return writer.Kind == "session" && writer.ID == agent
}
