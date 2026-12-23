package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/oidc"
)

const privacyStoresSetting = "DISPATCH_PRIVACY_STORES"

func privacyStores(raw string, issuers []oidc.NamedIssuer, issuersJudged bool) (api.PrivacyStores, error) {
	var names, entries []string
	for index, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, entry, found := strings.Cut(item, "/")
		entry = strings.TrimSpace(entry)
		subject, _, _ := strings.Cut(entry, "=")
		if !found || name == "" || name == "." || name == ".." || strings.ContainsAny(name, " \t\r\n%?#") || strings.TrimSpace(subject) == "" {
			return nil, fmt.Errorf("%s entry %d must be <store>/<subject> or <store>/<subject>=<issuer name>", privacyStoresSetting, index+1)
		}
		names, entries = append(names, name), append(entries, entry)
	}
	if len(entries) == 0 || !issuersJudged {
		return nil, nil
	}
	subjects, err := serviceSubjects(privacyStoresSetting, entries, issuers)
	if err != nil {
		return nil, err
	}
	stores := make(api.PrivacyStores, len(subjects))
	for index, subject := range subjects {
		name := names[index]
		if previous, held := stores[subject]; held && previous != name {
			return nil, fmt.Errorf("%s entry for store %q assigns a service account to more than one store", privacyStoresSetting, name)
		}
		stores[subject] = name
	}
	return stores, nil
}

// serviceSubjects reads entries, the entries of setting, a list of the verified service-account
// tokens a route admits, each bound to one issuer of issuers, DISPATCH_OIDC_ISSUER's: a subject
// beside one bare issuer URL or none, and <subject>=<issuer name> beside named issuers, since two
// trusted clusters can each run a service account of one name. An entry naming no issuer beside
// named issuers is refused rather than given one, so no entry's issuer rests on the order of
// DISPATCH_OIDC_ISSUER. No entries answer none.
func serviceSubjects(setting string, entries []string, issuers []oidc.NamedIssuer) ([]api.ServiceSubject, error) {
	if err := serviceSubjectShapes(setting, entries); err != nil {
		return nil, err
	}
	named := len(issuers) > 0 && issuers[0].Name != ""
	var subjects []api.ServiceSubject
	for _, text := range entries {
		subject, issuer, names := strings.Cut(text, "=")
		switch {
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

// serviceSubjectShapes refuses an entry of setting with no subject, which no issuer setting could
// make right, so config check names it beside a refused DISPATCH_OIDC_ISSUER too.
func serviceSubjectShapes(setting string, entries []string) error {
	for _, text := range entries {
		if subject, _, _ := strings.Cut(text, "="); subject == "" {
			return fmt.Errorf("%s gives the entry %q no subject: write it <subject>, or <subject>=<issuer name> beside named issuers", setting, text)
		}
	}
	return nil
}
