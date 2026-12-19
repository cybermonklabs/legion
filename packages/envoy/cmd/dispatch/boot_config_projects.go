package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/principal"
)

// projectsBootConfig holds the projects module's part of bootConfig.
type projectsBootConfig struct {
	// ProjectOwnerFallback is DISPATCH_PROJECT_OWNER_FALLBACK, a lowercase email: the full member
	// the boot makes the owner of every project with no owner (projectowners.EnsureProjectOwners); empty
	// gives none, and the boot then refuses to serve while a project has no owner.
	ProjectOwnerFallback string
	// ProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS, its whitespace-separated
	// entries, each a subject bound to one of OIDCIssuers (serviceSubjects): the verified
	// service-account tokens that read a project's repositories (api.Deps.ProjectRepositoryReaders).
	// Nil, unset or blank, admits none.
	ProjectRepositoryReaders []api.ServiceSubject
}

func resolveBootProjectsCore(env settingValues, boot bootConfig) (bootConfig, error) {
	boot.ProjectOwnerFallback = strings.TrimSpace(env.get("DISPATCH_PROJECT_OWNER_FALLBACK"))
	if fallback := boot.ProjectOwnerFallback; fallback != "" {
		if err := principal.CheckPersonLogin(fallback); err != nil {
			return bootConfig{}, fmt.Errorf("DISPATCH_PROJECT_OWNER_FALLBACK must be a lowercase email, the one a full member signed in with; got a value of %d characters", len(fallback))
		}
	}
	return boot, nil
}

func resolveBootProjectsFeatures(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.ProjectRepositoryReaders, err = serviceSubjects("DISPATCH_PROJECT_REPOSITORY_READERS",
		strings.Fields(env.get("DISPATCH_PROJECT_REPOSITORY_READERS")), boot.OIDCIssuers); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func fillProjectsDepsInput(boot bootConfig, input *api.ProjectsDepsInput) {
	input.ProjectRepositoryReaders = boot.ProjectRepositoryReaders
}
