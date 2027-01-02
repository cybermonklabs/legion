package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/privateprojects"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	privacyStoresSetting     = "DISPATCH_PRIVACY_STORES"
	switchConfirmedBySetting = "DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY"
)

func privacyStores(raw string, issuers []oidc.NamedIssuer, issuersJudged bool) (core.PrivacyStores, error) {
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
	if len(entries) == 0 {
		return nil, nil
	}
	if !issuersJudged {
		return nil, refusedUnderEveryIssuer(entries, func(issuers []oidc.NamedIssuer) error {
			_, err := assignedStores(names, entries, issuers)
			return err
		})
	}
	return assignedStores(names, entries, issuers)
}

func assignedStores(names, entries []string, issuers []oidc.NamedIssuer) (core.PrivacyStores, error) {
	subjects, err := serviceSubjects(privacyStoresSetting, entries, issuers)
	if err != nil {
		return nil, err
	}
	stores := make(core.PrivacyStores, len(subjects))
	for index, subject := range subjects {
		name := names[index]
		if previous, held := stores[subject]; held && previous != name {
			return nil, fmt.Errorf("%s entry for store %q assigns a service account to more than one store", privacyStoresSetting, name)
		}
		stores[subject] = name
	}
	return stores, nil
}

func switchWaitsForSessionDatabases(confirmedBy string, stores core.PrivacyStores) (bool, error) {
	switch strings.TrimSpace(confirmedBy) {
	case privateprojects.SessionDatabases:
		return true, nil
	case "":
		return slices.Contains(slices.Collect(maps.Values(stores)), privateprojects.SessionDatabases), nil
	default:
		return false, fmt.Errorf("invalid %s: a switch to private can wait for the store %s alone, and the setting names another", switchConfirmedBySetting, privateprojects.SessionDatabases)
	}
}

func judgedServiceSubjects(setting string, entries []string, issuers []oidc.NamedIssuer, issuersJudged bool) ([]core.ServiceSubject, error) {
	if !issuersJudged {
		return nil, refusedUnderEveryIssuer(entries, func(issuers []oidc.NamedIssuer) error {
			_, err := serviceSubjects(setting, entries, issuers)
			return err
		})
	}
	return serviceSubjects(setting, entries, issuers)
}

func refusedUnderEveryIssuer(entries []string, judge func([]oidc.NamedIssuer) error) error {
	var bareIssuer, issuersOfEveryNameUsed []oidc.NamedIssuer
	if judge(bareIssuer) == nil {
		return nil
	}
	for _, text := range entries {
		_, name, _ := strings.Cut(text, "=")
		parsed, err := oidc.ParseNamedIssuers("DISPATCH_OIDC_ISSUER", name+"=https://issuer.example")
		anIssuerCanHaveTheName := err == nil && parsed[0].Name == name
		if anIssuerCanHaveTheName {
			issuersOfEveryNameUsed = append(issuersOfEveryNameUsed, parsed[0])
		}
	}
	return judge(issuersOfEveryNameUsed)
}

func serviceSubjects(setting string, entries []string, issuers []oidc.NamedIssuer) ([]core.ServiceSubject, error) {
	if err := serviceSubjectShapes(setting, entries); err != nil {
		return nil, err
	}
	named := len(issuers) > 0 && issuers[0].Name != ""
	var subjects []core.ServiceSubject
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
		subjects = append(subjects, core.ServiceSubject{Issuer: issuer, Subject: subject})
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
