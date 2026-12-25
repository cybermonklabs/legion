package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const ProjectReleaseRoute = "/legion/v1/operator/project/release"

const ProjectReleaseRunsNoPod = "the tmux runtime runs no pod; a project release moves Kubernetes pods"

var ErrProjectReleaseRunsNoPod = errors.New(ProjectReleaseRunsNoPod)

const projectReleaseNoPod = "PROJECT_RELEASE_NO_POD"

const ProjectReleaseRunsNoWorkflow = "this daemon cannot release its project: it runs no workflow (legion.yaml names no dispatch_url), " +
	"so it has no outbox to ask a pod's roles to push their work through and no boot step that starts the claims a release stops; nothing changed"

var ErrProjectReleaseRunsNoWorkflow = errors.New(ProjectReleaseRunsNoWorkflow)

const projectReleaseNoWorkflow = "PROJECT_RELEASE_NO_WORKFLOW"

type ProjectRelease interface {
	Start(ctx context.Context, bound time.Duration, dryRun bool) (view ProjectReleaseResponse, started bool, err error)
	Read(ctx context.Context) (ProjectReleaseResponse, bool, error)
	AskRound() string
	Answer(ctx context.Context, token claim.Token, session string, generation uint64, head string) error
}

type ProjectReleaseRequest struct {
	Bound  string `json:"bound,omitempty"`
	DryRun bool   `json:"dryRun,omitempty"`
}

type ProjectReleaseResponse struct {
	ID         int64                     `json:"id,omitempty"`
	DryRun     bool                      `json:"dryRun,omitempty"`
	StartedAt  time.Time                 `json:"startedAt"`
	BoundAt    time.Time                 `json:"boundAt"`
	Bound      string                    `json:"bound"`
	FinishedAt *time.Time                `json:"finishedAt,omitempty"`
	EndedAt    *time.Time                `json:"endedAt,omitempty"`
	EndedBy    store.ProjectReleaseEnder `json:"endedBy,omitempty"`
	Result     ProjectReleaseResult      `json:"result"`
}

type ProjectReleaseResult struct {
	Sandboxes []ReleasedSandbox `json:"sandboxes"`
	Claims    []ReleasedClaim   `json:"claims"`
	Failure   string            `json:"failure,omitempty"`
}

type ReleaseOutcome string

const (
	ReleaseWaiting            ReleaseOutcome = "waiting"
	ReleaseDeletedClean       ReleaseOutcome = "deleted_clean"
	ReleaseDeletedUnread      ReleaseOutcome = "deleted_unread"
	ReleaseDeletedLost        ReleaseOutcome = "deleted_lost"
	ReleaseDeletedReadRefused ReleaseOutcome = "deleted_read_refused"
	ReleaseDeleted            ReleaseOutcome = "deleted"
	ReleaseLeft               ReleaseOutcome = "left"
)

var ReleaseOutcomes = []ReleaseOutcome{ReleaseWaiting, ReleaseDeletedClean, ReleaseDeletedUnread, ReleaseDeletedLost,
	ReleaseDeletedReadRefused, ReleaseDeleted, ReleaseLeft}

var releaseDeletedOutcomes = []ReleaseOutcome{ReleaseDeletedClean, ReleaseDeletedUnread, ReleaseDeletedLost, ReleaseDeletedReadRefused, ReleaseDeleted}

type ReleasedSandbox struct {
	Name               string                     `json:"name"`
	Kind               runtime.ProjectSandboxKind `json:"kind"`
	Issue              string                     `json:"issue,omitempty"`
	Outcome            ReleaseOutcome             `json:"outcome"`
	Reason             string                     `json:"reason,omitempty"`
	Commits            *int                       `json:"commits,omitempty"`
	WorkingCopyChanged *bool                      `json:"workingCopyChanged,omitempty"`
	Refusal            string                     `json:"refusal,omitempty"`
	OtherImage         bool                       `json:"otherImage,omitempty"`
	Asked              []ReleasedAsk              `json:"asked,omitempty"`
}

