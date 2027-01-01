package projectaccess

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/idna"

	"github.com/cybermonklabs/legion/packages/envoy/internal/login/people/rights"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

// ClassifyMember is a person's kind by Dispatch's answer for their address (Client.MemberKind). Dispatch
// answers MemberNone for everybody it has no row for, so then only an address on one of the configured
// Workspace domains is a colleague's.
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

// Members classifies a person by what access answers about them (ClassifyMember). Where access is nil, nobody
// can be asked, so a person counts as one for whom Dispatch has no row, and their address decides alone. An
// access that gives no answer is an error, whatever the address. Members is nil where access is nil and there is
// no Workspace domain, since then nothing tells a colleague.
func Members(access Access, workspace []string) func(context.Context, string) (rights.Member, error) {
	if access == nil && len(workspace) == 0 {
		return nil
	}
	return func(ctx context.Context, person string) (rights.Member, error) {
		if access == nil {
			return ClassifyMember(MemberNone, person, workspace)
		}
		kind, err := access.MemberKind(ctx, person)
		if err != nil {
			return rights.MemberUnknown, err
		}
		return ClassifyMember(kind, person, workspace)
	}
}

func onWorkspace(address string, workspace []string) bool {
	local, domain, found := strings.Cut(address, "@")
	if !found || local == "" || strings.ContainsAny(local, "<>(),;:\\\"[]") ||
		strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") ||
		strings.ContainsFunc(address, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	ascii, err := idna.Lookup.ToASCII(domain)
	return err == nil && oidc.IsDomainName(ascii) && slices.Contains(workspace, ascii)
}
