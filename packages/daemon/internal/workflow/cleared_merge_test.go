package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// clearsRead is read, the daemon's read of a pull request that read.Issue links, as the daemon's
// outbox applies it for the read that the clear of that issue's generation queued (rereadLinks):
// marked as that row marks it (record.PullRequestLinkRead.Cleared), as the outbox's executor copies
// the row's mark onto the fact it applies. The row is the newest pull_request_link_read row of the
// issue that names read's repository and number; a test that finds none fails.
func clearsRead(t *testing.T, pool *pgxpool.Pool, read intake.PullRequestLinkReadDone) intake.PullRequestLinkReadDone {
	t.Helper()
	rows := issueOutboxOf(t, pool, read.Issue, string(record.OutboxKindPullRequestLinkRead))
	for at := len(rows) - 1; at >= 0; at-- {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: rows[at].id, Kind: record.OutboxKindPullRequestLinkRead, Issue: read.Issue,
			Payload: rows[at].payload})
		if err != nil {
			t.Fatalf("decode the link read row %d of %s: %v", rows[at].id, read.Issue, err)
		}
		if queued := payload.(record.PullRequestLinkRead); strings.EqualFold(queued.Repo, read.Repo) && queued.Number == read.Number {
			read.Cleared = queued.Cleared
			return read
		}
	}
	t.Fatalf("no read of %s#%d is queued for %s, want the one its clear queued", read.Repo, read.Number, read.Issue)
	return read
}

