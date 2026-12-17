package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/oidc"
)

// serviceSubjects reads entries, the entries of setting, a list of the verified service-account
// tokens a route admits, each bound to one issuer of issuers, DISPATCH_OIDC_ISSUER's. Beside one
// bare issuer URL, or none, an entry is a subject (`sub`) and names no issuer, and that issuer's
// token of the subject matches it. Beside named issuers, an entry is <subject>=<issuer name>, and
// only that issuer's token of that subject matches it: two trusted clusters can each run a service
// account of one name. It refuses, naming setting and the entry: an empty subject; an issuer name
// beside one bare issuer URL or none, which no issuer has; no issuer name beside named issuers,
// which would leave the entry's issuer to the order of DISPATCH_OIDC_ISSUER; and a name issuers
// does not hold. No entries answer none.
func serviceSubjects(setting string, entries []string, issuers []oidc.NamedIssuer) ([]api.ServiceSubject, error) {
	named := len(issuers) > 0 && issuers[0].Name != ""
	var subjects []api.ServiceSubject
	for _, text := range entries {
		subject, issuer, names := strings.Cut(text, "=")
		switch {
		case subject == "":
			return nil, fmt.Errorf("%s gives the entry %q no subject: write it <subject>, or <subject>=<issuer name> beside named issuers", setting, text)
		case names && !named:
			return nil, fmt.Errorf("%s names the issuer of the entry %q, but DISPATCH_OIDC_ISSUER is unset or one bare issuer URL, which has no name: name its issuers as <name>=<issuer URL> entries, or name none here", setting, text)
		case !names && named:
			return nil, fmt.Errorf("%s gives the entry %q no issuer, but DISPATCH_OIDC_ISSUER names its issuers, %s: write it <subject>=<issuer name>, since two trusted clusters can each run a service account of one name", setting, text, oidc.IssuerNames(issuers))
		case names && !slices.ContainsFunc(issuers, func(held oidc.NamedIssuer) bool { return held.Name == issuer }):
			return nil, fmt.Errorf("%s names the issuer %q in the entry %q, which DISPATCH_OIDC_ISSUER does not hold: its issuers are %s", setting, issuer, text, oidc.IssuerNames(issuers))
		}
		subjects = append(subjects, api.ServiceSubject{Issuer: issuer, Subject: subject})
	}
	return subjects, nil
}
