package supervise

import (
	"context"
	"errors"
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
	sessionUnagedLine      = "supervise: the controller's session id is no UUIDv7, so controller_session_max_age_hours cannot read its age and its relaunches resume it"
	sessionNotReplacedLine = "supervise: the controller's session ended two launches in a row and has never finished a turn, so it is not replaced, and the keeper retries it with its waits"
	freshSessionReadyLine  = "supervise: the controller's fresh session is ready in place of the session it replaced"
)

// SessionRun keeps the recorded session's profile and the run of its launches since it last
// finished a turn (Claim.SessionRun, dispatch://INFRA-2045 R1): how many of them ended in one of the
// three ways counted, how the last of them ended, and whether the session has finished a turn under
// this claim at all.
//
// Three ends are counted (countEnd), and nothing else: a process that died, before or after its
// agent said ready, where the machine charges the death a launch failure or a death (died); a
// process whose agent never registered or never said ready, retired at its deadline and charged a
// launch failure (registrationDeadline); and a controller turn the daemon ended because it stayed
// open past its bound (endTurnPastBound), which charges no budget. Not counted: an operator's
// suspension, a held suspension, the stale-plugin relaunch, a process found at a stale address or
// displaced, a death or a deadline the roll edge or a resume by Oh My Pi's own lookup leaves
// uncharged (endOutcome, Charges), and a start the runtime refused, which is retried inside its
// own launch (launchTries) and says nothing of the session — a pod the cluster cannot place is
// not the session's fault.
//
// A finished turn starts the run again (turnEnded), and ready alone does not: a session killed
// seconds after its agent came up would never reach two ends if its ready reset them. A forgotten
// session takes its run with it (forgetStored), so the session after it starts with no end and no
// finished turn. The run is persisted with the claim, so a daemon restart between two ends reads
// the count the daemon before it kept.
//
// For the project's controller, its count decides whether a session that has finished a turn and
// then ended controllerSessionEnds launches in a row is forgotten by the next launch, which spawns
// a fresh agent (replaceEndedSession). A session that has never finished a turn is not replaced: a
// fresh session that fails the same way shows the cause is not the session, and it is left to the
// controller keeper's retries, with one Error line (sessionEnded).
type SessionRun struct {
	Profile      string          `json:"profile,omitempty"`
	Backend      runtime.Backend `json:"backend,omitempty"`
	Role         claim.Role      `json:"role,omitempty"`
	Ends         int             `json:"ends,omitempty"`
	Endings      []string        `json:"endings,omitempty"`
	TurnFinished bool            `json:"turnFinished,omitempty"`
}

func (c *Claim) recordedSessionBackend() runtime.Backend {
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

func (m *Machine) replaceEndedSession(ctx context.Context) (applied bool) {
	run := m.claim.SessionRun
	if m.claim.Role != claim.RoleController || m.claim.Session == "" || !run.TurnFinished || run.Ends < controllerSessionEnds {
		return false
	}
	old := m.claim.Session
	if err := m.mayForget(ctx, "the replacement of the controller's session"); err != nil {
		m.log.Warn("supervise: the controller's session ended two launches in a row before it finished a turn, but it cannot be cleared yet, so this launch resumes it",
			"session", old, "endings", run.Endings, "error", err)
		return true
	}
	why := fmt.Sprintf("%d of its launches in a row ended before it finished a turn; the last %d: %s",
		run.Ends, len(run.Endings), strings.Join(run.Endings, "; then "))
	m.log.Warn(sessionReplacedLine, "session", old, "requirement", "R1", "reason", why, "endings", run.Endings)
	m.forgetSession(why)
	return true
}

func (m *Machine) replaceAgedSession(ctx context.Context, exempt bool) {
	maxAge, old := m.deps.ControllerSessionMaxAge, m.claim.Session
	if maxAge <= 0 || exempt || m.claim.Role != claim.RoleController || old == "" {
		return
	}
	started, ok := sessionStarted(old)
	if !ok {
		if m.unagedSession != old {
			m.unagedSession = old
			m.log.Warn(sessionUnagedLine, "session", old)
		}
		return
	}
	now := m.deps.Clock.Now()
	if !started.Add(maxAge).Before(now) {
		return
	}
	if err := m.mayForget(ctx, "the replacement of the controller's old session"); err != nil {
		m.log.Warn("supervise: the controller's session is older than controller_session_max_age_hours, but it cannot be cleared yet, so this launch resumes it",
			"session", old, "sessionStartedAt", started, "error", err)
		return
	}
	why := fmt.Sprintf("the session is older than controller_session_max_age_hours (%s): it started at %s, %s before this relaunch",
		maxAge, started.UTC().Format(time.RFC3339), now.Sub(started).Round(time.Minute))
	m.log.Warn(sessionAgedOutLine, "session", old, "requirement", "R3", "reason", why, "sessionStartedAt", started)
	m.forgetSession(why)
}

func sessionStarted(id string) (time.Time, bool) {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 7 {
		return time.Time{}, false
	}
	sec, nsec := parsed.Time().UnixTime()
	return time.Unix(sec, nsec), true
}

func turnPastBound(m *Machine, ctx context.Context, ev Event) error {
	return m.endTurnPastBound(ctx, ev.(TurnPastBound))
}

func (m *Machine) endTurnPastBound(ctx context.Context, ev TurnPastBound) error {
	start, open := m.claim.OpenTurn()
	now := m.deps.Clock.Now()
	if m.endState() != StateWorking || !open || !start.Equal(ev.TurnStart) || !start.Add(ev.Bound).Before(now) {
		m.log.Info("supervise: the controller turn the keeper read open past its bound has ended, or another began; it is left alone",
			"turnStartedAt", start, "read", ev.TurnStart, "bound", ev.Bound)
		return nil
	}
	m.log.Warn("supervise: the controller's turn stayed open past its bound; the daemon ends the launch, and the task it was serving stays owed",
		"turnStartedAt", start, "bound", ev.Bound, "open", now.Sub(start).Round(time.Second))
	counted, ended := m.claim.SessionRun, m.claim.LastTurnEnd
	reached := m.countEnd(fmt.Sprintf("its turn stayed open longer than %s, from %s", ev.Bound, start.UTC().Format(time.RFC3339)))
	session, endings, oldSession := m.claim.Session, m.claim.SessionRun.Endings, m.claim.Abandoned.Session
	m.clearTurnUndo()
	m.claim.LastTurnEnd = now
	end, err := m.replaceProcess(ctx, "the daemon ended a controller turn that stayed open past its bound", ordinaryEnd, endedPastBound(ev.Bound))
	switch {
	case end == EndNotMade:
		m.claim.SessionRun, m.claim.LastTurnEnd = counted, ended
		err = errors.Join(err, m.persist(ctx))
	case reached:
		m.reportNotReplaced(session, endings, oldSession)
	}
	m.log.Info("supervise: the end of the controller turn open past its bound", "end", end)
	return err
}
