package apicode

var (
	// DeployInputInvalid is a deploy's repository, program, commit or deployed_at that the record
	// does not take, or a list of deploys whose repository is no owner/repo (recordDeploy,
	// currentDeploysIn).
	DeployInputInvalid = Condition{"deploy input invalid"}
	// DeployRecorderRowNotGranted is a deploy-only credential writing outside its assigned rows.
	DeployRecorderRowNotGranted = Condition{"deploy recorder is not granted the requested repository and program"}
	// DeployCommitAbsent is a deploy of a commit GitHub proves its repository does not hold.
	DeployCommitAbsent = Condition{"deploy commit absent from its repository"}
	// DeployOlderThanCurrent is a deploy older than the program's current deploy.
	DeployOlderThanCurrent = Condition{"deploy older than its program's current one"}
)
