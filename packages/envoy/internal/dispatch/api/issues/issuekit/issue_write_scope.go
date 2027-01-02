package issuekit

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
)

type issueWriteScope interface {
	readProvenSessions(ctx context.Context, tx pgx.Tx, key, project string) (bool, error)
	lockDependencies(ctx context.Context, tx pgx.Tx, key string, write treelocks.Write) (*treelocks.Trees, error)
	reachedOwners(ctx context.Context, tx pgx.Tx, key string, reach issueWriteReach) ([]string, error)
	lockOwners(ctx context.Context, tx pgx.Tx, key string, chain issueOwnerChain, named []string) ([]string, error)
	judgeParentStatus(ctx context.Context, tx pgx.Tx, plan IssueWritePlan, caller core.ProjectTie) error
	prepareReopenAbove(ctx context.Context, tx pgx.Tx, above *reopenAbove) error
	movedRankOrders(ctx context.Context, tx pgx.Tx, locked []string, seeds []deliveryrank.Seed) ([]string, error)
	eligibilityNotices(ctx context.Context, tx pgx.Tx, blockers []string, writer model.Actor) ([]model.Event, error)
	lockEventOwners(ctx context.Context, tx pgx.Tx, owners []model.Event) error
	refuseUnlockedStop(key string, recipients []string) error
	explain(payload *model.IssueEventPayload)
	commits() bool
}

type issueWriteReach struct{ stops, closes, reopens bool }

type issueOwnerChain struct{ parent, onReopen, authority bool }

type loneIssueWrite struct {
	server     *core.Server
	stopOwners []string
}

func (*loneIssueWrite) readProvenSessions(ctx context.Context, tx pgx.Tx, _, project string) (bool, error) {
	return core.ReadProvenSessionsShared(ctx, tx, project)
}

func (lone *loneIssueWrite) lockDependencies(ctx context.Context, tx pgx.Tx, _ string, write treelocks.Write) (*treelocks.Trees, error) {
	return Of(lone.server).LockDependencyWrite(ctx, tx, write, apicode.DependencyCycle)
}