func (s ReleasedSandbox) Deleted() bool { return slices.Contains(releaseDeletedOutcomes, s.Outcome) }

type ReleasedAsk struct {
	Token      claim.Token `json:"token"`
	Role       claim.Role  `json:"role"`
	AnsweredAt *time.Time  `json:"answeredAt,omitempty"`
	Bound      bool        `json:"bound,omitempty"`
}

type ReleasedClaimEnd string

const ReleasedClaimUnrecorded ReleasedClaimEnd = "unrecorded"

func ReleasedClaimEndOf(c supervise.Claim) ReleasedClaimEnd {
	if c.State == supervise.StateSuspended {
		return ReleasedClaimEnd(c.SuspendedBy)
	}
	return ReleasedClaimEnd(c.State)
}

var ReleasedClaimEnds = releasedClaimEnds()

func releasedClaimEnds() []ReleasedClaimEnd {
	states, sources := supervise.States(), supervise.SuspendSources()
	ends := make([]ReleasedClaimEnd, 0, len(states)+len(sources))
	for _, state := range states {
		if state != supervise.StateSuspended {
			ends = append(ends, ReleasedClaimEnd(state))
		}
	}
	for _, source := range sources {
		ends = append(ends, ReleasedClaimEnd(source))
	}
	return append(ends, ReleasedClaimUnrecorded)
}

type ReleasedClaim struct {
	Token      claim.Token      `json:"token"`
	Issue      string           `json:"issue,omitempty"`
	Role       claim.Role       `json:"role"`
	Session    string           `json:"session,omitempty"`
	Ended      ReleasedClaimEnd `json:"ended,omitempty"`
	BootStarts bool             `json:"bootStarts"`
	Detail     string           `json:"detail,omitempty"`
}

func ProjectReleaseResponseOf(release store.ProjectRelease) (ProjectReleaseResponse, error) {
	view := ProjectReleaseResponse{
		ID: release.ID, StartedAt: release.StartedAt.UTC(), BoundAt: release.BoundAt.UTC(),
		Bound: release.BoundAt.Sub(release.StartedAt).String(), EndedBy: release.EndedBy,
	}
	if !release.FinishedAt.IsZero() {
		at := release.FinishedAt.UTC()
		view.FinishedAt = &at
	}
	if !release.EndedAt.IsZero() {
		at := release.EndedAt.UTC()
		view.EndedAt = &at
	}
	if len(release.Result) > 0 {
		if err := json.Unmarshal(release.Result, &view.Result); err != nil {
			return ProjectReleaseResponse{}, fmt.Errorf("read the result of project release %d: %w", release.ID, err)
		}
	}
	view.Result = view.Result.Listed()
	return view, nil
}

func (r ProjectReleaseResult) Listed() ProjectReleaseResult {
	if r.Sandboxes == nil {
		r.Sandboxes = []ReleasedSandbox{}
	}
	if r.Claims == nil {
		r.Claims = []ReleasedClaim{}
	}
	return r
}

