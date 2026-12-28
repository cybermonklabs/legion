package workflow

import (
	"fmt"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

var rootsMerge = record.Merge{Number: waitRootNumber, Head: headOne, SHA: waitRootMerge, Base: "main", Repo: waitRepo, MergedAt: waitMergedAt}

func mergedRowOf(key string, merge record.Merge) record.PullRequest {
	return record.PullRequest{State: record.PullRequestMerged, Issue: key, Repo: waitRepo, Number: merge.Number, Branch: claim.IssueBranch(key),
		Base: merge.Base, HeadSHA: merge.Head, HeadConfirmed: merge.HeadConfirmed,
		MergeSHA: merge.SHA, MergedAt: merge.MergedAt, Failing: []string{}}
}

func (r *waitRig) seedOnRow(key string, at phase.Phase, status string, row record.PullRequest, snapshot record.Merge) {
	r.t.Helper()
	issue := record.Issue{Key: key, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: key, Project: "LEGION",
		Title: key, Phase: at, Generation: waitGeneration, Status: status, DispatchStatus: status, Rank: "U", LastDispatchSeq: 1}
	seedIssue(r.t, r.pool, issue)
	seedPR(r.t, r.pool, row)
	seedAt(r.t, r.pool, issue, at)
	seedTreeLifecycle(r.t, r.pool, key)
	if snapshot.Merged() {
		seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
			written, err := record.NewStore().PutMergeSnapshot(r.t.Context(), tx, key, snapshot)
			if err == nil && !written {
				err = fmt.Errorf("the snapshot %+v of %s was not written", snapshot, key)
			}
			return err
		})
	}
}

func (r *waitRig) seedRetroOnRow(row record.PullRequest, snapshot record.Merge) {
	r.t.Helper()
	r.seedOnRow(waitRoot, phase.Retro, "retro", row, snapshot)
	seedPhase(r.t, r.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: "root-merger", HandoffCommit: headOne})
	seedGate(r.t, r.pool, record.DesignGate{Issue: waitRoot, ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: new(4)})
	seedPhase(r.t, r.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: wakeTokenOf(r.t, waitRoot, claim.RoleImplementer)})
}

func (r *waitRig) retroCompletes() {
	r.t.Helper()
	if result := r.fact(intake.HandoffComplete{Issue: waitRoot, Role: claim.RoleImplementer, Claim: wakeTokenOf(r.t, waitRoot, claim.RoleImplementer), Generation: waitGeneration,
		Summary: "retro done", Commit: headOne}); result.Refusal != nil {
		r.t.Fatalf("the retro's completion = %+v, want it taken", result.Refusal)
	}
}

func (r *waitRig) githubAnswers(issue string, merged bool, branch string, merge record.Merge) {
	r.t.Helper()
	if result := r.fact(intake.MergeSnapshotRead{Issue: issue, Generation: waitGeneration, Merged: merged, Branch: branch, Merge: merge}); result.Refusal != nil {
		r.t.Fatalf("GitHub's answer for %s's pull request = %+v, want it taken", issue, result.Refusal)
	}
}

func (r *waitRig) snapshotIs(key string, want record.Merge, why string) {
	r.t.Helper()
	got := r.issue(key)
	if recordMergeOf(got) != recordMergeOf(record.Issue{Merge: want}) || !got.Merge.MergedAt.Equal(want.MergedAt) ||
		got.Merge.HeadConfirmed != want.HeadConfirmed {
		r.t.Fatalf("%s's merge snapshot %s = %+v, want %+v", key, why, got.Merge, want)
	}
}

func (r *waitRig) logTo() *testlog.Buffer {
	logged := &testlog.Buffer{}
	r.engine.log = slog.New(slog.NewTextHandler(logged, nil))
	return logged
}

func logsAbout(logged *testlog.Buffer, level, issue, key, value string) bool {
	return loggedLine(logged.String(), "level="+level, "issue="+issue+" ", key+"="+strconv.Quote(value)) != ""
}

func beforeMergeNoResult(id, head string) dispatch.CheckBlock {
	return beforeMergeAnswered(id, head, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)
}

func beforeMergeAnswered(id, head, answer, reason string) dispatch.CheckBlock {
	number := waitRootNumber
	basis := dispatch.CheckBasis{Kind: dispatch.CheckBasisPullRequest, Commit: head, PullRequest: &number, Merged: true}
	subject := dispatch.PassStandsSubject{Basis: basis, Answer: answer, Reason: reason}
	if reason == dispatch.PassStandsReasonFail {
		subject.Results = []string{"result-" + id}
	}
	return dispatch.CheckBlock{BlockID: id, ArtifactID: waitDocument, When: dispatch.CheckBeforeMerge, ComparedWith: []dispatch.CheckBasis{basis},
		PassStands: dispatch.PassStands{Answer: answer, Reason: reason, Subjects: []dispatch.PassStandsSubject{subject}}}
}

