package workflow

import (
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// closedWithNothingMerged is "" where the journal says key closed out of verifying with nothing
// merged: the close's own line (closeOnChecks) names the trigger nothing_merged and the reason
// "nothing merged; no merge to check", and no line of key names checks_passed. Else it is what
// the journal lacks, or the line that names checks_passed.
func closedWithNothingMerged(logged *testlog.Buffer, key string) string {
	text := logged.String()
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Contains(line, " issue="+key+" ") && strings.Contains(line, "checks_passed") {
			return "the line " + strconv.Quote(line) + " names checks_passed"
		}
	}
	line := loggedLine(text, `msg="workflow: an issue in verifying closes"`, " issue="+key+" ")
	if line == "" {
		return "no line of the close of " + key
	}
	for _, part := range []string{" trigger=nothing_merged ", " reason=" + strconv.Quote("nothing merged; no merge to check") + " "} {
		if !strings.Contains(line+" ", part) {
			return "the close's line " + strconv.Quote(line) + " lacks " + strings.TrimSpace(part)
		}
	}
	return ""
}

// LEGION-208 walks into merging, where the sign-off starts its merger and the retro beside the
// merge, whose agent, the implementer, is in a turn. Its task holds no pull request of its own and
// it links none, so its merger's report and the read of its branch, which finds nothing main lacks,
// finish its merge with nothing merged, and it stands in verifying. Its project runs a production
// check, and its Verification document names no check: the read of its checks closes it at once,
// with no production check opened, since nothing merged that one could look at. Nothing passed: the
// move out of verifying is logged on the trigger nothing_merged, the close's own line says "nothing
// merged; no merge to check", no line of the journal names checks_passed, and the implementer the
// close keeps for the retro is told that Legion moved the issue to done for that reason, never that
// a check passed. The control, "merged", is today's merge of #42 at merge-42: its production check
// opens, passes, and the read after the pass closes it on checks_passed, and the implementer is
// told that the checks of its goal passed. The fault it catches is a close whose run merged nothing
// that its journal and its done reason read as the pass of its checks.
func TestAnIssueWhoseMergeMergedNothingClosesWithNoPassInItsJournalOrItsDoneReason(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, merged := range []bool{false, true} {
		name := "nothing merged"
		if merged {
			name = "control: merged"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			logged := &testlog.Buffer{}
			r.engine.log = slog.New(slog.NewTextHandler(logged, nil))
			r.root(t, phase.Admitted)
			r.runTo(t, key, phase.Merging)
			agent := treeRoleToken(t, key, claim.RoleImplementer)
			seedRunClaim(t, r.pool, key, claim.RoleImplementer, 1, "working", "", "ses-implementer-"+key)
			trigger, reason := "checks_passed", "the checks of its goal passed"
			if merged {
				r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
				r.closeOnChecks(t, key, 1)
			} else {
				trigger, reason = "nothing_merged", "nothing merged; no merge to check"
				seedRecord(t, r.pool, func(tx pgx.Tx) error {
					return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
				})
				reportMerger(t, r.pool, r.apply, key, "merger-report")
				answerBranchRead(t, r.pool, r.apply, key, plan.DefaultTask, "head", "the merger's report")
				issueStandsIn(t, r.pool, key, phase.Verifying)
				r.readChecks("close-read", key, 1)
				issueStandsIn(t, r.pool, key, phase.Done)
				if check := productionCheck(t, r.pool, key); check != nil {
					t.Fatalf("premise: %s closed with the production check %+v; want none opened: nothing merged", key, check)
				}
			}

			moved := loggedLine(logged.String(), `msg="workflow: phase changed"`, " issue="+key+" ", " from=verifying ", " to=done ")
			if !strings.Contains(moved+" ", " trigger="+trigger+" ") {
				t.Errorf("the journal's move of %s out of verifying = %q; want it on the trigger %s", key, moved, trigger)
			}
			if says := closedWithNothingMerged(logged, key); !merged && says != "" {
				t.Errorf("the journal of the close of %s: %s; want it closed on nothing_merged, for nothing merged and no merge to check", key, says)
			}
			var told []string
			for _, message := range roleMessagesOf(t, r.pool, key) {
				if message.Role == agent && strings.Contains(message.Body, " left the workflow: ") {
					told = append(told, message.Body)
				}
			}
			want := "Legion (" + reason + ") moved it to done"
			if len(told) != 1 || !strings.Contains(told[0], want) || !merged && strings.Contains(told[0], "passed") {
				t.Errorf("the implementer the close of %s keeps was told %q; want one message that says %q, and never that a check passed where nothing merged",
					key, told, want)
			}
		})
	}
}

