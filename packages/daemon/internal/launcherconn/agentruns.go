package launcherconn

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	turnEndedSaveBound = 25 * time.Second

	reportsGoToDispatch = "this daemon takes no saved report, because a launcher of a later release sends each one to Dispatch itself; " +
		"the report stays on the disk"
)

var errTurnEndsNotSaved = errors.New("this daemon saves no turn ends")

type currentTurnEndKey struct{}

// CurrentLauncherTurnEnd reports whether this receipt came from the launcher's
// current authenticated connection, rather than a replaced connection.
func CurrentLauncherTurnEnd(ctx context.Context) bool {
	session, _ := ctx.Value(currentTurnEndKey{}).(*Session)
	return session != nil && session.owner.forPod(session.Token, session.PodUID) == session
}

// AgentRuns takes what the launcher of an agent program says. TurnEnded returns nil only after the
// end is saved, because the launcher then forgets it. AgentStateTold and ReportsLate run in the reader of the
// launcher's connection, so they must not wait for anything. The child of AgentStateTold has the generation 0
// when the launcher holds no agent.
type AgentRuns interface {
	Ordered(ctx context.Context, token claim.Token, podUID string, generation uint64, conversation string) error
	TurnEnded(ctx context.Context, token claim.Token, podUID string, ended shimwire.LauncherTurnEnded) error
	AgentStateTold(token claim.Token, podUID string, connection uint64, child shimwire.LauncherChild)
	CallLimits() shimwire.LauncherCallLimits
	ReportsLate(token claim.Token, late []shimwire.LauncherLateReport)
}

func (s *Session) agentStateTold(state shimwire.LauncherState) {
	if len(s.agentPrograms) == 0 || s.owner.AgentRuns == nil {
		return
	}
	if len(state.LateReports) > 0 {
		s.owner.AgentRuns.ReportsLate(s.Token, state.LateReports)
	}
	var child shimwire.LauncherChild
	if state.Child != nil {
		child = *state.Child
	}
	s.owner.AgentRuns.AgentStateTold(s.Token, s.PodUID, s.sequence, child)
}

func (s *Session) turnEnded(ctx context.Context, ended shimwire.LauncherTurnEnded) {
	answer := shimwire.LauncherTurnEndedAnswer{ID: ended.ID}
	if err := s.saveTurnEnd(ctx, ended); err != nil {
		answer.Error = err.Error()
		s.owner.log.Warn("launcher: the end of a turn is not saved; the launcher sends it again",
			"launcher", s.Token, "pod", s.PodUID, "session", ended.Session, "turn", ended.End.Turn, "error", err)
	}
	s.answer(ctx, answer)
}

func (s *Session) saveTurnEnd(ctx context.Context, ended shimwire.LauncherTurnEnded) error {
	if err := ended.Validate(); err != nil {
		return err
	}
	if s.owner.AgentRuns == nil {
		return errTurnEndsNotSaved
	}
	saving, cancel := context.WithTimeout(ctx, turnEndedSaveBound)
	defer cancel()
	return s.owner.AgentRuns.TurnEnded(context.WithValue(saving, currentTurnEndKey{}, s), s.Token, s.PodUID, ended)
}

// refuseSavedReport answers a launcher from v41.31.0 to v49.2.0 that gives the daemon a report: with an error, the
// launcher keeps the report on its disk and sends it again. The daemon sends no report to Dispatch, and it logs which
// report waits on that disk.
func (s *Session) refuseSavedReport(ctx context.Context, saved shimwire.LauncherSavedReport) {
	var named struct {
		Key, Issue, Attempt, File string
		Report                    struct{ Key, Issue, Attempt string }
	}
	_ = json.Unmarshal(saved.Request, &named)
	s.owner.log.Warn("launcher: a launcher of an earlier release gave the daemon a saved report, which only a launcher sends to Dispatch; "+
		"the report stays on the launcher's disk, and the launcher sends it again",
		"claim", s.Token, "launcher", s.id, "pod", s.PodUID, "generation", saved.Generation,
		"key", cmp.Or(named.Key, named.Report.Key), "issue", cmp.Or(named.Issue, named.Report.Issue),
		"attempt", cmp.Or(named.Attempt, named.Report.Attempt), "file", named.File)
	if saved.ID == "" {
		return
	}
	s.answer(ctx, shimwire.LauncherSavedReportAnswer{ID: saved.ID, Error: reportsGoToDispatch})
}

func (s *Session) answer(ctx context.Context, frame shimwire.Frame) {
	s.mu.Lock()
	if s.closed || s.write == nil {
		s.mu.Unlock()
		return
	}
	err := s.conn.SetWriteDeadline(time.Now().Add(writeBound))
	if err == nil {
		err = s.owner.writeFrame(ctx, s, frame)
		_ = s.conn.SetWriteDeadline(time.Time{})
	}
	s.mu.Unlock()
	if err != nil {
		s.Close()
	}
}
