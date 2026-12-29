package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (s *server) declareIssueCheckWait(w http.ResponseWriter, r *http.Request, held supervise.Claim, request WaitRequest, wakeAt time.Time, explicit bool) {
	if held.Role != claim.RoleArchitect || held.Generation == 0 {
		s.refuseWait(w, r, held.Token, http.StatusConflict, "WAIT_NOT_OPEN_PHASE", "the issue's current architect owns its check wait")
		return
	}
	reason, check, head := strings.TrimSpace(request.WaitingOn), strings.TrimSpace(request.Check), strings.TrimSpace(request.Head)
	if reason == "" || explicit && (check == "" || head == "") {
		s.refuseWait(w, r, held.Token, http.StatusBadRequest, "WAIT_TEXT_REQUIRED", "name the reason and include both check and head when selecting an issue check")
		return
	}
	if wakeAt.Sub(s.now()) > wait.MaxWaitAhead {
		s.refuseWait(w, r, held.Token, http.StatusBadRequest, "WAIT_TOO_FAR", "wakeAt must be at most 24 hours after the declaration")
		return
	}
	client, ok := s.dispatch.(dispatch.IssueCheckWaitClient)
	if !ok {
		s.writeFailure(w, r, http.StatusServiceUnavailable, "WAIT_WRITE_FAILED", "Dispatch has no issue check wait authority")
		return
	}
	ctx := r.Context()
	if explicit {
		launches, err := store.TaskWaitLaunches(ctx, s.pool, held.Token, held.Generation, held.Session)
		if err != nil {
			s.issueCheckWaitFailed(w, r, held, err)
			return
		}
		if len(launches) > 0 {
			snapshot, err := client.WorkflowSnapshot(ctx, held.Issue)
			if err != nil {
				s.issueCheckWaitFailed(w, r, held, err)
				return
			}
			for _, launch := range launches {
				if taskWaitLaunchCurrent(snapshot, launch) {
					s.refuseWait(w, r, held.Token, http.StatusConflict, "WAIT_NOT_OPEN_PHASE", "the architect's active task declares its own wait")
					return
				}
			}
		}
	}
	saved, err := client.DeclareIssueCheckWait(ctx, held.Issue, uuid.NewString(), report.IssueCheckWaitDeclaration{
		IssueCheckWaitHolder: report.IssueCheckWaitHolder{Claim: string(held.Token), Session: held.Session, Generation: held.Generation},
		WaitingOn:            reason, WakeAt: wakeAt.UTC().Truncate(time.Microsecond), Check: check, Merge: head,
	})
	if err != nil {
		s.issueCheckWaitFailed(w, r, held, err)
		return
	}
	s.writeAnswer(w, r, AnswerWait, http.StatusOK, WaitResponse{Wait: issueCheckWaitView(held, saved)})
}

func (s *server) issueCheckWaitFailed(w http.ResponseWriter, r *http.Request, held supervise.Claim, err error) {
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Status >= 400 && refusal.Status < 500 {
		s.refuseWait(w, r, held.Token, refusal.Status, "WAIT_NOT_OPEN_PHASE", refusal.Message)
		return
	}
	s.logRequestFailure(r, err, "api: the issue check wait request failed", "claim", held.Token)
	s.writeFailure(w, r, http.StatusServiceUnavailable, "WAIT_WRITE_FAILED", "Dispatch could not record the issue check wait")
}

func issueCheckWaitView(held supervise.Claim, saved report.IssueCheckWait) *WaitView {
	return &WaitView{ID: saved.ID, Issue: saved.Issue, Generation: held.Generation, Claim: held.Token, Kind: "issue",
		WaitingOn: saved.WaitingOn, WakeAt: saved.WakeAt, DeclaredAt: saved.DeclaredAt}
}

func (s *server) issueCheckWaitsOf(ctx context.Context, held supervise.Claim) ([]report.IssueCheckWait, error) {
	client, ok := s.dispatch.(dispatch.IssueCheckWaitClient)
	if held.Role != claim.RoleArchitect || !ok {
		return nil, nil
	}
	snapshot, err := client.WorkflowSnapshot(ctx, held.Issue)
	if dispatch.Missing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if snapshot.Issue != held.Issue || snapshot.Project != s.dispatchProject {
		return nil, fmt.Errorf("Dispatch returned workflow %s of %s for the architect of %s", snapshot.Issue, snapshot.Project, held.Issue)
	}
	return snapshot.IssueCheckWaits(), nil
}

func issueCheckWaitHolder(held supervise.Claim, wait report.IssueCheckWait) bool {
	return wait.Issue == held.Issue && wait.CurrentClaim == string(held.Token) && wait.CurrentSession == held.Session
}

func (s *server) owedIssueCheckWait(ctx context.Context, held supervise.Claim) (*WaitView, error) {
	waits, err := s.issueCheckWaitsOf(ctx, held)
	if err != nil {
		return nil, err
	}
	var newest report.IssueCheckWait
	for _, wait := range waits {
		if wait.Current && issueCheckWaitHolder(held, wait) && wait.EndedAt == nil && wait.DeclarationEvent > newest.DeclarationEvent {
			newest = wait
		}
	}
	if newest.ID == "" {
		return nil, nil
	}
	return issueCheckWaitView(held, newest), nil
}

// Wait news observes the receipt recorded by Dispatch. Input to the pane does not settle an issue check.
func (s *server) readIssueCheckWaitNews(w http.ResponseWriter, r *http.Request, held supervise.Claim, id string) bool {
	waits, err := s.issueCheckWaitsOf(r.Context(), held)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the issue check wait receipt", "claim", held.Token)
		s.writeFailure(w, r, http.StatusServiceUnavailable, "WAIT_READ_FAILED", "Dispatch could not read the issue check wait receipt")
		return true
	}
	for _, wait := range waits {
		if wait.ID == id && issueCheckWaitHolder(held, wait) {
			ended := wait.EndedAt != nil
			s.writeAnswer(w, r, AnswerWaitNews, http.StatusOK, WaitNewsResponse{Ended: ended, Pending: wait.Current && !ended})
			return true
		}
	}
	return false
}
