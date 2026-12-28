package store

// The upgrade precheck's checks, in the order they run and print.
const (
	CheckWriterCensus           = "writer_census"
	CheckLegacyAgentWaits       = "legacy_agent_waits"
	CheckObsoleteHolds          = "obsolete_holds"
	CheckSuspensionPreservation = "suspension_preservation"
)

// The upgrade precheck's overall statuses.
const (
	UpgradeClean   = "clean"
	UpgradeRefused = "refused"
	UpgradeUnknown = "unknown"
)

// The statuses of one check: UpgradeClean, UpgradeRefused and UpgradeUnknown, and these two.
const (
	CheckAlreadyApplied = "already_applied"
	CheckUninitialized  = "uninitialized"
)

// The bounded error codes of an unknown precheck. Nothing else is ever printed for a failure:
// no server detail, no driver error, no connection setting.
const (
	PrecheckErrorDSNFile       = "dsn_file"
	PrecheckErrorDSNInvalid    = "dsn_invalid"
	PrecheckErrorConnect       = "connect"
	PrecheckErrorPermission    = "permission"
	PrecheckErrorTimeout       = "timeout"
	PrecheckErrorSchema        = "schema"
	PrecheckErrorQuery         = "query"
	PrecheckErrorWriterUnknown = "writer_unknown"
)

// The history of a lossy suspension migration: not yet applied, or applied with no capture of
// what it lost.
const (
	HistoryNotApplied  = "not_applied"
	HistoryUnavailable = "unavailable_history"
)

// UpgradePrecheck is what `legion store precheck` prints and what the daemon's boot reads before
// its first pending migration. Its field order is the printed key order.
type UpgradePrecheck struct {
	Status             string              `json:"status"`
	Checks             []UpgradeCheck      `json:"checks"`
	Findings           []UpgradeFinding    `json:"findings"`
	Error              *string             `json:"error"`
	SuspensionVersions []SuspensionVersion `json:"suspension_versions"`
	Reported           []UpgradeNote       `json:"reported"`
}

// UpgradeCheck is one check's outcome. Its code, which is never printed, is the error code of an
// unknown or uninitialized check.
type UpgradeCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	code   string
}

// Code is the error code of an unknown or uninitialized check, and "" for any other.
func (c UpgradeCheck) Code() string { return c.code }

// UpgradeFinding is one condition that refuses the upgrade: the migration it stops or loses data
// in (0 for the writer census), how many rows meet it, and their issues in key order. Projects
// names the other projects a writer census finding found. Claims names each row of a class that
// gives each of its rows a reason (claim.retired.stop_marked), with that reason.
type UpgradeFinding struct {
	Migration int64                `json:"migration"`
	Condition string               `json:"condition"`
	Rows      int64                `json:"rows"`
	Issues    []string             `json:"issues"`
	Projects  []string             `json:"projects,omitempty"`
	Claims    []UpgradeClaimReason `json:"claims,omitempty"`
}

// UpgradeNote is a class of rows the upgrade rewrites or deletes without losing stored work, or
// the out-of-workflow rows of a class that does. It never refuses; it shows what the boot will
// restart or drop. Claims is as UpgradeFinding's.
type UpgradeNote struct {
	Migration     int64                `json:"migration"`
	Condition     string               `json:"condition"`
	Rows          int64                `json:"rows"`
	Issues        []string             `json:"issues"`
	OutOfWorkflow bool                 `json:"out_of_workflow"`
	Claims        []UpgradeClaimReason `json:"claims,omitempty"`
}

// UpgradeClaimReason is one claim a class counts and the reason the class gives it.
type UpgradeClaimReason struct {
	Token  string `json:"token"`
	Issue  string `json:"issue"`
	Role   string `json:"role"`
	Reason string `json:"reason"`
}

// SuspensionVersion is one lossy suspension migration: whether the store records it, and the
// history of what it rewrote.
type SuspensionVersion struct {
	Migration int64  `json:"migration"`
	Applied   bool   `json:"applied"`
	History   string `json:"history"`
}

// UpgradePrecheckFailure is the precheck of a store that could not be read at all: every check
// unknown with code, no finding, no suspension version and no note.
func UpgradePrecheckFailure(code string) UpgradePrecheck {
	checks := make([]UpgradeCheck, 0, 4)
	for _, name := range []string{CheckWriterCensus, CheckLegacyAgentWaits, CheckObsoleteHolds, CheckSuspensionPreservation} {
		checks = append(checks, UpgradeCheck{Name: name, Status: UpgradeUnknown, code: code})
	}
	return UpgradePrecheck{
		Status:             UpgradeUnknown,
		Checks:             checks,
		Findings:           []UpgradeFinding{},
		Error:              &code,
		SuspensionVersions: []SuspensionVersion{},
		Reported:           []UpgradeNote{},
	}
}

// Stops answers whether the precheck holds the upgrade back: any status but clean.
func (r UpgradePrecheck) Stops() bool { return r.Status != UpgradeClean }
