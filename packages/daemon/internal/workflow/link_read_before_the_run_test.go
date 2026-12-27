package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A pull request that GitHub merged or closed before the issue's run began is no part of that run
// (dispatch://INFRA-5910 D6; decision
// dispatch://INFRA-5910/comment/4247e846-a1ee-4a26-98d5-7ea34578bc64): a read of its link records
// nothing of it and marks the link read (record.PullRequestLink.ClearedRead), and the link then
// holds nothing of the close (setHolds), so no reader of the run meets that merge. LEGION-209, a
// child of LEGION-208, starts its run at 09:00 (retroOpened) with its own #43 open on
// legion/LEGION-209. Its rows:
//
//   - the merger gets its turn: a person links #41, the pull request of LEGION-209's branch of an
//     earlier run, which GitHub merged at 08:00; the read records nothing, and when the run reaches
//     merging with #43 open, its merger is started;
//   - a newer open pull request stays the own: after the same read, the pull request of the task
//     that the roles read (scopePullRequest) is the run's #43, open, and not #41;
//   - no check opens: a person links acme/deploy#6990, which GitHub merged at 08:00, and sets
//     LEGION-209 done with no merge in its run: no production check opens, and no pr-merged notice
//     names #6990;
//   - a kept open row: LEGION-209's run links #6990, read open; a person sets it done, GitHub merges
//     #6990 at 11:00 and no event of that merge reaches the daemon, and a person sets it back to
//     todo, whose clear keeps #6990's open row; the next run begins at 13:00, and the clear's read,
//     landing after, finds #6990 merged at 11:00: the record holds no row of it, so it holds no
//     close, and the run's merge of #43, at the head its review approved, moves LEGION-209 into
//     verifying;
//   - a late close event of a kept open row: as the row before, but GitHub closes #6990 unmerged at
//     11:00, and its close event, which carries GitHub's updated_at of 11:00 and no closed_at,
//     reaches the daemon after the next run began at 13:00: it records nothing of #6990 either
//     (decision dispatch://INFRA-5910/comment/79bdb032-dba3-46c4-9d5d-3571b2c0bf3e), its row goes
//     and its link is marked read, LEGION-209 stays where it stands, its architect is told of no
//     close, and the run's merge of #43, at the head its review approved, moves LEGION-209 into
//     verifying;
//   - a close by its closed_at: a person links acme/deploy#7001, which GitHub closed unmerged at
//     08:00 and last changed at 09:30; GitHub's answer, read as the daemon reads it
//     (intake.LinkRead), carries its closed_at, and the read records nothing;
//   - a change of no known time: a person links acme/deploy#7002 and #7003, which GitHub shows
//     merged with no merged_at, last changed at 08:30 and at 09:30: the read of #7002 records
//     nothing, since nothing GitHub changed after 08:30 merged it, and the read of #7003, which
//     nothing places before the run, records its merge;
//   - the control, a run with no start (main's rule, decision 8ab5708d): LEGION-209 stands
//     admitted with no pull request recorded, a person links its own #43 on legion/LEGION-209, and
//     the read finds it merged at 08:00: the read records the merge, the own merge counting
//     whenever GitHub made it, and a person's done opens the check of #43.
//
// The faults it catches: a read that records the merge or the close of a pull request GitHub made
// before the run began, under which the earlier run's #41 is the task's own by its lower number
// (pickOwnRow), so merging reads as merged already (PhaseFinished) and no merger is started, and the
// architect is told of a merge that is no part of the run (mergedNotOwn); a read that records
// nothing of an earlier run's merge yet leaves a kept open row standing, under which #6990 holds the
// close for ever; a read that weighs a close by its updated_at alone; a read that takes no pull
// request as the issue's own, under which a run with no start loses its own merge; and a close
// event, delivered late, that records a close GitHub made before the run began, under which #6990
// stands closed in the record and the architect is told of that close.
func TestALinkReadOfAMergeMadeBeforeTheRunRecordsNothing(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	eight := retroOpened.Add(-time.Hour)
	earlierOwn := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 41}
	// link links pull request link of LEGION-209 beside the ones it links already, ten minutes into
	// its run.
	link := func(t *testing.T, r *retroRig, links ...intake.PullRequestLink) {
		t.Helper()
		r.at(10 * time.Minute)
		r.seq = issueRecord(t, r.pool, child).LastDispatchSeq + 1
		mustSpend(t, "the links of "+child, r.apply("linked-"+child, linkEvent(t, r.pool, child, "LEGION-208", r.seq, links...)))
	}
	// nothingRecorded reports a failure unless the record holds no row of link's pull request after
	// the read after, and the link is marked read with nothing recorded; the row goes on, so a
	// failure here shows what a reader of the run meets after it too.
	nothingRecorded := func(t *testing.T, r *retroRig, link intake.PullRequestLink, after string) {
		t.Helper()
		if pr := storedPullRequest(t, r.pool, link.Repo, link.Number); pr != nil {
			t.Errorf("after %s the record holds %s#%d %s, want no row of it: GitHub merged or closed it before the run began", after, pr.Repo, pr.Number, pr.State)
		}
		links := storedLinks(t, r.pool, child)
		if at := slices.IndexFunc(links, func(l record.PullRequestLink) bool {
			return strings.EqualFold(l.Repo, link.Repo) && l.Number == link.Number
		}); at < 0 || !links[at].ClearedRead {
			t.Errorf("after %s the links of %s are %+v, want %s#%d marked read with nothing recorded", after, child, links, link.Repo, link.Number)
		}
	}
	// readEarlierOwn links #41 and reads it merged at 08:00 on legion/LEGION-209.
	readEarlierOwn := func(t *testing.T, r *retroRig) {
		t.Helper()
		link(t, r, earlierOwn)
		read := linkRead(child, earlierOwn.Repo, earlierOwn.Number, record.PullRequestMerged, "legion/"+child)
		read.MergedAt, read.UpdatedAt = eight, eight.Add(time.Minute)
		mustSpend(t, "the read of #41", r.apply("read-41", read))
		nothingRecorded(t, r, earlierOwn, "the read of #41")
	}
	// recordedMerged fails unless the record holds link's pull request merged after the read after.
	recordedMerged := func(t *testing.T, r *retroRig, link intake.PullRequestLink, after string) {
		t.Helper()
		pr := storedPullRequest(t, r.pool, link.Repo, link.Number)
		if pr == nil {
			t.Fatalf("after %s the record holds no row of %s#%d, want it merged", after, link.Repo, link.Number)
		}
		if pr.State != record.PullRequestMerged {
			t.Fatalf("after %s the record holds %s#%d %s, want it merged", after, link.Repo, link.Number, pr.State)
		}
	}
	for _, tc := range []struct {
		name string
		// unstarted seeds LEGION-209 admitted with no pull request and starts no run of it.
		unstarted bool
		drive     func(t *testing.T, r *retroRig)
	}{
		{name: "the merger gets its turn", drive: func(t *testing.T, r *retroRig) {
			readEarlierOwn(t, r)
			r.walkTo(t, child, phase.Merging)
			if starts := roleStartsOf(t, r.pool, child, claim.RoleMerger); len(starts) == 0 {
				t.Fatalf("after %s reached merging with its own #43 open no merger was started: #41, merged before the run began, is no merge of it", child)
			}
		}},
		{name: "a newer open pull request stays the own", drive: func(t *testing.T, r *retroRig) {
			readEarlierOwn(t, r)
			var own *record.PullRequest
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				issue, err := r.engine.store.Issue(t.Context(), tx, child)
				if err != nil {
					return err
				}
				s, err := r.engine.standingScope(t.Context(), tx, *issue)
				if err != nil {
					return err
				}
				own, err = r.engine.scopePullRequest(t.Context(), tx, s)
				return err
			})
			if own == nil {
				t.Fatalf("after the read of #41 %s's roles read no pull request of its task, want its run's #43, open", child)
			}
			if own.Number != 43 || own.State != record.PullRequestOpen {
				t.Fatalf("after the read of #41 the pull request %s's roles read is %s#%d %s, want its run's #43, open", child, own.Repo, own.Number, own.State)
			}
		}},
		{name: "no check opens", drive: func(t *testing.T, r *retroRig) {
			link(t, r, deployLink)
			mustSpend(t, "the read of "+linkedPR, r.apply("read-6990", mergedDeployRead(child, eight, eight.Add(time.Minute))))
			nothingRecorded(t, r, deployLink, "the read of "+linkedPR)
			r.at(time.Hour)
			r.person(t, child, "done")
			if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Done {
				t.Fatalf("premise: after a person's done %s stands in %s, want done", child, issue.Phase)
			}
			if check := productionCheck(t, r.pool, child); check != nil {
				t.Fatalf("after a person's done on %s, whose run merged nothing, its check = %+v, want none", child, check)
			}
			noMergeTold(t, r, child, linkedPR)
		}},
		{name: "a kept open row", drive: func(t *testing.T, r *retroRig) {
			link(t, r, deployLink)
			mustSpend(t, "the read of "+linkedPR, r.apply("read-6990", linkRead(child, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "legion/"+child)))
			r.at(time.Hour)
			r.person(t, child, "done")
			r.at(3 * time.Hour)
			r.person(t, child, "todo")
			if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestOpen {
				t.Fatalf("premise: after the next run's clear the record holds %+v, want %s's open row kept", pr, linkedPR)
			}
			r.at(4 * time.Hour)
			firstStep(t, r.pool, r.engine, child)
			r.at(4*time.Hour + 10*time.Minute)
			merge := retroOpened.Add(2 * time.Hour)
			mustSpend(t, "the clear's read of "+linkedPR, r.apply("read-6990-cleared", clearsRead(t, r.pool, mergedDeployRead(child, merge, merge.Add(time.Minute)))))
			nothingRecorded(t, r, deployLink, "the clear's read of "+linkedPR+", landed after the run began")
			noMergeTold(t, r, child, linkedPR)

			r.walkTo(t, child, phase.Merging)
			r.at(4*time.Hour + 30*time.Minute)
			mustSpend(t, "the merge of #43", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
				HeadSHA: retroHead(43), MergedAt: retroOpened.Add(4*time.Hour + 30*time.Minute)}))
			closedDone(t, r.pool, child, "the merge of #43, with "+linkedPR+" merged before the run began")
		}},
		{name: "a late close event of a kept open row", drive: func(t *testing.T, r *retroRig) {
			link(t, r, deployLink)
			mustSpend(t, "the read of "+linkedPR, r.apply("read-6990", linkRead(child, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "legion/"+child)))
			r.at(time.Hour)
			r.person(t, child, "done")
			r.at(3 * time.Hour)
			r.person(t, child, "todo")
			if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestOpen {
				t.Fatalf("premise: after the next run's clear the record holds %+v, want %s's open row kept", pr, linkedPR)
			}
			r.at(4 * time.Hour)
			firstStep(t, r.pool, r.engine, child)
			standing := issueAt(t, r.pool, child)
			r.at(4*time.Hour + 10*time.Minute)
			closed := deployClosed
			closed.UpdatedAt = retroOpened.Add(2 * time.Hour)
			mustSpend(t, "the close event of "+linkedPR+", delivered late", r.apply("closed-6990", closed))
			nothingRecorded(t, r, deployLink, "the close event of "+linkedPR+", closed at 11:00 and delivered late")
			if got := issueAt(t, r.pool, child); got != standing {
				t.Fatalf("after the close event of %s, delivered late, %s stands in %s, want %s, where it stood: GitHub closed it before the run began", linkedPR, child, got, standing)
			}
			for _, kind := range []record.NoticeKind{"pr-closed-others-open", "pr-closed-unmerged"} {
				if told := noticesOf(t, r.pool, child, kind); len(told) != 0 {
					t.Fatalf("after the close event of %s, delivered late, %s's architect was told %+v, want no %s: GitHub closed it before the run began", linkedPR, child, told, kind)
				}
			}

			r.walkTo(t, child, phase.Merging)
			r.at(4*time.Hour + 30*time.Minute)
			mustSpend(t, "the merge of #43", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
				HeadSHA: retroHead(43), MergedAt: retroOpened.Add(4*time.Hour + 30*time.Minute)}))
			closedDone(t, r.pool, child, "the merge of #43, with "+linkedPR+" closed before the run began")
		}},
		{name: "a close by its closed_at", drive: func(t *testing.T, r *retroRig) {
			closed := intake.PullRequestLink{Repo: "acme/deploy", Number: 7001}
			link(t, r, closed)
			var pull githubrest.PullRequest
			if err := json.Unmarshal([]byte(`{"number":7001,"state":"closed","merged":false,"html_url":"https://github.com/acme/deploy/pull/7001",`+
				`"base":{"ref":"main","repo":{"full_name":"acme/deploy"}},"head":{"ref":"fix/abandoned","sha":"head-7001","repo":{"full_name":"acme/deploy"}},`+
				`"closed_at":"2026-11-25T08:00:00Z","updated_at":"2026-11-25T09:30:00Z"}`), &pull); err != nil {
				t.Fatalf("decode GitHub's answer for acme/deploy#7001: %v", err)
			}
			read, _ := intake.LinkRead("LEGION", child, intake.ObservePullRequest(closed.Repo, &pull))
			mustSpend(t, "the read of acme/deploy#7001", r.apply("read-7001", read))
			nothingRecorded(t, r, closed, "the read of acme/deploy#7001, closed at 08:00")
		}},
		{name: "a change of no known time", drive: func(t *testing.T, r *retroRig) {
			before, after := intake.PullRequestLink{Repo: "acme/deploy", Number: 7002}, intake.PullRequestLink{Repo: "acme/deploy", Number: 7003}
			link(t, r, before, after)
			read := linkRead(child, before.Repo, before.Number, record.PullRequestMerged, "fix/before")
			read.UpdatedAt = eight.Add(30 * time.Minute)
			mustSpend(t, "the read of acme/deploy#7002", r.apply("read-7002", read))
			nothingRecorded(t, r, before, "the read of acme/deploy#7002, last changed at 08:30")
			read = linkRead(child, after.Repo, after.Number, record.PullRequestMerged, "fix/after")
			read.UpdatedAt = retroOpened.Add(30 * time.Minute)
			mustSpend(t, "the read of acme/deploy#7003", r.apply("read-7003", read))
			recordedMerged(t, r, after, "the read of acme/deploy#7003, last changed at 09:30, which nothing places before the run")
		}},
		// LEGION-209 stands admitted, its run not started, with no pull request recorded: the read of
		// the link of its own #43 on legion/LEGION-209, merged at 08:00, records the merge, and a
		// person's done opens its check, as main's rule has it for a run with no start.
		{name: "control: a run with no start counts its own merge", unstarted: true, drive: func(t *testing.T, r *retroRig) {
			own := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
			link(t, r, own)
			read := linkRead(child, own.Repo, own.Number, record.PullRequestMerged, "legion/"+child)
			read.HeadSHA, read.MergedAt, read.UpdatedAt = "head-"+child, eight, eight.Add(time.Minute)
			mustSpend(t, "the read of #43", r.apply("read-43", read))
			recordedMerged(t, r, own, "the read of its own #43 in a run with no start")
			r.at(2 * time.Hour)
			r.person(t, child, "done")
			if check := productionCheck(t, r.pool, child); check == nil || check.Number != 43 || check.MergeSHA != "merge-43" {
				t.Fatalf("after a person's done on %s, whose run has no start, its check = %+v, want the check of its own #43 at merge-43", child, check)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			if tc.unstarted {
				r.member(t, child, "LEGION-208", phase.Admitted, 0)
				tc.drive(t, r)
				return
			}
			r.member(t, child, "LEGION-208", phase.Admitted, 43)
			firstStep(t, r.pool, r.engine, child)
			tc.drive(t, r)
		})
	}
}

// noMergeTold fails unless key's architect was told of no merge of the pull request name
// (`pr-merged`).
func noMergeTold(t *testing.T, r *retroRig, key, name string) {
	t.Helper()
	for _, notice := range noticesOf(t, r.pool, key, "pr-merged") {
		if strings.Contains(notice.Reason, name) {
			t.Fatalf("%s's architect was told %q, want no notice of the merge of %s, which GitHub made before the run began", key, notice.Reason, name)
		}
	}
}