// LEGION-209, a child whose task holds no pull request of its own and links none, finishes its
// merge on its merger's report and the read of its branch with nothing merged while its tree runs,
// and stands in verifying. Its root then closes and its tree lingers. The read of the child's
// checks, which names no check, closes it in the lingering tree (closeLingeringMember): the close's
// line in the journal names the trigger nothing_merged and the reason "nothing merged; no merge to
// check", no line names checks_passed, and the child-closed notice to the architect above it says
// the same and never that a check passed. The control, "merged", is the same child with its own #43
// merged into main: the same read closes it, and its child-closed notice says neither. The fault it
// catches is a lingering tree's close of a merge with nothing merged that is taken and told as the
// pass of its checks.
func TestALingeringMemberWhoseMergeMergedNothingClosesWithNoPassInItsJournalOrItsNotice(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		name := "nothing merged"
		if merged {
			name = "control: merged"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			logged := rig.logTo()
			childAtVerifying(t, rig, merged, true)

			rig.read(waitChild, answerOf(waitChild, nil))
			closedOnChecks(t, rig, waitChild)
			if says := closedWithNothingMerged(logged, waitChild); !merged && says != "" {
				t.Errorf("the journal of the close of %s: %s; want it closed on nothing_merged, for nothing merged and no merge to check", waitChild, says)
			}
			closed := noticesOfKind(t, rig.pool, waitChild, "child-closed")
			if len(closed) != 1 {
				t.Fatalf("child-closed notices of %s = %+v; want one", waitChild, closed)
			}
			says := strings.Contains(closed[0].Reason, "nothing merged; no merge to check")
			if says == merged || strings.Contains(closed[0].Reason, "passed") {
				t.Fatalf("the child-closed notice of %s = %q; want it to say \"nothing merged; no merge to check\": %t, and never that a check passed",
					waitChild, closed[0].Reason, !merged)
			}
		})
	}
}

// childAtVerifying stands LEGION-209, a child of the running root LEGION-208, in verifying: by
// GitHub's merge of its own #43 into main where merged, else by its merger's report with #43 gone
// and no link and the read of its branch that finds nothing main lacks, which finish its merge with
// nothing merged. Where lingers, the root then closes and its tree lingers, so the child's close is
// a lingering tree's (closeLingeringMember).
func childAtVerifying(t *testing.T, rig *waitRig, merged, lingers bool) {
	t.Helper()
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	if merged {
		rig.mergeChild()
	} else {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			return record.NewStore().DeletePullRequest(t.Context(), tx, waitRepo, waitChildNumber)
		})
		reportMerger(t, rig.pool, rig.apply, waitChild, "merger-report")
		answerBranchRead(t, rig.pool, rig.apply, waitChild, plan.DefaultTask, "head", "the merger's report")
	}
	rig.stands(waitChild, phase.Verifying, "testing")
	if !lingers {
		return
	}
	until := rig.now.Add(time.Hour)
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until,
		LastDispatchSeq: 1}, phase.Done)
	if !rig.issue(waitRoot).Lingers() {
		t.Fatalf("premise: %s = %+v; want its tree lingering", waitRoot, rig.issue(waitRoot))
	}
}

