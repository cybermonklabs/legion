package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

type takenWaits interface {
	KeepTakenWait(ctx context.Context, id string, ownJob bool) error
}

// savedWaits declares the waits that agents saved in Dispatch, which takes a wait for a task's launch
// only from the daemon. So declare takes only the wait of a launch that the daemon recorded for the role
// that asks.
type savedWaits struct {
	launches attemptLaunches
	dispatch dispatch.TaskWaitClient
	taken    takenWaits
	log      *slog.Logger
}

func (s savedWaits) declare(ctx context.Context, role claim.Token, saved launcherwire.SavedWait) (status int, body string, err error) {
	log := s.log.With("claim", role, "issue", saved.Issue, "attempt", saved.Attempt, "launch", saved.Launch, "wait", saved.Key)
	var said launcherwire.WaitBody
	if err := json.Unmarshal([]byte(saved.Body), &said); err != nil {
		log.Warn("a saved wait cannot be read, and nothing went to Dispatch", "error", err)
		return refusedReport(http.StatusBadRequest, "SAVED_WAIT_NOT_READABLE", fmt.Sprintf("the daemon cannot read this saved wait: %v", err))
	}
	launch, found, err := s.launches.AttemptLaunch(ctx, saved.Issue, saved.Attempt, saved.Launch)
	switch {
	case err != nil:
		return 0, "", fmt.Errorf("read the launch of a saved wait: %w", err)
	case !found || launch.Claim != role:
		log.Error("a role asked to declare a wait for a launch that is not its own, and nothing went to Dispatch", "launch_claim", launch.Claim)
		return refusedReport(http.StatusForbidden, "SAVED_WAIT_NOT_THIS_ROLE", "the daemon has no record that this role had the launch of this wait")
	case launch.Session == "":
		return 0, "", errors.New("the launch of the saved wait has no session in the daemon's record yet")
	}
	wait, err := s.dispatch.DeclareTaskWait(ctx, launch.Issue, saved.Key, report.TaskWaitDeclaration{
		TaskWaitProof: launch.TaskWaitProof(), WaitingOn: said.WaitingOn, WakeAt: said.WakeAt})
	if refusal, final := refusedWait(err); final {
		log.Warn("Dispatch refused a wait that an agent declared", "status", refusal.Status, "code", refusal.Code, "reason", refusal.Message)
		return refusedReport(refusal.Status, refusal.Code, refusal.Message)
	}
	if err != nil {
		return 0, "", fmt.Errorf("declare a saved wait in Dispatch: %w", err)
	}
	if err := s.taken.KeepTakenWait(ctx, saved.Key, said.OwnJob); err != nil {
		return 0, "", err
	}
	log.Info("an agent declared a wait", "waiting_on", said.WaitingOn, "wake_at", said.WakeAt, "own_job", said.OwnJob)
	answer, err := json.Marshal(wait)
	return http.StatusOK, string(answer), err
}

func refusedWait(err error) (refusal *dispatch.Error, final bool) {
	if !errors.As(err, &refusal) || refusal.Status/100 != 4 {
		return nil, false
	}
	return refusal, strings.HasPrefix(refusal.Code, "RUN_REPORT_") || refusal.Code == "ISSUE_NOT_FOUND" || refusal.Code == "INVALID_ASK"
}

func standsFor(wait report.TaskWait, row store.SavedTaskLaunch) bool {
	return wait.Current && wait.EndedAt == nil && wait.Attempt == row.Attempt && wait.Launch == row.Launch && wait.Session == row.Session
}

type waitPoint struct {
	generation  uint64
	turn, ended string
	launches    int
}

type waitLook struct {
	at   waitPoint
	next time.Time
	done bool
}

