package projectaccess

import (
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/oidc"
)

func ClassifyMember(kind, address string, workspace []string) (rights.Member, error) {
	switch kind {
	case MemberFull:
		return rights.MemberFull, nil
	case MemberRestricted:
		return rights.MemberLimited, nil
	case MemberNone:
		if onWorkspace(address, workspace) {
			return rights.MemberFull, nil
		}
		return rights.MemberLimited, nil
	default:
		return rights.MemberUnknown, ErrUnknownMemberKind
	}
}

func onWorkspace(address string, workspace []string) bool {
	local, domain, found := strings.Cut(address, "@")
	if !found || local == "" || strings.ContainsAny(local, "<>(),;:\\\"[]") ||
		strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") ||
		strings.ContainsFunc(address, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	domain, valid := oidc.WorkspaceDomainALabel(strings.ToLower(domain))
	if !valid {
		return false
	}
	for _, configured := range workspace {
		if domain == configured {
			return true
		}
	}
	return false
}
