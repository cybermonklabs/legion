package apicode

var (
	// RUMIntakeUnnamed is a RUM batch sent to a server that names no RUM intake.
	RUMIntakeUnnamed = shared("rum intake not configured", RUMDisabled)
	// RUMTargetInvalid is a RUM batch whose ddforward is missing, given twice or names another place
	// than the intake.
	RUMTargetInvalid = Condition{"rum batch names no target of the intake"}
	// RUMBatchUnreadable is a RUM batch that the server could not read to its end.
	RUMBatchUnreadable = Condition{"rum batch unreadable"}
	// RUMBatchRefused is a RUM batch that the intake refused.
	RUMBatchRefused = shared("rum batch refused by the intake", RUMIntakeRefused)
	// RUMIntakeUnreached is a RUM batch that the intake did not answer.
	RUMIntakeUnreached = shared("rum intake did not answer", RUMIntakeUnavailable)
)
