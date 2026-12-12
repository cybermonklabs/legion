package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The outbox's read of a link carries the mark of a clear's read from its row onto the fact it
// applies (dispatch://INFRA-5910 D3): the read a clear of the issue's generation queued records a
// pull request GitHub shows merged nothing of it and marks the link, and any other read records the
// merge, as GitHub shows it. CAPTURE-1, in implementing, links acme/deploy#87 and acme/deploy#88,
// each merged on GitHub, and the record holds no row of either. The outbox runs the read of #87 as
// a clear queues it (record.PullRequestLinkRead.Cleared) and the read of #88 as a new link queues
// it: #87 stays unrecorded and its link is marked, and #88 is recorded merged.
//
// The fault it catches: an executor that drops the row's mark (outbox.pullRequestLinkRead), under
// which a clear's read in the running daemon records the merge the clear deleted, since the
// workflow's tests hand the mark to the workflow directly and the daemon's tests queue no clear.
func TestTheOutboxCarriesTheMarkOfAClearsReadOntoItsRead(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Implementing, "in_progress")
	seedLinks(t, pool, "CAPTURE-1", []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: linkedDeploy, Number: 87}, {Issue: "CAPTURE-1", Repo: linkedDeploy, Number: 88}})
	github := newLinkedGitHub(t,
		linkedPull{repo: "acme/widgets", number: 86, branch: "legion/CAPTURE-1", base: "main", head: "own-head", state: "open"},
		linkedPull{repo: linkedDeploy, number: 87, branch: "fix/cleared", base: "main", head: "cleared-head", state: "closed", merged: true},
		linkedPull{repo: linkedDeploy, number: 88, branch: "fix/new", base: "main", head: "new-head", state: "closed", merged: true})
	rig := newLinkedRig(t, pool, github)
	o := rig.outbox()
	if err := o.pullRequestLinkRead(context.Background(), record.OutboxRow{ID: 7, Issue: "CAPTURE-1"}, record.PullRequestLinkRead{Repo: linkedDeploy, Number: 87, Cleared: true}); err != nil {
		t.Fatalf("the clear's read of acme/deploy#87: %v", err)
	}
	if err := o.pullRequestLinkRead(context.Background(), record.OutboxRow{ID: 8, Issue: "CAPTURE-1"}, record.PullRequestLinkRead{Repo: linkedDeploy, Number: 88}); err != nil {
		t.Fatalf("the read of the new link of acme/deploy#88: %v", err)
	}

	if pr := linkedRow(t, pool, linkedDeploy, 88); pr == nil || pr.State != record.PullRequestMerged {
		t.Fatalf("premise: after the read of the new link of acme/deploy#88 the record holds %+v, want it merged, as GitHub shows it", pr)
	}
	if pr := linkedRow(t, pool, linkedDeploy, 87); pr != nil {
		t.Errorf("after the clear's read of acme/deploy#87, which GitHub shows merged, the record holds %+v, want nothing: the merge the clear deleted is the earlier run's", pr)
	}
	var link *record.PullRequestLink
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		link, err = record.NewStore().PullRequestLinkOf(ctx, tx, linkedDeploy, 87)
		return err
	}); err != nil || link == nil || !link.ClearedRead {
		t.Errorf("after the clear's read of acme/deploy#87 its link = %+v, %v; want it marked read by the clear's read", link, err)
	}
}
