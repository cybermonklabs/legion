package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/principal"
)

type projectsBootConfig struct {
	ProjectOwnerFallback     string
	Admins                   []string
	AccessAccounts           []core.ServiceSubject
	PrivacyStores            core.PrivacyStores
	PrivateSwitch            []string
	ProjectRepositoryReaders []core.ServiceSubject
	SessionMoveConsumers     []core.ServiceSubject
	SessionMoveLegacy        core.SessionMoveLegacy
	ExclusionRosterReaders   map[string]string
}

func collectBootProjectsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.ProjectOwnerFallback = strings.TrimSpace(env.get("DISPATCH_PROJECT_OWNER_FALLBACK"))
	if fallback := boot.ProjectOwnerFallback; fallback != "" {
		if err := principal.CheckPersonLogin(fallback); err != nil {
			problems.invalid("DISPATCH_PROJECT_OWNER_FALLBACK", fmt.Errorf("DISPATCH_PROJECT_OWNER_FALLBACK must be a lowercase email, the one a full member signed in with; got a value of %d characters", len(fallback)))
		}
	}
	var err error
	boot.Admins, err = adminsSetting(env)
	problems.invalid("DISPATCH_ADMINS", err)
	return boot
}

func adminsSetting(env settingValues) ([]string, error) {
	var admins []string
	for i, entry := range strings.Split(env.get("DISPATCH_ADMINS"), ",") {
		email := strings.TrimSpace(entry)
		if email == "" {
			continue
		}
		if err := principal.CheckPersonLogin(email); err != nil {
			return nil, fmt.Errorf("DISPATCH_ADMINS must be a comma-separated list of lowercase emails; entry %d is not one", i+1)
		}
		if !slices.Contains(admins, email) {
			admins = append(admins, email)
		}
	}
	return admins, nil
}

func collectBootProjectsFeatures(env settingValues, boot bootConfig, issuersJudged bool, problems *settingProblems) bootConfig {
	var err error
	readers := strings.Fields(env.get("DISPATCH_PROJECT_REPOSITORY_READERS"))
	boot.ProjectRepositoryReaders, err = judgedServiceSubjects("DISPATCH_PROJECT_REPOSITORY_READERS", readers, boot.OIDCIssuers, issuersJudged)
	problems.invalid("DISPATCH_PROJECT_REPOSITORY_READERS", err)
	consumers := strings.Fields(env.get("DISPATCH_SESSION_MOVE_CONSUMERS"))
	boot.SessionMoveConsumers, err = judgedServiceSubjects("DISPATCH_SESSION_MOVE_CONSUMERS", consumers, boot.OIDCIssuers, issuersJudged)
	problems.invalid("DISPATCH_SESSION_MOVE_CONSUMERS", err)
	var accessAccounts []string
	for entry := range strings.SplitSeq(env.get("DISPATCH_ACCESS_ACCOUNTS"), ",") {
		if subject := strings.TrimSpace(entry); subject != "" {
			accessAccounts = append(accessAccounts, subject)
		}
	}
	boot.AccessAccounts, err = judgedServiceSubjects("DISPATCH_ACCESS_ACCOUNTS", accessAccounts, boot.OIDCIssuers, issuersJudged)
	problems.invalid("DISPATCH_ACCESS_ACCOUNTS", err)
	boot.PrivacyStores, err = privacyStores(env.get(privacyStoresSetting), boot.OIDCIssuers, issuersJudged)
	problems.invalid(privacyStoresSetting, err)
	boot.SessionMoveLegacy = sessionMoveLegacySettings(env, boot, issuersJudged, problems)
	boot.PrivateSwitch, err = projectKeyList(env, "DISPATCH_PRIVATE_SWITCH")
	problems.invalid("DISPATCH_PRIVATE_SWITCH", err)
	if len(boot.PrivateSwitch) > 0 && boot.NATSCredential.StaticUser() {
		seed := boot.NATSCredential.SeedVariable
		problems.group("conflict", fmt.Errorf("DISPATCH_PRIVATE_SWITCH names a project, and %s makes Dispatch a static NATS user, whose grant writes no list of private projects for Envoy", seed),
			"DISPATCH_PRIVATE_SWITCH", seed)
	}
	boot.ExclusionRosterReaders, err = exclusionRosterReaders(env.get("DISPATCH_EXCLUSION_ROSTER_READERS"))
	problems.invalid("DISPATCH_EXCLUSION_ROSTER_READERS", err)
	return boot
}

