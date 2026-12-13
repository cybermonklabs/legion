// Package pause is a project's pause (dispatch://INFRA-3759): the daemon's flag that says whether
// its project is paused, and the service that pauses and resumes it. The pause's records and its
// two transactions are the store's (internal/store/pause.go, and the stop records' operations in
// internal/store/pause_stops.go). This package refuses a pause the daemon cannot hold, builds the
// rows those transactions queue, keeps the flag in step with the store, logs each act, and hands
// what runs after each commit to the daemon (Effects).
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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The codes the API answers a refused pause or resume with (decision 20 of the plan).
const (
	// CodeReasonRequired is a pause whose reason is empty or white space alone
	// (ErrReasonRequired), answered 400.
	CodeReasonRequired = "PAUSE_REASON_REQUIRED"
	// CodeUnavailable is a pause this daemon's configuration cannot hold (*UnavailableError, which
	// names the setting), answered 409.
	CodeUnavailable = "PAUSE_UNAVAILABLE"
	// CodeAlreadyPaused is a pause while another stands (*store.AlreadyPausedError, which names the
	// pause that stands), answered 409.
	CodeAlreadyPaused = "PROJECT_ALREADY_PAUSED"
	// CodeNotPaused is a resume of a project that is not paused (*store.NotPausedError), answered
	// 409.
	CodeNotPaused = "PROJECT_NOT_PAUSED"
)

// ErrReasonRequired is a pause refused because its reason is empty or white space alone. The
// store refuses such a pause too (store.Store.Pause); this refusal comes first and writes nothing.
var ErrReasonRequired = errors.New("a pause needs a reason")

// HeldRowReleasedMessage is the line the resume writes for each row the pause held that it
// released (decision 23, Service.Resume). The daemon's stop transaction writes it too for the
// start it owes once its pause has ended with no pause open after it, so the log names that row
// as well.
const HeldRowReleasedMessage = "pause: a held row released"

// Setting is a setting of legion.yaml under which a daemon cannot hold a pause, spelled as the
// file spells it, with the path of its key as the config package's own errors name a key
// (config's readIdleRelease).
type Setting string

// The three settings under which a daemon cannot hold a pause (decision 20).
const (
	// SettingTmux is the tmux runtime, which has no idle release.
	SettingTmux Setting = "runtime: tmux"
	// SettingIdleReleaseOff is the idle release turned off (config.IdleReleaseConfig.Releases).
	SettingIdleReleaseOff Setting = "runtime.kubernetes.idle_release.idle_minutes: 0"
	// SettingWakePacingOff is the wake pacing turned off (config.Config.WorkerWakesPerMinute).
	SettingWakePacingOff Setting = "worker_wakes_per_minute: 0"
)

// Unavailable is the setting under which cfg's daemon cannot hold a pause, and false when it can.
// A pause stops a role as the idle release does and brings it back through the released role's
// wake path and the release's backstop, which run only under runtime: kubernetes with
// idle_minutes above 0, and the resume lets the held work out through the wake pacing, which
// worker_wakes_per_minute: 0 turns off (dispatch://INFRA-3759/artifact/decisions-md). `legion
// config check` names the same setting (decision 21).
func Unavailable(cfg config.Config) (Setting, bool) {
	switch {
	case cfg.Runtime.Kubernetes == nil:
		return SettingTmux, true
	case !cfg.Runtime.Kubernetes.IdleRelease.Releases():
		return SettingIdleReleaseOff, true
	case cfg.WorkerWakesPerMinute == 0:
		return SettingWakePacingOff, true
	}
	return "", false
}

// UnavailableError is a pause refused because the daemon runs under Setting (Unavailable).
type UnavailableError struct {
	Setting Setting
}

