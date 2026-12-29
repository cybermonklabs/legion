package projectaccess

import "github.com/sjawhar/envoy/internal/login/people/rights"

func ClassifyMember(kind, address string, workspace []string) (rights.Member, error) {
	return rights.MemberUnknown, ErrUnknownMemberKind
}
