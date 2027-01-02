package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	roleQuestionLater      = 5 * time.Second
	roleQuestionUnreadable = time.Minute
)

func newRoleQuestionGauge(met *metrics.Registry) *atomic.Bool {
	return newHandOverGauge(met, "envoy_listener_role_question_subscribed", "the role service's questions who holds a role")
}

func newRoleQuestion(deps *listenerDeps, stands *atomic.Bool, requests *metrics.Counter, logger *logging.Logger) *rolePass {
	pass := newRolePass(deps, stands, requests, logger)
	pass.subject, pass.name = native.RolePassReadSubject, "role question"
	pass.takesNone, pass.takes = "does not tell the role service who holds a role", "answers its questions"
	pass.serve, pass.turnAway = (*rolePass).serveQuestion, (*rolePass).refuseQuestion
	return pass
}

func startRoleQuestion(deps *listenerDeps, environment func(string) (string, bool), stands *atomic.Bool, requests *metrics.Counter, logger *logging.Logger) *rolePass {
	return newRoleQuestion(deps, stands, requests, logger).start(environment)
}

func unsaid(wait time.Duration) native.RoleLeaseRead {
	return native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: uint64(wait.Milliseconds())}
}

func (p *rolePass) refuseQuestion(msg *nats.Msg, _, why string) {
	p.logger.Warn("role question turned away: " + why)
	p.say(msg, unsaid(roleQuestionLater))
}

func (p *rolePass) serveQuestion(msg *nats.Msg, arrived time.Time) {
	question, err := readRoleQuestion(msg.Data)
	if err != nil {
		p.logger.Error("role question cannot be read", slog.String("error", err.Error()))
		p.say(msg, unsaid(roleQuestionUnreadable))
		return
	}
	p.requests.Inc([2]string{"credential", credentialRolePass}, [2]string{"path", p.subject})
	budget, cancelBudget := p.deps.clk().WithDeadline(context.Background(), arrived.Add(listenerSendRequestBudget))
	defer cancelBudget()
	ctx, cancel := clock.WithShownDeadline(budget)
	defer cancel()
	answer, err := whoHolds(ctx, p.deps, question)
	if err != nil {
		p.logger.Warn("role question not answered: nobody can say now who holds the role",
			slog.String("role", question.Role), slog.String("project", question.Project), slog.String("error", err.Error()))
		answer = unsaid(roleQuestionLater)
	}
	p.say(msg, answer)
}

func (p *rolePass) say(msg *nats.Msg, answer native.RoleLeaseRead) {
	body, err := native.EncodeRoleLeaseRead(answer)
	if err == nil {
		err = msg.Respond(body)
	}
	if err != nil {
		p.logger.Error("listener could not answer a role question", slog.String("error", err.Error()))
	}
}

func readRoleQuestion(data []byte) (native.RolePassRead, error) {
	question, err := native.DecodeRolePassRead(data)
	if err != nil {
		return native.RolePassRead{}, err
	}
	if _, err := contracts.ClaimProject(question.Role, question.Project); err != nil {
		return native.RolePassRead{}, err
	}
	if !roles.Valid(question.Role) {
		return native.RolePassRead{}, fmt.Errorf("%q is no role that a session can claim", question.Role)
	}
	return question, nil
}

func whoHolds(ctx context.Context, d *listenerDeps, question native.RolePassRead) (native.RoleLeaseRead, error) {
	if d == nil || d.registry == nil || d.sessions == nil {
		return native.RoleLeaseRead{}, fmt.Errorf("the role claims or holder sessions are unavailable")
	}
	notAllowed := native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}
	var hold *privateHold
	caller := question.Caller
	switch caller.Scope.Scope {
	case native.RoleScopeNamed, native.RoleScopePerson, native.RoleScopePublic, native.RoleScopeAll:
	default:
		return notAllowed, nil
	}
	if checkPassedCaller(caller) != nil || caller.Kind == native.RoleCallerDaemon && caller.Scope.Projects[0] != question.Project {
		return notAllowed, nil
	}
	if caller.Kind == native.RoleCallerSession {
		hold = d.privateProjects.holdNaming(caller.Scope.Projects)
	}
	held, err := resolveRoleHolderFromLeaders(ctx, d, contracts.RoleClaimKey(question.Project, question.Role))
	if err != nil {
		return native.RoleLeaseRead{}, err
	}
	if held.Holder == "" || held.Holder != caller.Session {
		if refused, err := hold.refuses(question.Project); err != nil || refused {
			return notAllowed, err
		}
		if held, err = hold.shownHolder(d.sessions, d.known, held); err != nil {
			return native.RoleLeaseRead{}, err
		}
	}
	if caller.Kind == native.RoleCallerSession || caller.Kind == native.RoleCallerDaemon {
		// A session or a project's daemon is told the holder's time only where the private-project rule shows
		// it to a caller of the projects its token names: by the scope of the registration or known-session
		// record that the time is of. A session that asks of its own hold is still told the holder and epoch,
		// so that it can release the role, and a project's daemon who holds a role of its project.
		held.LastSeen = d.privateProjects.holdNaming(caller.Scope.Projects).shownLastSeen(held)
	}
	if held.State == roles.Unclaimed {
		return native.RoleLeaseRead{Result: native.LeaseResultNoLease}, nil
	}
	lease := native.RoleLeaseRead{
		Result: native.LeaseResultLease, HolderEpoch: held.HolderEpoch,
		Holder: &native.RoleLeaseHolder{
			Session: held.Holder, ClientInstanceID: held.HolderClientInstanceID,
			HolderState: native.HolderState(held.HolderState), HandedBack: held.HolderHandedBack,
		},
	}
	if held.LastSeen > 0 {
		lease.Holder.LastSeen = &held.LastSeen
	}
	_, err = native.EncodeRoleLeaseRead(lease)
	return lease, err
}
