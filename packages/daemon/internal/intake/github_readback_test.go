package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghanswer"
	"github.com/sjawhar/legion/daemon/internal/ghanswer/ghanswertest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// checksHead is the head the captured checks settlement (testdata/github/checks.json) names.
const checksHead = "abcdef1234567890abcdef1234567890abcdef12"

// gitHubReadBack is the read-back rig's durable made the GitHub one, reading GitHub facts back from
// github, a stand-in of GitHub that holds what each row says it holds.
type gitHubReadBack struct {
	*readBack
	github *ghanswertest.GitHub
}

// newGitHubReadBack is a GitHub durable of project ACME whose GitHub holds nothing yet.
func newGitHubReadBack(t *testing.T) *gitHubReadBack {
	t.Helper()
	rig := &gitHubReadBack{readBack: newReadBack(t), github: &ghanswertest.GitHub{}}
	rig.run.spec = rig.run.spec.WithGitHub(rig.github)
	return rig
}

// deliverGitHub delivers data on subject to the rig's GitHub durable as the stream's message seq,
// delivered for the deliveries-th time, and answers the delivery.
func (r *gitHubReadBack) deliverGitHub(subject string, data []byte, seq uint64, deliveries uint64) *fakeDelivery {
	d := newDelivery(r.t, githubConsumerName(r.run.spec.Project), subject, data, seq, readBackStored)
	d.metadata.NumDelivered = deliveries
	consumeDelivery(context.Background(), d, r.run, r.facts)
	return d
}

// recordPullRequestAt records sjawhar/legion#number of key standing at head, in implementing, as
// recordPullRequest does at its own head.
func recordPullRequestAt(t *testing.T, pool *pgxpool.Pool, key string, number int, head string) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", Rank: "U", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion"},
			phase.Implementing); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "sjawhar/legion", Number: number, Branch: "legion/" + key,
			HeadSHA: head, State: record.PullRequestOpen, Generation: 1})
	}); err != nil {
		t.Fatalf("record %s's pull request #%d at %s: %v", key, number, head, err)
	}
}

// contradictions is each GitHubContradictionLine the rig's durable wrote.
func (r *gitHubReadBack) contradictions() []map[string]any {
	r.t.Helper()
	return r.linesSaying(GitHubContradictionLine)
}

// requireOneContradiction fails t unless the durable wrote one GitHubContradictionLine at WARN,
// saying whether the fact applied and naming want in its contradiction.
func (r *gitHubReadBack) requireOneContradiction(t *testing.T, applies bool, want string) {
	t.Helper()
	lines := r.contradictions()
	if len(lines) != 1 {
		t.Fatalf("the durable wrote %d lines saying %q, want one: %v", len(lines), GitHubContradictionLine, lines)
	}
	contradiction, _ := lines[0]["contradiction"].(string)
	if lines[0]["level"] != "WARN" || lines[0]["applies"] != applies || !strings.Contains(contradiction, want) {
		t.Errorf("the contradiction line is %v, want one at WARN with applies %t naming %q", lines[0], applies, want)
	}
}

// gitHubFactRow is one kind of GitHub fact the read-back judges: its captured envelope, the head
// its pull request is recorded at, the read GitHub counts, what GitHub holds for a forged delivery
// and for a true one, and how a row checks the fact the true delivery applied.
type gitHubFactRow struct {
	name, envelope, subject, head, read string
	forged                              func(*ghanswertest.GitHub)
	contradiction                       string
	confirmed                           func(*ghanswertest.GitHub)
	applied                             func(t *testing.T, delivered, applied Fact)
}

