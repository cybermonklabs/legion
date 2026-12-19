package api

// projectsDeps holds the projects module's part of Deps.
type projectsDeps struct {
	// ProjectRepositoryReaders are the verified service-account tokens that may read
	// GET /api/v2/access/projects/{key}/repositories, each a subject bound to its issuer
	// (cmd/dispatch: DISPATCH_PROJECT_REPOSITORY_READERS; readsProjectRepositories). Empty refuses
	// every caller.
	ProjectRepositoryReaders []ServiceSubject
}

// ProjectsDepsInput holds the projects module's part of DepsInput.
type ProjectsDepsInput struct {
	// ProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS. See
	// Deps.ProjectRepositoryReaders.
	ProjectRepositoryReaders []ServiceSubject
}

func newProjectsDeps(input ProjectsDepsInput) projectsDeps {
	return projectsDeps{ProjectRepositoryReaders: input.ProjectRepositoryReaders}
}
