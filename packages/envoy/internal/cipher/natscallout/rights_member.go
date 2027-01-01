package natscallout

import (
	"context"
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/login/people/rights"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	memberLimit    = 200 * time.Millisecond
	keptKindNeeded = 100 * time.Millisecond
)

func (d answerDeadline) saysFull() bool {
	return d.stated != nil && d.stated.Member == native.TokenMemberFull && d.answer.Person != ""
}

func memberFound(ctx context.Context, deps Deps, valid answerDeadline) (rights.Member, error) {
	if !valid.saysFull() {
		return rights.MemberUnknown, nil
	}
	if deps.Member == nil {
		return rights.MemberUnknown, errors.New("natscallout: this deployment cannot tell a person's kind")
	}
	left := memberLimit + keptKindNeeded
	if deadline, ok := ctx.Deadline(); ok {
		left = deadline.Sub(deps.clock().Now()) - pathLimit - listLimit
	}
	whole, cancel := deps.clock().WithTimeout(ctx, left)
	defer cancel()
	asking, cancel := deps.clock().WithTimeout(whole, min(memberLimit, left-keptKindNeeded))
	defer cancel()
	found, err := deps.Member(projectaccess.EndedWithToken(projectaccess.KeptKindWithin(asking, whole)), valid.answer.Person)
	if err != nil {
		return rights.MemberUnknown, &projectaccess.UnreadKindError{Err: err}
	}
	return found, nil
}

func memberRefusal(valid answerDeadline, found rights.Member) *Refusal {
	if !valid.saysFull() || found == rights.MemberFull {
		return nil
	}
	refused := refuse(labelPathTryAgain, "rights unchecked: whether the token's person is still a full member cannot be told now")
	if found == rights.MemberLimited {
		refused = refuse(labelMemberLimited, "rights changed: the token says full and its person is limited now, so get a new token")
	}
	refused.Session = valid.answer.Session
	return refused
}