// gitHubFactRows are the merge, the review and the checks settlement of sjawhar/legion#42.
func gitHubFactRows() []gitHubFactRow {
	return []gitHubFactRow{{
		name: "merge", envelope: "pr-merged.json", subject: "notifications.github.sjawhar.legion.pr.42", head: "head-captured",
		read: ghanswertest.PullRequestRead,
		forged: func(github *ghanswertest.GitHub) {
			github.SetPullRequest("sjawhar/legion", 42, ghanswer.PullRequest{State: "closed", HeadSHA: "head-captured", Base: "main"})
		},
		contradiction: "GitHub answers it closed and not merged",
		confirmed: func(github *ghanswertest.GitHub) {
			github.SetPullRequest("sjawhar/legion", 42, ghanswer.PullRequest{State: "closed", Merged: true, MergeCommitSHA: "merge-on-github",
				HeadSHA: "head-captured", Base: "main", MergedAt: time.Date(2026, 9, 23, 0, 0, 1, 0, time.UTC)})
		},
		applied: func(t *testing.T, _, applied Fact) {
			want := PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-on-github", HeadSHA: "head-captured", Base: "main",
				MergedAt: time.Date(2026, 9, 23, 0, 0, 1, 0, time.UTC)}
			if !reflect.DeepEqual(applied, want) {
				t.Errorf("the merge applied is %+v, want GitHub's %+v", applied, want)
			}
		},
	}, {
		name: "review", envelope: "review.json", subject: "notifications.github.sjawhar.legion.pr.42.review", head: "head-captured",
		read:          ghanswertest.ReviewRead,
		forged:        func(*ghanswertest.GitHub) {},
		contradiction: "GitHub holds no such review",
		confirmed: func(github *ghanswertest.GitHub) {
			github.SetReview("sjawhar/legion", 42, 7001, ghanswer.Review{State: "CHANGES_REQUESTED", CommitID: "head-captured", Author: "reviewer",
				Body: "The whole review GitHub holds", SubmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
		},
		applied: func(t *testing.T, delivered, applied Fact) {
			want := delivered.(PullRequestReview)
			want.State, want.Body = "changes_requested", "The whole review GitHub holds"
			if !reflect.DeepEqual(applied, want) {
				t.Errorf("the review applied is %+v, want GitHub's %+v", applied, want)
			}
		},
	}, {
		name: "checks settlement", envelope: "checks.json", subject: "notifications.github.sjawhar.legion.pr.42.checks", head: checksHead,
		read: ghanswertest.ChecksRead,
		forged: func(github *ghanswertest.GitHub) {
			github.SetChecks("sjawhar/legion", checksHead, ghanswer.Checks{Runs: []ghanswer.CheckRun{{Name: "unit", ID: 73, Status: "in_progress"}}})
		},
		contradiction: "GitHub's checks have not settled: unit is in_progress",
		confirmed: func(github *ghanswertest.GitHub) {
			github.SetChecks("sjawhar/legion", checksHead, ghanswer.Checks{
				Runs: []ghanswer.CheckRun{{Name: "unit", ID: 73, Status: "completed", Conclusion: "failure"},
					{Name: "unit", ID: 70, Status: "completed", Conclusion: "success"}, {Name: "lint", ID: 80, Status: "completed", Conclusion: "success"}},
				Statuses: []ghanswer.CommitStatus{{Context: "deploy", State: "success", CreatedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)},
					{Context: "deploy", State: "pending", CreatedAt: time.Date(2026, 9, 23, 0, 1, 0, 0, time.UTC)}},
			})
		},
		applied: func(t *testing.T, delivered, applied Fact) {
			checks, ok := applied.(PullRequestChecks)
			if !ok {
				t.Fatalf("the fact applied is %T, want a checks settlement", applied)
			}
			if checks.Snapshot == "" || checks.Snapshot == delivered.(PullRequestChecks).Snapshot {
				t.Errorf("the settlement's snapshot is %q, want a digest of GitHub's answer, not the delivery's %q", checks.Snapshot, delivered.(PullRequestChecks).Snapshot)
			}
			requireReadTime(t, checks.Generation)
			checks.Snapshot, checks.Generation = "", 0
			want := PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: checksHead,
				CheckRuns: []record.AttemptRun{{Name: "lint", ID: 80, GitHubConclusion: "success"}, {Name: "unit", ID: 73, GitHubConclusion: "failure"}},
				Failing:   []string{"unit"}, Cancelled: []string{},
				Statuses: []record.CommitStatus{{Context: "deploy", State: record.CommitStatusSuccess, CreatedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)}}}
			if !reflect.DeepEqual(checks, want) {
				t.Errorf("the settlement applied is %+v, want GitHub's %+v", checks, want)
			}
		},
	}}
}