// TestAMergeConfirmsOnlyTheFinalHeadItNames: a merge event that names a valid final head confirms it.
// One that names no head keeps Legion's last recorded head, unconfirmed, also after a late check
// settlement at that head, so the walk still knows the head and a close read never counts it.
func TestAMergeConfirmsOnlyTheFinalHeadItNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, readHead, wantHead, settledHead string
		wantConfirmed                         bool
	}{
		{name: "missing final head", wantHead: headOne},
		{name: "confirmed final head", readHead: headTwo, wantHead: headTwo, wantConfirmed: true},
		{name: "invalid final head", readHead: "not-a-commit", wantHead: "not-a-commit"},
		{name: "zero final head", readHead: "0000000000000000000000000000000000000000", wantHead: "0000000000000000000000000000000000000000"},
		{name: "late settlement after a merge without a final head", settledHead: headTwo, wantHead: headTwo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			if tc.settledHead != "" {
				pr := storedPullRequest(t, rig.pool, waitRepo, waitRootNumber)
				pr.Run = &record.HeadRun{Anchor: record.Judgement{HeadSHA: pr.HeadSHA},
					Steps: []record.RunStep{{Head: tc.settledHead}}}
				pr.HeadSHA = tc.settledHead
				seedPR(t, rig.pool, *pr)
			}
			mustSpend(t, "the merge", rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber,
				Base: "main", MergeSHA: waitRootMerge, HeadSHA: tc.readHead, MergedAt: waitMergedAt}))
			if tc.settledHead != "" {
				result := rig.fact(intake.PullRequestChecks{Repo: waitRepo, Number: waitRootNumber, HeadSHA: tc.settledHead,
					Generation: 1, Snapshot: "settled after the merge", CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}})
				if result.Refusal != nil {
					t.Fatalf("the late settlement was refused: %+v", result.Refusal)
				}
			}

			pr := storedPullRequest(t, rig.pool, waitRepo, waitRootNumber)
			if !record.IssueMerged(pr) {
				t.Fatalf("the pull request after the merge = %+v, want merged", pr)
			}
			if merge := pr.MergeSnapshot(); merge.SHA != waitRootMerge || merge.Head != tc.wantHead || merge.HeadConfirmed != tc.wantConfirmed {
				t.Errorf("pull request merge evidence = %+v, want commit %q, head %q and head confirmed %t", merge, waitRootMerge, tc.wantHead, tc.wantConfirmed)
			}
			if merge := rig.issue(waitRoot).Merge; merge.Number != waitRootNumber || merge.SHA != waitRootMerge ||
				merge.Head != tc.wantHead || merge.HeadConfirmed != tc.wantConfirmed {
				t.Errorf("issue merge evidence = %+v, want pull request #%d with commit %q, head %q and head confirmed %t",
					merge, waitRootNumber, waitRootMerge, tc.wantHead, tc.wantConfirmed)
			}
		})
	}
}

func TestGitHubsAnswerFillsTheBaseTheMergedRowLacks(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	row := rootsMerge
	row.Base, row.MergedAt = "", time.Time{}
	rig.seedRetroOnRow(mergedRowOf(waitRoot, row), record.Merge{})
	rig.retroCompletes()
	rig.stands(waitRoot, phase.Verifying, "in_progress")
	rig.snapshotIs(waitRoot, row, "after the entry on a row with no base")

	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if stored := rig.stored(waitRoot); stored.Unread == nil {
		t.Fatalf("the stored wait before GitHub's answer = %+v, want it unread", stored)
	}
	if check := productionCheck(t, rig.pool, waitRoot); check != nil {
		t.Fatalf("the production check before GitHub's answer = %+v, want none: the read did not count", check)
	}

	rig.githubAnswers(waitRoot, true, claim.IssueBranch(waitRoot), record.Merge{Number: waitRootNumber, Head: headTwo, SHA: waitLaterMerge, Base: "main",
		Repo: waitRepo, MergedAt: waitMergedAt})
	rig.snapshotIs(waitRoot, rootsMerge, "after GitHub's answer")

	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if stored := rig.stored(waitRoot); stored.Unread != nil {
		t.Fatalf("the stored wait after GitHub's answer = %+v, want the read counted", stored)
	}
	if check := rig.check(waitRoot); !check.Open() || check.Generation != waitGeneration || check.MergeSHA != waitRootMerge {
		t.Fatalf("the production check after the read = %+v, want generation %d's open at %s", check, waitGeneration, waitRootMerge)
	}
}

