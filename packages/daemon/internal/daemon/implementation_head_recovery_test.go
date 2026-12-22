package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// handedOffReadFailed is the line readHandedOff logs when the read a completion queued fails.
const handedOffReadFailed = "read the pull request of an issue whose agent handed off; the record stands as it was until the next read"

// A built-in implementer's completion at a commit GitHub's pull request already holds, while the
// record still holds that pull request at the head before it, is held, and the daemon's own read
// moves it on with no push. Task a runs `implementer implementer reviewer acceptance:owner`. The
// first implementer opens the task's pull request at its commit, and the daemon records it there.
// The second implementer's commit reaches the task's branch on GitHub, whose synchronize the rig
// never sends, and it completes at that commit: the route lists the branch's open pull requests
// and finds the pull request at the reported commit, while the record holds it at the first. The
// task stays at step 2, and the second implementer, on its own claim's topic, is sent the
// pull-request-missing recovery: check the live head and, where it is the reported commit, do not
// push again. The architect is told nothing. The read the completion queued (readHandedOff)
// follows GitHub's head (followHead) and moves the task to its review on the same branch, which
// still stands at the reported commit.
//
// The faults it catches are the held recovery that says GitHub did not move the pull request onto
// the push and asks for an empty carry commit after the route read GitHub at the reported commit
// (the core's notice before R7-1), and the recovery told to the architect rather than the worker.
func TestAHeldImplementationAtTheLiveHeadMovesOnTheQueuedReadWithNoPush(t *testing.T) {
	t.Parallel()
	r, github := newHeadRecoveryRig(t)
	r.givePlan("implementer", "implementer", "reviewer", "acceptance:owner")
	r.openGate(phase.Implementing)
	recorded, number := openThroughTheFirstImplementer(r, github)
	second, step := expectOrderedStep(r, "a", 2, phase.Implementing)
	reported := completeAheadOfTheRecord(r, github, second, step, recorded, number)
	told := missingRecoveryTold(r, second.token)
	for _, want := range []string{
		recorded,
		"Check the live pull request head on GitHub.",
		"If the live head is " + reported + ", do not push again.",
	} {
		if !strings.Contains(told, want) {
			t.Errorf("the worker was told %q of the completion at %s held on #%d recorded at %s, want it to say %q", told, reported, number, recorded, want)
		}
	}
	for _, refused := range []string{"GitHub did not move", "carry the pull request to the pushed commit"} {
		if strings.Contains(told, refused) {
			t.Errorf("the worker was told %q of the completion at %s, which the route read GitHub at: want no %q", told, reported, refused)
		}
	}
	assertFollowedWithNoPush(r, step.branch, reported, number)
	if sent, owner := missingRecoveriesTo(r, second.token), r.architectNotices(r.key, "pull-request-missing"); len(sent) != 1 || len(owner) != 0 {
		t.Fatalf("after following the head, the worker has %d recoveries and the architect %d pull-request-missing notices, want 1 and 0", len(sent), len(owner))
	}
}

