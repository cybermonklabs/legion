package natscallout

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// pathLimit and listLimit bound each question about the path and the list, and the hold gate's readReserve keeps
// both and endLimit free after its question to Dispatch. Only a write that shares its commit waits longer, for
// as long as the decision has left but for listLimit, where the list is still to come, and answerReserve: a
// disk that stands still for a moment is no reason to refuse anybody. The answer itself takes far less than
// answerReserve, but the answers of a whole batch are due at the same moment.
// The question to Deps.Stored has the time of the list, since no login that it is about stores one.
const (
	pathLimit     = 200 * time.Millisecond
	listLimit     = 200 * time.Millisecond
	answerReserve = 100 * time.Millisecond
)

// pathTold is the path that a session's token was told. A program that cannot run its session's path is told
// none, or the stored one beside sessionpath.ProgramTooOld, and keeps the subscribes of legacy.
func pathTold(answer oauthwire.Introspection) sessionpath.Path {
	told := sessionpath.LoginOf(answer).Told
	if told.Problem == sessionpath.ProgramTooOld {
		return sessionpath.Legacy
	}
	return cmp.Or(told.Path, sessionpath.Legacy)
}

func onStoredPath(ctx context.Context, deps Deps, valid answerDeadline, decision Decision) (Decision, error) {
	if told := pathTold(valid.answer); deps.LetsIn != nil && !slices.Contains(deps.LetsIn, told) {
		if err := storedHere(ctx, deps, valid.answer, told); err != nil {
			return Decision{}, err
		}
	}
	var admission sessionpath.Admission
	if deps.Paths != nil {
		var err error
		if admission, err = admitPath(ctx, deps, valid.answer); err != nil {
			return Decision{}, err
		}
		if decision.Grant, err = pathGrant(deps, valid, admission, decision.Account, decision.Grant); err != nil {
			return Decision{}, err
		}
		if admission.Path == sessionpath.Native {
			decision.UnreadAuthority = nil
		}
		if refused := valid.refusal(deps.clock().Now()); refused != nil {
			return Decision{}, refused
		}
	}
	labels, err := deps.labels(sessionRecords(valid.answer, admission.Link)...)
	if err != nil {
		return Decision{}, err
	}
	if admission.Path == sessionpath.Native && !admission.TwoSubscribes {
		held, err := holdList(ctx, deps, valid.answer, decision.Expires)
		if err != nil {
			return Decision{}, err
		}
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

func storedHere(ctx context.Context, deps Deps, answer oauthwire.Introspection, told sessionpath.Path) error {
	if deps.Stored == nil || os.Getenv("ONESET_FAULT") == "unasked" {
		return pathNotHere(answer.Session, told)
	}
	tryAgain := pathRefusal(answer.Session, sessionpath.RefusedTryAgain)
	ctx, cancel := askTheLoginsDatabase(ctx, deps.clock(), listLimit, pathLimit+answerReserve)
	defer cancel()
	ctx, end, err := logindb.Ask(ctx)
	if err != nil && os.Getenv("ONESET_FAULT") == "turn" {
		ctx, end, err = context.Background(), func() {}, nil
	}
	if err != nil {
		return tryAgain.because(err)
	}
	defer end()
	stored, err := deps.Stored(ctx, sessionpath.LoginOf(answer))
	switch {
	case err != nil:
		return tryAgain.because(err)
	case stored.Path == sessionpath.StoredUnknown && os.Getenv("ONESET_FAULT") != "restore":
		return tryAgain
	case !slices.Contains(deps.LetsIn, sessionpath.Path(stored.Path)):
		return pathNotHere(answer.Session, told)
	}
	return nil
}

func admitPath(ctx context.Context, deps Deps, answer oauthwire.Introspection) (sessionpath.Admission, error) {
	ctx, cancel := askTheLoginsDatabase(ctx, deps.clock(), pathLimit, listLimit+answerReserve)
	defer cancel()
	admission, refused, err := deps.Paths(ctx, sessionpath.LoginOf(answer))
	switch {
	case err != nil:
		return sessionpath.Admission{}, pathRefusal(answer.Session, sessionpath.RefusedTryAgain).because(err)
	case refused != nil:
		return sessionpath.Admission{}, pathRefusal(answer.Session, refused.Code)
	case deps.Stored != nil && !slices.Contains(deps.LetsIn, admission.Path) && os.Getenv("ONESET_FAULT") != "change":
		return sessionpath.Admission{}, pathNotHere(answer.Session, admission.Path)
	}
	return admission, nil
}

func holdList(ctx context.Context, deps Deps, answer oauthwire.Introspection, ends time.Time) (string, error) {
	if deps.Lists == nil {
		return "", noRightsNow(answer.Session, errors.New("natscallout: no store of the sessions' lists of projects"))
	}
	ctx, cancel := askTheLoginsDatabase(ctx, deps.clock(), listLimit, answerReserve)
	defer cancel()
	id, differs, err := deps.Lists(ctx, answer.Session, sessionlist.Of(answer), ends.Sub(deps.now()))
	switch {
	case err != nil:
		return "", noRightsNow(answer.Session, err)
	case len(differs) > 0:
		refused := refuse(labelPathAnotherList, "session path: another connection of the session holds another list of projects, which differs in: "+strings.Join(differs, ", "))
		refused.Session = answer.Session
		return "", refused
	}
	return id, nil
}

var errNoAuthority = errors.New("the broker's answer names no authority of the token")

func (d answerDeadline) contextID() (string, error) {
	switch {
	case d.unread != nil:
		return "", d.unread
	case d.stated == nil:
		return "", errNoAuthority
	}
	return d.stated.ContextID(d.answer.Session)
}

func pathGrant(deps Deps, valid answerDeadline, admission sessionpath.Admission, account string, today natsgrant.Permissions) (natsgrant.Permissions, error) {
	session := valid.answer.Session
	unknown := func(cause error) (natsgrant.Permissions, error) {
		return natsgrant.Permissions{}, noRightsNow(session, cause)
	}
	switch {
	case !admission.Path.Known():
		return natsgrant.Permissions{}, pathRefusal(session, sessionpath.RefusedTryAgain).because(fmt.Errorf("natscallout: this release knows no path %q", admission.Path))
	case admission.TwoSubscribes:
		subscribes, err := natsgrant.Session(session)
		if err != nil {
			return unknown(err)
		}
		subscribes.Subscribe = []string{bus.DeliverSubject(session), contracts.AgentStreamControlSubject(session)}
		subscribes.PublishDeny = []string{">"}
		return subscribes, nil
	case admission.Path == sessionpath.Legacy:
		return today, nil
	case deps.NativeGrant == nil:
		return unknown(errors.New("natscallout: this release has no rights for a session on the path native"))
	case account == natslayout.ClientsAccount:
		return unknown(errors.New("natscallout: the hub's layout step places a session on the path native in " + account))
	}
	contextID, err := valid.contextID()
	if err != nil {
		return unknown(fmt.Errorf("natscallout: no context for a session on the path native: %w", err))
	}
	grant, err := deps.NativeGrant(session, contextID)
	if err != nil {
		return unknown(err)
	}
	return deps.answered(grant), nil
}

func noRightsNow(session string, cause error) *Refusal {
	refused := refuse(labelPathTryAgain, "session path: the stored path is known, but the session cannot be given its rights now")
	refused.Session = session
	return refused.because(cause)
}

func pathNotHere(session string, told sessionpath.Path) *Refusal {
	refused := refuse(labelPathNotHere, "session path: these servers let in no session on the path "+string(told))
	refused.Session = session
	return refused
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
