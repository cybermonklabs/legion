package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	startTaskAnswerBound = 25 * time.Second
	turnEndedSaveBound   = 25 * time.Second
	savedReportBound     = 25 * time.Second

	startTaskUndecided = "The daemon cannot say yet if this task may start. Ask again."
)

var (
	errTurnEndsNotSaved = errors.New("this daemon saves no turn ends")
	errReportsNotSent   = errors.New("this daemon sends no saved reports")
)

// AgentRuns decides what the launcher of an agent program asks. TurnEnded returns nil only after the
// end is saved, because the launcher then forgets it. SendReport sends a report that an agent saved,
// and returns an error while there is no final answer to it. AgentStateTold runs in the reader of the
// launcher's connection, so it must not wait for anything.
type AgentRuns interface {
	// Ordered records a run the daemon is about to order, and returns only when that record stands.
	// The order goes out after it, so the claim's connection is the launcher's from the first word
	// of the run.
	Ordered(ctx context.Context, token claim.Token, podUID string, generation uint64, conversation string) error
	StartTask(ctx context.Context, token claim.Token, ask shimwire.LauncherStartTask) shimwire.LauncherStartTaskAnswer
	TurnEnded(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded) error
	SendReport(ctx context.Context, token claim.Token, file json.RawMessage) (status int, body string, err error)
	AgentStateTold(token claim.Token, podUID string, connection uint64, child shimwire.LauncherChild)
	// AgentConversationUnknown tells that the program of a run did not know the conversation the
	// daemon ordered. It runs in the reader of the connection, so it must not wait either.
	AgentConversationUnknown(token claim.Token, podUID string, generation uint64)
}

// agentStateTold passes the child of a launcher that runs an agent program to the daemon, which
// reads the agent's login and its turns from it. A launcher that runs none tells nothing: its agent
// has a shim of its own, which tells the daemon on its own connection.
func (s *launcherSession) agentStateTold(state shimwire.LauncherState) {
	if len(s.agentPrograms) == 0 || s.owner.agentRuns == nil {
		return
	}
	if state.Child == nil {
		if state.LastExit != nil && state.LastExit.Code == shimwire.LauncherExitConversationUnknown {
			s.owner.agentRuns.AgentConversationUnknown(s.token, s.podUID, state.LastExit.Generation)
		}
		return
	}
	s.owner.agentRuns.AgentStateTold(s.token, s.podUID, s.sequence, *state.Child)
}

func (s *launcherSession) startTask(ctx context.Context, ask shimwire.LauncherStartTask) {
	wait := shimwire.LauncherStartTaskAnswer{ID: ask.ID, State: shimwire.StartTaskWait, Reason: startTaskUndecided}
	if err := ask.Validate(); err != nil {
		s.owner.log.Warn("launcher: a request to start a task cannot be read; it is answered with a wait", "launcher", s.token, "pod", s.podUID, "error", err)
		s.answer(ctx, wait)
		return
	}
	if s.owner.agentRuns == nil {
		s.answer(ctx, wait)
		return
	}
	deciding, cancel := context.WithTimeout(ctx, startTaskAnswerBound)
	defer cancel()
	decided := make(chan shimwire.LauncherStartTaskAnswer, 1)
	go func() { decided <- s.owner.agentRuns.StartTask(deciding, s.token, ask) }()
	select {
	case answer := <-decided:
		answer.ID = ask.ID
		s.answer(ctx, answer)
	case <-deciding.Done():
		s.answer(ctx, wait)
	}
}

func (s *launcherSession) turnEnded(ctx context.Context, ended shimwire.LauncherTurnEnded) {
	answer := shimwire.LauncherTurnEndedAnswer{ID: ended.ID}
	if err := s.saveTurnEnd(ctx, ended); err != nil {
		answer.Error = err.Error()
		s.owner.log.Warn("launcher: the end of a turn is not saved; the launcher sends it again",
			"launcher", s.token, "pod", s.podUID, "session", ended.Session, "turn", ended.End.Turn, "error", err)
	}
	s.answer(ctx, answer)
}

func (s *launcherSession) saveTurnEnd(ctx context.Context, ended shimwire.LauncherTurnEnded) error {
	if err := ended.Validate(); err != nil {
		return err
	}
	if s.owner.agentRuns == nil {
		return errTurnEndsNotSaved
	}
	saving, cancel := context.WithTimeout(ctx, turnEndedSaveBound)
	defer cancel()
	return s.owner.agentRuns.TurnEnded(saving, s.token, ended)
}

func (s *launcherSession) savedReport(ctx context.Context, saved shimwire.LauncherSavedReport) {
	answer := shimwire.LauncherSavedReportAnswer{ID: saved.ID}
	status, body, err := s.sendReport(ctx, saved)
	if err != nil {
		answer.Error = err.Error()
		s.owner.log.Warn("launcher: a saved report has no final answer; the launcher sends it again",
			"launcher", s.token, "pod", s.podUID, "error", err)
	} else {
		answer.Status, answer.Body = status, body
		if size, err := shimwire.FrameLen(answer); err != nil || size > shimwire.MaxFrameBytes {
			answer.Body = receiptWithoutItsReport(body)
		}
	}
	s.answer(ctx, answer)
}

func (s *launcherSession) sendReport(ctx context.Context, saved shimwire.LauncherSavedReport) (status int, body string, err error) {
	if err := saved.Validate(); err != nil {
		return 0, "", err
	}
	if s.owner.agentRuns == nil {
		return 0, "", errReportsNotSent
	}
	sending, cancel := context.WithTimeout(ctx, savedReportBound)
	defer cancel()
	return s.owner.agentRuns.SendReport(sending, s.token, saved.Request)
}

func receiptWithoutItsReport(body string) string {
	var receipt report.Receipt
	_ = json.Unmarshal([]byte(body), &receipt)
	receipt.Facts = report.Facts{}
	short, _ := json.Marshal(receipt)
	return string(short)
}

func (s *launcherSession) answer(ctx context.Context, frame shimwire.Frame) {
	s.mu.Lock()
	if s.closed || s.write == nil {
		s.mu.Unlock()
		return
	}
	err := s.conn.SetWriteDeadline(time.Now().Add(apiTimeout))
	if err == nil {
		err = s.owner.writeFrame(ctx, s, frame)
		_ = s.conn.SetWriteDeadline(time.Time{})
	}
	s.mu.Unlock()
	if err != nil {
		s.close()
	}
}
