package natscallout

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/natsgrant"
)

// The hold gate's readReserve keeps pathLimit and listLimit free after its question to Dispatch, beside
// the time of the hold's row. It keeps nothing free for memberLimit, so the question for a person's kind
// gets only what those two leave until the decision's deadline. The machine's clock counts it
// (projectaccess.ReadContext): a context's deadline is a time of that clock, and the service's can differ.
//
// pathLimit and listLimit bound each question to the login's database. Only a write that shares its commit
// waits longer, for as long as the decision has left but for listLimit, where the list is still to come, and
// answerReserve: a disk that stands still for a moment is no reason to refuse anybody. The answer itself
// takes far less than answerReserve, but the answers of a whole batch are due at the same moment.
const (
	memberLimit   = 200 * time.Millisecond
	pathLimit     = 200 * time.Millisecond
	listLimit     = 200 * time.Millisecond
	answerReserve = 100 * time.Millisecond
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
	if admission.Access != nil {
		var err error
		decision.Expires, err = withinContact(deps, valid, admission.Access, asked, decision.Expires)
		if err != nil {
			return Decision{}, err
		}
	}
	recordsBy := func(state *people.State) []record {
		records := sessionRecords(valid.answer, admission.Link, memberBy(valid.right, state))
		if admission.TwoSubscribes {
			records = append(records, record{"list", people.NoList})
		}
		return records
	}
	labels, err := deps.labels(recordsBy(admission.Access)...)
	if err != nil {
		return Decision{}, err
	}
	if admission.Path == sessionpath.Native && !admission.TwoSubscribes {
		held, state, ends, err := holdList(ctx, deps, valid, admission.Access, decision.Expires)
		if err != nil {
			return Decision{}, err
		}
		decision.Expires = ends
		if labels, err = deps.labels(append(recordsBy(state), record{"list", held})...); err != nil {
			return Decision{}, err
		}
		if refused := valid.refusal(deps.clock().Now()); refused != nil {
			return Decision{}, refused
		}
	}
	decision.Labels = labels
	return decision, nil
}

func memberBy(right *sessionpath.Right, state *people.State) rights.Member {
	switch {
	case right == nil:
		return rights.MemberUnknown
	case state == nil:
		return right.Subject.Member
	}
	return state.Source.Rights.Judged(right.Subject).Member
}

func admitPath(ctx context.Context, deps Deps, valid answerDeadline) (sessionpath.Admission, error) {
	ctx, cancel := askTheLoginsDatabase(ctx, deps.clock(), pathLimit, listLimit+answerReserve)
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
		now := deps.now()
		wholeSeconds := asked.Add(state.Left - contactMargin).Sub(now).Truncate(time.Second)
		if wholeSeconds <= 0 {
			return time.Time{}, accessRefusal(valid.answer.Session, people.ErrContact)
		}
		if last := now.Add(wholeSeconds); last.Before(ends) {
			ends = last
		}
	}
	return ends, nil
}

func holdList(ctx context.Context, deps Deps, valid answerDeadline, state *people.State, ends time.Time) (id string, by *people.State, until time.Time, err error) {
	answer := valid.answer
	if deps.Lists == nil {
		return "", nil, time.Time{}, pathRefusal(answer.Session, sessionpath.RefusedTryAgain).because(errors.New("natscallout: no store of the sessions' lists of projects"))
	}
	ctx, cancel := askTheLoginsDatabase(ctx, deps.clock(), listLimit, answerReserve)
	defer cancel()
	list := sessionlist.Of(answer)
	for {
		list.Member = memberBy(valid.right, state)
		if state != nil {
			list.Judged = state.Hash
		}
		asked := deps.now()
		id, differs, err := deps.Lists(ctx, answer.Session, list, ends.Sub(asked))
		var changed *people.Changed
		switch {
		case errors.As(err, &changed):
			state = &changed.State
			ends, err = withinContact(deps, valid, state, asked, ends)
			if err != nil {
				return "", nil, time.Time{}, err
			}
			if refused := valid.refusal(deps.clock().Now()); refused != nil {
				return "", nil, time.Time{}, refused
			}
			continue
		case errors.Is(err, people.ErrSource), errors.Is(err, people.ErrNoState):
			return "", nil, time.Time{}, accessRefusal(answer.Session, err)
		case err != nil:
			return "", nil, time.Time{}, pathRefusal(answer.Session, sessionpath.RefusedTryAgain).because(err)
		case len(differs) > 0:
			refused := refuse(labelPathAnotherList, "session path: another connection of the session holds another list of projects, which differs in: "+strings.Join(differs, ", "))
			refused.Session = answer.Session
			return "", nil, time.Time{}, refused
		}
		return id, state, ends, nil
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
