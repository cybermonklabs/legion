package pause

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const (
	CodeReasonRequired        = "PAUSE_REASON_REQUIRED"
	CodeUnavailable           = "PAUSE_UNAVAILABLE"
	CodeAlreadyPaused         = "PROJECT_ALREADY_PAUSED"
	CodeNotPaused             = "PROJECT_NOT_PAUSED"
	CodeReleasing             = "PROJECT_RELEASING"
	CodeSandboxesNotSuspended = "SANDBOXES_NOT_SUSPENDED"
	CodeSandboxesNotRestored  = "SANDBOXES_NOT_RESTORED"
)

var ErrReasonRequired = errors.New("a pause needs a reason")

// ErrNoSandboxes is the failure of a suspension on a daemon whose runtime runs no Sandboxes.
var ErrNoSandboxes = errors.New("this daemon's runtime runs no Kubernetes Sandboxes, so it suspended none")

// Sandboxes suspends the Sandboxes of the project for a pause, and restores the ones it suspended.
type Sandboxes interface {
	SuspendProject(ctx context.Context, pause int64) ([]string, error)
	RestoreProject(ctx context.Context, pause int64) ([]string, error)
}

// SandboxesError is the failure of a pause's suspension of the project's Sandboxes, or of its
// resume's restore of them. Either way the pause stands.
type SandboxesError struct {
	Pause   store.Pause
	Restore bool
	Err     error
}

func (e *SandboxesError) Error() string {
	if e.Restore {
		return fmt.Sprintf("pause %d stands, and no Sandbox it suspended runs: not every one could be set running again: %v", e.Pause.ID, e.Err)
	}
	return fmt.Sprintf("pause %d stands, but not every running Sandbox of the project was suspended: %v", e.Pause.ID, e.Err)
}

func (e *SandboxesError) Unwrap() error { return e.Err }

const HeldRowReleasedMessage = "pause: a held row released"

type Effects interface {
	Paused(ctx context.Context, pause store.Pause, asked []store.PauseStopClaim)
	Resumed(ctx context.Context, ended store.Pause, owed []store.PauseLaunch)
}

type Options struct {
	Store   *store.Store
	Records *record.Postgres
	Project string
	Effects Effects
	Log     *slog.Logger
	Now     func() time.Time
}

type Service struct {
	store   *store.Store
	records *record.Postgres
	project string
	effects Effects
	log     *slog.Logger
	now     func() time.Time

	mu         sync.Mutex
	paused     atomic.Int64
	controller atomic.Int64
	holdsPods  atomic.Bool
	sandboxes  Sandboxes
	// suspendOwed is the id of the open pause whose suspension of the project's Sandboxes failed
	// last; each Refresh tries it again.
	suspendOwed int64
	owed        owedEffects
}

type owedEffects struct {
	mu      sync.Mutex
	pauses  []owedPause
	resumes []owedResume
}

type owedPause struct {
	pause store.Pause
	asked []store.PauseStopClaim
}

type owedResume struct {
	ended store.Pause
	owed  []store.PauseLaunch
}

func (o *owedEffects) pauseCommitted(pause store.Pause, asked []store.PauseStopClaim) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pauses = append(o.pauses, owedPause{pause: pause, asked: asked})
}

func (o *owedEffects) resumeCommitted(ended store.Pause, owed []store.PauseLaunch) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.resumes = append(o.resumes, owedResume{ended: ended, owed: owed})
}

func (o *owedEffects) takePause(id int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pauses = slices.DeleteFunc(o.pauses, func(p owedPause) bool { return p.pause.ID == id })
}

func (o *owedEffects) takeResume(id int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.resumes = slices.DeleteFunc(o.resumes, func(r owedResume) bool { return r.ended.ID == id })
}

func (o *owedEffects) due(open store.Pause, found bool) ([]owedPause, []owedResume) {
	var pauses []owedPause
	for _, p := range o.pauses {
		if found && p.pause.ID == open.ID {
			pauses = append(pauses, p)
		}
	}
	o.pauses = nil
	if found {
		return pauses, nil
	}
	resumes := o.resumes
	o.resumes = nil
	return pauses, resumes
}

