package projectaccess_test

import (
	"errors"
	"strings"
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
		{"local-part-with-a-bracket", "none", "<ana@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"local-part-that-begins-with-a-dot", "none", ".ana@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"local-part-that-ends-with-a-dot", "none", "ana.@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"local-part-with-two-dots", "none", "ana..b@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"local-part-with-a-space", "none", "ana b@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"local-part-with-a-control", "none", "ana\x00@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"local-part-with-an-invisible-character", "none", "ana\u200b@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"local-part-with-an-invisible-letter", "none", "ana\u3164@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"local-part-with-letters-outside-ascii", "none", "jürgen.李+o'neil@example.com", []string{"example.com"}, rights.MemberFull, false},
		{"broken-text", "none", "\xff@example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"empty-label", "none", "ana@bad..example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"outside-with-an-empty-label", "none", "ana@bad..outside.net", []string{"example.com"}, rights.MemberLimited, false},
		{"leading-empty-label", "none", "ana@.example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"trailing-empty-label", "none", "ana@example.com.", []string{"example.com"}, rights.MemberLimited, false},
		{"subdomain", "none", "ana@sub.example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"suffix-not-a-domain", "none", "ana@notexample.com", []string{"example.com"}, rights.MemberLimited, false},
		{"capitals", "none", "ANA@EXAMPLE.COM", []string{"example.com"}, rights.MemberFull, false},
		{"international-domain", "none", "ana@bücher.example", []string{"xn--bcher-kva.example"}, rights.MemberFull, false},
		{"international-domain-ascii-capitals", "none", "ANA@BüCHER.EXAMPLE", []string{"xn--bcher-kva.example"}, rights.MemberFull, false},
		{"international-domain-in-a-labels", "none", "ana@XN--BCHER-KVA.example", []string{"xn--bcher-kva.example"}, rights.MemberFull, false},
		{"international-domain-with-a-capital-outside-ascii", "none", "ana@bÜcher.example", []string{"xn--bcher-kva.example"}, rights.MemberLimited, false},
		{"international-domain-with-a-letter-in-two-characters", "none", "ana@bu\u0308cher.example", []string{"xn--bcher-kva.example"}, rights.MemberLimited, false},
		{"soft-hyphen-in-the-domain", "none", "ana@exam\u00adple.com", []string{"example.com"}, rights.MemberLimited, false},
		{"full-width-letter-in-the-domain", "none", "ana@\uff45xample.com", []string{"example.com"}, rights.MemberLimited, false},
		{"ideographic-full-stop-in-the-domain", "none", "ana@example\u3002com", []string{"example.com"}, rights.MemberLimited, false},
		{"kelvin-sign-in-the-domain", "none", "ana@wor\u212a.example", []string{"work.example"}, rights.MemberLimited, false},
		{"long-s-in-the-domain", "none", "ana@de\u017fk.example", []string{"desk.example"}, rights.MemberLimited, false},
		{"another-domain-with-a-dotted-capital-i", "none", "ana@exİt.example", []string{"exit.example"}, rights.MemberLimited, false},
		{"malformed-punycode", "none", "ana@xn--example-.com", []string{"example.com"}, rights.MemberLimited, false},
		{"a-label-with-a-letter-outside-ascii", "none", "ana@xn--bücher-.example", []string{"xn--bcher-kva.example"}, rights.MemberLimited, false},
		{"no-domain-beside-an-empty-configured-one", "none", "ana@", []string{""}, rights.MemberLimited, false},
		{"single-word-beside-the-same-configured-one", "none", "ana@intranet", []string{"intranet", "INTRANET"}, rights.MemberLimited, false},
		{"empty-configured-domain", "none", "ana@outside.net", []string{""}, rights.MemberLimited, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := projectaccess.ClassifyMember(row.answer, row.address, row.domains)
			if got != row.want || (err != nil) != row.refused {
				t.Fatalf("classification = %q, %v; want %q, refused %t", got, err, row.want, row.refused)
			}
			if dispatchAnswered := row.answer != ""; row.refused && (errors.Is(err, projectaccess.ErrUnknownMemberKind) != dispatchAnswered || !strings.Contains(err.Error(), row.answer) || !strings.Contains(err.Error(), row.address)) {
				t.Fatalf("the error = %v, want one that names %s and the answer %q, and says that Dispatch answered: %t", err, row.address, row.answer, dispatchAnswered)
			}
		})
	}
}
