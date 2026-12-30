package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	Ordered(ctx context.Context, token claim.Token, podUID string, generation uint64, conversation string) error
	StartTask(ctx context.Context, token claim.Token, podUID string, ask shimwire.LauncherStartTask) shimwire.LauncherStartTaskAnswer
	TurnEnded(ctx context.Context, token claim.Token, podUID string, ended shimwire.LauncherTurnEnded) error
	SendReport(ctx context.Context, token claim.Token, file json.RawMessage) (status int, body string, err error)
	AgentStateTold(token claim.Token, podUID string, connection uint64, child shimwire.LauncherChild)
}

func (s *launcherSession) agentStateTold(state shimwire.LauncherState) {
	if len(s.agentPrograms) == 0 || s.owner.agentRuns == nil {
		return
	}
	if state.Child == nil {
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
	go func() { decided <- s.owner.agentRuns.StartTask(deciding, s.token, s.podUID, ask) }()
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
	return s.owner.agentRuns.TurnEnded(saving, s.token, s.podUID, ended)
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

const unknownReportsBound = 5 * time.Minute

func (r *Runtime) UnsentReports(issue, podUID string) (held runtime.UnsentReports) {
	if r.launchers.agentRuns == nil {
		return held
	}
	roles, err := r.rolesOnTheDisk(issue, podUID)
	if err != nil {
		return runtime.UnsentReports{Unknown: []string{err.Error()}}
	}
	for role, token := range roles {
		state, connected := r.launchers.state(token, podUID)
		switch {
		case !connected:
			held.Unknown = append(held.Unknown, fmt.Sprintf("the launcher of the %s is not connected", role))
		case state.UnsentReportsUnknown:
			held.Unknown = append(held.Unknown, fmt.Sprintf("the launcher of the %s cannot list its reports", role))
		}
		held.Count += state.UnsentReports
	}
	slices.Sort(held.Unknown)
	return held
}

func (r *Runtime) keepsForReports(issue, podUID string) string {
	held := r.UnsentReports(issue, podUID)
	unknown := strings.Join(held.Unknown, "; ")
	r.mu.Lock()
	defer r.mu.Unlock()
	since, asked := r.reportsUnknown[podUID]
	switch {
	case held.Count > 0:
		return fmt.Sprintf("the pod %s holds %d unsent reports", podUID, held.Count)
	case unknown == "":
		return ""
	case !asked:
		if r.reportsUnknown == nil {
			r.reportsUnknown = map[string]time.Time{}
		}
		r.reportsUnknown[podUID] = r.now()
	case r.now().Sub(since) >= unknownReportsBound:
		r.log.Warn("sandbox runtime: a launch replaces its pod although it is not known if the disk holds unsent reports",
			"issue", issue, "pod", podUID, "unknown", unknown)
		return ""
	}
	return fmt.Sprintf("it is not known if the pod %s holds unsent reports: %s", podUID, unknown)
}

func (r *Runtime) rolesOnTheDisk(issue, podUID string) (map[claim.Role]claim.Token, error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return nil, err
	}
	seen, err := r.view(name)
	if err != nil {
		return nil, err
	}
	if seen.pod == nil || string(seen.pod.UID) != podUID {
		return nil, errors.New("the issue has another pod now, or none")
	}
	if !keptVolumeSince(seen.sandbox).IsZero() {
		return nil, nil
	}
	project, err := claim.ProjectToken(r.project)
	if err != nil {
		return nil, err
	}
	built, roles := append(templateRoles(seen.sandbox), builtRoles(seen.pod.Spec)...), map[claim.Role]claim.Token{}
	if len(built) == 0 {
		return nil, errors.New("neither the pod nor its stored template names a role")
	}
	for _, role := range built {
		if roles[role], err = claim.AgentToken(project, issue, claim.Agent(role)); err != nil {
			return nil, err
		}
	}
	return roles, nil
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
