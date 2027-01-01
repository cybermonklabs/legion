package apicode

// The conditions of a record of an agent failure of an issue (POST /api/v2/issues/{key}/role-failures).
var (
	// RoleFailureInvalid is an agent failure whose kind, role, task, session, cause, detail, launch
	// or time is outside its form (InvalidBody).
	RoleFailureInvalid = Condition{"agent failure outside its form"}
	// RoleFailureAmbiguousTask is an older failure record that does not identify exactly one task launch.
	RoleFailureAmbiguousTask = Condition{"agent failure needs its task launch binding"}
	// RoleFailureNotTheDaemon is an agent failure that any writer but the Legion daemon of the
	// issue's project sends (StepWriter).
	RoleFailureNotTheDaemon = Condition{"agent failure from another than the issue's daemon"}
)
