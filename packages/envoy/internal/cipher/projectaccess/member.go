package projectaccess

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/oidc"
)

// ClassifyMember is a person's kind by Dispatch's answer for their address (Client.MemberKind), or by
// the kept one that stands for it at the hub's sign-in (Client.MemberKindOrKept). Dispatch
// answers MemberNone for everybody it has no row for, so then only an address on one of the configured
// Workspace domains is a colleague's. Dispatch is asked with only the address's ASCII letters lowered, so an
// address in any other spelling can miss its row there. Therefore the domain counts only as the configured one is
// written, in A-labels or in its own letters. A malformed address is nobody's: before the @ it holds a dot-atom of
// RFC 5322, with the characters outside ASCII that RFC 6532 adds as far as one can see them.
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
	case "":
		return rights.MemberUnknown, fmt.Errorf("projectaccess: no member kind is known for %s", address)
	default:
		return rights.MemberUnknown, fmt.Errorf("%w: %q for %s", ErrUnknownMemberKind, kind, address)
	}
}

func onWorkspace(address string, workspace []string) bool {
	local, domain, _ := strings.Cut(address, "@")
	if !utf8.ValidString(address) || !isDotAtom(local) {
		return false
	}
	domain = fold.ASCII(domain)
	return slices.ContainsFunc(workspace, func(configured string) bool {
		return oidc.IsDomainName(configured) && (domain == configured || domain == oidc.DomainInLetters(configured))
	})
}

func isDotAtom(local string) bool {
	for atom := range strings.SplitSeq(local, ".") {
		if atom == "" || strings.ContainsFunc(atom, func(r rune) bool { return !inAtom(r) }) {
			return false
		}
	}
	return true
}

func inAtom(r rune) bool {
	if r < utf8.RuneSelf {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("!#$%&'*+-/=?^_`{|}~", r)
	}
	return unicode.IsPrint(r) && !unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}
