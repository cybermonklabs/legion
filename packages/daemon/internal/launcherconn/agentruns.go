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
	startTaskAnswerBound = 25 * time.Second
	turnEndedSaveBound   = 25 * time.Second

	startTaskUndecided = "The daemon cannot say yet if this task may start. Ask again."

	reportsGoToDispatch = "this daemon takes no saved report, because a launcher of a later release sends each one to Dispatch itself; " +
		"the report stays on the disk"
)

var errTurnEndsNotSaved = errors.New("this daemon saves no turn ends")

// AgentRuns decides what the launcher of an agent program asks. TurnEnded returns nil only after the
// end is saved, because the launcher then forgets it. AgentStateTold and ReportsLate run in the reader of the
// launcher's connection, so they must not wait for anything. The child of AgentStateTold has the generation 0
// when the launcher holds no agent.
type AgentRuns interface {
	Ordered(ctx context.Context, token claim.Token, podUID string, generation uint64, conversation string) error
	StartTask(ctx context.Context, token claim.Token, podUID string, ask shimwire.LauncherStartTask) shimwire.LauncherStartTaskAnswer
	TurnEnded(ctx context.Context, token claim.Token, podUID string, ended shimwire.LauncherTurnEnded) error
	AgentStateTold(token claim.Token, podUID string, connection uint64, child shimwire.LauncherChild)
	// CallLimits go into the order that starts an agent.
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

func (s *Session) startTask(ctx context.Context, ask shimwire.LauncherStartTask) {
	wait := shimwire.LauncherStartTaskAnswer{ID: ask.ID, State: shimwire.StartTaskWait, Reason: startTaskUndecided}
	if err := ask.Validate(); err != nil {
		s.owner.log.Warn("launcher: a request to start a task cannot be read; it is answered with a wait", "launcher", s.Token, "pod", s.PodUID, "error", err)
		s.answer(ctx, wait)
		return
	}
	if s.owner.AgentRuns == nil {
		s.answer(ctx, wait)
		return
	}
	deciding, cancel := context.WithTimeout(ctx, startTaskAnswerBound)
	defer cancel()
	decided := make(chan shimwire.LauncherStartTaskAnswer, 1)
	go func() { decided <- s.owner.AgentRuns.StartTask(deciding, s.Token, s.PodUID, ask) }()
	select {
	case answer := <-decided:
		answer.ID = ask.ID
		s.answer(ctx, answer)
	case <-deciding.Done():
		s.answer(ctx, wait)
	}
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
	return s.owner.AgentRuns.TurnEnded(saving, s.Token, s.PodUID, ended)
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