func (lone *loneIssueWrite) reachedOwners(ctx context.Context, tx pgx.Tx, key string, reach issueWriteReach) ([]string, error) {
	var reached []string
	if reach.stops {
		var err error
		if lone.stopOwners, err = StopFanoutRecipients(ctx, tx, key); err != nil {
			return nil, err
		}
		reached = append(reached, lone.stopOwners...)
	}
	if !reach.closes && !reach.reopens {
		return reached, nil
	}
	blockers := []string{key}
	if reach.reopens {
		above, err := refs.IssueAncestors(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		blockers = append(blockers, above...)
	}
	waiting, err := IssuesWaitingOn(ctx, tx, blockers)
	return append(reached, waiting...), err
}

func (*loneIssueWrite) lockOwners(ctx context.Context, tx pgx.Tx, key string, chain issueOwnerChain, named []string) ([]string, error) {
	if chain.parent {
		return lockPatchOwnersAndParent(ctx, tx, key, chain.onReopen, chain.authority, named...)
	}
	return nil, LockPatchOwners(ctx, tx, key, named...)
}

func (lone *loneIssueWrite) judgeParentStatus(ctx context.Context, tx pgx.Tx, plan IssueWritePlan, caller core.ProjectTie) error {
	rule := lone.server.Deps.ParentStatusRule
	if !rule.On() {
		return nil
	}
	conflict, err := ParentStatusConflictOf(ctx, tx, plan, rule.Holds, caller)
	if err != nil {
		return err
	}
	if conflict != nil {
		return conflict
	}
	return nil
}

func (*loneIssueWrite) prepareReopenAbove(context.Context, pgx.Tx, *reopenAbove) error { return nil }

func (*loneIssueWrite) movedRankOrders(ctx context.Context, tx pgx.Tx, locked []string, seeds []deliveryrank.Seed) ([]string, error) {
	if !slices.ContainsFunc(seeds, func(seed deliveryrank.Seed) bool { return seed.Moves }) {
		return nil, nil
	}
	projects, err := deliveryrank.AffectedProjects(ctx, tx, seeds)
	if err != nil {
		return nil, err
	}
	for _, project := range projects.Moved {
		if !slices.Contains(locked, project) {
			slog.WarnContext(ctx, "dispatch: an issue write moves the delivery order of a project that it did not lock", "project", project)
		}
	}
	return projects.Moved, nil
}

func (*loneIssueWrite) eligibilityNotices(ctx context.Context, tx pgx.Tx, blockers []string, writer model.Actor) ([]model.Event, error) {
	return events.IssueEligibilityNotices(ctx, tx, blockers, IssueEligibilityActor.After(writer))
}

func (lone *loneIssueWrite) lockEventOwners(ctx context.Context, tx pgx.Tx, owners []model.Event) error {
	return lone.server.Deps.Events.LockOwners(ctx, tx, owners...)
}

func (lone *loneIssueWrite) refuseUnlockedStop(key string, recipients []string) error {
	if slices.Equal(lone.stopOwners, recipients) {
		return nil
	}
	return core.Errorf(apicode.ParentContended,
		"%s's open descendants changed while this request waited to lock them. Read the issue and retry.", key)
}

func (*loneIssueWrite) explain(*model.IssueEventPayload) {}

func (*loneIssueWrite) commits() bool { return true }

type IssueWriteTransaction struct {
	Server         *core.Server        `json:"-" dispatch:"private"`
	Named          string              `json:"-" dispatch:"private"`
	Reason         *string             `json:"-" dispatch:"private"`
	Chains         map[string][]string `json:"-" dispatch:"private"`
	Trees          *treelocks.Trees    `json:"-" dispatch:"private"`
	ProvenSessions map[string]bool     `json:"-" dispatch:"private"`
	Owners         []string            `json:"-" dispatch:"private"`
	RankSeeds      []deliveryrank.Seed `json:"-" dispatch:"private"`
	Unblocked      []string            `json:"-" dispatch:"private"`
}

func (joined *IssueWriteTransaction) HoldsOwner(key string) bool {
	_, held := slices.BinarySearch(joined.Owners, key)
	return held
}

func (joined *IssueWriteTransaction) readProvenSessions(_ context.Context, _ pgx.Tx, key, project string) (bool, error) {
	on, read := joined.ProvenSessions[project]
	if !read {
		return false, fmt.Errorf("the state write of %s writes %s without the proven-sessions setting of %s", joined.Named, key, project)
	}
	return on, nil
}

func (joined *IssueWriteTransaction) lockDependencies(ctx context.Context, _ pgx.Tx, key string, write treelocks.Write) (*treelocks.Trees, error) {
	if held, err := joined.Trees.Covers(ctx, write); err != nil || held {
		return joined.Trees, err
	}
	return nil, fmt.Errorf("the state write of %s writes %s without the locks of its issue trees", joined.Named, key)
}

func (*IssueWriteTransaction) reachedOwners(context.Context, pgx.Tx, string, issueWriteReach) ([]string, error) {
	return nil, nil
}

func (joined *IssueWriteTransaction) lockOwners(_ context.Context, _ pgx.Tx, key string, _ issueOwnerChain, _ []string) ([]string, error) {
	return joined.Chains[key], nil
}

func (*IssueWriteTransaction) judgeParentStatus(context.Context, pgx.Tx, IssueWritePlan, core.ProjectTie) error {
	return nil
}

func (joined *IssueWriteTransaction) prepareReopenAbove(ctx context.Context, tx pgx.Tx, above *reopenAbove) error {
	return Of(joined.Server).prepareReopenAboveComments(ctx, tx, above)
}

func (joined *IssueWriteTransaction) movedRankOrders(_ context.Context, _ pgx.Tx, _ []string, seeds []deliveryrank.Seed) ([]string, error) {
	joined.RankSeeds = append(joined.RankSeeds, seeds...)
	return nil, nil
}

func (joined *IssueWriteTransaction) eligibilityNotices(_ context.Context, _ pgx.Tx, blockers []string, _ model.Actor) ([]model.Event, error) {
	joined.Unblocked = append(joined.Unblocked, blockers...)
	return nil, nil
}

func (*IssueWriteTransaction) lockEventOwners(context.Context, pgx.Tx, []model.Event) error {
	return nil
}

func (joined *IssueWriteTransaction) refuseUnlockedStop(_ string, recipients []string) error {
	if slices.ContainsFunc(recipients, func(recipient string) bool { return !joined.HoldsOwner(recipient) }) {
		return ErrIssueStatePlanMoved
	}
	return nil
}

func (joined *IssueWriteTransaction) explain(payload *model.IssueEventPayload) {
	if joined.Reason == nil {
		return
	}
	payload.Reason = joined.Reason
	if payload.Key != joined.Named {
		payload.Cause = &model.IssueEventCause{Kind: model.IssueEventCauseStatus, Issue: joined.Named}
	}
}

func (*IssueWriteTransaction) commits() bool { return false }