// requireReadTime fails t unless generation is a read's start on the database clock in
// microseconds: within a minute of now, never a generation a delivery carried.
func requireReadTime(t *testing.T, generation int64) {
	t.Helper()
	if at := time.UnixMicro(generation); time.Since(at).Abs() > time.Minute {
		t.Errorf("the settlement's generation is %d (%s), want the read's start on the database clock, within a minute of now", generation, at)
	}
}

// A merge, a review and a checks settlement of a recorded pull request apply only as GitHub answers
// them, each read once. A delivery GitHub contradicts applies nothing, records nothing applied, is
// acknowledged, and writes one line naming the contradiction; a true delivery applies GitHub's
// answer, field for field, where it differs from the delivery's; and a read GitHub fails is naked,
// nothing applied or recorded, and its next delivery applies once GitHub answers. Controls, each a
// mutant that fails its row: drop the merged check (ReadMergeBack), the review's not-found check or
// the settlement's not-ended check, and the forged row applies; apply the delivered fact in place of
// GitHub's answer, and the true row fails; acknowledge a failed read, and the error row fails.
func TestAGitHubFactAppliesOnlyAsGitHubAnswersIt(t *testing.T) {
	t.Parallel()
	for _, row := range gitHubFactRows() {
		t.Run(row.name+" GitHub contradicts", func(t *testing.T) {
			t.Parallel()
			rig := newGitHubReadBack(t)
			recordPullRequestAt(t, rig.raw, "LEGION-42", 42, row.head)
			row.forged(rig.github)
			d := rig.deliverGitHub(row.subject, capturedGitHubEnvelope(t, row.envelope), 1, 1)
			requireAsked(t, d, 1, 0, 0)
			if _, applied := rig.facts.handed(); len(applied) != 0 {
				t.Errorf("the handler applied %+v, want nothing: GitHub contradicts the delivery", applied)
			}
			rig.requireNotProcessed(t)
			if reads := rig.github.Reads(row.read); reads != 1 {
				t.Errorf("GitHub was read %d times, want once", reads)
			}
			rig.requireOneContradiction(t, false, row.contradiction)
		})
		t.Run(row.name+" GitHub confirms", func(t *testing.T) {
			t.Parallel()
			rig := newGitHubReadBack(t)
			recordPullRequestAt(t, rig.raw, "LEGION-42", 42, row.head)
			row.confirmed(rig.github)
			envelope := capturedGitHubEnvelope(t, row.envelope)
			d := rig.deliverGitHub(row.subject, envelope, 1, 1)
			requireAsked(t, d, 1, 0, 0)
			_, applied := rig.facts.handed()
			if len(applied) != 1 {
				t.Fatalf("the handler applied %+v, want GitHub's fact once", applied)
			}
			row.applied(t, decodedEnvelope(t, row.subject, envelope), applied[0])
			if reads := rig.github.Reads(row.read); reads != 1 {
				t.Errorf("GitHub was read %d times, want once", reads)
			}
			if all, _ := processedFacts(t, rig.raw, "github", ""); all != 1 {
				t.Errorf("processed_events holds %d facts, want the one GitHub fact", all)
			}
			if lines := rig.contradictions(); len(lines) != 1 || lines[0]["applies"] != true {
				t.Errorf("the durable wrote %v, want one contradiction line saying GitHub's answer applies", lines)
			}
		})
		t.Run(row.name+" GitHub fails", func(t *testing.T) {
			t.Parallel()
			rig := newGitHubReadBack(t)
			recordPullRequestAt(t, rig.raw, "LEGION-42", 42, row.head)
			row.confirmed(rig.github)
			rig.github.Fail(errors.New("GitHub answered 502"))
			envelope := capturedGitHubEnvelope(t, row.envelope)
			d := rig.deliverGitHub(row.subject, envelope, 1, 1)
			requireAsked(t, d, 0, 0, 1)
			rig.requireNothingHandled(t)
			rig.requireNotProcessed(t)
			if lines := rig.contradictions(); len(lines) != 0 {
				t.Errorf("the durable wrote %v, want no contradiction line: GitHub answered nothing", lines)
			}
			rig.github.Fail(nil)
			again := rig.deliverGitHub(row.subject, envelope, 1, 2)
			requireAsked(t, again, 1, 0, 0)
			if _, applied := rig.facts.handed(); len(applied) != 1 {
				t.Errorf("the redelivery applied %+v, want GitHub's fact once GitHub answers", applied)
			}
		})
	}
}

