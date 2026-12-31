package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/oidc"
)

const privacyStoresSetting = "DISPATCH_PRIVACY_STORES"

func commaDelimitedServiceEntries(setting, raw string) ([]string, error) {
	if !strings.HasPrefix(strings.TrimSpace(raw), "[") {
		return strings.Split(raw, ","), nil
	}
	var entries []string
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, fmt.Errorf("%s must be a comma-separated list or a JSON array of strings", setting)
	}
	for i, entry := range entries {
		if strings.TrimSpace(entry) == "" {
			return nil, fmt.Errorf("%s JSON array entry %d is empty", setting, i+1)
		}
	}
	return entries, nil
}

func privacyStores(raw string, issuers []oidc.NamedIssuer, issuersJudged, awsConfigured bool) (core.PrivacyStores, error) {
	items, err := commaDelimitedServiceEntries(privacyStoresSetting, raw)
	if err != nil {
		return nil, err
	}
	var names, entries []string
	for index, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, entry, found := strings.Cut(item, "/")
		entry = strings.TrimSpace(entry)
		if !found || name == "" || name == "." || name == ".." || strings.ContainsAny(name, " \t\r\n%?#") || entry == "" || strings.HasPrefix(entry, "=") {
			return nil, fmt.Errorf("%s entry %d must be <store>/<subject> or <store>/<subject>=<issuer name>; use a JSON array for entries containing a comma", privacyStoresSetting, index+1)
		}
		names, entries = append(names, name), append(entries, entry)
	}
	if len(entries) == 0 || !issuersJudged {
		return nil, nil
	}
	subjects, err := serviceSubjects(privacyStoresSetting, entries, issuers, awsConfigured)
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

func serviceSubjects(setting string, entries []string, issuers []oidc.NamedIssuer, awsConfigured bool) ([]core.ServiceSubject, error) {
	if err := serviceSubjectShapes(setting, entries); err != nil {
		return nil, err
	}
	named := len(issuers) > 0 && issuers[0].Name != ""
	var subjects []core.ServiceSubject
	for _, text := range entries {
		if strings.HasPrefix(text, "arn:") {
			if !awsConfigured || !awsoidc.ValidRoleARN(text) {
				return nil, fmt.Errorf("%s requires an exact IAM role ARN for callers of %s; use a JSON array in comma-separated settings for ARNs containing a comma", setting, dispatchAWSIssuer)
			}
			subjects = append(subjects, core.ServiceSubject{Issuer: dispatchAWSServiceIssuer, Subject: text})
			continue
		}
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
