package natscallout

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const memberLimit = 200 * time.Millisecond

func (d answerDeadline) saysFull() bool {
	return d.member == native.TokenMemberFull && d.answer.Person != ""
}

func memberFound(ctx context.Context, deps Deps, valid answerDeadline) (rights.Member, error) {
	if !valid.saysFull() {
		return rights.MemberUnknown, nil
	}
	if deps.Member == nil {
		return rights.MemberUnknown, errors.New("natscallout: this deployment cannot tell a person's kind")
	}
	limit := memberLimit
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, deadline.Sub(deps.clock().Now())-pathLimit-listLimit)
	}
	ctx, cancel := deps.clock().WithTimeout(ctx, limit)
	defer cancel()
	found, err := deps.Member(ctx, valid.answer.Person)
	if err != nil {
		return rights.MemberUnknown, err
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