// A merge, a review or a checks settlement of a pull request the daemon does not record costs no
// GitHub read: it is kept unread for the path that records the pull request. The stand-in of GitHub
// fails the test at any read, and the kept row is the control that the delivery was handled.
func TestAGitHubFactOfAPullRequestTheDaemonDoesNotRecordIsKeptWithNoRead(t *testing.T) {
	t.Parallel()
	for _, row := range gitHubFactRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGitHubReadBack(t)
			rig.run.spec = rig.run.spec.WithGitHub(ghanswertest.NoReads(t, "a durable that records no pull request"))
			d := rig.deliverGitHub(row.subject, capturedGitHubEnvelope(t, row.envelope), 1, 1)
			requireAsked(t, d, 1, 0, 0)
			var kept int
			if err := rig.raw.QueryRow(context.Background(), `select count(*) from kept_pull_request_facts where number = 42`).Scan(&kept); err != nil {
				t.Fatalf("count the kept facts: %v", err)
			}
			if kept != 1 {
				t.Errorf("%d facts of #42 are kept, want the delivery's one", kept)
			}
			if _, applied := rig.facts.handed(); len(applied) != 0 {
				t.Errorf("the handler applied %+v, want nothing before the pull request is recorded", applied)
			}
		})
	}
}

// A checks settlement of a recorded pull request at a head the record neither stands at nor holds
// a head run for costs no GitHub read: no settlement of that head applies, so it reaches the
// workflow as an unread nudge that carries only the pull request and the head. Control: record the
// pull request at the settlement's head, and GitHub is read (the confirm row above).
func TestAChecksSettlementOfAHeadTheRecordDoesNotStandAtIsAnUnreadNudge(t *testing.T) {
	t.Parallel()
	rig := newGitHubReadBack(t)
	rig.run.spec = rig.run.spec.WithGitHub(ghanswertest.NoReads(t, "a durable whose pull request stands at another head"))
	recordPullRequestAt(t, rig.raw, "LEGION-42", 42, "head-captured")
	d := rig.deliverGitHub("notifications.github.sjawhar.legion.pr.42.checks", capturedGitHubEnvelope(t, "checks.json"), 1, 1)
	requireAsked(t, d, 1, 0, 0)
	rig.requireApplied(t, PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: checksHead, Unread: true})
}

// A checks settlement found at another head before its transaction, whose pull request moves onto
// that head before the transaction, is naked, and its next delivery reads it back from GitHub and
// applies it: the transaction asks again (keepOrJudge's settlementApplies), so no settlement that
// would apply is acknowledged as an unread nudge. Control: drop that recheck, and the nudge applies
// and is acknowledged at the first delivery.
func TestAnUnreadSettlementWhoseHeadArrivesBeforeItsTransactionIsDeliveredAgain(t *testing.T) {
	t.Parallel()
	const number = 4243
	rig := newGitHubReadBack(t)
	recordPullRequestAt(t, rig.raw, "LEGION-4243", number, "head-captured")
	rig.github.SetChecks("sjawhar/legion", checksHead, ghanswer.Checks{Runs: []ghanswer.CheckRun{{Name: "unit", ID: 73, Status: "completed", Conclusion: "failure"}}})
	restore := UseTestHooksFor(number, TestHooks{BeforeTransaction: func(ctx context.Context, _, _ string, _ Fact) error {
		_, err := rig.raw.Exec(ctx, `update pull_requests set head_sha = $1 where number = $2`, checksHead, number)
		return err
	}})
	defer restore()
	subject := fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d.checks", number)
	envelope := editedEnvelope(t, capturedGitHubEnvelope(t, "checks.json"), func(event map[string]any) { event["number"] = strconv.Itoa(number) })
	d := rig.deliverGitHub(subject, envelope, 1, 1)
	requireAsked(t, d, 0, 0, 1)
	if _, applied := rig.facts.handed(); len(applied) != 0 {
		t.Errorf("the handler applied %+v, want nothing: the settlement's head became the recorded one before its transaction", applied)
	}
	if reads := rig.github.Reads(ghanswertest.ChecksRead); reads != 0 {
		t.Errorf("GitHub was read %d times at the first delivery, want none: the pull request stood at another head when the consumer looked", reads)
	}
	rig.requireNotProcessed(t)

	again := rig.deliverGitHub(subject, envelope, 1, 2)
	requireAsked(t, again, 1, 0, 0)
	_, applied := rig.facts.handed()
	if len(applied) != 1 || applied[0].(PullRequestChecks).Unread || rig.github.Reads(ghanswertest.ChecksRead) != 1 {
		t.Errorf("the redelivery applied %+v after %d reads, want GitHub's settlement read once and applied", applied, rig.github.Reads(ghanswertest.ChecksRead))
	}
}

