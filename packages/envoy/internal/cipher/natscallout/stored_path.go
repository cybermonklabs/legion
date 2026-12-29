package natscallout

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/natsgrant"
)

// The hold gate's readReserve keeps these times free after its question to Dispatch.
const (
	memberLimit = 200 * time.Millisecond
	pathLimit   = 200 * time.Millisecond
	listLimit   = 200 * time.Millisecond
)

const contactMargin = 2 * time.Second

func onStoredPath(ctx context.Context, deps Deps, valid answerDeadline, decision Decision) (Decision, error) {
	var admission sessionpath.Admission
	asked := deps.now()
	if deps.Paths != nil {
		var err error
		if admission, err = admitPath(ctx, deps, valid); err != nil {
			return Decision{}, err
		}
		if decision.Grant, err = pathGrant(deps, valid.answer.Session, admission, decision.Grant); err != nil {
			return Decision{}, err
		}
		if refused := valid.refusal(deps.clock().Now()); refused != nil {
			return Decision{}, refused
		}
	}
	if valid.right == nil && admission.Access != nil {
		right := sessionpath.RightOf(ctx, valid.answer, nil)
		valid.right = &right
	}
	if valid.right != nil && admission.Access != nil {
		var err error
		decision.Expires, err = withinContact(deps, valid, admission.Access, asked, decision.Expires)
		if err != nil {
			return Decision{}, err
		}
	}
	var member rights.Member
	if valid.right != nil {
		member = valid.right.Subject.Member
	}
	labels, err := deps.sessionLabels(valid.answer, admission.Link, member)
	if err != nil {
		return Decision{}, err
	}
	if admission.Path == sessionpath.Native && !admission.TwoSubscribes {
		held, ends, err := holdList(ctx, deps, valid, admission.Access, decision.Expires)
		if err != nil {
			return Decision{}, err
		}
		decision.Expires = ends
		list, err := deps.labels(record{"list", held})
		if err != nil {
			return Decision{}, err
		}
		labels = append(labels, list...)
		if refused := valid.refusal(deps.clock().Now()); refused != nil {
			return Decision{}, refused
		}
	}
	decision.Labels = labels
	return decision, nil
}

func admitPath(ctx context.Context, deps Deps, valid answerDeadline) (sessionpath.Admission, error) {
	ctx, cancel := deps.clock().WithTimeout(ctx, pathLimit)
	defer cancel()
	login := sessionpath.LoginOf(valid.answer)
	if valid.right != nil {
		login.Judge = valid.right.Check
	}
	admission, refused, err := deps.Paths(ctx, login)
	switch {
	case err != nil:
		return sessionpath.Admission{}, pathRefusal(valid.answer.Session, sessionpath.RefusedTryAgain).because(err)
	case refused != nil && refused.Code == sessionpath.RefusedByAccessList:
		return sessionpath.Admission{}, accessRefusal(valid.answer.Session, refused.Cause)
	case refused != nil:
		return sessionpath.Admission{}, pathRefusal(valid.answer.Session, refused.Code)
	}
	return admission, nil
}

func withinContact(deps Deps, valid answerDeadline, state *people.State, asked, ends time.Time) (time.Time, error) {
	if err := valid.right.Check(state); err != nil {
		return time.Time{}, accessRefusal(valid.answer.Session, err)
	}
	if state.Source.Rights.Dependent(valid.right.Subject) {
		last := asked.Add(state.Left - contactMargin)
		if !last.After(deps.now()) {
			return time.Time{}, accessRefusal(valid.answer.Session, people.ErrContact)
		}
		if last.Before(ends) {
			ends = last
		}
	}
	return ends, nil
}

func holdList(ctx context.Context, deps Deps, valid answerDeadline, state *people.State, ends time.Time) (string, time.Time, error) {
	answer := valid.answer
	if deps.Lists == nil {
		return "", time.Time{}, pathRefusal(answer.Session, sessionpath.RefusedTryAgain).because(errors.New("natscallout: no store of the sessions' lists of projects"))
	}
	ctx, cancel := deps.clock().WithTimeout(ctx, listLimit)
	defer cancel()
	list := sessionlist.Of(answer)
	if valid.right != nil {
		list.Member = valid.right.Subject.Member
	}
	for {
		if state != nil {
			list.Judged = state.Hash
		}
		asked := deps.now()
		id, differs, err := deps.Lists(ctx, answer.Session, list, ends.Sub(asked))
		var changed *people.Changed
		switch {
		case errors.As(err, &changed):
			state = &changed.State
			if valid.right == nil {
				return "", time.Time{}, pathRefusal(answer.Session, sessionpath.RefusedTryAgain).because(err)
			}
			ends, err = withinContact(deps, valid, state, asked, ends)
			if err != nil {
				return "", time.Time{}, err
			}
			if refused := valid.refusal(deps.clock().Now()); refused != nil {
				return "", time.Time{}, refused
			}
			continue
		case err != nil:
			return "", time.Time{}, pathRefusal(answer.Session, sessionpath.RefusedTryAgain).because(err)
		case len(differs) > 0:
			refused := refuse(labelPathAnotherList, "session path: another connection of the session holds another list of projects, which differs in: "+strings.Join(differs, ", "))
			refused.Session = answer.Session
			return "", time.Time{}, refused
		}
		return id, ends, nil
	}
}

func accessRefusal(session string, err error) *Refusal {
	var refused *Refusal
	switch {
	case errors.Is(err, rights.ErrHeld):
		refused = refuse(labelMembershipHeld, "membership held: Dispatch holds the token's person")
	case errors.Is(err, rights.ErrRenew), errors.Is(err, rights.ErrScope):
		refused = refuse(labelAccessLost, "access changed: get a new token for the authority that remains")
	case errors.Is(err, people.ErrContact):
		refused = refuse(labelAccessContactLost, "access unchecked: Dispatch's last usable confirmation is too old")
	case errors.Is(err, people.ErrMember):
		refused = pathRefusal(session, sessionpath.RefusedTryAgain)
	default:
		refused = refuse(labelAccessListUnread, "access unchecked: Dispatch's applied access list cannot be read")
	}
	refused.Session = session
	return refused.because(err)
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
