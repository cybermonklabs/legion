package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
)

func edgeFormVerdict(repositories *edgeRepositories, projects []string, scope copyScope) frameVerdict {
	if !scope.ownForm() {
		return frameDrops(withheldAnotherSessionForm)
	}
	switch scope.form.Kind {
	case contracts.PerSessionFormBrokerWake:
		return framePasses()
	case contracts.PerSessionFormMergeState:
		if repositories == nil {
			return frameAnswerUnknownVerdict()
		}
		return repositories.relayVerdict(projects, scope.subject, scope.data)
	}
	if project, _, _ := contracts.SubjectProject(scope.subject); project != contracts.NoProject && !slices.Contains(projects, project) {
		return frameDrops(withheldProjectNotHeld)
	}
	return framePasses()
}
