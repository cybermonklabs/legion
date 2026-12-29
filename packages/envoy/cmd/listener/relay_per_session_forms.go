package main

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func edgeFormVerdict(repositories *edgeRepositories, projects []string, scope copyScope) frameVerdict {
	if !scope.ownForm() {
		return frameDrops(withheldAnotherSessionForm)
	}
	return perSessionFormVerdict(repositories, projects, scope.form.Kind, scope.subject, scope.text.Data)
}

func perSessionFormVerdict(repositories *edgeRepositories, projects []string, kind contracts.PerSessionFormKind, subject string, data []byte) frameVerdict {
	switch kind {
	case contracts.PerSessionFormBrokerWake:
		return framePasses()
	case contracts.PerSessionFormMergeState:
		if repositories == nil {
			return frameAnswerUnknownVerdict()
		}
		return repositories.relayVerdict(projects, subject, data)
	}
	if project, _, _ := contracts.SubjectProject(subject); project != contracts.NoProject && !slices.Contains(projects, project) {
		return frameDrops(withheldProjectNotHeld)
	}
	return framePasses()
}