const (
	sessionMoveLegacyWatchSetting   = "DISPATCH_SESSION_MOVE_LEGACY_WATCH"
	sessionMoveLegacyAccountSetting = "DISPATCH_SESSION_MOVE_LEGACY_ACCOUNT"
)

func sessionMoveLegacySettings(env settingValues, boot bootConfig, issuersJudged bool, problems *settingProblems) core.SessionMoveLegacy {
	watchEntries := strings.Fields(env.get(sessionMoveLegacyWatchSetting))
	account := strings.TrimSpace(env.get(sessionMoveLegacyAccountSetting))
	if len(watchEntries) == 0 && account == "" {
		return core.SessionMoveLegacy{}
	}
	switch {
	case account == "":
		problems.add(sessionMoveLegacyAccountSetting, "required",
			errors.New(sessionMoveLegacyAccountSetting+" is required when "+sessionMoveLegacyWatchSetting+" is set"))
	case !cipheroauth.IsAccountSubject(account):
		problems.invalid(sessionMoveLegacyAccountSetting,
			errors.New(sessionMoveLegacyAccountSetting+" must be one Kubernetes account: system:serviceaccount:<namespace>:<name>"))
	}
	if boot.RoleFront.Enforced() && len(watchEntries) == 0 && account == "\x00" {
		if problems.has(sessionMoveLegacyAccountSetting) {
			return core.SessionMoveLegacy{}
		}
		return core.SessionMoveLegacy{Account: account}
	}
	switch {
	case len(watchEntries) == 0:
		problems.add(sessionMoveLegacyWatchSetting, "required",
			errors.New(sessionMoveLegacyWatchSetting+" is required when "+sessionMoveLegacyAccountSetting+" is set"))
		return core.SessionMoveLegacy{}
	case len(watchEntries) != 1:
		problems.invalid(sessionMoveLegacyWatchSetting,
			errors.New(sessionMoveLegacyWatchSetting+" must name one service-account subject and its issuer"))
		return core.SessionMoveLegacy{}
	}
	_, issuer, _ := strings.Cut(watchEntries[0], "=")
	if issuer == "" {
		problems.invalid(sessionMoveLegacyWatchSetting,
			errors.New(sessionMoveLegacyWatchSetting+" must include a named issuer: <subject>=<issuer name>"))
		return core.SessionMoveLegacy{}
	}
	if boot.RoleFront.Enforced() {
		_, err := judgedServiceSubjects(sessionMoveLegacyWatchSetting, watchEntries, nil, false)
		problems.invalid(sessionMoveLegacyWatchSetting, err)
		if err != nil || problems.has(sessionMoveLegacyAccountSetting) {
			return core.SessionMoveLegacy{}
		}
		return core.SessionMoveLegacy{Account: account}
	}
	if !issuersJudged {
		problems.invalid(sessionMoveLegacyWatchSetting, serviceSubjectShapes(sessionMoveLegacyWatchSetting, watchEntries))
		return core.SessionMoveLegacy{}
	}
	watch, err := serviceSubjects(sessionMoveLegacyWatchSetting, watchEntries, boot.OIDCIssuers)
	if err != nil {
		problems.invalid(sessionMoveLegacyWatchSetting, err)
		return core.SessionMoveLegacy{}
	}
	if !slices.Contains(boot.SessionMoveConsumers, watch[0]) {
		if !problems.has("DISPATCH_SESSION_MOVE_CONSUMERS") {
			problems.invalid(sessionMoveLegacyWatchSetting,
				errors.New(sessionMoveLegacyWatchSetting+" must match an entry in DISPATCH_SESSION_MOVE_CONSUMERS"))
		}
		return core.SessionMoveLegacy{}
	}
	if problems.has(sessionMoveLegacyAccountSetting) {
		return core.SessionMoveLegacy{}
	}
	return core.SessionMoveLegacy{Watch: watch[0], Account: account}
}

var rosterServiceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func exclusionRosterReaders(value string) (map[string]string, error) {
	const setting = "DISPATCH_EXCLUSION_ROSTER_READERS"
	readers := make(map[string]string)
	for i, entry := range strings.Fields(value) {
		project, service, found := strings.Cut(entry, "=")
		if !found || !projectKeyPattern.MatchString(project) || !rosterServiceName.MatchString(service) {
			return nil, fmt.Errorf("%s entry %d must be PROJECT=service", setting, i+1)
		}
		if readers[project] != "" {
			return nil, fmt.Errorf("%s repeats a project at entry %d", setting, i+1)
		}
		readers[project] = service
	}
	return readers, nil
}
