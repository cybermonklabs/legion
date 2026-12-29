//go:build e2e

package daemon

import (
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestNativeSiblingTestersKeepTheirOwnExactInputs(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	t.Run("same-producer", func(t *testing.T) { nativeSiblingTesterInputs(t, false) })
	t.Run("different-producers", func(t *testing.T) { nativeSiblingTesterInputs(t, true) })
}

func nativeSiblingTesterInputs(t *testing.T, different bool) {
	t.Helper()
	name := "join-attestation-same-producer"
	if different {
		name = "join-attestation-different-producers"
	}
	f := newComposedOutside(t, name)
	f.sourceApp(f.home)
	issue := f.issue(f.home, "Two sibling testers with exact independent inputs", "backlog", "")
	listener := f.deliveryListener()
	w := f.openDeliveryPull(listener, issue.Key, "narrow-work", "main")
	repository := f.gitHome.Dir()
	git := fixturegit.Isolated(t, t.TempDir())
	wTask := composedOutsideTask("w")
	wTask["repository"], wTask["pull_request"] = composedSourceRepo, w.number
	narrow := composedTaskAs("narrow", "tester")
	narrow["attests"] = []string{"w"}
	broad := composedTaskAs("broad", "tester")
	broad["attests"] = []string{"w"}
	ids := []string{"w", "narrow", "broad", "finish"}
	tasks := []map[string]any{wTask, narrow, broad, composedTaskAs("finish", "reviewer", "narrow", "broad")}
	var extraHead string
	joined := w
	if different {
		extraHead = f.gitHome.Commit(t, "extra", map[string]string{"extra.txt": "extra producer\n"}, "Produce the broad check's additional input")
		tree := git.Run(repository, "git", "merge-tree", "--write-tree", w.head, extraHead)
		head := git.Run(repository, "git", "commit-tree", tree, "-p", w.head, "-p", extraHead, "-m", "Join W and X")
		git.Run(repository, "git", "branch", "joined-work", head)
		joined = f.openDeliveryPull(listener, issue.Key, "joined-work", "main")
		join := composedTaskAs("z-join", "joiner", "w", "extra")
		join["repository"], join["pull_request"] = composedSourceRepo, joined.number
		broad["attests"] = []string{"w", "z-join"}
		ids = append(ids, "extra", "z-join")
		tasks = append(tasks, composedOutsideTask("extra"), join)
		if base := git.Run(repository, "git", "merge-base", w.head, extraHead); base == extraHead {
			t.Fatalf("the narrow producer already contains the extra producer %s", extraHead)
		}
		git.Run(repository, "git", "merge-base", "--is-ancestor", w.head, joined.head)
		git.Run(repository, "git", "merge-base", "--is-ancestor", extraHead, joined.head)
	}
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	team := f.planTeam(f.home, issue.Key)
	plan := f.publishPlan("siblings-plan", team, issue.Key, composedPlanMarkdown(ids...))
	f.selectAs("select-siblings-plan", team, issue.Key, uuid.NewString(), composedPlanBody("owner", plan, 1, tasks...), http.StatusOK)
	work := f.worker(f.home, issue.Key, claim.RoleImplementer)
	var extra composedWorker
	if different {
		extra = f.worker(f.home, issue.Key, claim.RoleImplementer, work.start.Claim)
		if work.start.Attempt != f.workflow("sibling-producers", issue.Key).slot(t, "w").Attempt {
			work, extra = extra, work
		}
	}
	f.assertStart(work, issue.Key, f.workflow("narrow-producer", issue.Key).slot(t, "w"))
	wReport := f.report(work, report.Facts{Summary: "Report the narrow input", Commit: w.head, Body: `{}`, PullRequest: w.result()})
	first := f.worker(f.home, issue.Key, claim.RoleTester)
	starts := []composedWorkerStart{work.start}
	receipts := []report.Receipt{wReport}
	wantBroad := []composedReviewInput{{Attempt: wReport.Run, Attests: true}}
	if different {
		f.assertStart(first, issue.Key, f.workflow("narrow-tester-starts-before-join", issue.Key).slot(t, "narrow"))
		f.assertStart(extra, issue.Key, f.workflow("additional-producer", issue.Key).slot(t, "extra"))
		extraReport := f.report(extra, report.Facts{Summary: "Report the additional input", Commit: extraHead, Body: `{}`})
		join := f.worker(f.home, issue.Key, claim.RoleImplementer, work.start.Claim, extra.start.Claim)
		f.assertStart(join, issue.Key, f.workflow("join-both-producers", issue.Key).slot(t, "z-join"))
		joinReport := f.report(join, report.Facts{Summary: "Report the real Git join of both producers", Commit: joined.head, Body: `{}`, PullRequest: joined.result()})
		wantBroad = append(wantBroad, composedReviewInput{Attempt: joinReport.Run, Attests: true})
		starts = append(starts, extra.start, join.start)
		receipts = append(receipts, extraReport, joinReport)
	}
	second := f.worker(f.home, issue.Key, claim.RoleTester, first.start.Claim)
	before := f.workflow("both-sibling-testers-are-running", issue.Key)
	if first.start.Attempt != before.slot(t, "narrow").Attempt {
		first, second = second, first
	}
	f.assertStart(first, issue.Key, before.slot(t, "narrow"))
	f.assertStart(second, issue.Key, before.slot(t, "broad"))
	if first.start.Session == second.start.Session || first.start.PID == second.start.PID {
		t.Fatalf("the two sibling testers did not start concurrently in independent sessions: %+v %+v", first.start, second.start)
	}
	check := func(worker composedWorker, head string, inputs []composedReviewInput) {
		t.Helper()
		a := composedReviewAttemptAt(t, before, worker.start.Attempt)
		if !a.Current || a.Report != nil || !a.launchedAt(worker.start, head) || len(a.Inputs) != len(inputs) ||
			slices.ContainsFunc(a.Inputs, func(input composedReviewInput) bool { return !slices.Contains(inputs, input) }) {
			t.Fatalf("tester %s launch must read exactly %s and %+v while its sibling is still running: %+v", worker.start.Task, head, inputs, a)
		}
	}
	check(first, w.head, []composedReviewInput{{Attempt: wReport.Run, Attests: true}})
	check(second, joined.head, wantBroad)
	f.reviewPassChecks(listener, w, []composedReviewCheck{{name: "independent-narrow", state: "completed", conclusion: "success", id: 840}})
	if different {
		f.reviewPassChecks(listener, joined, []composedReviewCheck{{name: "independent-joined", state: "completed", conclusion: "success", id: 841}})
	}
	waitForStanding := func(label string, receipt report.Receipt) {
		t.Helper()
		testwait.Eventually(t, label, func() bool {
			a := composedReviewAttemptAt(t, f.workflow(label, issue.Key), receipt.Run)
			return a.PassStands && a.Report != nil && a.Report.ID == receipt.ID && a.Report.Commit == receipt.Commit
		})
	}
	narrowPass := f.report(first, report.Facts{Summary: "Test only the narrow producer", Commit: w.head, Body: `{}`})
	waitForStanding("narrow-pass-while-broad-is-running", narrowPass)
	middle := f.workflow("narrow-pass-does-not-finish-its-sibling", issue.Key)
	if a := composedReviewAttemptAt(t, middle, second.start.Attempt); a.Report != nil || !a.Current || a.PassStands {
		t.Fatalf("the narrow report settled its sibling's running attempt: %+v", a)
	}
	if slot := middle.slot(t, "finish"); slot.Ready || slot.Attempt != "" {
		t.Fatalf("a downstream task consumed both siblings before the broad pass: %+v", slot)
	}
	broadPass := f.report(second, report.Facts{Summary: "Test the broad pinned producer scope", Commit: joined.head, Body: `{}`})
	waitForStanding("broad-pass-keeps-narrow-pass", broadPass)
	f.assertStandingVerdict("both-reports-still-stand", issue.Key, narrowPass)
	finish := f.worker(f.home, issue.Key, claim.RoleReviewer)
	final := f.workflow("both-tester-passes-release-consumer", issue.Key)
	f.assertStart(finish, issue.Key, final.slot(t, "finish"))
	a := composedReviewAttemptAt(t, final, finish.start.Attempt)
	if len(a.Inputs) != 2 || !slices.Contains(a.Inputs, composedReviewInput{Attempt: narrowPass.Run}) ||
		!slices.Contains(a.Inputs, composedReviewInput{Attempt: broadPass.Run}) {
		t.Fatalf("downstream work was not released by both independent tester attempts: %+v", a.Inputs)
	}
	f.finish(append(starts, first.start, second.start, finish.start), append(receipts, narrowPass, broadPass))
}