// A tree's re-admission inside its linger begins no new run for its members, and what its clear
// deletes does not come back (dispatch://INFRA-5910 D3, v17). LEGION-209, a member of LEGION-208's
// tree, runs into merging with its own #43 open and links pull requests of acme/deploy. A person
// sets the root done, so the tree lingers, and back to todo inside the linger: the re-admission
// clears the tree's generation (Engine.ClearTreeGeneration, as admission's readmit does), which
// deletes the member's merged and closed rows but the own pull request of a member that still
// stands at its merge (record.Postgres.keptAtMerge), and queues the read of each of its links, and
// each of those reads finds its pull request as GitHub shows it now, merged or closed. Two rows:
//
//   - a person's done on the member, whose own #43 (linked) and acme/deploy#6990 merged after its
<<<<<<< HEAD
//     run began while acme/infra#7000, still open, held its close: the reads record neither merge
//     again, and the done opens no check;
||||||| merged common ancestors
//     run began while acme/deploy#7000, still open, held its close: the reads record neither merge
//     again, and the done opens no check;
=======
//     run began while acme/deploy#7000, still open, held its close: the clear keeps #43 merged, the
//     member still at its merge, and the reads record neither merge again, so the done opens the
//     check of #43 and none of the cleared #6990;
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
//   - the member's own #43 merging after the re-admission, where acme/deploy#6990 merged and
//     acme/infra#7001 closed unmerged before it: the reads record neither again, and neither link,
//     read with nothing recorded, holds the close, so the member closes at #43's merge, whose check
//     opens.
//
// The faults it catches: a read the clear queued that records the pull request as GitHub shows it,
// merged or closed, under which the cleared #6990 comes back; a clear that deletes the member's own
// merged #43 while the member waits at its merge, under which the done opens no check; and a link
// whose clear's read recorded nothing that still counts as a read owed (setHolds), under which the
// member of the second row waits in merging for ever.
func TestATreesReadmissionInItsLingerBringsBackNoClearedMerge(t *testing.T) {
	t.Parallel()
	const (
		child = "LEGION-209"
		root  = "LEGION-208"
	)
	own := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
	holder := intake.PullRequestLink{Repo: "acme/infra", Number: 7000}
	closed := intake.PullRequestLink{Repo: "acme/infra", Number: 7001}
	// ownMerged is GitHub's merge of #43 at the head the record holds, the head its review approved:
	// a merge at a head nobody reviewed waits at the merge for the review to pass again
	// (TestAMergeThatFirstShowsNewWorkWaitsAtItsSavedRerun), which is no part of this test.
	ownMerged := func(at time.Time) intake.PullRequestMerged {
		return intake.PullRequestMerged{Repo: own.Repo, Number: own.Number, MergeSHA: "merge-43", HeadSHA: retroHead(own.Number), MergedAt: at}
	}
	// Read the links on the run's branch except its own #43, which the record holds already.
	running := func(t *testing.T, links ...intake.PullRequestLink) *retroRig {
		t.Helper()
		r := newRetroRig(t)
		r.root(t, phase.Implementing)
		r.member(t, child, root, phase.Admitted, own.Number)
		r.runTo(t, child, phase.Merging)
		r.at(10 * time.Minute)
		r.seq++
		mustSpend(t, "the links of "+child, r.apply("links-209", linkEvent(t, r.pool, child, root, r.seq, links...)))
		for _, link := range links {
			if link == own {
				continue
			}
			mustSpend(t, "the read of "+prName(link.Repo, link.Number), r.apply(prName(link.Repo, link.Number), linkRead(child, link.Repo, link.Number,
				record.PullRequestOpen, "legion/"+child)))
		}
		return r
	}
	// readmitted is the root set done at 40 minutes, so its tree lingers, and re-admitted inside
	// the linger at 50 minutes: the root's next generation, then the clear of its tree's.
	readmitted := func(t *testing.T, r *retroRig) {
		t.Helper()
		r.at(40 * time.Minute)
		r.person(t, root, "done")
		lingering(t, r.pool, root)
		r.at(50 * time.Minute)
		r.readmits(t, root)
		applyInTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
			return r.engine.ClearTreeGeneration(ctx, tx, root, 1, r.clock.Now())
		})
		if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Merging || issue.Generation != 3 {
			t.Fatalf("premise: after the re-admission %s = %+v, want it in merging at generation 3: a re-admission begins no new run for its members", child, issue)
		}
	}
	// cleared applies each of reads as the read the clear queued (clearsRead), at 55 minutes, and
	// fails the test where the record holds a row of its pull request before it, or after it.
	cleared := func(t *testing.T, r *retroRig, reads ...intake.PullRequestLinkReadDone) {
		t.Helper()
		r.at(55 * time.Minute)
		for _, read := range reads {
			name := prName(read.Repo, read.Number)
			if pr := storedPullRequest(t, r.pool, read.Repo, read.Number); pr != nil {
				t.Fatalf("premise: after the re-admission %s is %+v, want its row cleared", name, pr)
			}
			mustSpend(t, "the clear's read of "+name, r.apply("reread-"+name, clearsRead(t, r.pool, read)))
			if pr := storedPullRequest(t, r.pool, read.Repo, read.Number); pr != nil {
				t.Errorf("after the clear's read of %s, which GitHub shows %s, the record holds %+v, want nothing: the clear deleted it with the run it was of",
					name, read.State, pr)
			}
		}
	}

	t.Run("a person's done on the member, whose own merge the re-admission keeps and whose linked merge it cleared", func(t *testing.T) {
		t.Parallel()
		r := running(t, own, deployLink, holder)
		mergedOwn, mergedDeploy := retroOpened.Add(20*time.Minute), retroOpened.Add(30*time.Minute)
		r.at(20 * time.Minute)
		mustSpend(t, "the merge of #43", r.apply("merged-43", ownMerged(mergedOwn)))
		r.at(30 * time.Minute)
		merge := deployMerged
		merge.MergedAt = mergedDeploy
		mustSpend(t, "the merge of "+linkedPR, r.apply("merged-6990", merge))
		stillOpen(t, r.pool, child, phase.Merging, "the merges of #43 and "+linkedPR+" while acme/infra#7000 holds the close")

		readmitted(t, r)
		// The member still stands at its merge, so the clear keeps its own #43, merged in this run,
		// as the merge it waits for (record.Postgres.keptAtMerge), and the clear's read of its link,
		// which finds it merged, records nothing more of it.
		kept := storedPullRequest(t, r.pool, own.Repo, own.Number)
		t.Logf("after the re-admission: %s = %+v; #43 = %+v", child, issueRecord(t, r.pool, child), kept)
		if kept == nil || kept.State != record.PullRequestMerged || kept.MergeSHA != "merge-43" {
			t.Fatalf("after the re-admission #43 is %+v, want it kept merged at merge-43: its member stands at its merge", kept)
		}
		ownRead := linkRead(child, own.Repo, own.Number, record.PullRequestMerged, "legion/"+child)
<<<<<<< HEAD
		ownRead.HeadSHA, ownRead.MergeSHA, ownRead.MergedAt, ownRead.UpdatedAt = retroHead(own.Number), "merge-43", mergedOwn, mergedOwn.Add(time.Minute)
		cleared(t, r, ownRead, mergedDeployRead(child, mergedDeploy, mergedDeploy.Add(time.Minute)))
||||||| merged common ancestors
		ownRead.HeadSHA, ownRead.MergeSHA, ownRead.MergedAt, ownRead.UpdatedAt = "head-"+child, "merge-43", mergedOwn, mergedOwn.Add(time.Minute)
		cleared(t, r, ownRead, mergedDeployRead(child, mergedDeploy, mergedDeploy.Add(time.Minute)))
=======
		ownRead.HeadSHA, ownRead.MergeSHA, ownRead.MergedAt, ownRead.UpdatedAt = "head-"+child, "merge-43", mergedOwn, mergedOwn.Add(time.Minute)
		r.at(55 * time.Minute)
		mustSpend(t, "the clear's read of #43", r.apply("reread-43", clearsRead(t, r.pool, ownRead)))
		if after := storedPullRequest(t, r.pool, own.Repo, own.Number); after == nil || after.State != record.PullRequestMerged ||
			after.MergeSHA != kept.MergeSHA || !after.MergedAt.Equal(kept.MergedAt) {
			t.Fatalf("after the clear's read of #43 the record holds %+v, want #43 as the re-admission kept it, %+v", after, kept)
		}
		cleared(t, r, mergedDeployRead(child, mergedDeploy, mergedDeploy.Add(time.Minute)))
		stillOpen(t, r.pool, child, phase.Merging, "the kept merge of #43 while acme/deploy#7000 still holds the close")
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

		r.at(time.Hour)
		r.person(t, child, "done")
		checkOfEachMerge(t, r.pool, child, "a person's done on "+child+", re-admitted with its tree inside the linger",
			record.Merge{Repo: own.Repo, Number: own.Number, SHA: "merge-43"})
	})

	t.Run("the member's own merge after the re-admission, held by no link whose cleared pull request merged or closed", func(t *testing.T) {
		t.Parallel()
		r := running(t, deployLink, closed)
		mergedDeploy := retroOpened.Add(20 * time.Minute)
		r.at(20 * time.Minute)
		merge := deployMerged
		merge.MergedAt = mergedDeploy
		mustSpend(t, "the merge of "+linkedPR, r.apply("merged-6990", merge))
		r.at(30 * time.Minute)
		mustSpend(t, "the close of acme/infra#7001", r.apply("closed-7001", intake.PullRequestClosed{Repo: closed.Repo, Number: closed.Number,
			HeadSHA: "head-7001", UpdatedAt: retroOpened.Add(30 * time.Minute)}))
		stillOpen(t, r.pool, child, phase.Merging, "the merge of "+linkedPR+" and the close of acme/infra#7001 with #43 open")

		readmitted(t, r)
		closedRead := linkRead(child, closed.Repo, closed.Number, record.PullRequestClosed, "legion/"+child)
		closedRead.UpdatedAt = retroOpened.Add(30 * time.Minute)
		cleared(t, r, mergedDeployRead(child, mergedDeploy, mergedDeploy.Add(time.Minute)), closedRead)

		r.at(time.Hour)
		mustSpend(t, "the merge of #43 after the re-admission", r.apply("merged-43", ownMerged(retroOpened.Add(time.Hour))))
		if got := issueAt(t, r.pool, child); got != phase.Verifying {
			t.Fatalf("after the merge of #43 in the run the re-admission left %s in, it stands in %s, want verifying: %s merged and acme/infra#7001 closed before the re-admission, and their links, read with nothing recorded, hold nothing",
				child, got, linkedPR)
		}
		readTheChecks(t, r.pool, r.apply, child)
		if check := productionCheck(t, r.pool, child); check == nil || check.Repo != own.Repo || check.Number != own.Number || check.MergeSHA != "merge-43" {
			t.Fatalf("after the close of %s at the merge of #43 its check = %+v, want the check of #43 at merge-43", child, check)
		}
	})
}
