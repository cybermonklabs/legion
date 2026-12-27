package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	privacyStoresSetting    = "DISPATCH_PRIVACY_STORES"
	listenerAccountsSetting = "DISPATCH_LISTENER_ACCOUNTS"
)

func privacyStores(raw string, issuers []oidc.NamedIssuer, issuersJudged bool) (api.PrivacyStores, error) {
	return namedServiceSubjects(privacyStoresSetting, "store", raw, issuers, issuersJudged)
}

func listenerAccounts(raw string, issuers []oidc.NamedIssuer, issuersJudged bool) (api.ListenerAccounts, error) {
	return namedServiceSubjects(listenerAccountsSetting, "machine id", raw, issuers, issuersJudged)
}

func namedServiceSubjects(
	setting, kind, raw string, issuers []oidc.NamedIssuer, issuersJudged bool,
) (map[api.ServiceSubject]string, error) {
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
			return nil, fmt.Errorf("%s entry %d must be <%s>/<subject> or <%s>/<subject>=<issuer name>", setting, index+1, kind, kind)
		}
		names, entries = append(names, name), append(entries, entry)
	}
	if len(entries) == 0 || !issuersJudged {
		return nil, nil
	}
	subjects, err := serviceSubjects(setting, entries, issuers)
	if err != nil {
		return nil, err
	}
	named := make(map[api.ServiceSubject]string, len(subjects))
	for index, subject := range subjects {
		name := names[index]
		if previous, held := named[subject]; held && previous != name {
			return nil, fmt.Errorf("%s entry for %s %q assigns a service account to more than one %s", setting, kind, name, kind)
		}
		named[subject] = name
	}
	return named, nil
}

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

func serviceSubjectShapes(setting string, entries []string) error {
	for _, text := range entries {
		if subject, _, _ := strings.Cut(text, "="); subject == "" {
			return fmt.Errorf("%s gives the entry %q no subject: write it <subject>, or <subject>=<issuer name> beside named issuers", setting, text)
		}
	}
	return nil
}
