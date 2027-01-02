package supervise

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

const controllerSessionEnds = 2

const (
	sessionReplacedLine    = "supervise: the controller's session ended two launches in a row before it finished a turn; this launch starts a fresh session in its place"
	sessionAgedOutLine     = "supervise: the controller's session is older than controller_session_max_age_hours; this relaunch starts a fresh session in its place"
	sessionUnagedLine      = "supervise: the controller's session id is no UUIDv7 and no start of it is recorded, so controller_session_max_age_hours cannot read its age and its relaunches resume it"
	sessionNotReplacedLine = "supervise: the controller's session ended two launches in a row and has never finished a turn, so it is not replaced, and the keeper retries it with its waits"
	freshSessionReadyLine  = "supervise: the controller's fresh session is ready in place of the session it replaced"
)

type SessionRun struct {
	Profile       string          `json:"profile,omitempty"`
	WorkerModel   string          `json:"workerModel,omitempty"`
	WorkerRelease string          `json:"workerRelease,omitempty"`
	WorkerImage   string          `json:"workerImage,omitempty"`
	Backend       runtime.Backend `json:"backend,omitempty"`
	Role          claim.Role      `json:"role,omitempty"`
	RoleType      string          `json:"roleType,omitempty"`
	// ServesAs is runtime.SpawnSpec.ServesAs of the last start.
	ServesAs       claim.Role `json:"servesAs,omitempty"`
	Ends           int        `json:"ends,omitempty"`
	Endings        []string   `json:"endings,omitempty"`
	TurnFinished   bool       `json:"turnFinished,omitempty"`
	TurnFinishedAt time.Time  `json:"turnFinishedAt,omitzero"`
	Began          time.Time  `json:"began,omitzero"`

	CodexFreshGeneration uint64 `json:"codexFreshGeneration,omitempty"`
	CodexHomeGeneration  uint64 `json:"codexHomeGeneration,omitempty"`

	OwedTurnGeneration uint64 `json:"owedTurnGeneration,omitempty"`
	OwedTurn           string `json:"owedTurn,omitempty"`
	StoppedGeneration  uint64 `json:"stoppedGeneration,omitempty"`
}

// OwesTurn says whether the agent owes a turn. OwedTurnGeneration is the generation of the process that asked
// the model in it, and StoppedGeneration that of the last process whose work was stopped.
func (s SessionRun) OwesTurn() bool { return s.OwedTurnGeneration > s.StoppedGeneration }

func (s *SessionRun) resetCodexHome(generation uint64) {
	s.CodexFreshGeneration = generation
	s.CodexHomeGeneration = 0
}

func (m *Machine) noteTurn(start StreamTurnStart) bool {
	run := &m.claim.SessionRun
	owed, turn := run.OwedTurnGeneration, run.OwedTurn
	switch {
	case start.Stopped:
		owed, turn = 0, ""
	case !start.NoWork && m.agentRun():
		owed, turn = m.claim.Generation, start.Turn
	}
	changed := owed != run.OwedTurnGeneration || turn != run.OwedTurn
	run.OwedTurnGeneration, run.OwedTurn = owed, turn
	return changed
}

func (m *Machine) dropTurn() bool {
	run := &m.claim.SessionRun
	owed := run.OwesTurn()
	run.OwedTurnGeneration, run.OwedTurn = 0, ""
	return owed
}

func (m *Machine) stopWork(generation uint64) bool {
	run := &m.claim.SessionRun
	if generation <= run.StoppedGeneration {
		return false
	}
	run.StoppedGeneration = generation
	if run.OwedTurnGeneration <= generation {
		m.dropTurn()
	}
	return true
}

func (m *Machine) takeOwedTurn(owes bool) bool {
	run := &m.claim.SessionRun
	if owes == run.OwesTurn() || owes && m.claim.Generation <= run.StoppedGeneration {
		return false
	}
	m.dropTurn()
	if owes {
		run.OwedTurnGeneration = m.claim.Generation
	}
	return true
}

// DropEndedTurn records that the work of the processes up to generation was stopped, if the claim runs nothing.
func (m *Machine) DropEndedTurn(ctx context.Context, generation uint64) error {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return err
	}
	if err := m.withheld(); err != nil {
		return err
	}
	drops := generation <= m.claim.Generation && m.claim.RunsNothing() && m.stopWork(generation)
	if !drops && m.owedWrite == nil {
		return nil
	}
	return m.persist(ctx)
}

func (s SessionRun) settledBy(end StreamTurnEnd) bool {
	return end.Saved == s.OwedTurn || end.Generation > s.OwedTurnGeneration
}

func (m *Machine) sessionBegins(session string) {
	if m.claim.Role != claim.RoleController {
		return
	}
	if _, told := sessionStarted(session); told {
		m.claim.SessionRun.Began = time.Time{}
	} else if session != m.claim.Session {
		m.claim.SessionRun.Began = m.deps.Clock.Now()
	}
}

func (c *Claim) authorizeFreshCodexLaunch() bool {
	if c.Role != claim.RoleImplementer || c.SessionRun.CodexFreshGeneration > c.Generation {
		return false
	}
	c.SessionRun.resetCodexHome(c.Generation + 1)
	return true
}