func TestTheCloseReadsABeforeMergeCheckAtTheFilledHead(t *testing.T) {
	t.Parallel()
	noHead := rootsMerge
	noHead.Head = ""
	atHead := answerOf(waitRoot, nil, beforeMergeNoResult("c-before", headOne))
	readsAtHead := func(t *testing.T, rig *waitRig) {
		t.Helper()
		stored := rig.stored(waitRoot)
		if stored.Unread != nil || len(stored.Checks) != 1 || stored.Checks[0].ID != "c-before" || stored.Checks[0].When != dispatch.CheckBeforeMerge ||
			stored.Checks[0].Reason != dispatch.PassStandsReasonNoResult {
			t.Fatalf("the stored wait = %+v, want the read counted and c-before waiting for its result at %s", stored, headOne)
		}
	}

	t.Run("from the merged row at the entry", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		confirmed := rootsMerge
		confirmed.HeadConfirmed = true
		rig.seedRetroOnRow(mergedRowOf(waitRoot, confirmed), noHead)
		rig.retroCompletes()
		rig.stands(waitRoot, phase.Verifying, "in_progress")
		rig.snapshotIs(waitRoot, confirmed, "after the entry")
		rig.read(waitRoot, atHead)
		readsAtHead(t, rig)
	})

	t.Run("from GitHub's answer where the row names no head", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRetroOnRow(mergedRowOf(waitRoot, noHead), noHead)
		rig.retroCompletes()
		rig.stands(waitRoot, phase.Verifying, "in_progress")
		rig.snapshotIs(waitRoot, noHead, "after the entry on a row with no head")
		rig.read(waitRoot, atHead)
		if stored := rig.stored(waitRoot); stored.Unread == nil || len(stored.Checks) != 0 {
			t.Fatalf("the stored wait before GitHub's answer = %+v, want it unread: no head to read c-before at", stored)
		}
		rig.githubAnswers(waitRoot, true, claim.IssueBranch(waitRoot), rootsMerge)
		confirmed := rootsMerge
		confirmed.HeadConfirmed = true
		rig.snapshotIs(waitRoot, confirmed, "after GitHub's answer")
		rig.read(waitRoot, atHead)
		readsAtHead(t, rig)
	})
}

