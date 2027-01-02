package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const claimReleaseWait = time.Hour

type claimVerdict string

const (
	claimStays      claimVerdict = "stays"
	claimUnrecorded claimVerdict = "unrecorded"
	claimTakeable   claimVerdict = "takeable"
)

func (r *outbox) validateClaimRelease(ctx context.Context, row record.OutboxRow, release record.ClaimRelease) (string, outboxkit.Verdict, error) {
	if r.dispatch == nil {
		return "", outboxkit.Verdict{}, errors.New("claim release executor has no Dispatch client")
	}
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return "", outboxkit.Verdict{}, fmt.Errorf("read Dispatch issue %s before its claim release: %w", row.Issue, err)
	}
	if release.Session != "" && !issue.ClaimUnread && issue.Claim != nil &&
		(issue.Claim.Kind != "session" || issue.Claim.ID != release.Session) {
		return "", outboxkit.Verdict{Drop: "another holder than the left session holds the claim"}, nil
	}
	holder := ""
	if issue.Claim != nil && !issue.ClaimUnread {
		holder = issue.Claim.Holder()
	}
	var verdict claimVerdict
	var reason record.ClaimLeftReason
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if verdict, reason, err = r.judgeClaim(ctx, tx, row.Issue, release, issue); err != nil {
			return err
		}
		switch verdict {
		case claimTakeable, claimUnrecorded:
			return nil
		}
		return r.recordClaimLeft(ctx, tx, row.Issue, holder, reason)
	}); err != nil {
		return "", outboxkit.Verdict{}, fmt.Errorf("judge the Dispatch claim of %s against its record: %w", row.Issue, err)
	}
	switch {
	case reason == record.ClaimLeftUnread:
		r.log.Warn("outbox claim release left a claim Dispatch names no actor for", "issue", row.Issue, "row", row.ID)
	case reason == record.ClaimLeftUnattributed:
		r.log.Warn("outbox claim release left a claim the daemon cannot attribute to the issue's tree",
			"issue", row.Issue, "holder", holder)
	case verdict == claimTakeable:
		return holder, outboxkit.Verdict{}, nil
	}
	if reason != "" {
		return "", outboxkit.Verdict{Drop: "the claim stays: " + string(reason)}, nil
	}
	if verdict == claimUnrecorded {
		return "", outboxkit.Verdict{Drop: "the record holds no such issue"}, nil
	}
	return "", outboxkit.Verdict{Drop: "Dispatch shows no claim on the issue"}, nil
}

func (r *outbox) releaseClaim(ctx context.Context, row record.OutboxRow, _ record.ClaimRelease, holder string) error {
	return r.takeClaim(ctx, row, holder)
}

func (r *outbox) judgeClaim(ctx context.Context, tx pgx.Tx, key string, release record.ClaimRelease, shown dispatch.Issue) (claimVerdict, record.ClaimLeftReason, error) {
	switch {
	case shown.ClaimUnread:
		return claimStays, record.ClaimLeftUnread, nil
	case shown.Claim == nil:
		return claimStays, "", nil
	}
	holder := shown.Claim
	if release.Session == "" {
		switch {
		case holder.Kind != "session":
			return claimStays, record.ClaimLeftPerson, nil
		case holder.ID == dispatch.DaemonSession(r.dispatchProject):
			return claimStays, record.ClaimLeftDaemon, nil
		}
	}
	recorded, err := r.records.Issue(ctx, tx, key)
	if err != nil || recorded == nil {
		return claimUnrecorded, "", err
	}
	if release.Session == "" && !record.Stopped(*recorded) {
		return claimStays, record.ClaimLeftIssueRuns, nil
	}
	held, err := record.OperatorHoldsTree(ctx, r.records, tx, *recorded)
	if err != nil {
		return "", "", err
	}
	if held {
		return claimStays, record.ClaimLeftOperatorTree, nil
	}
	if release.Session != "" {
		return r.judgeLeftSession(ctx, tx, recorded.Tree, holder.ID)
	}
	ofTree, err := r.records.SessionOfTree(ctx, tx, recorded.Tree, holder.ID)
	if err != nil {
		return "", "", err
	}
	if ofTree {
		return claimTakeable, "", nil
	}
	owner, found, err := r.records.SessionClaim(ctx, tx, r.project, holder.ID)
	switch {
	case err != nil:
		return "", "", err
	case !found:
		return claimStays, record.ClaimLeftUnattributed, nil
	}
	return claimStays, ownerLeft(owner), nil
}