func (e *UnavailableError) Error() string {
	why := "the resume lets the held work out through the wake pacing, which this setting turns off"
	switch e.Setting {
	case SettingTmux:
		why = "a pause stops and wakes roles through the idle release, which runs only under runtime: kubernetes"
	case SettingIdleReleaseOff:
		why = "a pause stops and wakes roles through the idle release, which this setting turns off"
	}
	return fmt.Sprintf("this daemon cannot pause its project under %s: %s", e.Setting, why)
}

// Effects is what the daemon does once a pause or a resume has committed: the machines, the pod
// holds, the outbox lanes and the admission pass are the daemon's, so it supplies these steps, and
// a test runs the service with a fake of them. Each runs after the flag is set or cleared, under
// the service's lock, so the next act, Load and Refresh wait for it: it must call nothing of the
// Service but Paused. The act's line is a hook of the act's commit, so it is written before them.
// Its context is never cancelled, because the transaction it follows has committed.
//
// Both follow the flag, and so does the work they do: the catch-up must read the machines once the
// gate holds every launch, and a machine posted the end of a pause must find the flag cleared. So
// neither is a hook of the act's commit, which may run late, after a later act moved the flag. An
// act whose outcome the store could not say sets no flag and runs neither; its commit's hook,
// which runs once the store says it committed, holds it as owed (owed), and the next Refresh runs
// it once the flag follows the store. A pause or a resume this daemon's earlier boot made, or one a
// daemon of an earlier release made during an upgrade (such a daemon takes no project hold), is no
// act of this one: its Refresh moves the flag and runs nothing.
type Effects interface {
	// Paused runs once pause has committed and the flag is set. asked are the claims the pause's
	// transaction asked to stop; the daemon asks the stop of every other live role of the project
	// but the controller, which catches a launch that passed the gate before the flag was set
	// (decision 3).
	Paused(ctx context.Context, pause store.Pause, asked []store.PauseStopClaim)
	// Resumed runs once the resume that ended pause has committed and the flag is cleared: the
	// steps of decision 22 after the transaction, in their order, are the daemon's.
	Resumed(ctx context.Context, ended store.Pause)
}

// Options is what a Service is built with.
type Options struct {
	Store *store.Store
	// Records marks the rows the pause holds with the pause at its resume, and reads them for the
	// resume's log (record.Postgres.MarkPauseHeldRows), and reads whether a controller is
	// registered (record.Postgres.ControllerSession).
	Records *record.Postgres
	// Project is the project's Dispatch key ("LEGION"), the spelling of project_pauses and of the
	// outbox (internal/store/pause.go). The project token is derived from it where one is read.
	Project string
	// Config is the daemon's settled configuration, which says whether it can hold a pause
	// (Unavailable).
	Config config.Config
	// Effects runs after each commit; nil runs nothing.
	Effects Effects
	// Log takes the lines of decision 23 this package writes: the pause, the resume, and each held
	// row the resume released. nil is slog.Default().
	Log *slog.Logger
	// Now is the daemon's clock; nil is time.Now.
	Now func() time.Time
}

// Service pauses and resumes the daemon's project and holds its flag.
type Service struct {
	store       *store.Store
	records     *record.Postgres
	project     string
	unavailable Setting
	effects     Effects
	log         *slog.Logger
	now         func() time.Time

	// mu serializes Pause, Resume, Load and Refresh, each from before its store read or write to
	// after its set of the flag and the Effects that follow it, so a Refresh never writes a reading
	// taken before this daemon's own act over the flag that act set.
	mu sync.Mutex
	// paused is the open pause's id, 0 while the project runs. A pause's id is never 0 (bigserial).
	paused atomic.Int64
	// owed is this daemon's own acts that committed and whose Effects have not run.
	owed owedEffects
}

