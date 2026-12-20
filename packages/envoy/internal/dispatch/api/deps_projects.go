package api

type projectsDeps struct {
	// ProjectRepositoryReaders are the verified service-account tokens that may read
	// GET /api/v2/access/projects/{key}/repositories, each a subject bound to its issuer
	// (cmd/dispatch: DISPATCH_PROJECT_REPOSITORY_READERS; readsProjectRepositories). Empty refuses
	// every caller.
	ProjectRepositoryReaders []ServiceSubject
}

type ProjectsDepsInput struct {
	// ProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS. See
	// Deps.ProjectRepositoryReaders.
	ProjectRepositoryReaders []ServiceSubject
}
