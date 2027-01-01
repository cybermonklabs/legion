package projectaccess_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/login/people/rights"
)

const (
	colleague = "ana@example.com"
	outsider  = "ana@outside.net"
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
		{"empty-label", "none", "ana@bad..example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"outside-with-an-empty-label", "none", "ana@bad..outside.net", []string{"example.com"}, rights.MemberLimited, false},
		{"leading-empty-label", "none", "ana@.example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"trailing-empty-label", "none", "ana@example.com.", []string{"example.com"}, rights.MemberLimited, false},
		{"subdomain", "none", "ana@sub.example.com", []string{"example.com"}, rights.MemberLimited, false},
		{"suffix-not-a-domain", "none", "ana@notexample.com", []string{"example.com"}, rights.MemberLimited, false},
		{"capitals", "none", "ANA@EXAMPLE.COM", []string{"example.com"}, rights.MemberFull, false},
		{"international-domain", "none", "ana@bücher.example", []string{"xn--bcher-kva.example"}, rights.MemberFull, false},
		{"international-domain-capitals", "none", "ANA@BÜCHER.EXAMPLE", []string{"xn--bcher-kva.example"}, rights.MemberFull, false},
		{"another-domain-with-a-dotted-capital-i", "none", "ana@exİt.example", []string{"exit.example"}, rights.MemberLimited, false},
		{"malformed-punycode", "none", "ana@xn--example-.com", []string{"example.com"}, rights.MemberLimited, false},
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

func dispatchThatAnswers(t *testing.T, kind string) *projectaccesstest.Server {
	return projectaccesstest.NewServer(t, nil, map[string]string{colleague: kind, outsider: kind})
}

func TestMembersGoByTheAddressOnlyWithoutDispatch(t *testing.T) {
	t.Parallel()
	domains := []string{"example.com"}
	down := dispatchThatAnswers(t, projectaccess.MemberFull)
	down.SetDown(true)
	for _, row := range []struct {
		name     string
		dispatch *projectaccesstest.Server
		address  string
		want     rights.Member
	}{
		{"no-dispatch-and-a-colleague", nil, colleague, rights.MemberFull},
		{"no-dispatch-and-an-outsider", nil, outsider, rights.MemberLimited},
		{"dispatch-restricts-a-colleague", dispatchThatAnswers(t, projectaccess.MemberRestricted), colleague, rights.MemberLimited},
		{"dispatch-calls-an-outsider-full", dispatchThatAnswers(t, projectaccess.MemberFull), outsider, rights.MemberFull},
		{"dispatch-does-not-answer-about-a-colleague", down, colleague, rights.MemberUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var access projectaccess.Access
			if row.dispatch != nil {
				access = projectaccess.New(row.dispatch.URL, row.dispatch.Account, nil)
			}
			member := projectaccess.Members(access, domains)
			if member == nil {
				t.Fatal("nobody tells the kind of a person, though there are domains")
			}
			got, err := member(t.Context(), row.address)
			if refused := row.want == rights.MemberUnknown; got != row.want || (err != nil) != refused {
				t.Fatalf("%s is %q, %v; want %q, refused %t", row.address, got, err, row.want, refused)
			}
		})
	}
	t.Run("no-dispatch-and-no-domain", func(t *testing.T) {
		t.Parallel()
		if projectaccess.Members(nil, nil) != nil {
			t.Fatal("the kind of a person is told without Dispatch and without a domain, want nobody who tells it")
		}
	})
}
