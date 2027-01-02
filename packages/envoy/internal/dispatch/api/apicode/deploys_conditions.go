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
	// DeployOlderThanCurrent is a deploy older than the program's current deploy, or one of a repository whose deploys are closed
	// to the caller.
	DeployOlderThanCurrent = Condition{"deploy older than its program's current one"}
	// DeployReceiptWriterNotGranted is an Apply receipt from a caller that is not the configured
	// recorder of the repository and program it names.
	DeployReceiptWriterNotGranted = Condition{"deploy receipt writer is not the configured recorder of the row"}
	// DeployReceiptUnprovable is an Apply receipt the server cannot take: an identifier that is no
	// canonical decimal number, an origin repository that is not the configured one, a generation
	// beside a receipt, a missing completion time, or an adoption the stored row refuses.
	DeployReceiptUnprovable = Condition{"deploy receipt unprovable"}
	// DeployReceiptKeyTaken is a durable Apply key stored with other immutable facts.
	DeployReceiptKeyTaken = Condition{"deploy receipt key stored with other facts"}
	// DeployReceiptsHeld is an Apply receipt before the deployment admits receipts.
	DeployReceiptsHeld = Condition{"deploy receipts not admitted yet"}
)
