package apicode

var (
	// SpecReadCommitInvalid is a read of a commit's spec check results, or of the CI runs Dispatch
	// read for them, whose commit is absent or no commit id (GET
	// /api/v2/projects/{key}/spec-check-results and /spec-check-run-reads), answered INVALID_QUERY.
	SpecReadCommitInvalid = Condition{"spec read commit invalid"}
	// CredentialNotAResultsToken is a write of a spec check's result by another credential than a CI
	// job's results token.
	CredentialNotAResultsToken = Condition{"credential is no results token"}
	// ResultCommitNotTheRuns is a result for another commit than the one the token's run tested.
	ResultCommitNotTheRuns = Condition{"result commit is not the run's"}
	// RunRepositoryNotTheProjects is a run of a repository that is not the project's default one.
	RunRepositoryNotTheProjects = Condition{"run repository is not the project's default"}
	// CheckRunOfAnotherCommit is a token whose check run Dispatch recorded at another commit.
	CheckRunOfAnotherCommit = Condition{"check run is of another commit than the run's"}
	// CheckRunUnrecorded is a token whose check run Dispatch holds no readable record of.
	CheckRunUnrecorded = Condition{"check run has no readable record"}
	// SpecFilesProblematic is a commit whose spec files the graph logic refuses.
	SpecFilesProblematic = Condition{"spec files hold problems"}
	// CheckNotInSpecFiles is a check the spec files at the run's commit do not hold.
	CheckNotInSpecFiles = Condition{"check not in the spec files"}
	// CheckRunNotTheChecksJob is a check run the run's workflow file does not show to be a run of
	// the check's job.
	CheckRunNotTheChecksJob = Condition{"check run is no run of the check's job"}
	// WorkflowFileUnshown is a run's workflow file whose read GitHub answers 403 or 404.
	WorkflowFileUnshown = Condition{"workflow file not shown to the App"}
)
