package natscallout

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natsgrant"
)

// The hold gate's readReserve keeps this time free after its question to Dispatch.
const pathLimit = 200 * time.Millisecond

func onStoredPath(ctx context.Context, deps Deps, valid answerDeadline, decision Decision) (Decision, error) {
	var admission sessionpath.Admission
	if deps.Paths != nil {
		var err error
		if admission, err = admitPath(ctx, deps, valid.answer); err != nil {
			return Decision{}, err
		}
		if decision.Grant, err = pathGrant(deps, valid.answer.Session, admission, decision.Grant); err != nil {
			return Decision{}, err
		}
		if refused := valid.refusal(deps.clock().Now()); refused != nil {
			return Decision{}, refused
		}
	}
	decision.Labels = deps.sessionLabels(valid.answer, admission.Link)
	return decision, nil
}

func admitPath(ctx context.Context, deps Deps, answer oauthwire.Introspection) (sessionpath.Admission, error) {
	login := sessionpath.Login{
		Session: answer.Session,
		Holder:  sessionpath.HolderOf(answer.Person, answer.Service),
		Told:    sessionpath.Told{Path: sessionpath.Path(answer.Path.Path), Problem: sessionpath.Problem(answer.Path.Problem)},
		Actor:   answer.ActorUID != "",
	}
	for _, program := range answer.Path.Programs {
		login.Programs = append(login.Programs, sessionpath.Path(program))
	}
	ctx, cancel := deps.clock().WithTimeout(ctx, pathLimit)
	defer cancel()
	admission, refused, err := deps.Paths(ctx, login)
	switch {
	case err != nil:
		return sessionpath.Admission{}, pathRefusal(answer.Session, sessionpath.RefusedTryAgain).because(err)
	case refused != nil:
		return sessionpath.Admission{}, pathRefusal(answer.Session, refused.Code)
	}
	return admission, nil
}

func pathGrant(deps Deps, session string, admission sessionpath.Admission, today natsgrant.Permissions) (natsgrant.Permissions, error) {
	unknown := func(cause error) (natsgrant.Permissions, error) {
		return natsgrant.Permissions{}, pathRefusal(session, sessionpath.RefusedTryAgain).because(cause)
	}
	switch {
	case !admission.Path.Known():
		return unknown(fmt.Errorf("natscallout: this release knows no path %q", admission.Path))
	case admission.TwoSubscribes:
		subscribes, err := natsgrant.Session(session)
		if err != nil {
			return unknown(err)
		}
		subscribes.PublishDeny = []string{">"}
		return subscribes, nil
	case admission.Path == sessionpath.Legacy:
		return today, nil
	case deps.NativeGrant == nil:
		return unknown(errors.New("natscallout: this release has no rights for a session on the path native"))
	}
	grant, err := deps.NativeGrant(session)
	if err != nil {
		return unknown(err)
	}
	return grant, nil
}

func pathRefusal(session, code string) *Refusal {
	refused := refuse(labelPathTryAgain, "session path: the stored path cannot be told now")
	switch code {
	case sessionpath.RefusedGetNewToken:
		refused = refuse(labelPathGetNewToken, "session path: the token was told another path than the stored one, and a new token names it")
	case sessionpath.RefusedNotMoved:
		refused = refuse(labelPathNotMoved, "session path: the actor's session is not moved to its path yet")
	}
	refused.Session = session
	return refused
}
