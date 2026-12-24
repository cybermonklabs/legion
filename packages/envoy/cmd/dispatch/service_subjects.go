package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/oidc"
)

func privacyStoreEntries(raw string) (names, entries []string, err error) {
	stores := map[api.ServiceSubject]string{}
	for index, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, entry, found := strings.Cut(item, "/")
		entry = strings.TrimSpace(entry)
		account, _ := serviceSubjectOf(entry)
		if !found || name == "" || name == "." || name == ".." || strings.ContainsAny(name, " \t\r\n%?#") || strings.TrimSpace(account.Subject) == "" {
			return nil, nil, fmt.Errorf("%s entry %d must be <store>/<subject> or <store>/<subject>=<issuer name>", privacyStoresSetting, index+1)
		}
		if err := issuerReferenceShape(privacyStoresSetting, entry); err != nil {
			return nil, nil, err
		}
		if previous, held := stores[account]; held && previous != name {
			return nil, nil, fmt.Errorf("%s entry for store %q assigns a service account to more than one store", privacyStoresSetting, name)
		}
		stores[account] = name
		names, entries = append(names, name), append(entries, entry)
	}
	return names, entries, nil
}

func privacyStores(names, entries []string, issuers []oidc.NamedIssuer) (api.PrivacyStores, error) {
	subjects, err := serviceSubjects(privacyStoresSetting, entries, issuers)
	if err != nil {
		return nil, err
	}
	stores := make(api.PrivacyStores, len(subjects))
	for index, subject := range subjects {
		stores[subject] = names[index]
	}
	return stores, nil
}

func serviceSubjects(setting string, entries []string, issuers []oidc.NamedIssuer) ([]api.ServiceSubject, error) {
	if err := serviceSubjectShapes(setting, entries); err != nil {
		return nil, err
	}
	named := len(issuers) > 0 && issuers[0].Name != ""
	var subjects []api.ServiceSubject
	for _, text := range entries {
		account, names := serviceSubjectOf(text)
		issuer := account.Issuer
		switch {
		case names && !named:
			return nil, fmt.Errorf("%s names the issuer of the entry %q, but DISPATCH_OIDC_ISSUER is unset or one bare issuer URL, which has no name: name its issuers as <name>=<issuer URL> entries, or name none here", setting, text)
		case !names && named:
			return nil, fmt.Errorf("%s gives the entry %q no issuer, but DISPATCH_OIDC_ISSUER names its issuers, %s: write it <subject>=<issuer name>, since two trusted clusters can each run a service account of one name", setting, text, oidc.IssuerNames(issuers))
		case names && !slices.ContainsFunc(issuers, func(held oidc.NamedIssuer) bool { return held.Name == issuer }):
			return nil, fmt.Errorf("%s names the issuer %q in the entry %q, which DISPATCH_OIDC_ISSUER does not hold: its issuers are %s", setting, issuer, text, oidc.IssuerNames(issuers))
		}
		subjects = append(subjects, account)
	}
	return subjects, nil
}

func serviceSubjectShapes(setting string, entries []string) error {
	for _, text := range entries {
		if account, _ := serviceSubjectOf(text); account.Subject == "" {
			return fmt.Errorf("%s gives the entry %q no subject: write it <subject>, or <subject>=<issuer name> beside named issuers", setting, text)
		}
		if err := issuerReferenceShape(setting, text); err != nil {
			return err
		}
	}
	return nil
}

// serviceSubjectOf is the account an entry names, as authorization compares it: its subject and
// its issuer name, each as written; named reports whether the entry names an issuer.
func serviceSubjectOf(entry string) (account api.ServiceSubject, named bool) {
	subject, issuer, named := strings.Cut(entry, "=")
	return api.ServiceSubject{Issuer: issuer, Subject: subject}, named
}

// issuerReferenceShape refuses an entry that names an issuer outside the issuer-name form: no
// value of DISPATCH_OIDC_ISSUER holds such a name, so the entry is refused by its own value.
func issuerReferenceShape(setting, entry string) error {
	if account, named := serviceSubjectOf(entry); named && !oidc.IsIssuerName(account.Issuer) {
		return fmt.Errorf("%s names the issuer %q in the entry %q, which is no issuer's name: a name in DISPATCH_OIDC_ISSUER is lowercase letters, digits and hyphens, at most 64", setting, account.Issuer, entry)
	}
	return nil
}