func (c *Claim) RecordedSessionBackend() runtime.Backend {
	if b := c.SessionRun.Backend; b != "" || c.SessionFile == "" {
		return b
	}
	if _, ok := claudelaunch.Transcript(c.SessionFile); ok {
		return runtime.BackendClaude
	}
	if stem, ok := strings.CutSuffix(filepath.Base(c.SessionFile), ".jsonl"); ok && ompSessionFileID(stem) != "" {
		return runtime.BackendOmp
	}
	return ""
}

func (m *Machine) sessionEnded(how string) {
	if m.countEnd(how) {
		m.reportNotReplaced(m.claim.Session, m.claim.SessionRun.Endings, m.claim.Abandoned.Session)
	}
}

func (m *Machine) countEnd(how string) (reached bool) {
	if m.claim.Role != claim.RoleController || m.claim.Session == "" {
		return false
	}
	run := &m.claim.SessionRun
	run.Ends++
	run.Endings = append(run.Endings, storetext.FarSideText(how))
	if over := len(run.Endings) - controllerSessionEnds; over > 0 {
		run.Endings = slices.Clone(run.Endings[over:])
	}
	return run.Ends == controllerSessionEnds && !run.TurnFinished
}

func (m *Machine) reportNotReplaced(session string, endings []string, oldSession string) {
	if oldSession == session {
		oldSession = ""
	}
	m.log.Error(sessionNotReplacedLine, "session", session, "endings", endings, "oldSession", oldSession)
}

func diedEnding(beforeReady bool, cause string) string {
	if beforeReady {
		return "its process died before the controller was ready: " + cause
	}
	return "its process died after the controller was ready: " + cause
}

type leavingSession struct {
	abandoned AbandonedSession
	epoch     uint64
	line      string
	attrs     []any
	task      *taskSessionReplacement
}

type taskSessionReplacement struct {
	role   claim.Role
	detail string
}

func (m *Machine) replacedSession(ctx context.Context, exempt bool) *leavingSession {
	if leaving, due := m.endedSession(ctx); due {
		return leaving
	}
	return m.agedSession(ctx, exempt)
}

func (m *Machine) sessionLeft() {
	leaving := m.leaving
	if leaving == nil {
		return
	}
	m.leaving = nil
	m.forget(leaving.abandoned)
	if task := leaving.task; task != nil {
		m.claim.takeRole(task.role)
		m.lostCause = SessionLossTaskModelChanged
		if m.deps.SessionLost != nil {
			m.awaitRecord(afterRecord{lost: &lostSession{claim: m.current(), cause: m.lostCause, detail: task.detail}})
		}
		return
	}
	m.log.Warn(leaving.line, leaving.attrs...)
}

func (m *Machine) endedSession(ctx context.Context) (leaving *leavingSession, due bool) {
	run := m.claim.SessionRun
	if m.claim.Role != claim.RoleController || m.claim.Session == "" || !run.TurnFinished || run.Ends < controllerSessionEnds {
		return nil, false
	}
	old := m.claim.Session
	epoch, err := m.mayForget(ctx, "the replacement of the controller's session")
	if err != nil {
		m.log.Warn("supervise: the controller's session ended two launches in a row before it finished a turn, but it cannot be cleared yet, so this launch resumes it",
			"session", old, "endings", run.Endings, "error", err)
		return nil, true
	}
	why := fmt.Sprintf("%d of its launches in a row ended before it finished a turn; the last %d: %s",
		run.Ends, len(run.Endings), strings.Join(run.Endings, "; then "))
	return &leavingSession{abandoned: m.abandonedSession(why), epoch: epoch, line: sessionReplacedLine,
		attrs: []any{"session", old, "requirement", "R1", "reason", why, "endings", run.Endings}}, true
}

func (m *Machine) agedSession(ctx context.Context, exempt bool) *leavingSession {
	maxAge, old := m.deps.ControllerSessionMaxAge, m.claim.Session
	if maxAge <= 0 || exempt || m.claim.Role != claim.RoleController || old == "" {
		return nil
	}
	started, ok := sessionStarted(old)
	if began := m.claim.SessionRun.Began; !ok && !began.IsZero() {
		started, ok = began, true
	}
	if !ok {
		if m.unagedSession != old {
			m.unagedSession = old
			m.log.Warn(sessionUnagedLine, "session", old)
		}
		return nil
	}
	now := m.deps.Clock.Now()
	if !started.Add(maxAge).Before(now) {
		return nil
	}
	epoch, err := m.mayForget(ctx, "the replacement of the controller's old session")
	if err != nil {
		m.log.Warn("supervise: the controller's session is older than controller_session_max_age_hours, but it cannot be cleared yet, so this launch resumes it",
			"session", old, "sessionStartedAt", started, "error", err)
		return nil
	}
	why := fmt.Sprintf("the session is older than controller_session_max_age_hours (%s): it started at %s, %s before this relaunch",
		maxAge, started.UTC().Format(time.RFC3339), now.Sub(started).Round(time.Minute))
	return &leavingSession{abandoned: m.abandonedSession(why), epoch: epoch, line: sessionAgedOutLine,
		attrs: []any{"session", old, "requirement", "R3", "reason", why, "sessionStartedAt", started}}
}

func sessionStarted(id string) (time.Time, bool) {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 7 {
		return time.Time{}, false
	}
	sec, nsec := parsed.Time().UnixTime()
	return time.Unix(sec, nsec), true
}