// A suite of GitHub Actions that has not completed holds its head unsettled, as one waiting for a
// person to approve its run does, with no check run yet: GitHub's checks have not settled, and the
// settlement applies nothing. Another App's queued suite, and an approval wait GitHub lists a pull
// request on, hold nothing, and the settlement applies. Control: drop the suite rule
// (settleFromGitHub's suiteHolds) and the held rows apply.
func TestAGitHubActionsSuiteThatHasNotCompletedHoldsTheHeadUnsettled(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		suite   ghanswer.CheckSuite
		applies bool
	}{
		{"a queued GitHub Actions suite", ghanswer.CheckSuite{ID: 9, AppID: 15368, Status: "queued"}, false},
		{"a suite of no App GitHub names, in progress", ghanswer.CheckSuite{ID: 9, Status: "in_progress"}, false},
		{"a run waiting for approval", ghanswer.CheckSuite{ID: 9, AppID: 15368, Status: "completed", Conclusion: "action_required"}, false},
		{"another App's queued suite", ghanswer.CheckSuite{ID: 9, AppID: 99, Status: "queued"}, true},
		{"an approval wait GitHub lists a pull request on", ghanswer.CheckSuite{ID: 9, AppID: 15368, Status: "completed",
			Conclusion: "action_required", PullRequests: 1}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newGitHubReadBack(t)
			recordPullRequestAt(t, rig.raw, "LEGION-42", 42, checksHead)
			rig.github.SetChecks("sjawhar/legion", checksHead, ghanswer.Checks{
				Runs:   []ghanswer.CheckRun{{Name: "unit", ID: 73, Status: "completed", Conclusion: "success"}},
				Suites: []ghanswer.CheckSuite{row.suite}})
			d := rig.deliverGitHub("notifications.github.sjawhar.legion.pr.42.checks", capturedGitHubEnvelope(t, "checks.json"), 1, 1)
			requireAsked(t, d, 1, 0, 0)
			_, applied := rig.facts.handed()
			if got := len(applied) == 1; got != row.applies {
				t.Fatalf("the settlement applied %+v, want applied %t", applied, row.applies)
			}
			if !row.applies {
				rig.requireOneContradiction(t, false, "check suite 9 of GitHub Actions")
			}
		})
	}
}

// A settlement's order is when its read of GitHub started, on the database's clock, never the
// generation a delivery claims: a forged settlement claiming the highest generation, then a real
// one claiming generation 1, apply in the order they were read, the real one the newer, so the
// workflow takes it (classify.ClassifySettlement orders by generation). Control: keep the
// delivery's generation (ReadChecksBack), and the forged settlement is the newer for ever.
func TestAForgedHighGenerationDoesNotMakeALaterRealSettlementStale(t *testing.T) {
	t.Parallel()
	rig := newGitHubReadBack(t)
	recordPullRequestAt(t, rig.raw, "LEGION-42", 42, checksHead)
	const subject = "notifications.github.sjawhar.legion.pr.42.checks"
	settlement := func(eventID string, generation int64) []byte {
		envelope := editedEnvelope(t, capturedGitHubEnvelope(t, "checks.json"), func(event map[string]any) { event["generation"] = generation })
		return editedJSON(t, envelope, func(fields map[string]any) { fields["event_id"] = eventID })
	}
	rig.github.SetChecks("sjawhar/legion", checksHead, ghanswer.Checks{Runs: []ghanswer.CheckRun{{Name: "unit", ID: 73, Status: "completed", Conclusion: "failure"}}})
	rig.deliverGitHub(subject, settlement("forged-settlement", 1<<62), 1, 1)
	rig.github.SetChecks("sjawhar/legion", checksHead, ghanswer.Checks{Runs: []ghanswer.CheckRun{{Name: "unit", ID: 74, Status: "completed", Conclusion: "success"}}})
	rig.deliverGitHub(subject, settlement("real-settlement", 1), 2, 1)
	_, applied := rig.facts.handed()
	if len(applied) != 2 {
		t.Fatalf("the handler applied %+v, want both settlements", applied)
	}
	forged, real := applied[0].(PullRequestChecks), applied[1].(PullRequestChecks)
	requireReadTime(t, forged.Generation)
	requireReadTime(t, real.Generation)
	if real.Generation <= forged.Generation {
		t.Errorf("the real settlement's generation %d is not after the forged one's %d: the forged delivery's claim ordered them", real.Generation, forged.Generation)
	}
}

