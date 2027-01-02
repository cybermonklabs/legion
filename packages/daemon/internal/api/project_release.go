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

const ProjectReleaseRunsNoPod = "the tmux runtime runs no pod; a project release moves Kubernetes pods"

var ErrProjectReleaseRunsNoPod = errors.New(ProjectReleaseRunsNoPod)

const projectReleaseNoPod = "PROJECT_RELEASE_NO_POD"

const ProjectReleaseRunsNoWorkflow = "this daemon cannot release its project: it runs no workflow (legion.yaml names no dispatch_url), " +
	"so it has no boot step that starts the claims a release stops; nothing changed"

var ErrProjectReleaseRunsNoWorkflow = errors.New(ProjectReleaseRunsNoWorkflow)

const projectReleaseNoWorkflow = "PROJECT_RELEASE_NO_WORKFLOW"

const (
	projectPauseMismatch     = "PROJECT_PAUSE_MISMATCH"
	projectReleaseAlreadyRan = "PROJECT_RELEASE_ALREADY_RAN"
)

// ProjectReleaseAlreadyRanError refuses a release from Pause in a daemon process whose one release,
// Release, finished with no such pause open. What that release held may have started again since, so
// answered with it, the caller would read an emptied project that is not empty.
type ProjectReleaseAlreadyRanError struct {
	Release int64
	Pause   int64
}

func (e *ProjectReleaseAlreadyRanError) Error() string {
	return fmt.Sprintf("this daemon process already ran project release %d, which did not finish under pause %d", e.Release, e.Pause)
}

type ProjectRelease interface {
	Start(ctx context.Context, bound time.Duration, dryRun bool) (view ProjectReleaseResponse, started bool, err error)
	StartFromPause(ctx context.Context, pause int64, bound time.Duration, dryRun bool) (view ProjectReleaseResponse, started bool, err error)
	Read(ctx context.Context) (ProjectReleaseResponse, bool, error)
}

type ProjectReleaseRequest struct {
	Bound  string `json:"bound,omitempty"`
	DryRun bool   `json:"dryRun,omitempty"`
	Pause  *int64 `json:"pause,omitempty"`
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
	if req.Pause != nil && *req.Pause <= 0 {
		s.refuse(w, r, http.StatusBadRequest, fmt.Sprintf("pause %d is no pause's id, which is a positive number", *req.Pause))
		return
	}
	var (
		view    ProjectReleaseResponse
		started bool
		err     error
	)
	if req.Pause == nil {
		view, started, err = s.projectRelease.Start(r.Context(), bound, req.DryRun)
	} else {
		view, started, err = s.projectRelease.StartFromPause(r.Context(), *req.Pause, bound, req.DryRun)
	}
	var (
		mismatched *store.PauseMismatchError
		alreadyRan *ProjectReleaseAlreadyRanError
	)
	switch {
	case errors.Is(err, ErrProjectReleaseRunsNoPod):
		s.writeFailure(w, r, http.StatusConflict, projectReleaseNoPod, ProjectReleaseRunsNoPod)
		return
	case errors.Is(err, ErrProjectReleaseRunsNoWorkflow):
		s.writeFailure(w, r, http.StatusConflict, projectReleaseNoWorkflow, ProjectReleaseRunsNoWorkflow)
		return
	case errors.As(err, &mismatched):
		s.log.Info("api: refused a project release: it names a pause that is not the project's open operator pause",
			"dry_run", req.DryRun, "pause", mismatched.Asked, "open_pause", mismatched.Standing.ID)
		s.writeAnswer(w, r, AnswerRefusal, http.StatusConflict, pauseMismatchFailure(mismatched))
		return
	case errors.As(err, &alreadyRan):
		s.log.Info("api: refused a project release: this process already ran one that did not finish under the pause it names",
			"dry_run", req.DryRun, "pause", alreadyRan.Pause, "release", alreadyRan.Release)
		s.writeFailure(w, r, http.StatusConflict, projectReleaseAlreadyRan, alreadyRan.Error()+
			"; nothing was recorded, stopped or deleted. A daemon process runs one release: restart the daemon, then run the release again")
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

func pauseMismatchFailure(refused *store.PauseMismatchError) PauseFailure {
	failure := PauseFailure{}
	why := "the project is not paused"
	if refused.Standing.ID != 0 {
		view := pauseViewOf(refused.Standing)
		failure.Pause, why = &view, "the project's open pause is another ("+describePause(refused.Standing)+")"
		if refused.Standing.ID == refused.Asked {
			why = "the controller made it (" + describePause(refused.Standing) + "), and it lets the controller start"
		}
	}
	failure.Failure = Failure{Code: projectPauseMismatch, Error: fmt.Sprintf(
		"project release from pause %d refused: %s. The id must be the operator's pause that is open now; nothing was recorded, stopped or deleted",
		refused.Asked, why)}
	return failure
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
