package projectaccess_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func TestMemberClassificationUsesDispatchAndExactWorkspaceDomains(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, answer, address string
		domains               []string
		want                  rights.Member
		refused               bool
	}{
		{"full", "full", "ana@outside.net", nil, rights.MemberFull, false},
		{"restricted", "restricted", "ana@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"workspace-none", "none", "ana@example.com", []string{"example.com"}, rights.MemberFull, false},
		{"outside-none", "none", "ana@outside.net", []string{"example.com"}, rights.MemberLimited, false},
		{"no-answer", "", "ana@example.com", []string{"example.com"}, rights.MemberUnknown, true},
		{"unknown-word", "future", "ana@example.com", []string{"example.com"}, rights.MemberUnknown, true},
		{"missing-address", "none", "", []string{"example.com"}, rights.MemberLimited, false},
		{"malformed-address", "none", "ana@@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"missing-local-part", "none", "@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"address-with-display-name", "none", "Ana <ana@example.com>", []string{"example.com"}, rights.MemberLimited, false},
		{"empty-label", "none", "ana@bad..example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"leading-empty-label", "none", "ana@.example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"trailing-empty-label", "none", "ana@example.com.", []string{"example.com"}, rights.MemberLimited, false},
		{"subdomain", "none", "ana@sub.example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"suffix-not-a-domain", "none", "ana@notexample.com", []string{"example.com"}, rights.MemberLimited, false},
		{"capitals", "none", "ANA@EXAMPLE.COM", []string{"example.com"}, rights.MemberFull, false},
		{"international-domain", "none", "ana@bücher.example", []string{"xn--bcher-kva.example"}, rights.MemberFull, false},
		{"international-domain-capitals", "none", "ANA@BÜCHER.EXAMPLE", []string{"xn--bcher-kva.example"}, rights.MemberFull, false},
		{"empty-configured-domain", "none", "ana@outside.net", []string{""}, rights.MemberLimited, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := projectaccess.ClassifyMember(row.answer, row.address, row.domains)
			if got != row.want || (err != nil) != row.refused {
				t.Fatalf("classification = %q, %v; want %q, refused %t", got, err, row.want, row.refused)
			}
			if row.refused && !errors.Is(err, projectaccess.ErrUnknownMemberKind) {
				t.Fatalf("unknown classification error = %v, want ErrUnknownMemberKind", err)
			}
		})
	}
}