// A failed run of a watched workflow alerts only as GitHub answers that attempt of it: a run GitHub
// holds failed on the repository's default branch alerts once, with GitHub's conclusion; one GitHub
// holds succeeded, one it does not hold, and one it holds on another branch alert nothing and are
// acknowledged, each after one read and a contradiction line; a read GitHub fails is a nak with no
// alert. Controls: drop the conclusion check, the not-found check or the branch check
// (readWatchedRunBack), and its row alerts; acknowledge a failed read, and the error row fails.
func TestAFailedWatchedRunAlertsOnlyAsGitHubAnswersIt(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	ran := ghanswer.WorkflowRun{Repository: "acme/gadgets", HeadRepository: "acme/gadgets", Path: ".github/workflows/nightly.yaml", Event: "schedule",
		Status: "completed", Conclusion: "timed_out", HeadBranch: "main", DefaultBranch: "main", Attempt: 1}
	for _, row := range []struct {
		name          string
		hold          func(*ghanswertest.GitHub)
		fail          bool
		alert         string
		contradiction string
		nak           bool
	}{
		{name: "GitHub holds it failed", hold: func(g *ghanswertest.GitHub) { g.SetWorkflowRun("acme/gadgets", 71, 1, ran) },
			alert: "acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended timed_out", contradiction: `conclusion is "failure" in the delivery and "timed_out" on GitHub`},
		{name: "GitHub holds it succeeded", hold: func(g *ghanswertest.GitHub) {
			succeeded := ran
			succeeded.Conclusion = "success"
			g.SetWorkflowRun("acme/gadgets", 71, 1, succeeded)
		}, contradiction: "which is not a failure"},
		{name: "GitHub holds no such run", hold: func(*ghanswertest.GitHub) {}, contradiction: "GitHub holds no such run"},
		{name: "GitHub holds it on another branch", hold: func(g *ghanswertest.GitHub) {
			feature := ran
			feature.HeadBranch = "feature"
			g.SetWorkflowRun("acme/gadgets", 71, 1, feature)
		}, contradiction: "not on the default branch main"},
		{name: "GitHub fails", hold: func(g *ghanswertest.GitHub) { g.SetWorkflowRun("acme/gadgets", 71, 1, ran) }, fail: true, nak: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedBuffer{}
			github := &ghanswertest.GitHub{}
			row.hold(github)
			if row.fail {
				github.Fail(errors.New("GitHub answered 502"))
			}
			topic := &alertTopic{}
			spec := consumerSpec(logs).WithGitHub(github)
			spec.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			spec.Alerts = alertRoute(t, spec.Logger, topic)
			spec.WatchedWorkflows = []config.WatchedWorkflow{{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}}}
			spec, err := normalizedSpec(spec)
			if err != nil {
				t.Fatalf("normalizedSpec: %v", err)
			}
			failed, ok := spec.watched.failedRun(subject, watchedRunEnvelope(t, "watched-run-readback", map[string]any{"repo": "acme/gadgets",
				"path": ".github/workflows/nightly.yaml", "event": "schedule", "conclusion": "failure", "run_id": "71"}))
			if !ok {
				t.Fatal("the delivery is no failed watched run")
			}
			var lines []string
			outcome := alertWatchedRun(context.Background(), spec, failed, func(level slog.Level, line string, attributes ...any) {
				lines = append(lines, fmt.Sprint(append([]any{level, line}, attributes...)...))
				spec.Logger.Log(context.Background(), level, line, attributes...)
			})
			if got := outcome.kind == outcomeNak; got != row.nak {
				t.Errorf("the run's outcome is %v, want a nak %t", outcome.kind, row.nak)
			}
			if reads := github.Reads(ghanswertest.WorkflowRunRead); reads != 1 {
				t.Errorf("GitHub was read %d times, want once", reads)
			}
			_, taken := topic.state()
			switch {
			case row.alert == "" && len(taken) != 0:
				t.Errorf("the topic took %v, want no alert", taken)
			case row.alert != "" && (len(taken) != 1 || !strings.HasPrefix(fmt.Sprint(taken[0]["instructions"]), row.alert)):
				t.Errorf("the topic took %v, want one alert saying %q", taken, row.alert)
			}
			switch {
			case row.contradiction == "" && len(lines) != 0:
				t.Errorf("the run wrote %v, want no line", lines)
			case row.contradiction != "" && (len(lines) != 1 || !strings.Contains(lines[0], row.contradiction)):
				t.Errorf("the run wrote %v, want one line naming %q", lines, row.contradiction)
			}
		})
	}
}