func (s *server) startProjectRelease(w http.ResponseWriter, r *http.Request) {
	if s.projectRelease == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the project release is not served by this daemon")
		return
	}
	var req ProjectReleaseRequest
	if !s.readOptionalBody(w, r, &req) {
		return
	}
	var bound time.Duration
	if req.Bound != "" {
		parsed, err := time.ParseDuration(req.Bound)
		if err != nil || parsed <= 0 {
			s.refuse(w, r, http.StatusBadRequest, fmt.Sprintf("bound %q is no positive Go duration, such as 30m", req.Bound))
			return
		}
		bound = parsed
	}
	view, started, err := s.projectRelease.Start(r.Context(), bound, req.DryRun)
	var paused *store.ProjectPausedError
	switch {
	case errors.Is(err, ErrProjectReleaseRunsNoPod):
		s.writeFailure(w, r, http.StatusConflict, projectReleaseNoPod, ProjectReleaseRunsNoPod)
		return
	case errors.Is(err, ErrProjectReleaseRunsNoWorkflow):
		s.writeFailure(w, r, http.StatusConflict, projectReleaseNoWorkflow, ProjectReleaseRunsNoWorkflow)
		return
	case errors.As(err, &paused):
		held := make([]string, len(paused.Held))
		for i, pod := range paused.Held {
			held[i] = pod.Issue
		}
		s.log.Info("api: refused a project release: a pause holds the project", "dry_run", req.DryRun,
			"paused", paused.Paused, "pause", paused.Pause.ID, "held", held)
		s.writeAnswer(w, r, AnswerRefusal, http.StatusConflict, releasePausedFailure(paused))
		return
	case err != nil:
		s.logRequestFailure(r, err, "api: the project release could not start")
		s.refuse(w, r, http.StatusInternalServerError, "start the project release: "+err.Error())
		return
	}
	status := http.StatusOK
	if started {
		status = http.StatusAccepted
	}
	s.writeUnparsedAnswer(w, r, status, view)
}

func releasePausedFailure(refused *store.ProjectPausedError) PauseFailure {
	body := PauseFailure{Failure: Failure{Code: projectPaused}}
	var why []string
	if refused.Paused {
		view := pauseViewOf(refused.Pause)
		body.Pause = &view
		why = append(why, "the project is paused ("+describePause(refused.Pause)+")")
	}
	if len(refused.Held) > 0 {
		body.HeldPods = make([]PauseHeldPodView, len(refused.Held))
		pods := make([]string, len(refused.Held))
		for i, held := range refused.Held {
			claims := held.Claims
			if claims == nil {
				claims = []claim.Token{}
			}
			body.HeldPods[i] = PauseHeldPodView{Issue: held.Issue, Pause: held.Pause, HeldAt: held.HeldAt.UTC(), Claims: claims}
			pods[i] = held.Issue + " (" + heldPodClaimsWords(claims) + ")"
		}
		why = append(why, fmt.Sprintf("a pause still holds %d pod(s), each with its claims stored suspended by `released`: %s", len(pods), strings.Join(pods, "; ")))
	}
	end := "End each pod's hold by resuming one role of the pod (legion claims resume --claim <token>), whose ready ends the hold, then run the release again"
	if refused.Paused {
		end = "Resume the project first (legion project resume); then end the hold of each pod the pause stopped by resuming one role of the pod (legion claims resume --claim <token>), whose ready ends the hold, and run the release again"
	}
	body.Error = "project release refused: " + strings.Join(why, ", and ") +
		". A release reads a pod in which no role runs only through its launcher, which does not count every commit its roles did not push, and deletes it with no role asked to push, so it does not run while a pause holds the project; nothing was recorded, stopped or deleted. " + end +
		". A hold also ends with no role resumed once nothing needs its pod after the resume, when the daemon's release of a pod no claim owns deletes the pod or an update round replaces it"
	return body
}

func heldPodClaimsWords(claims []claim.Token) string {
	if len(claims) == 0 {
		return "no claim of it is stored suspended by `released`; legion claims list names its claims"
	}
	tokens := make([]string, len(claims))
	for i, token := range claims {
		tokens[i] = string(token)
	}
	return "resume one of " + strings.Join(tokens, ", ")
}

func (s *server) readProjectRelease(w http.ResponseWriter, r *http.Request) {
	if s.projectRelease == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the project release is not served by this daemon")
		return
	}
	view, found, err := s.projectRelease.Read(r.Context())
	if err != nil {
		s.logRequestFailure(r, err, "api: the project release could not be read")
		s.refuse(w, r, http.StatusInternalServerError, "read the project release: "+err.Error())
		return
	}
	if !found {
		s.refuse(w, r, http.StatusNotFound, "no project release of this project was recorded")
		return
	}
	s.writeUnparsedAnswer(w, r, http.StatusOK, view)
}