// A completion of a plan's own role of the type implementation, held at a stale recorded head
// whose read after the completion failed, is moved on by the daemon's start read after a restart.
// Task a runs `implementer coder reviewer acceptance:owner`, coder a plan role of the type
// implementation. The implementer opens the task's pull request; the coder's commit reaches the
// task's branch on GitHub with no synchronize, and the coder passes at it. The route finds GitHub
// at that commit and the record at the implementer's, so the task holds at the coder's step, and
// the coder, on its own claim's topic, is sent the pull-request-missing recovery naming both
// heads, with nothing told to the architect. GitHub answers 503 to the read of the pull request
// the completion queued, which fails and leaves the hold. The daemon restarts with GitHub
// answering, and its start read (readIssuesAtStart) follows the head and moves the task to its
// review, with no push and still nothing told to the architect.
//
// The fault it catches is a custom step held at a commit GitHub already shows that only a webhook
// or a new completion can release: the start read leaving the task's open pull request unread, or
// the pull request event at the held commit moving only the built-in implementer; and the hold's
// recovery sent to the architect, or to the built-in implementer's claim, rather than the coder's.
func TestTheStartReadAfterARestartReleasesACustomStepHeldAtTheReportedHead(t *testing.T) {
	t.Parallel()
	r, github := newHeadRecoveryRig(t, stepOrderModel)
	registerOrderedPlan(r, stepOrderCoder+planOf("implementer", "coder", "reviewer", "acceptance:owner"))
	r.openGate(phase.Implementing)
	recorded, number := openThroughTheFirstImplementer(r, github)
	coder, step := expectOrderedStep(r, "a", 2, phase.Step)
	github.down.Store(true)
	reported := completeAheadOfTheRecord(r, github, coder, step, recorded, number)
	testwait.Eventually(t, "the read the coder's completion queued to fail", func() bool {
		return slices.ContainsFunc(loggedMessages(t, r.logs.String(), handedOffReadFailed), func(line map[string]any) bool {
			return line["issue"] == r.key
		})
	})
	assertOrderedPlace(r, "a", 2)
	if pr := recordedPullRequestOn(r, step.branch); pr == nil || pr.HeadSHA != recorded {
		t.Fatalf("after the failed read the record holds %+v on %s, want #%d still at %s", pr, step.branch, number, recorded)
	}
	told := missingRecoveryTold(r, coder.token)
	for _, want := range []string{recorded, "If the live head is " + reported + ", do not push again."} {
		if !strings.Contains(told, want) {
			t.Errorf("the coder was told %q of the completion at %s held on #%d recorded at %s, want it to say %q", told, reported, number, recorded, want)
		}
	}
	github.down.Store(false)
	r.restartAttestation()
	assertFollowedWithNoPush(r, step.branch, reported, number)
	if owner := r.architectNotices(r.key, "pull-request-missing"); len(owner) != 0 {
		t.Fatalf("after the restart the architect has %d pull-request-missing notices, want none: the recovery is the coder's", len(owner))
	}
}

// missingRecoveriesTo is each pull-request-missing recovery the listener took on the topic of the
// claim worker, oldest first: a kept prompt whose words begin missingRecoveryPrefix.
func missingRecoveriesTo(r *tasksRig, worker claim.Token) []listenerPublish {
	return slices.DeleteFunc(r.notices.acceptedOn(notify.RoleTopicPrefix+string(worker)), func(p listenerPublish) bool {
		return !strings.HasPrefix(p.Message, missingRecoveryPrefix)
	})
}

// missingRecoveryTold waits for the hold of the rig's issue to send worker its pull-request-missing
// recovery or to tell the architect, and fails the test unless worker was sent one recovery and
// the architect no pull-request-missing notice. It answers the recovery's words.
func missingRecoveryTold(r *tasksRig, worker claim.Token) string {
	r.t.Helper()
	testwait.Eventually(r.t, "the hold to tell its worker or its architect", func() bool {
		return len(missingRecoveriesTo(r, worker))+len(r.architectNotices(r.key, "pull-request-missing")) != 0
	})
	sent := missingRecoveriesTo(r, worker)
	if owner := r.architectNotices(r.key, "pull-request-missing"); len(sent) != 1 || len(owner) != 0 {
		r.t.Fatalf("the recovery was sent to worker %s %d times and its architect %d times, want 1 and 0", worker, len(sent), len(owner))
	}
	return sent[0].Message
}

// headRecoveryGitHub is what the tasks rig's GitHub (serveGitHub) saw of the reads of the task's
// pull request, and whether it refuses them.
type headRecoveryGitHub struct {
	// lists counts the lists of a branch's open pull requests (GET /pulls?head=), the route's read.
	lists atomic.Int32
	// reads counts the reads of one pull request (GET /pulls/{number}) GitHub answered.
	reads atomic.Int32
	// down has GitHub answer 503 to each read of one pull request.
	down atomic.Bool
}

// newHeadRecoveryRig is newTasksRig, its proof's models models, over a GitHub that counts the
// route's lists and the reads of one pull request, and refuses those reads while down is set.
func newHeadRecoveryRig(t *testing.T, models ...string) (*tasksRig, *headRecoveryGitHub) {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	if len(models) != 0 {
		proof.cfg.Models = models
	}
	r := newTasksPodRig(t, &proof, false)
	github := &headRecoveryGitHub{}
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		rest, ours := strings.CutPrefix(req.URL.Path, "/repos/"+liveRepo+"/pulls")
		number, one := strings.CutPrefix(rest, "/")
		switch {
		case !ours || req.Method != http.MethodGet:
		case rest == "" && req.URL.Query().Has("head"):
			github.lists.Add(1)
		case one && number != "" && !strings.Contains(number, "/"):
			if github.down.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			github.reads.Add(1)
		}
		r.serveGitHub(w, req)
	}})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	return r, github
}