// ReadReviewBack answers GitHub's whole body for a review whose delivered body Envoy truncated, and
// clears the truncation, so the footer at the end of a long review is read from GitHub's answer; a
// review whose commit_id GitHub no longer agrees with is applied on GitHub's commit_id, marked read
// from GitHub (CommitFromRead), and one whose delivery names no review id applies nothing, with no
// read. Controls: keep the delivered body, keep the delivered commit_id, or read a review with no
// id, and its row fails.
func TestAReviewReadBackAnswersGitHubsWholeReview(t *testing.T) {
	t.Parallel()
	delivered := PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 7001, State: "approved", CommitID: "head-1", Author: "legion-review[bot]",
		Body: "Approved. The footer was cut", BodyTruncated: true, SubmittedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	github := &ghanswertest.GitHub{}
	github.SetReview("sjawhar/legion", 42, 7001, ghanswer.Review{State: "APPROVED", CommitID: "head-1", Author: "legion-review[bot]",
		Body: "Approved. The footer was cut, and here it is\n\nLegion-Head: head-1", SubmittedAt: delivered.SubmittedAt})
	answer, err := ReadReviewBack(context.Background(), github.Review, delivered)
	if err != nil || !answer.Applies {
		t.Fatalf("the review read back answers %+v, %v; want it applied", answer, err)
	}
	if answer.Fact.Body != "Approved. The footer was cut, and here it is\n\nLegion-Head: head-1" || answer.Fact.BodyTruncated || answer.Fact.CommitFromRead {
		t.Errorf("the review read back is %+v, want GitHub's whole body, not truncated, on the delivered commit_id", answer.Fact)
	}
	if answer.Contradiction != "" {
		t.Errorf("a truncated body GitHub completes contradicts %q, want nothing", answer.Contradiction)
	}

	github.SetReview("sjawhar/legion", 42, 7001, ghanswer.Review{State: "APPROVED", CommitID: "head-2", Author: "legion-review[bot]", Body: "Approved"})
	moved, err := ReadReviewBack(context.Background(), github.Review, delivered)
	if err != nil || !moved.Applies || moved.Fact.CommitID != "head-2" || !moved.Fact.CommitFromRead {
		t.Errorf("a review GitHub holds on another commit reads back as %+v, %v; want it applied on GitHub's commit_id, read from GitHub", moved, err)
	}

	unnamed := delivered
	unnamed.ID = 0
	before := github.Reads(ghanswertest.ReviewRead)
	none, err := ReadReviewBack(context.Background(), github.Review, unnamed)
	if err != nil || none.Applies || github.Reads(ghanswertest.ReviewRead) != before {
		t.Errorf("a review naming no id reads back as %+v, %v after %d reads; want nothing applied and no read", none, err, github.Reads(ghanswertest.ReviewRead)-before)
	}
}
