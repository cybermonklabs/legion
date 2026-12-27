package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/oidc"
)

func commaEntries(raw string) []string {
	var entries []string
	for _, entry := range strings.Split(raw, ",") {
		if value := strings.TrimSpace(entry); value != "" {
			entries = append(entries, value)
		}
	}
	return entries
}

func projectVisibilityReaders(raw string, issuers []oidc.NamedIssuer) ([]api.ServiceSubject, error) {
	entries := commaEntries(raw)
	if len(entries) == 0 {
		return nil, nil
	}
	if len(issuers) == 0 || issuers[0].Name == "" {
		return nil, fmt.Errorf("%s requires named DISPATCH_OIDC_ISSUER entries", projectVisibilityReadersSetting)
	}
	return serviceSubjects(projectVisibilityReadersSetting, entries, issuers)
}

func knownIssuerAlias(issuers []oidc.NamedIssuer, name string) bool {
	return name != "" && slices.ContainsFunc(issuers, func(issuer oidc.NamedIssuer) bool { return issuer.Name == name })
}

func stsIssuerAliases(raw string, issuers []oidc.NamedIssuer) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var names []string
	for index, entry := range strings.Split(raw, ",") {
		name := strings.TrimSpace(entry)
		if !knownIssuerAlias(issuers, name) || slices.Contains(names, name) {
			return nil, fmt.Errorf("%s entry %d must name a distinct configured nonempty issuer alias", oidcSTSIssuersSetting, index+1)
		}
		names = append(names, name)
	}
	return names, nil
}

func issuerSockets(raw string, issuers []oidc.NamedIssuer) (map[string]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	paths := make(map[string]string)
	for index, entry := range strings.Split(raw, ",") {
		name, path, found := strings.Cut(strings.TrimSpace(entry), "=")
		if !found || !knownIssuerAlias(issuers, name) || !filepath.IsAbs(path) || strings.ContainsRune(path, '\x00') {
			return nil, fmt.Errorf("%s entry %d must be <configured issuer alias>=<absolute socket path>", oidcIssuerSocketsSetting, index+1)
		}
		for _, issuer := range issuers {
			if issuer.Name != name {
				continue
			}
			if _, duplicate := paths[issuer.URL]; duplicate {
				return nil, fmt.Errorf("%s entry %d repeats an issuer alias", oidcIssuerSocketsSetting, index+1)
			}
			paths[issuer.URL] = path
		}
	}
	return paths, nil
}

func collectProjectVisibility(env settingValues, boot *bootConfig, problems *settingProblems, issuersJudged bool) {
	var err error
	if issuersJudged {
		boot.ProjectVisibilityReaders, err = projectVisibilityReaders(env.get(projectVisibilityReadersSetting), boot.OIDCIssuers)
		problems.invalid(projectVisibilityReadersSetting, err)
		if err == nil && len(boot.ProjectVisibilityReaders) > 0 && boot.OIDCAudience != "" && boot.OIDCAudience != "envoy-dispatch" {
			problems.invalid("DISPATCH_OIDC_AUDIENCE", fmt.Errorf("%s requires DISPATCH_OIDC_AUDIENCE=envoy-dispatch", projectVisibilityReadersSetting))
		}
		boot.OIDCSTSIssuers, err = stsIssuerAliases(env.get(oidcSTSIssuersSetting), boot.OIDCIssuers)
		problems.invalid(oidcSTSIssuersSetting, err)
		boot.OIDCIssuerSockets, err = issuerSockets(env.get(oidcIssuerSocketsSetting), boot.OIDCIssuers)
		problems.invalid(oidcIssuerSocketsSetting, err)
	} else {
		problems.invalid(projectVisibilityReadersSetting,
			serviceSubjectShapes(projectVisibilityReadersSetting, commaEntries(env.get(projectVisibilityReadersSetting))))
	}
	boot.ProjectVisibilitySocket = strings.TrimSpace(env.get(projectVisibilitySocketSetting))
	if boot.ProjectVisibilitySocket != "" {
		switch {
		case !filepath.IsAbs(boot.ProjectVisibilitySocket) || strings.ContainsRune(boot.ProjectVisibilitySocket, '\x00'):
			problems.invalid(projectVisibilitySocketSetting, fmt.Errorf("%s must be an absolute Unix socket path", projectVisibilitySocketSetting))
		case len(commaEntries(env.get(projectVisibilityReadersSetting))) == 0:
			problems.invalid(projectVisibilitySocketSetting, fmt.Errorf("%s requires %s", projectVisibilitySocketSetting, projectVisibilityReadersSetting))
		}
	}
}
