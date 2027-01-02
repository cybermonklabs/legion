package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

const replacedDraft = 301

func (r *stepRecordsRig) seedReplaced(draft int, created createdIssue, spec string) {
	r.t.Helper()
	ctx := context.Background()
	approved := 1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: r.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Project: r.cfg.Project,
			Title: r.title, Phase: phase.Reviewing, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
			Rank: created.Rank, LastDispatchSeq: created.LastSeq, HandedOver: true,
		}, phase.Reviewing); err != nil {
			return err
		}
		if err := r.records.PutGate(ctx, tx, record.DesignGate{
			Issue: r.key, ArtifactID: spec, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, entry) values ($1, 'implementer', $2, $3, '', 1)`,
			r.key, string(r.token(claim.RoleImplementer)), stepRecordsHead); err != nil {
			return err
		}
		pr := stepRecordsPullRequest(r.key, draft)
		pr.Base = claim.IssueBranch(r.key) + "-ci-base"
		return r.records.PutPullRequest(ctx, tx, pr)
	}); err != nil {
		r.t.Fatalf("record %s as an earlier daemon left it: %v", r.key, err)
	}
}
