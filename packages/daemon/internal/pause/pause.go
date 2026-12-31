package pause

import (
	"cmp"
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
	CodeReasonRequired = "PAUSE_REASON_REQUIRED"
	CodeUnavailable    = "PAUSE_UNAVAILABLE"
	CodeAlreadyPaused  = "PROJECT_ALREADY_PAUSED"
	CodeNotPaused      = "PROJECT_NOT_PAUSED"
	CodeReleasing      = "PROJECT_RELEASING"
)

var ErrReasonRequired = errors.New("a pause needs a reason")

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
	owed       owedEffects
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

func (s *Service) hold(pause store.Pause) {
	if pause.HoldsController() {
		s.controller.Store(pause.ID)
	} else {
		s.controller.Store(0)
	}
	s.paused.Store(pause.ID)
}

func (s *Service) Pause(ctx context.Context, by store.PauseActor, reason string) (store.Pause, error) {
	if strings.TrimSpace(reason) == "" {
		return store.Pause{}, ErrReasonRequired
	}
	ctx = context.WithoutCancel(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	tell, err := s.tellsController(ctx, by)
	if err != nil {
		return store.Pause{}, err
	}
	req := store.PauseRequest{Project: s.project, By: by, Reason: reason, At: s.now(), StopRow: StopRow}
	if tell {
		req.Notice = pausedNotice
	}
	var (
		pause store.Pause
		asked []store.PauseStopClaim
	)
	err = store.TransactScoped(ctx, s.store.Pool(), "pause the project", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if pause, asked, err = s.store.Pause(ctx, req); err != nil {
			return err
		}
		made, stops := pause, asked
		pg.OnCommit(ctx, func() {
			s.logPaused(made, stops, tell)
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

func (s *Service) logPaused(pause store.Pause, asked []store.PauseStopClaim, told bool) {
	claims := make([]string, len(asked))
	for i, stop := range asked {
		claims[i] = string(stop.Claim)
	}
	s.log.Info("pause: the project is paused", "pause", pause.ID, "by", string(pause.By.Kind), "by_session", pause.By.Session,
		"reason", pause.Reason, "stops", len(asked), "claims", claims, "told_controller", told)
}

func (s *Service) Resume(ctx context.Context, by store.PauseActor) (store.Pause, []record.PauseHeldRow, error) {
	ctx = context.WithoutCancel(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	tell, err := s.tellsController(ctx, by)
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
		if err != nil {
			return err
		}
		held, err = AppendHeldTaskStarts(ctx, tx, held, pause.ID, s.now())
		return err
	}, OwedStart: OwedStartRow}
	if tell {
		req.Notice = resumedNotice
	}
	var resumed store.Resumed
	err = store.TransactScoped(ctx, s.store.Pool(), "resume the project", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if resumed, err = s.store.Resume(ctx, req); err != nil {
			return err
		}
		ended, rows, goals, owed := resumed.Pause, held, dropped, resumed.Launches
		pg.OnCommit(ctx, func() {
			s.logResumed(ended, rows, tell)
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
	if notPaused := (*store.NotPausedError)(nil); errors.As(err, &notPaused) {
		s.hold(store.Pause{})
	}
	if err != nil {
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

// AppendHeldTaskStarts adds the native starts to the held outbox rows for the pause.
func AppendHeldTaskStarts(ctx context.Context, tx pgx.Tx, held []record.PauseHeldRow, id int64, now time.Time) ([]record.PauseHeldRow, error) {
	starts, err := store.PauseTaskStartsTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	for _, start := range starts {
		held = append(held, record.PauseHeldRow{
			OutboxRow:     record.OutboxRow{ID: start.ID, Kind: record.OutboxKindSupervise, Issue: start.Issue, NextAt: start.Since},
			Claim:         start.Claim,
			WaitedSeconds: max(0, int64(now.Sub(start.Since).Seconds())),
		})
	}
	if len(starts) > 0 {
		slices.SortFunc(held, func(a, b record.PauseHeldRow) int {
			return cmp.Or(a.NextAt.Compare(b.NextAt), cmp.Compare(a.ID, b.ID))
		})
	}
	return held, nil
}

func (s *Service) logResumed(ended store.Pause, held []record.PauseHeldRow, told bool) {
	s.log.Info("pause: the project is resumed", "pause", ended.ID, "by", string(ended.EndedBy.Kind), "by_session", ended.EndedBy.Session,
		"paused_by", string(ended.By.Kind), "paused_by_session", ended.By.Session, "held", len(held), "told_controller", told)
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

func (s *Service) tellsController(ctx context.Context, by store.PauseActor) (bool, error) {
	if by.Kind != store.PauseByOperator {
		return false, nil
	}
	var registered bool
	if err := store.TransactWith(ctx, s.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		session, err := s.records.ControllerSession(ctx, tx, s.project)
		registered = session != ""
		return err
	}); err != nil {
		return false, fmt.Errorf("pause %s: %w", s.project, err)
	}
	return registered, nil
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

func pausedNotice(pause store.Pause) (store.PauseRow, error) {
	return pauseRow(pause.Project, record.ControllerNotice{Kind: record.ProjectPausedNotice,
		Pause: &record.ProjectPause{ID: pause.ID, By: actor(pause.By), At: pause.Since, Reason: pause.Reason}}, pause.Since)
}

func resumedNotice(ended store.Pause) (store.PauseRow, error) {
	return pauseRow(ended.Project, record.ControllerNotice{Kind: record.ProjectResumedNotice,
		Pause: &record.ProjectPause{ID: ended.ID, By: actor(ended.EndedBy), At: ended.EndedAt}}, ended.EndedAt)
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

func actor(a store.PauseActor) record.PauseActor {
	return record.PauseActor{Kind: string(a.Kind), Session: a.Session}
}