// owedEffects is this daemon's own pauses and resumes whose commit's hook ran — the store said
// they committed — and whose Effects have not run yet: an act whose outcome the store could not
// say returns without them. The hook records the act (pauseCommitted, resumeCommitted), and an
// act that runs its Effects itself takes its record back (takePause, takeResume); Refresh runs the
// rest. Hooks run on the outcome watcher's goroutine, without the service's lock, so the records
// have a lock of their own. Refresh holds it from before its store read to after due has judged
// that reading (Service.Refresh), and every other use holds it only to read or write a record.
type owedEffects struct {
	mu      sync.Mutex
	pauses  []owedPause
	resumes []store.Pause
}

// owedPause is a committed pause with the claims its transaction asked to stop.
type owedPause struct {
	pause store.Pause
	asked []store.PauseStopClaim
}

func (o *owedEffects) pauseCommitted(pause store.Pause, asked []store.PauseStopClaim) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pauses = append(o.pauses, owedPause{pause: pause, asked: asked})
}

func (o *owedEffects) resumeCommitted(ended store.Pause) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.resumes = append(o.resumes, ended)
}

// takePause drops the record of pause id, which its act's own Effects cover.
func (o *owedEffects) takePause(id int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.pauses = slices.DeleteFunc(o.pauses, func(p owedPause) bool { return p.pause.ID == id })
}

// takeResume drops the record of the resume that ended pause id, which its act's own Effects cover.
func (o *owedEffects) takeResume(id int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.resumes = slices.DeleteFunc(o.resumes, func(p store.Pause) bool { return p.ID == id })
}

// due answers the Effects owed once the flag holds the reading — open, while found — and keeps
// what is not due yet. A pause is due while it is the open one; once it has ended its catch-up
// asks nothing, so it is dropped. A resume is due once no pause is open, since a machine posted the
// end of a pause must find the flag cleared; while a later pause stands it stays owed, and that
// pause's end makes it due. Its caller holds o.mu, and held it since before it read the store.
func (o *owedEffects) due(open store.Pause, found bool) ([]owedPause, []store.Pause) {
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

// New builds a Service. The flag reads no pause until Load.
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
	unavailable, _ := Unavailable(opts.Config)
	return &Service{store: opts.Store, records: opts.Records, project: opts.Project, unavailable: unavailable,
		effects: opts.Effects, log: opts.Log, now: opts.Now}, nil
}

// Paused is the open pause's id and true while the project is paused, as this daemon last read
// or made it (decision 18). It is one atomic load, cheap enough for every launch, task send and
// stop write to call, and the method value fits a func() (int64, bool).
func (s *Service) Paused() (int64, bool) {
	id := s.paused.Load()
	return id, id != 0
}

// Pause pauses the project for reason, by `by` (decisions 3, 20 and 24). It refuses a blank reason
// (ErrReasonRequired) and a daemon that cannot hold a pause (*UnavailableError), then runs the
// store's pause transaction, which refuses a second pause with the *store.AlreadyPausedError it
// returns unchanged; the flag then holds the pause that stands. The pause's line is a hook of that
// commit (logPaused). Once the commit returns, Pause sets the flag and runs Effects.Paused with the
// claims the transaction asked to stop. A pause whose outcome the store could not say returns that
// error and does neither: the next Refresh finds the flag behind the store and does both. A caller
// that goes away does not stop an act under way, so no pause commits without its flag and its
// after-commit steps.
func (s *Service) Pause(ctx context.Context, by store.PauseActor, reason string) (store.Pause, error) {
	if strings.TrimSpace(reason) == "" {
		return store.Pause{}, ErrReasonRequired
	}
	if s.unavailable != "" {
		return store.Pause{}, &UnavailableError{Setting: s.unavailable}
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
	err = store.Transact(ctx, s.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if pause, asked, err = s.store.Pause(ctx, req); err != nil {
			return err
		}
		made, stops := pause, asked
		store.OnCommit(ctx, func() {
			s.logPaused(made, stops, tell)
			s.owed.pauseCommitted(made, stops)
		})
		return nil
	})
	if standing := (*store.AlreadyPausedError)(nil); errors.As(err, &standing) {
		// The refusal read the pause that stands, which a daemon of an earlier release may have made
		// during an upgrade (such a daemon takes no project hold) since this one's last Refresh, or
		// this daemon's own pause whose outcome the store could not say: the flag holds it from now.
		// Its owed Effects are the next Refresh's, which reads the store under the owed acts' lock.
		s.paused.Store(standing.Standing.ID)
	}
	if err != nil {
		return store.Pause{}, err
	}
	s.owed.takePause(pause.ID)
	s.paused.Store(pause.ID)
	if s.effects != nil {
		s.effects.Paused(ctx, pause, asked)
	}
	return pause, nil
}

