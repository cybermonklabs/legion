package natscallout

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const pathLimit = 200 * time.Millisecond

func onStoredPath(ctx context.Context, deps Deps, valid answerDeadline, decision Decision) (Decision, error) {
	var admission sessionpath.Admission
	if deps.Paths != nil {
		var err error
		if admission, err = admitPath(ctx, deps, valid.answer); err != nil {
			return Decision{}, err
		}
		if decision.Grant, err = pathGrant(deps, valid.answer, admission, decision.Account, decision.Grant); err != nil {
			return Decision{}, err
		}
		if admission.Path == sessionpath.Native {
			decision.UnreadAuthority = nil
		}
		if refused := valid.refusal(deps.clock().Now()); refused != nil {
			return Decision{}, refused
		}
	}
	labels, err := deps.sessionLabels(valid.answer, admission.Link)
	if err != nil {
		return Decision{}, err
	}
	decision.Labels = labels
	return decision, nil
}

func admitPath(ctx context.Context, deps Deps, answer oauthwire.Introspection) (sessionpath.Admission, error) {
	ctx, cancel := deps.clock().WithTimeout(ctx, pathLimit)
	defer cancel()
	admission, refused, err := deps.Paths(ctx, sessionpath.LoginOf(answer))
	switch {
	case err != nil:
		return sessionpath.Admission{}, pathRefusal(answer.Session, sessionpath.RefusedTryAgain).because(err)
	case refused != nil:
		return sessionpath.Admission{}, pathRefusal(answer.Session, refused.Code)
	}
	return admission, nil
}

func pathGrant(deps Deps, answer oauthwire.Introspection, admission sessionpath.Admission, account string, today natsgrant.Permissions) (natsgrant.Permissions, error) {
	unknown := func(cause error) (natsgrant.Permissions, error) {
		return natsgrant.Permissions{}, pathRefusal(answer.Session, sessionpath.RefusedTryAgain).because(cause)
	}
	switch {
	case !admission.Path.Known():
		return unknown(fmt.Errorf("natscallout: this release knows no path %q", admission.Path))
	case admission.TwoSubscribes:
		subscribes, err := natsgrant.Session(answer.Session)
		if err != nil {
			return unknown(err)
		}
		subscribes.PublishDeny = []string{">"}
		return subscribes, nil
	case admission.Path == sessionpath.Legacy:
		return today, nil
	case deps.NativeGrant == nil:
		return unknown(errors.New("natscallout: this release has no rights for a session on the path native"))
	case account == natslayout.ClientsAccount:
		return unknown(errors.New("natscallout: the hub's layout step places a session on the path native in " + account))
	}
	contextID, err := authorityContext(answer.Session, answer.Authority)
	if err != nil {
		return unknown(fmt.Errorf("natscallout: no context for a session on the path native: %w", err))
	}
	grant, err := deps.NativeGrant(answer.Session, contextID)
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
