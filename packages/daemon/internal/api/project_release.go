package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const ProjectReleaseRoute = "/legion/v1/operator/project/release"

const ProjectReleaseRunsNoPod = "this daemon's runtime runs no pod; a project release moves the pods of runtime.kubernetes, and a daemon under runtime tmux or actors refuses it"

var ErrProjectReleaseRunsNoPod = errors.New(ProjectReleaseRunsNoPod)

const projectReleaseNoPod = "PROJECT_RELEASE_NO_POD"

const ProjectReleaseRunsNoWorkflow = "this daemon cannot release its project: it runs no workflow (legion.yaml names no dispatch_url), " +
	"so it has no boot step that starts the claims a release stops; nothing changed"

var ErrProjectReleaseRunsNoWorkflow = errors.New(ProjectReleaseRunsNoWorkflow)

const projectReleaseNoWorkflow = "PROJECT_RELEASE_NO_WORKFLOW"

type ProjectRelease interface {
	Start(ctx context.Context, bound time.Duration, dryRun bool) (view ProjectReleaseResponse, started bool, err error)
	Read(ctx context.Context) (ProjectReleaseResponse, bool, error)
}

// ProjectReleaseMover starts a release that moves the project onto actors: before the release
// deletes an issue pod, it saves the pod's work by a push or a rescue (package sandboxmove).
type ProjectReleaseMover interface {
	StartMove(ctx context.Context, bound time.Duration) (view ProjectReleaseResponse, started bool, err error)
}

// ErrProjectReleaseCannotMove is a release with move that this daemon cannot run.
var ErrProjectReleaseCannotMove = errors.New("this daemon cannot save its issue pods' work for a move: a release with move needs the Agent Sandbox runtime and its cluster")

type ProjectReleaseRequest struct {
	Bound  string `json:"bound,omitempty"`
	DryRun bool   `json:"dryRun,omitempty"`
	// Move saves each issue pod's work before its delete, for the project's move onto actors. A
	// dry run reads no disk, and reports the release as it reports one without move.
	Move bool `json:"move,omitempty"`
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

const (
	ReleasedClaimStopped    ReleasedClaimEnd = "project_release"
	ReleasedClaimUnrecorded ReleasedClaimEnd = "unrecorded"
)

func ReleasedClaimEndOf(c supervise.Claim) ReleasedClaimEnd {
	if c.ProjectReleased() {
		return ReleasedClaimStopped
	}
	return ReleasedClaimEnd(c.State)
}

var ReleasedClaimEnds = releasedClaimEnds()

func releasedClaimEnds() []ReleasedClaimEnd {
	states := supervise.States()
	ends := make([]ReleasedClaimEnd, 0, len(states)+2)
	for _, state := range states {
		ends = append(ends, ReleasedClaimEnd(state))
	}
	return append(ends, ReleasedClaimStopped, ReleasedClaimUnrecorded)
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
	var view ProjectReleaseResponse
	var started bool
	var err error
	if mover, ok := s.projectRelease.(ProjectReleaseMover); req.Move && !req.DryRun {
		if !ok {
			s.refuse(w, r, http.StatusConflict, ErrProjectReleaseCannotMove.Error()+"; nothing changed")
			return
		}
		view, started, err = mover.StartMove(r.Context(), bound)
	} else {
		view, started, err = s.projectRelease.Start(r.Context(), bound, req.DryRun)
	}
	var paused *store.ProjectPausedError
	switch {
	case errors.Is(err, ErrProjectReleaseRunsNoPod):
		s.writeFailure(w, r, http.StatusConflict, projectReleaseNoPod, ProjectReleaseRunsNoPod)
		return
	case errors.Is(err, ErrProjectReleaseRunsNoWorkflow):
		s.writeFailure(w, r, http.StatusConflict, projectReleaseNoWorkflow, ProjectReleaseRunsNoWorkflow)
		return
	case errors.Is(err, ErrProjectReleaseCannotMove):
		s.refuse(w, r, http.StatusConflict, err.Error()+"; nothing changed")
		return
	case errors.As(err, &paused):
		s.log.Info("api: refused a project release: the project is paused", "dry_run", req.DryRun,
			"pause", paused.Pause.ID)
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
	view := pauseViewOf(refused.Pause)
	return PauseFailure{
		Failure: Failure{Code: projectPaused, Error: "project release refused: the project is paused (" + describePause(refused.Pause) +
			"). A release does not run while the project is paused; nothing was recorded, stopped or deleted. Resume the project first (legion project resume), then run the release again"},
		Pause: &view,
	}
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