// logPaused writes the pause's line: the pause, who made it, why, and how many roles and which
// claims its transaction asked to stop. It is the hook of the pause's commit, so it states what
// committed whenever it runs.
func (s *Service) logPaused(pause store.Pause, asked []store.PauseStopClaim, told bool) {
	claims := make([]string, len(asked))
	for i, stop := range asked {
		claims[i] = string(stop.Claim)
	}
	s.log.Info("pause: the project is paused", "pause", pause.ID, "by", string(pause.By.Kind), "by_session", pause.By.Session,
		"reason", pause.Reason, "stops", len(asked), "claims", claims, "told_controller", told)
}

// Resume ends the project's pause, by `by` (decisions 22 and 24). The store's resume transaction
// marks each row the pause holds with the pause, and reads those rows, before it ends the pause
// (record.Postgres.MarkPauseHeldRows), so a row that runs after the resume and wakes a released
// role takes that pause's held wake; it refuses a project that is not paused with the
// *store.NotPausedError it returns unchanged, and the flag then holds no pause. The resume's line,
// and one line for each held row it released, are a hook of that commit (logResumed). Once the
// commit returns, Resume clears the flag and runs Effects.Resumed. A resume whose outcome the store
// could not say returns that error and does neither: the next Refresh finds the flag behind the
// store and does both. It answers the ended pause and the rows it released. Resume is never refused
// for the daemon's configuration: a pause another daemon made is always this one's to end.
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
	req := store.ResumeRequest{Project: s.project, By: by, At: at, MarkHeld: func(ctx context.Context, tx pgx.Tx, pause store.Pause) error {
		// The rows are read at a moment taken once the transaction holds the pause's row, not at
		// the resume's moment, which precedes the wait for that lock: a row that falls due during
		// the wait is held by the pause, and the earlier moment would leave it unmarked.
		var err error
		held, err = s.records.MarkPauseHeldRows(ctx, tx, s.project, pause.ID, s.now())
		return err
	}}
	if tell {
		req.Notice = resumedNotice
	}
	var resumed store.Resumed
	err = store.Transact(ctx, s.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if resumed, err = s.store.Resume(ctx, req); err != nil {
			return err
		}
		ended, rows := resumed.Pause, held
		store.OnCommit(ctx, func() {
			s.logResumed(ended, rows, tell)
			s.owed.resumeCommitted(ended)
		})
		return nil
	})
	if notPaused := (*store.NotPausedError)(nil); errors.As(err, &notPaused) {
		// The refusal read no open pause, which a daemon of an earlier release may have ended during
		// an upgrade since this one's last Refresh, or this daemon's own resume whose outcome the
		// store could not say: the flag reads none from now. Its owed Effects are the next
		// Refresh's, as for a refused pause.
		s.paused.Store(0)
	}
	if err != nil {
		return store.Pause{}, nil, err
	}
	ended := resumed.Pause
	s.owed.takeResume(ended.ID)
	s.paused.Store(0)
	if s.effects != nil {
		s.effects.Resumed(ctx, ended)
	}
	return ended, held, nil
}