func (r *outbox) judgeLeftSession(ctx context.Context, tx pgx.Tx, tree, session string) (claimVerdict, record.ClaimLeftReason, error) {
	owner, found, err := r.records.SessionClaim(ctx, tx, r.project, session)
	switch {
	case err != nil:
		return "", "", err
	case !found || owner.Session != session:
		return claimTakeable, "", nil
	case owner.Tree == tree:
		return claimStays, record.ClaimLeftWorksNow, nil
	}
	return claimStays, ownerLeft(owner), nil
}

func ownerLeft(owner record.SessionClaim) record.ClaimLeftReason {
	if claim.IsController(owner.Role, owner.Issue, owner.Tree) {
		return record.ClaimLeftController
	}
	return record.ClaimLeftOtherTree
}

func (r *outbox) takeClaim(ctx context.Context, row record.OutboxRow, holder string) error {
	err := r.dispatch.ReleaseClaim(ctx, row.Issue)
	var reason record.ClaimLeftReason
	switch {
	case err == nil:
	case dispatch.Contended(err):
		return claimContendedWait(row.Issue)
	case !dispatch.Claimed(err):
		return &claimReleaseFailure{holder: holder, err: fmt.Errorf("release the Dispatch claim of %s: %w", row.Issue, err)}
	case r.now().UTC().Sub(row.CreatedAt) < claimReleaseWait:
		return claimHeldWait(holder)
	default:
		reason = record.ClaimLeftHeldAnHour
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.recordClaimLeft(ctx, tx, row.Issue, holder, reason)
	}); err != nil {
		return fmt.Errorf("record what the Dispatch claim release of %s left: %w", row.Issue, err)
	}
	if reason == record.ClaimLeftHeldAnHour {
		r.log.Warn("outbox claim release gave up: the holder still holds the claim an hour after the row was written",
			"issue", row.Issue, "holder", holder)
	}
	return nil
}

func (r *outbox) recordClaimLeft(ctx context.Context, tx pgx.Tx, issue, holder string, reason record.ClaimLeftReason) error {
	var left *record.ClaimLeft
	if reason != "" {
		left = &record.ClaimLeft{Holder: holder, Reason: reason, At: r.now().UTC()}
	}
	return r.records.RecordClaimLeft(ctx, tx, issue, left)
}

type claimReleaseFailure struct {
	holder string
	err    error
}

func (f *claimReleaseFailure) Error() string { return f.err.Error() }

func (f *claimReleaseFailure) Unwrap() error { return f.err }

func claimHeldWait(holder string) error {
	return wait.Routine(wait.Errorf("the Dispatch claim is still held by %s", holder))
}

func claimContendedWait(issue string) error {
	return wait.Routine(wait.Errorf("the Dispatch claim of %s was contended while it was released", issue))
}

func (w *workflowRuntime) releaseParkedClaims(ctx context.Context, tx pgx.Tx, scope []dispatch.IssueSummary) error {
	keys := make([]string, 0, len(scope))
	for _, summary := range scope {
		if summary.ClaimedBy == "" && !summary.ClaimUnread {
			continue
		}
		if summary.Status == record.DoneStatus {
			continue
		}
		keys = append(keys, summary.Key)
	}
	issues, err := w.records.IssuesOf(ctx, tx, w.dispatchProject, keys)
	if err != nil {
		return fmt.Errorf("read the records of the claimed issues of %s before their claim release: %w", w.dispatchProject, err)
	}
	recorded := recordsByKey(issues)
	for _, key := range keys {
		issue := recorded[key]
		if issue == nil || !record.Stopped(*issue) {
			continue
		}
		row, err := record.NewOutboxRow(key, record.ClaimRelease{}, time.Now().UTC())
		if err != nil {
			return err
		}
		if err := w.records.Enqueue(ctx, tx, row); err != nil {
			return fmt.Errorf("queue the Dispatch claim release of %s: %w", key, err)
		}
		pg.OnCommit(ctx, func() {
			w.log.Info("workflow: boot queues a Dispatch claim release for an issue out of the workflow",
				"issue", issue.Key, "tree", issue.Tree, "status", issue.Status)
		})
	}
	return nil
}