// LEGION-209 stands in verifying as childAtVerifying puts it there, and the read of its checks,
// which answers its document's one after_merge check passing at #43's merge or names no check,
// closes it. The child-closed notice to the architect above it reads the same whether its tree
// runs (leave) or lingers (closeLingeringMember): where nothing merged, "LEGION-209 is done;
// nothing merged; " and the check not run, or "no merge to check" where it names none; where #43
// merged, the control, "LEGION-209 is done". The fault it catches is a done notice whose words
// hang on which way the tree closed the child, one of which says nothing of the merge that never
// happened.
func TestTheDoneNoticeOfAChildWhoseMergeMergedNothingReadsTheSameInARunningAndALingeringTree(t *testing.T) {
	t.Parallel()
	for _, lingers := range []bool{false, true} {
		for _, named := range []bool{false, true} {
			for _, merged := range []bool{false, true} {
				name := map[bool]string{false: "running tree", true: "lingering tree"}[lingers] + "/" +
					map[bool]string{false: "no check", true: "c-after"}[named] + "/" +
					map[bool]string{false: "nothing merged", true: "control: merged"}[merged]
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					rig := newWaitRig(t, "")
					childAtVerifying(t, rig, merged, lingers)
					var checks []dispatch.CheckBlock
					want := waitChild + " is done; nothing merged; no merge to check"
					if named {
						checks = append(checks, passing("c-after", waitChildMerge))
						want = waitChild + " is done; nothing merged; check c-after not run: no merge to check"
					}
					if merged {
						want = waitChild + " is done"
					}
					rig.read(waitChild, answerOf(waitChild, nil, checks...))
					closedOnChecks(t, rig, waitChild)
					var said []string
					for _, notice := range noticesOfKind(t, rig.pool, waitChild, "child-closed") {
						said = append(said, notice.Reason)
					}
					if len(said) != 1 || said[0] != want {
						t.Errorf("the child-closed notices of %s say %q; want one that says %q", waitChild, said, want)
					}
				})
			}
		}
	}
}

// LEGION-208 at its merge has no pull request of its own and links none, so its merger's report
// and the read of its branch finish its merge with nothing merged (finishedAtMerge), and it stands
// in verifying. The journal logs that move on the trigger nothing_merged and says the issue waits in
// verifying with no merge for its checks to read; no line of it names pull_request_merged or a
// merged issue waiting there. The control, "merged", is today's merge of #42 into main at merge-42:
// the move is on pull_request_merged, and the journal says a merged issue waits in verifying for
// the checks of its goal. The fault it catches is a finish with nothing merged that the journal
// reads as a pull request's merge.
func TestAFinishWithNothingMergedEntersVerifyingOnNothingMergedInTheJournal(t *testing.T) {
	t.Parallel()
	for _, merged := range []bool{false, true} {
		name := "nothing merged"
		if merged {
			name = "control: merged"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			engine := noCheckEngine()
			logged := &testlog.Buffer{}
			engine.log = slog.New(slog.NewTextHandler(logged, nil))
			_, _, root := finishedAtMerge(t, engine, merged)
			text := logged.String()
			trigger, waits := "nothing_merged", `msg="workflow: an issue whose run merged nothing waits in verifying`
			if merged {
				trigger, waits = "pull_request_merged", `msg="workflow: a merged issue waits in verifying for the checks of its goal"`
			}
			moved := loggedLine(text, `msg="workflow: phase changed"`, " issue="+root.Key+" ", " from=merging ", " to=verifying ")
			if !strings.Contains(moved+" ", " trigger="+trigger+" ") {
				t.Errorf("the journal's move of %s into verifying = %q; want it on the trigger %s", root.Key, moved, trigger)
			}
			if loggedLine(text, waits, " issue="+root.Key+" ") == "" {
				t.Errorf("the journal of %s holds no line %s", root.Key, waits)
			}
			if merged {
				return
			}
			for line := range strings.SplitSeq(text, "\n") {
				if strings.Contains(line, " issue="+root.Key+" ") &&
					(strings.Contains(line, "pull_request_merged") || strings.Contains(line, "a merged issue waits in verifying")) {
					t.Errorf("the journal of %s says %q; want no pull request's merge where nothing merged", root.Key, line)
				}
			}
		})
	}
}