// logResumed writes the resume's line, naming the pause, who ended it, who made it and how many
// rows it held, then one line for each row it held, naming the row, its kind, its issue and its
// claim. It is the hook of the resume's commit, so it states what committed whenever it runs.
func (s *Service) logResumed(ended store.Pause, held []record.PauseHeldRow, told bool) {
	s.log.Info("pause: the project is resumed", "pause", ended.ID, "by", string(ended.EndedBy.Kind), "by_session", ended.EndedBy.Session,
		"paused_by", string(ended.By.Kind), "paused_by_session", ended.By.Session, "held", len(held), "told_controller", told)
	for _, row := range held {
		s.log.Info(HeldRowReleasedMessage, "pause", ended.ID, "row", row.ID, "kind", string(row.Kind), "issue", row.Issue,
			"claim", string(row.Claim))
	}
}

// Load reads the project's open pause and sets the flag from it: the boot calls it before
// supervision starts, so no launch runs before the flag holds a pause an earlier boot, or a
// daemon of an earlier release during an upgrade, made (decision 18). It runs no Effects: the
// boot has no machine yet, and its own pass asks the stops of the claims it restores (the
// daemon's askBootStops). It answers that pause, and whether one is open. A failed read leaves
// the flag as it was.
func (s *Service) Load(ctx context.Context) (store.Pause, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	open, found, err := s.store.OpenPause(ctx, s.project)
	if err != nil {
		return store.Pause{}, false, err
	}
	s.paused.Store(open.ID)
	return open, found, nil
}

// Refresh reads the project's open pause at each outbox sweep and moves the flag to it, so a pause
// made or ended through a daemon of an earlier release during an upgrade, which takes no project
// hold, reaches this daemon's flag within one sweep (decision 18): no second daemon of this
// release boots beside a live one. It then runs the Effects of this daemon's own acts that the
// reading makes due (owedEffects.due): those whose commit's hook ran while the act itself
// returned the store's unknown outcome. A pause or a resume such a daemon made moves the flag and
// runs nothing, as the daemon that made it runs its own Effects and this daemon's machines meet
// the flag at their next decision. A failed read leaves the flag and the owed acts as they were.
//
// The owed acts' lock is held from before the read to after due has judged the reading, and a
// commit's hook takes that lock to record its act. So a hook records its act either before the
// read begins, and the read, which starts after the store said the act committed, holds the act's
// commit, or once due is done, and the next Refresh's reading judges it. No act is judged by a
// reading taken before its hook ran, which could say nothing of it and would drop it.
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
	s.paused.Store(open.ID)
	if s.effects == nil {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	for _, ended := range resumes {
		s.effects.Resumed(ctx, ended)
	}
	for _, p := range pauses {
		s.effects.Paused(ctx, p.pause, p.asked)
	}
	return nil
}

// OpenPause is the project's open pause, and whether one is open, as the store holds it now.
func (s *Service) OpenPause(ctx context.Context) (store.Pause, bool, error) {
	return s.store.OpenPause(ctx, s.project)
}

// LastEndedPause is the project's newest ended pause, and whether one has ended (decision 25's
// `lastPause`).
func (s *Service) LastEndedPause(ctx context.Context) (store.Pause, bool, error) {
	return s.store.LastEndedPause(ctx, s.project)
}

// tellsController is whether an act by `by` queues the controller's notice (decision 24). The
// operator's act does and the controller's own does not, and only while a controller is
// registered, which is the rule every wake of the controller keeps (admit.Admission.wakeController):
// a controller that starts later reads the pause from the state instead (decision 25). A notice
// queued while one is registered waits, as every controller notice does, for the registered
// session to hold the controller's role live (the daemon's outbox, controllerNotice). The pause's
// notice has no rule of a waiting notice of its kind, as that function has: each names its own
// pause, who acted and why, which the next notice does not repeat. The registration is read just
// before the act's transaction, which reads it no more firmly: a registration takes neither the
// fact serializer nor the pause's row.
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

