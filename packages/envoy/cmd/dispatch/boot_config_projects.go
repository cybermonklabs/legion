package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/principal"
)

type projectsBootConfig struct {
	ProjectOwnerFallback     string
	Admins                   []string
	AccessAccounts           []core.ServiceSubject
	PrivacyStores            core.PrivacyStores
	PrivateSwitch            bool
	ProjectRepositoryReaders []core.ServiceSubject
	SessionMoveConsumers     []core.ServiceSubject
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
	// A missing or invalid issuer must not mask a list entry with no subject.
	readers := strings.Fields(env.get("DISPATCH_PROJECT_REPOSITORY_READERS"))
	if issuersJudged {
		boot.ProjectRepositoryReaders, err = serviceSubjects("DISPATCH_PROJECT_REPOSITORY_READERS", readers, boot.OIDCIssuers)
	} else {
		err = serviceSubjectShapes("DISPATCH_PROJECT_REPOSITORY_READERS", readers)
	}
	problems.invalid("DISPATCH_PROJECT_REPOSITORY_READERS", err)
	consumers := strings.Fields(env.get("DISPATCH_SESSION_MOVE_CONSUMERS"))
	if issuersJudged {
		boot.SessionMoveConsumers, err = serviceSubjects("DISPATCH_SESSION_MOVE_CONSUMERS", consumers, boot.OIDCIssuers)
	} else {
		err = serviceSubjectShapes("DISPATCH_SESSION_MOVE_CONSUMERS", consumers)
	}
	problems.invalid("DISPATCH_SESSION_MOVE_CONSUMERS", err)
	var accessAccounts []string
	for entry := range strings.SplitSeq(env.get("DISPATCH_ACCESS_ACCOUNTS"), ",") {
		if subject := strings.TrimSpace(entry); subject != "" {
			accessAccounts = append(accessAccounts, subject)
		}
	}
	if issuersJudged {
		boot.AccessAccounts, err = serviceSubjects("DISPATCH_ACCESS_ACCOUNTS", accessAccounts, boot.OIDCIssuers)
	} else {
		err = serviceSubjectShapes("DISPATCH_ACCESS_ACCOUNTS", accessAccounts)
	}
	problems.invalid("DISPATCH_ACCESS_ACCOUNTS", err)
	boot.PrivacyStores, err = privacyStores(env.get(privacyStoresSetting), boot.OIDCIssuers, issuersJudged)
	problems.invalid(privacyStoresSetting, err)
	storesListed := err != nil || !issuersJudged || len(boot.PrivacyStores) > 0
	boot.PrivateSwitch, err = strictOnOffSetting(env, privateSwitchSetting)
	if boot.PrivateSwitch && !storesListed {
		err = fmt.Errorf("%s=on needs a store in %s: a project is private only once each listed store has closed its readers", privateSwitchSetting, privacyStoresSetting)
	}
	problems.invalid(privateSwitchSetting, err)
	boot.ExclusionRosterReaders, err = exclusionRosterReaders(env.get("DISPATCH_EXCLUSION_ROSTER_READERS"))
	problems.invalid("DISPATCH_EXCLUSION_ROSTER_READERS", err)
	return boot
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