// The root LEGION-208 at its merge enters verifying, alone or, in "holds", with its child LEGION-209
// in the workflow beneath it and an open defect of its own. Where its own #42 is gone and it links
// none, its merger's report and the read of its branch finish its merge with nothing merged, and
// the close-waits notice says what happens: every check of its goal reads a merge and none exists,
// so the read of its checks records each one not run and none as passed, and no production check
// opens; it goes on to done at that read, unless the read finds an open child or changed checks,
// and names each thing that still holds its close (the issue beneath it, the open defect), or that
// nothing else does. The control, "merged", is today's merge of #42: its notice says #42 merged and
// the issue waits for the checks of its goal and the issues beneath it, as before. The fault it
// catches is a notice of a merge with nothing merged that tells the architect to wait for checks
// that will never run.
func TestTheCloseWaitsNoticeOfAMergeWithNothingMergedSaysWhatHappensAndWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	const read = "Read what the close waits for in close-wait.md and in legion state."
	for _, holds := range []bool{false, true} {
		for _, merged := range []bool{false, true} {
			name := map[bool]string{false: "alone", true: "holds"}[holds] + "/" + map[bool]string{false: "nothing merged", true: "control: merged"}[merged]
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newWaitRig(t, "")
				rig.seedRoot(phase.Merging, "retro")
				var defect int64
				if holds {
					rig.seedChild(waitChild, phase.Implementing, "in_progress")
					defect = rig.seedDefect(waitRoot, "the retry never stops")
				}
				if merged {
					rig.mergeRoot()
				} else {
					seedRecord(t, rig.pool, func(tx pgx.Tx) error {
						return record.NewStore().DeletePullRequest(t.Context(), tx, waitRepo, waitRootNumber)
					})
					reportMerger(t, rig.pool, rig.apply, waitRoot, "merger-report")
					answerBranchRead(t, rig.pool, rig.apply, waitRoot, plan.DefaultTask, "head", "the merger's report")
				}
				rig.stands(waitRoot, phase.Verifying, "testing")
				var want string
				switch {
				case merged && !holds:
					want = "Pull request sjawhar/legion#42 of LEGION-208 merged. LEGION-208 now waits in verifying for the checks of its goal, with the status testing. " + read
				case merged:
					want = "Pull request sjawhar/legion#42 of LEGION-208 merged. LEGION-208 now waits in verifying for the checks of its goal, with the status testing." +
						" Its close also waits for these issues beneath it:\n- LEGION-209\n" + read
				default:
					want = "The merge of LEGION-208 had nothing to merge, and none of its pull requests merged. LEGION-208 now waits in verifying, with the status testing." +
						" Every check of its goal reads a merge and none exists, so the read of its checks records each check not run, for no merge to check, and none as passed," +
						" and no production check opens. LEGION-208 goes on to done at that read"
					if holds {
						want += " once nothing else holds its close"
					}
					want += ", unless the read finds an open child of it or checks changed since the approval of its Verification document."
					if holds {
						want += " Its close also waits for:\n- issue LEGION-209, beneath it\n- open defect " + strconv.FormatInt(defect, 10) + "\n" + read
					} else {
						want += " Nothing else holds its close. " + read
					}
				}
				var said []string
				for _, notice := range noticesOfKind(t, rig.pool, waitRoot, "close-waits") {
					said = append(said, notice.Reason)
				}
				if len(said) != 1 || said[0] != want {
					t.Errorf("the close-waits notices of %s say %q; want one that says %q", waitRoot, said, want)
				}
			})
		}
	}
}