// StopRow is the `pause_stop` row of one claim the pause asks to stop (decision 4): a supervise row
// naming the pause, the claim it acts on where that is not its role's own token
// (record.SuperviseClaimNamed), the role, tree and generation, and a reason the stopped claim's log
// line carries, keyed as StopKey keys it. The pause's transaction builds its rows with it, and so
// do the daemon's catch-up after a pause and its boot's pass while paused
// (store.Store.AskPauseStops, AskLivePauseStops), so every stop of a pause is one row of one
// shape. A row keyed by the project names the claim's issue in its payload
// (record.SuperviseRequest.Issue), which the executor reads its claim from. The row names the
// claim it stops where that claim is not its role's own token (record.SuperviseClaimNamed): two
// claims of one issue can hold one role (record.WorkerClaim), and a row naming none stops the role's own claim
// (record.SuperviseRequest.ClaimOf).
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

// StopKey is the outbox key (record.OutboxRow.Issue) of pause's `pause_stop` row of a claim of
// issue, and so the key of the lifecycle lane that runs it: the issue itself where it is an issue
// of pause's project, and otherwise the project's own key, a project-level row. The outbox runs
// only the rows whose key names its own project (record's outbox.project scope), so a
// row keyed by another project's issue would never run, and the resume's delete of the pause's
// rows that have not run would never find it. Such a claim is one the operator's spawn made
// under this daemon's project token (api's spawn), which the pause stops as it stops every other.
func StopKey(pause store.Pause, issue string) string {
	if project, _, _ := strings.Cut(issue, "-"); project == pause.Project {
		return issue
	}
	return pause.Project
}

// PausedNotice is the controller's project-paused notice of pause, as the record of its kind
// (texts.ProjectPausedRecord): its issue is the project key, and it names the pause, who paused,
// when, and why. The reason is the words of who paused, bounded at texts.OneAct and named in the
// notice's words object with who paused and when (pause.reason).
func PausedNotice(pause store.Pause) texts.ProjectPausedRecord {
	by := actor(pause.By)
	reason := texts.Carry(pause.Reason, texts.OneAct, false)
	return texts.ProjectPausedRecord{
		NoticeHead: texts.NoticeHead{Kind: texts.ProjectPaused, Issue: pause.Project},
		Pause:      &record.ProjectPause{ID: pause.ID, By: by, At: pause.Since, Reason: reason.Text},
		Words:      map[string]texts.WordsMeta{"pause.reason": {By: by.Kind, At: pause.Since, Rest: reason.Rest}},
	}
}

// ResumedNotice is the controller's project-resumed notice of ended, the pause a resume ended, as
// the record of its kind (texts.ProjectResumedRecord): its issue is the project key, and it names
// that pause, who resumed, and when.
func ResumedNotice(ended store.Pause) texts.ProjectResumedRecord {
	return texts.ProjectResumedRecord{
		NoticeHead: texts.NoticeHead{Kind: texts.ProjectResumed, Issue: ended.Project},
		Pause:      &record.ProjectPause{ID: ended.ID, By: actor(ended.EndedBy), At: ended.EndedAt},
	}
}

// pausedNotice is the row of pause's project-paused notice (PausedNotice).
func pausedNotice(pause store.Pause) (store.PauseRow, error) {
	notice, err := record.ControllerNoticeOf(PausedNotice(pause))
	if err != nil {
		return store.PauseRow{}, err
	}
	return pauseRow(pause.Project, notice, pause.Since)
}

// resumedNotice is the row of the project-resumed notice of ended (ResumedNotice).
func resumedNotice(ended store.Pause) (store.PauseRow, error) {
	notice, err := record.ControllerNoticeOf(ResumedNotice(ended))
	if err != nil {
		return store.PauseRow{}, err
	}
	return pauseRow(ended.Project, notice, ended.EndedAt)
}

// pauseRow encodes payload through record's own constructor, which validates it, as the store's
// pause transaction takes a row (store.PauseRow), keyed by issue.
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