// lookAtWaits looks once at the waits that an agent declared, after each change between a turn and rest.
// It ends the waits that are over, and it puts on the claim whether the resting agent waits for a job of
// its own. seen is a time before the agent's state was read, so the claim says nothing of a turn that
// began after it.
func (n *taskwayNotices) lookAtWaits(ctx context.Context, token claim.Token, open []store.SavedTaskLaunch, rest agentRest, seen time.Time) error {
	if !rest.known {
		return nil
	}
	at := waitPoint{generation: rest.state.Generation, turn: rest.state.Turn, ended: rest.end.Turn, launches: len(open)}
	n.mu.Lock()
	look := n.waits[token]
	if look.at != at {
		look = waitLook{at: at, next: seen.Add(taskNoticePace)}
		n.waits[token] = look
	}
	n.mu.Unlock()
	if look.done || seen.Before(look.next) {
		return nil
	}
	ownJob, err := n.endPassedWaits(ctx, token, open, rest)
	if err == nil && rest.state.Turn == "" {
		err = n.restsWith(ctx, token, rest, ownJob, seen)
	}
	look.done, look.next = err == nil, seen.Add(taskNoticeFirstRepeat)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.waits[token] = look
	return err
}

func (n *taskwayNotices) restsWith(ctx context.Context, token claim.Token, rest agentRest, ownJob bool, seen time.Time) error {
	work := claim.BackgroundWork{Running: ownJob}
	if ownJob {
		work.Kinds = []string{"async-job"}
	}
	known, err := n.idle.ends.PutClaimActivity(ctx, token, rest.state.Generation, claim.SessionActivity{At: seen, BackgroundWork: work})
	if err == nil && !known {
		err = fmt.Errorf("the claim %s has no run %d", token, rest.state.Generation)
	}
	return err
}

func (n *taskwayNotices) endPassedWaits(ctx context.Context, token claim.Token, open []store.SavedTaskLaunch, rest agentRest) (ownJob bool, err error) {
	taken, err := n.idle.ends.TakenWaits(ctx, rest.state.Session)
	if err != nil || len(taken) == 0 {
		return false, err
	}
	for _, row := range open {
		snapshot, err := n.idle.snapshot(ctx, row.Issue)
		if dispatch.Missing(err) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read the waits of %s: %w", token, err)
		}
		for _, wait := range snapshot.TaskWaits() {
			mine, saved := taken[wait.ID]
			if !saved || !standsFor(wait, row) {
				continue
			}
			cause := "a turn began after it"
			switch {
			case mine.OwnJob && mine.Generation != rest.state.Generation:
				cause = "the process that ran its job is gone"
				if err := n.tellOfGoneJob(ctx, row, wait); err != nil {
					return false, err
				}
			case rest.state.Turn == "" && mine.Turn == rest.end.Turn:
				ownJob = ownJob || mine.OwnJob
				continue
			}
			if _, err := n.idle.endWait(ctx, row.Issue, wait.ID, row.TaskWaitProof()); err != nil {
				return false, fmt.Errorf("end the wait %s of %s: %w", wait.ID, token, err)
			}
			if n.log != nil {
				n.log.Info("the wait of an agent ended", "claim", token, "issue", row.Issue, "attempt", row.Attempt, "wait", wait.ID, "cause", cause)
			}
		}
	}
	return ownJob, nil
}

func (n *taskwayNotices) tellOfGoneJob(ctx context.Context, row store.SavedTaskLaunch, wait report.TaskWait) error {
	hold, err := n.hold(ctx, row.Issue)
	if err != nil {
		return err
	}
	if hold != taskWorkFree {
		return fmt.Errorf("the work of %s is held, so its agent does not hear yet that its job is gone", row.Issue)
	}
	return n.say(ctx, row, "own-job-gone", "legion-own-job/"+wait.ID,
		fmt.Sprintf("The job of your own that you waited for is gone: the process that ran it ended when Legion started you again. No result of it comes.\n"+
			"You waited on this: %s\n"+
			"Look at what the job left, and start it again if you still need it. Your declared wait has ended.", storetext.FarSideError(wait.WaitingOn)))
}