func New(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Records == nil {
		return nil, errors.New("pause service: needs the store and the outbox reader")
	}
	if _, err := claim.ProjectToken(opts.Project); err != nil {
		return nil, fmt.Errorf("pause service: %w", err)
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Service{store: opts.Store, records: opts.Records, project: opts.Project,
		effects: opts.Effects, log: opts.Log, now: opts.Now}, nil
}

func (s *Service) Paused() (int64, bool) {
	id := s.paused.Load()
	return id, id != 0
}

func (s *Service) ControllerPaused() (int64, bool) {
	id := s.paused.Load()
	return id, id != 0 && s.controller.Load() == id
}

// HoldsSandboxes is whether the open pause suspended the project's running Sandboxes, so the
// daemon starts no pod of the project until its resume.
func (s *Service) HoldsSandboxes() bool {
	return s.holdsPods.Load()
}

// SetSandboxes gives the service the runtime's Sandboxes, which a pause with suspendRunning
// suspends and its resume restores.
func (s *Service) SetSandboxes(sandboxes Sandboxes) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sandboxes = sandboxes
}

func (s *Service) hold(pause store.Pause) {
	if pause.HoldsController() {
		s.controller.Store(pause.ID)
	} else {
		s.controller.Store(0)
	}
	s.holdsPods.Store(pause.SuspendRunning)
	s.paused.Store(pause.ID)
}

