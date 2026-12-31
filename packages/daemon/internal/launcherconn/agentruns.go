package launcherconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// end is saved, because the launcher then forgets it. The reader supplies its receipt time and
// whether that connection served the reported generation and session when the end arrived.
// SendReport returns an error until there is a final answer to the agent's saved report.
// AgentStateTold runs in the reader of the launcher's connection, so it must not wait for anything.
type AgentRuns interface {
	Ordered(ctx context.Context, token claim.Token, podUID string, generation uint64, conversation string) error
	StartTask(ctx context.Context, token claim.Token, podUID string, ask shimwire.LauncherStartTask) shimwire.LauncherStartTaskAnswer
	TurnEnded(ctx context.Context, token claim.Token, podUID string, ended shimwire.LauncherTurnEnded, received time.Time, current bool) error
	SendReport(ctx context.Context, token claim.Token, file json.RawMessage) (status int, body string, err error)
	AgentStateTold(token claim.Token, podUID string, connection uint64, child shimwire.LauncherChild)
}

func (s *Session) agentStateTold(state shimwire.LauncherState) {
	if len(s.agentPrograms) == 0 || s.owner.AgentRuns == nil {
		return
	}
	if state.Child == nil {
		return
	}
	s.owner.AgentRuns.AgentStateTold(s.Token, s.PodUID, s.sequence, *state.Child)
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

func (s *Session) turnEnded(ctx context.Context, ended shimwire.LauncherTurnEnded, received time.Time, current bool) {
	answer := shimwire.LauncherTurnEndedAnswer{ID: ended.ID}
	if err := s.saveTurnEnd(ctx, ended, received, current); err != nil {
		answer.Error = err.Error()
		s.owner.log.Warn("launcher: the end of a turn is not saved; the launcher sends it again",
			"launcher", s.Token, "pod", s.PodUID, "session", ended.Session, "turn", ended.End.Turn, "error", err)
	}
	s.answer(ctx, answer)
}

func (s *Session) saveTurnEnd(ctx context.Context, ended shimwire.LauncherTurnEnded, received time.Time, current bool) error {
	if err := ended.Validate(); err != nil {
		return err
	}
	if s.owner.AgentRuns == nil {
		return errTurnEndsNotSaved
	}
	saving, cancel := context.WithTimeout(ctx, turnEndedSaveBound)
	defer cancel()
	return s.owner.AgentRuns.TurnEnded(saving, s.Token, s.PodUID, ended, received, current)
}

func (s *Session) currentTurnEnd(ended shimwire.LauncherTurnEnded) bool {
	if s.owner.forPod(s.Token, s.PodUID) != s || len(s.agentPrograms) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	child := s.state.Child
	return !s.closed && child != nil && child.Generation == ended.Generation &&
		child.Agent != nil && child.Agent.Session == ended.Session
}

func (s *Session) savedReport(ctx context.Context, saved shimwire.LauncherSavedReport) {
	answer := shimwire.LauncherSavedReportAnswer{ID: saved.ID}
	status, body, err := s.sendReport(ctx, saved)
	if err != nil {
		answer.Error = err.Error()
		s.owner.log.Warn("launcher: a saved report has no final answer; the launcher sends it again",
			"launcher", s.Token, "pod", s.PodUID, "error", err)
	} else {
		answer.Status, answer.Body = status, body
		if size, err := shimwire.FrameLen(answer); err != nil || size > shimwire.MaxFrameBytes {
			answer.Body = receiptWithoutItsReport(body)
		}
	}
	s.answer(ctx, answer)
}

func (s *Session) sendReport(ctx context.Context, saved shimwire.LauncherSavedReport) (status int, body string, err error) {
	if err := saved.Validate(); err != nil {
		return 0, "", err
	}
	if s.owner.AgentRuns == nil {
		return 0, "", errReportsNotSent
	}
	sending, cancel := context.WithTimeout(ctx, savedReportBound)
	defer cancel()
	return s.owner.AgentRuns.SendReport(sending, s.Token, saved.Request)
}

func receiptWithoutItsReport(body string) string {
	var receipt report.Receipt
	_ = json.Unmarshal([]byte(body), &receipt)
	receipt.Facts = report.Facts{}
	short, _ := json.Marshal(struct {
		report.Receipt
		Summary *string `json:"summary,omitempty"`
		Body    *string `json:"body,omitempty"`
		LeftOut string  `json:"facts_left_out"`
	}{Receipt: receipt, LeftOut: fmt.Sprintf("Dispatch has the facts of this report. The whole receipt was too long to pass on. "+
		"The facts are in the saved report beside this answer, and at GET /api/v2/issues/%s/runs/%s/reports/%s.", receipt.Issue, receipt.Run, receipt.ID)})
	return string(short)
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