// openThroughTheFirstImplementer works step 1 of task a, the built-in implementer's, which opens
// the task's pull request at its commit and completes there. It answers that commit and the pull
// request's number once the daemon has applied the pull request's opened and GitHub has answered a
// read of the pull request, the one the completion queued among them, so no read of that
// completion follows a later push.
func openThroughTheFirstImplementer(r *tasksRig, github *headRecoveryGitHub) (string, int) {
	r.t.Helper()
	implementer, step := expectOrderedStep(r, "a", 1, phase.Implementing)
	r.implement(implementer, step)
	number := r.openPullOf(step.branch)
	if number == 0 {
		r.t.Fatalf("the first implementer opened no pull request on %s", step.branch)
	}
	r.waitProcessed(fmt.Sprintf("%s-pr-%d-opened", r.cfg.Project, number))
	testwait.Eventually(r.t, "a read of #"+fmt.Sprint(number)+" after the first implementer's completion", func() bool {
		return github.reads.Load() > 0
	})
	return r.lasts["a"], number
}

// completeAheadOfTheRecord commits on step's branch on GitHub, as a push whose synchronize has not
// arrived, and has worker complete step at that commit. Before the completion the record must hold
// pull request number open at recorded, and the route must list the branch's open pull requests,
// so it read GitHub at the reported commit. It answers that commit.
func completeAheadOfTheRecord(r *tasksRig, github *headRecoveryGitHub, worker *stepClaimant, step taskStep, recorded string, number int) string {
	r.t.Helper()
	reported := r.repo.Commit(r.t, step.branch, map[string]string{step.task + "-again.txt": "the next implementation\n"}, "Implement task "+step.task+" again")
	r.lasts[step.task] = reported
	if pr := recordedPullRequestOn(r, step.branch); pr == nil || pr.State != record.PullRequestOpen || pr.Number != number || pr.HeadSHA != recorded {
		r.t.Fatalf("before the completion at %s the record holds %+v on %s, want #%d open at %s, behind GitHub", reported, pr, step.branch, number, recorded)
	}
	listed := github.lists.Load()
	finishOrderedImplementation(r, worker, reported)
	if github.lists.Load() == listed {
		r.t.Fatalf("the completion at %s listed no open pull request on %s: the route did not read GitHub", reported, step.branch)
	}
	return reported
}

// assertFollowedWithNoPush fails the test unless task a's review starts on branch with the record
// holding pull request number at reported, the daemon's reads followed GitHub's head of it once
// (followHead's head-read synchronize, since the rig sends no webhook of the move), and GitHub's
// branch still stands at reported, so nothing pushed during the recovery.
func assertFollowedWithNoPush(r *tasksRig, branch, reported string, number int) {
	r.t.Helper()
	_, review := expectOrderedStep(r, "a", 3, phase.Reviewing)
	if review.branch != branch {
		r.t.Fatalf("task a's review was started on %q, want %q", review.branch, branch)
	}
	if pr := recordedPullRequestOn(r, branch); pr == nil || pr.Number != number || pr.HeadSHA != reported {
		r.t.Fatalf("after the review started the record holds %+v on %s, want #%d at %s", pr, branch, number, reported)
	}
	var follows int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'github' and event_id like $1`,
		fmt.Sprintf("head-read:%%:%s#%d:%%", liveRepo, number)).Scan(&follows); err != nil {
		r.t.Fatalf("read the heads the daemon's reads followed: %v", err)
	}
	if follows != 1 {
		r.t.Fatalf("the daemon's reads followed the head of #%d %d times, want once", number, follows)
	}
	if head := r.repo.Head(r.t, branch); head != reported {
		r.t.Fatalf("GitHub holds %s at %s after the recovery, want %s: nothing was to push", branch, head, reported)
	}
}

// recordedPullRequestOn is the own pull request of the rig's issue on branch as the daemon's record
// holds it now, nil for none.
func recordedPullRequestOn(r *tasksRig, branch string) *record.PullRequest {
	r.t.Helper()
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = record.NewStore().PullRequestOnBranch(ctx, tx, r.key, branch)
		return err
	}); err != nil {
		r.t.Fatalf("read the record of %s's pull request on %s: %v", r.key, branch, err)
	}
	return pr
}