func (s *Service) Pause(ctx context.Context, by store.PauseActor, reason string) (store.Pause, error) {
	if strings.TrimSpace(reason) == "" {
		return store.Pause{}, ErrReasonRequired
	}
	ctx = context.WithoutCancel(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pause(ctx, store.PauseRequest{Project: s.project, By: by, Reason: reason, At: s.now()})
}

// PauseSuspendingRunning pauses the project as Pause does, and also sets Suspended each Sandbox of
// the project that is not, one whose pod runs a turn included. The pause then holds the
// controller and every pod of the project until its resume, which sets back exactly the Sandboxes
// it suspended. When the suspension fails the pause stands, and the error is a *SandboxesError.
func (s *Service) PauseSuspendingRunning(ctx context.Context, by store.PauseActor, reason string) (store.Pause, error) {
	if strings.TrimSpace(reason) == "" {
		return store.Pause{}, ErrReasonRequired
	}
	ctx = context.WithoutCancel(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	pause, err := s.pause(ctx, store.PauseRequest{Project: s.project, By: by, Reason: reason, SuspendRunning: true, At: s.now()})
	if err != nil {
		return store.Pause{}, err
	}
	if err := s.suspend(ctx, pause); err != nil {
		return store.Pause{}, err
	}
	return pause, nil
}

// suspend sets Suspended, for pause, each Sandbox of the project that is not. When that fails the
// pause stands, the error is a *SandboxesError, and each Refresh tries the suspension again until
// it succeeds or the pause ends; a daemon with no Sandboxes is not tried again.
func (s *Service) suspend(ctx context.Context, pause store.Pause) error {
	var suspended []string
	var err error
	if s.sandboxes == nil {
		err = ErrNoSandboxes
	} else {
		suspended, err = s.sandboxes.SuspendProject(ctx, pause.ID)
	}
	s.log.Info("pause: suspended the project's running Sandboxes", "pause", pause.ID, "sandboxes", suspended)
	if err != nil {
		if !errors.Is(err, ErrNoSandboxes) {
			s.suspendOwed = pause.ID
		}
		s.log.Warn("pause: the pause stands, but not every running Sandbox of the project was suspended", "pause", pause.ID, "error", err)
		return &SandboxesError{Pause: pause, Err: err}
	}
	s.suspendOwed = 0
	return nil
}

// FinishSuspension sets Suspended each running Sandbox of the project when the open pause
// suspends them. A daemon that stopped after the pause was written and before each Sandbox was
// suspended, or after a resume set them Running and before it ended the pause, left some
// running; the boot calls it once the runtime is built. A failure is a *SandboxesError, and each
// Refresh tries again.
func (s *Service) FinishSuspension(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	open, found, err := s.store.OpenPause(ctx, s.project)
	if err != nil || !found || !open.SuspendRunning {
		return err
	}
	return s.suspend(ctx, open)
}

func (s *Service) pause(ctx context.Context, req store.PauseRequest) (store.Pause, error) {
	var (
		pause store.Pause
		asked []store.PauseStopClaim
	)
	err := store.TransactScoped(ctx, s.store.Pool(), "pause the project", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if pause, asked, err = s.store.Pause(ctx, req); err != nil {
			return err
		}
		made, stops := pause, asked
		pg.OnCommit(ctx, func() {
			s.logPaused(made, stops)
			s.owed.pauseCommitted(made, stops)
		})
		return nil
	})
	if standing := (*store.AlreadyPausedError)(nil); errors.As(err, &standing) {
		s.hold(standing.Standing)
	}
	if err != nil {
		return store.Pause{}, err
	}
	s.owed.takePause(pause.ID)
	s.hold(pause)
	if s.effects != nil {
		s.effects.Paused(ctx, pause, asked)
	}
	return pause, nil
}

func (s *Service) logPaused(pause store.Pause, asked []store.PauseStopClaim) {
	claims := make([]string, len(asked))
	for i, stop := range asked {
		claims[i] = string(stop.Claim)
	}
	s.log.Info("pause: the project is paused", "pause", pause.ID, "by", string(pause.By.Kind), "by_session", pause.By.Session,
		"reason", pause.Reason, "suspend_running", pause.SuspendRunning, "stops", len(asked), "claims", claims)
}

func (s *Service) Resume(ctx context.Context, by store.PauseActor) (store.Pause, []record.PauseHeldRow, error) {
	ctx = context.WithoutCancel(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	restored, err := s.restoreSandboxes(ctx)
	if err != nil {
		return store.Pause{}, nil, err
	}
	at := s.now()
	var held []record.PauseHeldRow
	var dropped []record.DroppedGoalNotice
	req := store.ResumeRequest{Project: s.project, By: by, At: at, MarkHeld: func(ctx context.Context, tx pgx.Tx, pause store.Pause) error {
		var err error
		if dropped, err = s.records.EndGoalChecksOfProject(ctx, tx, s.project); err != nil {
			return err
		}
		held, err = s.records.MarkPauseHeldRows(ctx, tx, s.project, pause.ID, s.now())
		return err
	}, OwedStart: OwedStartRow}
	var resumed store.Resumed
	err = store.TransactScoped(ctx, s.store.Pool(), "resume the project", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if resumed, err = s.store.Resume(ctx, req); err != nil {
			return err
		}
		ended, rows, goals, owed := resumed.Pause, held, dropped, resumed.Launches
		pg.OnCommit(ctx, func() {
			s.logResumed(ended, rows)
			for _, notice := range goals {
				s.log.Info(record.GoalNoticeDroppedMessage, "row", notice.Row, "issue", notice.Issue, "opening", notice.Opening)
			}
			for _, launch := range owed {
				s.log.Info("pause: the resume owes a worker the launch its pause's stop took", "pause", ended.ID, "claim", string(launch.Claim),
					"issue", launch.Issue, "start_row", launch.Recorded)
			}
			s.owed.resumeCommitted(ended, owed)
		})
		return nil
	})
	notPaused := (*store.NotPausedError)(nil)
	if errors.As(err, &notPaused) {
		s.hold(store.Pause{})
	}
	if err != nil {
		if restored != nil && notPaused == nil {
			// The pause stands, so the Sandboxes this resume set Running are suspended again.
			if still, found, read := s.store.OpenPause(ctx, s.project); read != nil || found && still.ID == restored.ID {
				err = errors.Join(err, read, s.suspend(ctx, *restored))
			}
		}
		return store.Pause{}, nil, err
	}
	ended := resumed.Pause
	s.owed.takeResume(ended.ID)
	s.hold(store.Pause{})
	if s.effects != nil {
		s.effects.Resumed(ctx, ended, resumed.Launches)
	}
	return ended, held, nil
}

// restoreSandboxes sets Running again the Sandboxes the open pause suspended, all or none, and
// answers that pause when it did.
func (s *Service) restoreSandboxes(ctx context.Context) (*store.Pause, error) {
	open, found, err := s.store.OpenPause(ctx, s.project)
	if err != nil || !found || !open.SuspendRunning || s.sandboxes == nil {
		return nil, err
	}
	restored, err := s.sandboxes.RestoreProject(ctx, open.ID)
	s.log.Info("pause: set running again the Sandboxes the pause suspended", "pause", open.ID, "sandboxes", restored)
	if err != nil {
		s.log.Warn("pause: the pause stands, and no Sandbox it suspended runs, since not every one could be set running again", "pause", open.ID, "error", err)
		return nil, &SandboxesError{Pause: open, Restore: true, Err: err}
	}
	return &open, nil
}

func (s *Service) logResumed(ended store.Pause, held []record.PauseHeldRow) {
	s.log.Info("pause: the project is resumed", "pause", ended.ID, "by", string(ended.EndedBy.Kind), "by_session", ended.EndedBy.Session,
		"paused_by", string(ended.By.Kind), "paused_by_session", ended.By.Session, "held", len(held))
	for _, row := range held {
		s.log.Info(HeldRowReleasedMessage, "pause", ended.ID, "row", row.ID, "kind", string(row.Kind), "issue", row.Issue,
			"claim", string(row.Claim))
	}
}

func (s *Service) Load(ctx context.Context) (store.Pause, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	open, found, err := s.store.OpenPause(ctx, s.project)
	if err != nil {
		return store.Pause{}, false, err
	}
	s.hold(open)
	return open, found, nil
}

func (s *Service) Refresh(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owed.mu.Lock()
	open, found, err := s.store.OpenPause(ctx, s.project)
	if err != nil {
		s.owed.mu.Unlock()
		return err
	}
	pauses, resumes := s.owed.due(open, found)
	s.owed.mu.Unlock()
	s.hold(open)
	if found && open.SuspendRunning && s.suspendOwed == open.ID {
		_ = s.suspend(context.WithoutCancel(ctx), open)
	}
	if s.effects == nil {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	for _, r := range resumes {
		s.effects.Resumed(ctx, r.ended, r.owed)
	}
	for _, p := range pauses {
		s.effects.Paused(ctx, p.pause, p.asked)
	}
	return nil
}

func (s *Service) OpenPause(ctx context.Context) (store.Pause, bool, error) {
	return s.store.OpenPause(ctx, s.project)
}

func (s *Service) LastEndedPause(ctx context.Context) (store.Pause, bool, error) {
	return s.store.LastEndedPause(ctx, s.project)
}

func StopRow(pause store.Pause, stop store.PauseStopClaim) (store.PauseRow, error) {
	project, err := claim.ProjectToken(pause.Project)
	if err != nil {
		return store.PauseRow{}, err
	}
	named, err := record.SuperviseClaimNamed(project, stop.Issue, stop.Role, stop.Claim)
	if err != nil {
		return store.PauseRow{}, fmt.Errorf("the claim %s a pause of %s stops: %w", stop.Claim, pause.Project, err)
	}
	request := record.SuperviseRequest{Op: "pause_stop", Tree: stop.Tree, Role: stop.Role, Claim: named,
		Generation: stop.Generation, Pause: pause.ID,
		Reason: fmt.Sprintf("project %s is paused (pause %d): %s", pause.Project, pause.ID, pause.Reason)}
	key := StopKey(pause, stop.Issue)
	if key != stop.Issue {
		request.Issue = stop.Issue
	}
	return pauseRow(key, request, pause.Since)
}

func StopKey(pause store.Pause, issue string) string {
	if project, _, _ := strings.Cut(issue, "-"); project == pause.Project {
		return issue
	}
	return pause.Project
}

// OwedStartRow builds the start row owed to a worker whose issue the project records.
func OwedStartRow(ended store.Pause, owed store.PauseLaunch) (store.PauseRow, error) {
	project, err := claim.ProjectToken(ended.Project)
	if err != nil {
		return store.PauseRow{}, err
	}
	named, err := record.SuperviseClaimNamed(project, owed.Issue, owed.Role, owed.Claim)
	if err != nil {
		return store.PauseRow{}, fmt.Errorf("the claim %s pause %d owes a launch: %w", owed.Claim, ended.ID, err)
	}
	return pauseRow(owed.Issue, record.ReleaseStoppedStart(owed.Tree, owed.Role, named, owed.Generation), ended.EndedAt)
}

func pauseRow(issue string, payload record.OutboxPayload, at time.Time) (store.PauseRow, error) {
	row, err := record.NewOutboxRow(issue, payload, at)
	if err != nil {
		return store.PauseRow{}, err
	}
	return store.PauseRow{Issue: row.Issue, Kind: string(row.Kind), Payload: row.Payload}, nil
}