func TestGitHubsAnswerFillsOnlyTheMissingFieldsOfTheIssuesOwnMerge(t *testing.T) {
	t.Parallel()
	const other, otherNumber = "LEGION-210", 44
	noBase := rootsMerge
	noBase.Base = ""
	ontoOther := rootsMerge
	ontoOther.Base = claim.IssueBranch(other)
	confirmed := rootsMerge
	confirmed.HeadConfirmed = true
	confirmedOntoOther := ontoOther
	confirmedOntoOther.HeadConfirmed = true
	for _, tc := range []struct {
		name               string
		snapshot           record.Merge
		answer             func(read *intake.MergeSnapshotRead)
		want               record.Merge
		level, field, said string
	}{
		{name: "control: GitHub answers the pull request merged from the issue's branch into main", snapshot: noBase,
			answer: func(*intake.MergeSnapshotRead) {}, want: confirmed,
			level: "INFO", field: "msg", said: "workflow: an incomplete merge snapshot is completed from GitHub's answer for its pull request"},
		{name: "GitHub does not answer the pull request merged", snapshot: noBase,
			answer: func(read *intake.MergeSnapshotRead) { read.Merged = false }, want: noBase,
			level: "WARN", field: "reason", said: "GitHub answers pull request #42 as not merged"},
		{name: "GitHub answers another pull request than the snapshot names", snapshot: noBase,
			answer: func(read *intake.MergeSnapshotRead) { read.Merge.Number = 43 }, want: noBase,
			level: "INFO", field: "msg", said: "workflow: GitHub's answer is of another pull request than the incomplete merge snapshot names now; the snapshot stays as it stands"},
		{name: "the snapshot names no pull request", snapshot: record.Merge{},
			answer: func(*intake.MergeSnapshotRead) {}, want: record.Merge{},
			level: "INFO", field: "msg", said: "workflow: GitHub's answer is of another pull request than the incomplete merge snapshot names now; the snapshot stays as it stands"},
		{name: "GitHub's base is the branch of another issue's pull request", snapshot: noBase,
			answer: func(read *intake.MergeSnapshotRead) { read.Merge.Base = claim.IssueBranch(other) }, want: confirmedOntoOther,
			level: "INFO", field: "msg", said: "workflow: an incomplete merge snapshot is completed from GitHub's answer for its pull request"},
		{name: "GitHub answers the pull request from another issue's branch", snapshot: noBase,
			answer: func(read *intake.MergeSnapshotRead) { read.Branch = claim.IssueBranch(other) }, want: noBase,
			level: "WARN", field: "reason", said: fmt.Sprintf("GitHub answers pull request #42 from branch \"legion/%s\", which is no branch of %s", other, waitRoot)},
		{name: "GitHub's answer differs in fields the snapshot names", snapshot: noBase,
			answer: func(read *intake.MergeSnapshotRead) {
				read.Merge = record.Merge{Number: waitRootNumber, Head: headTwo, SHA: waitLaterMerge, Base: "main", Repo: "Sjawhar/Legion", MergedAt: waitMergedAt.Add(time.Hour)}
			}, want: rootsMerge},
		{name: "the read began at another generation", snapshot: noBase,
			answer: func(read *intake.MergeSnapshotRead) { read.Generation = waitGeneration - 1 }, want: noBase},
		{name: "GitHub confirms a different head on a complete legacy snapshot", snapshot: rootsMerge,
			answer: func(read *intake.MergeSnapshotRead) { read.Merge.Head = headTwo },
			want:   record.Merge{Number: waitRootNumber, Head: headTwo, HeadConfirmed: true, SHA: waitRootMerge, Base: "main", Repo: waitRepo, MergedAt: waitMergedAt}},
		{name: "GitHub confirms a recorded merge on an old unlinked branch", snapshot: rootsMerge,
			answer: func(read *intake.MergeSnapshotRead) { read.Branch, read.Merge.Head = "fix/old-delivery", headTwo },
			want:   record.Merge{Number: waitRootNumber, Head: headTwo, HeadConfirmed: true, SHA: waitRootMerge, Base: "main", Repo: waitRepo, MergedAt: waitMergedAt}},
		{name: "an unlinked branch does not confirm a head without the recorded merge commit", snapshot: rootsMerge,
			answer: func(read *intake.MergeSnapshotRead) { read.Branch, read.Merge.SHA = "fix/old-delivery", "" }, want: rootsMerge},
		{name: "a commit-only answer cannot confirm the old head", snapshot: rootsMerge,
			answer: func(read *intake.MergeSnapshotRead) { read.Merge.Head = "" }, want: rootsMerge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			logged := rig.logTo()
			rig.seedOnRow(waitRoot, phase.Verifying, "testing", mergedRowOf(waitRoot, noBase), tc.snapshot)
			rig.seedOnRow(other, phase.Implementing, "in_progress", record.PullRequest{State: record.PullRequestOpen, Issue: other, Repo: waitRepo,
				Number: otherNumber, Branch: claim.IssueBranch(other), Base: "main", HeadSHA: headThree, Failing: []string{}}, record.Merge{})
			read := intake.MergeSnapshotRead{Issue: waitRoot, Generation: waitGeneration, Merged: true, Branch: claim.IssueBranch(waitRoot), Merge: rootsMerge}
			tc.answer(&read)
			if result := rig.fact(read); result.Refusal != nil {
				t.Fatalf("GitHub's answer = %+v, want it taken", result.Refusal)
			}
			rig.snapshotIs(waitRoot, tc.want, "after GitHub's answer")
			if tc.level != "" && !logsAbout(logged, tc.level, waitRoot, tc.field, tc.said) {
				t.Fatalf("the engine's log = %s, want a %s line naming %s with %s %q", logged.String(), tc.level, waitRoot, tc.field, tc.said)
			}
		})
	}
}

func TestGitHubsAnswerCompletesTheSnapshotOfALinkedPullRequestOnAnyBranch(t *testing.T) {
	t.Parallel()
	snapshot := record.Merge{Number: deployLink.Number, Head: "head-6990", Repo: deployLink.Repo}
	answer := record.Merge{Number: deployLink.Number, Head: "head-6990", SHA: "merge-6990", Base: "main", Repo: deployLink.Repo, MergedAt: waitMergedAt}
	for _, tc := range []struct {
		name, branch, repo string
		linked             bool
		want               record.Merge
	}{
		{name: "the issue links it", branch: "fix/deploy", repo: deployLink.Repo, linked: true, want: answer},
		{name: "the issue does not link it", branch: "fix/deploy", repo: deployLink.Repo, want: snapshot},
		{name: "GitHub's answer is of the number in another repository", branch: claim.IssueBranch(waitRoot), repo: "acme/other", linked: true,
			want: snapshot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedOnRow(waitRoot, phase.Verifying, "testing", mergedRowOf(waitRoot, rootsMerge), snapshot)
			if tc.linked {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, waitRoot,
						[]record.PullRequestLink{{Repo: deployLink.Repo, Number: deployLink.Number}})
				})
				seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitRoot, Repo: deployLink.Repo, Number: deployLink.Number,
					Branch: "fix/deploy", Base: "main", HeadSHA: "head-6990", MergeSHA: "merge-6990", MergedAt: waitMergedAt, Failing: []string{}})
			}
			read := answer
			read.Repo = tc.repo
			rig.githubAnswers(waitRoot, true, tc.branch, read)
			rig.snapshotIs(waitRoot, tc.want, "after GitHub's answer")
		})
	}
}
