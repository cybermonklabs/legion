package sessionpath

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

type MemberOf func(context.Context, string) (rights.Member, error)

type Right struct {
	Subject rights.Subject
	unread  error
}

func RightOf(ctx context.Context, answer oauthwire.Introspection, member MemberOf) Right {
	r := Right{Subject: rights.Subject{Person: answer.Person, Service: answer.Service, Scope: answer.ProjectScope, Granted: answer.Projects,
		SharedMachine: answer.Person == "" && record.ValidService(answer.Service)}}
	if answer.Person == "" {
		return r
	}
	if member != nil {
		r.Subject.Member, r.unread = member(ctx, answer.Person)
	}
	if r.unread != nil || r.Subject.Member != rights.MemberFull && r.Subject.Member != rights.MemberLimited {
		r.Subject.Member = rights.MemberUnknown
		r.unread = errors.Join(people.ErrMember, r.unread)
	}
	return r
}

func (r Right) Known() error { return r.unread }

func (r Right) Check(state *people.State) error {
	if r.unread != nil {
		return r.unread
	}
	if state == nil {
		return rights.ErrNoList
	}
	if state.Unread != nil {
		return state.Unread
	}
	return state.Check(r.Subject)
}
