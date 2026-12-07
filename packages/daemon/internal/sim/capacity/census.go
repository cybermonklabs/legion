package capacity

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// CensusVersion is the census reading's own schema_version, independent of InputVersion.
const CensusVersion = 1

// The status of a census row. Only a ready row is an arrival: a carry_in head was ready before
// the cohort began and is initial state, a never_ready head met no gate in the cohort or is
// known to be into another base, and an incomplete row lacks evidence the decision needs.
const (
	CensusReady      = "ready"
	CensusCarryIn    = "carry_in"
	CensusNeverReady = "never_ready"
	CensusIncomplete = "incomplete"
)

// The reasons the census reading's readers act on. A never_ready row of not_target_base is a
// known non-member of the target base branch, kept as a diagnostic. An incomplete row of
// unknown_base_at_readiness is a candidate whose base at its ready second no record proves,
// and its base_at_readiness is null. The header's discovery_reasons name
// pull_request_discovery_not_collected where the pull request inventory was not collected and
// pull_request_discovery_incomplete where it was partial or unreadable.
const (
	ReasonNotTargetBase          = "not_target_base"
	ReasonUnknownBaseAtReadiness = "unknown_base_at_readiness"
	ReasonDiscoveryNotCollected  = "pull_request_discovery_not_collected"
	ReasonDiscoveryIncomplete    = "pull_request_discovery_incomplete"
)

// The status of the required-check course a census read.
const (
	CourseCollected    = "collected"
	CourseNotCollected = "not_collected"
)

// The rule that made an approval count: a User's permission, read in the present
// (write_permission, current_only), or GitHub's admission to the merge queue of a pull request
// whose only approving review on its head at that entry was that Bot's (queue_admission).
const (
	BasisWritePermission = "write_permission"
	BasisQueueAdmission  = "queue_admission"
	TimingCurrentOnly    = "current_only"
)

// Census is a census reading: every discovered candidate of the one census repository whose
// life meets the cohort [CohortFrom, CohortEnd), membership known or not, with the gate evidence
// of its final head. It names the window and the capacity input it read by their digests, and
// its own digest is the SHA-256 of its file's bytes (WriteCensus, ReadCensus). The discovery
// header says whether the inventory of candidates is whole: complete with no reason, or
// not_collected or incomplete with the reasons it lacks, whether or not any row stands.
type Census struct {
	CapacityInputDigest string            `json:"capacity_input_digest"`
	CensusRepository    string            `json:"census_repository"`
	CohortEnd           time.Time         `json:"cohort_end"`
	CohortFrom          time.Time         `json:"cohort_from"`
	DiscoveryReasons    []DiscoveryReason `json:"discovery_reasons"`
	DiscoveryStatus     string            `json:"discovery_status"`
	ProducerRevision    string            `json:"producer_revision"`
	RequiredCheckCourse CensusCourse      `json:"required_check_course"`
	Rows                []CensusRow       `json:"rows"`
	SchemaVersion       int               `json:"schema_version"`
	WindowDigest        string            `json:"window_digest"`
}

// CensusCourse is the required-check course the census read: its source and digest where it
// was collected, and both null where it was not, which is no known empty set.
type CensusCourse struct {
	Digest *string `json:"digest"`
	Source *string `json:"source"`
	Status string  `json:"status"`
}

// CensusRow is one candidate pull request: its final head (the last head pushed at or before
// cohort_end), its base at readiness, its status, its ready second where it is ready, the reason
// where it is not, and the evidence of each entry gate on that head. A head or base no record
// proves is null, never a value made up for it.
type CensusRow struct {
	BaseAtReadiness *string      `json:"base_at_readiness"`
	Evidence        GateEvidence `json:"evidence"`
	Head            *string      `json:"head"`
	Number          int          `json:"number"`
	ReadyAt         *time.Time   `json:"ready_at"`
	Reason          *string      `json:"reason"`
	Repository      string       `json:"repository"`
	Status          string       `json:"status"`
}

// GateEvidence is what each pull-request entry gate read on a row's final head: each approval
// that counted and the rule that made it count, the approvals the head needed (the rule's count,
// plus one for unattributed changes; null where the rule or the head's commits were not read),
// each code owner the head's paths required and the review that met it, each required check's
// run, conclusion and completion, the CodeQL run of the code-scanning rule (null where the head
// has none), and each admission of the head to the merge queue.
type GateEvidence struct {
	Approvals         []Approval      `json:"approvals"`
	CodeOwners        []CodeOwner     `json:"code_owners"`
	CodeScanning      *CheckEvidence  `json:"code_scanning"`
	QueueEntries      []QueueEntry    `json:"queue_entries"`
	RequiredApprovals *int            `json:"required_approvals"`
	RequiredChecks    []CheckEvidence `json:"required_checks"`
}

// Approval is one approving review that counted toward the required approvals. A
// write_permission approval names the User's permission read and its time, which is of the
// present alone (current_only); a queue_admission approval names, in Admission, the id of the
// added_to_merge_queue event whose admission proves the Bot's approval met the rule.
type Approval struct {
	Admission    *string             `json:"admission"`
	Basis        string              `json:"basis"`
	Permission   *PermissionEvidence `json:"permission"`
	ReviewID     string              `json:"review_id"`
	Reviewer     string              `json:"reviewer"`
	ReviewerType string              `json:"reviewer_type"`
	SubmittedAt  time.Time           `json:"submitted_at"`
}

// PermissionEvidence is a User reviewer's permission as the collection read it.
type PermissionEvidence struct {
	Level  string    `json:"level"`
	ReadAt time.Time `json:"read_at"`
	Timing string    `json:"timing"`
}

// CodeOwner is one owner `.github/CODEOWNERS` at the base in force requires for the head's
// changed paths, as the file writes it, and the review that met it (null where none did).
type CodeOwner struct {
	Owner    string  `json:"owner"`
	ReviewID *string `json:"review_id"`
}

// CheckEvidence is a check the gates read on the head: its context and App, and the run that
// reported it with its conclusion and completion, each null where the head has no completed run
// of it. A known App's id is a decimal string. The App is null, never 0, empty or another App's
// id, where no rule in force binds the context to an App and no run reported it: a run names its
// App, so a check of no known App has no run, conclusion or completion, no ready or carry_in row
// holds one as a required check, and a code-scanning CodeQL run always names its App.
type CheckEvidence struct {
	AppID       *string    `json:"app_id"`
	CheckRunID  *string    `json:"check_run_id"`
	CompletedAt *time.Time `json:"completed_at"`
	Conclusion  *string    `json:"conclusion"`
	Context     string     `json:"context"`
}

// QueueEntry is one added_to_merge_queue event of the head. GitHub admits a head only once its
// gates hold, so no entry of a ready row comes before its ready second.
type QueueEntry struct {
	At      time.Time `json:"at"`
	EventID string    `json:"event_id"`
}

// ID is the row's source identity, <repository>#<number>.
func (r CensusRow) ID() string { return r.Repository + "#" + strconv.Itoa(r.Number) }

// WriteCensus writes a valid census reading in canonical key order through window.WriteFile's
// atomic replacement, and answers its digest and size.
func WriteCensus(path string, c Census) (string, int64, error) {
	if err := c.validate(); err != nil {
		return "", 0, err
	}
	return WriteDocument("census reading", path, c)
}

// ReadCensus reads a census reading strictly and answers it with its digest: an unknown or a
// missing member, a null where none may be, another schema_version, a row of another
// repository than census_repository, a ready row with no ready second and a discovery header
// its reasons do not support are each refused.
func ReadCensus(path string) (Census, string, error) {
	var c Census
	digest, err := readDocument("census reading", path, &c)
	if err != nil {
		return Census{}, "", err
	}
	if err := c.validate(); err != nil {
		return Census{}, "", fmt.Errorf("%w (%s)", err, path)
	}
	return c, digest, nil
}

func (c Census) validate() error {
	if c.SchemaVersion != CensusVersion {
		return fmt.Errorf("census reading: schema_version %d, want %d", c.SchemaVersion, CensusVersion)
	}
	if !inputDigest(c.WindowDigest) || !inputDigest(c.CapacityInputDigest) {
		return errors.New("census reading: window_digest and capacity_input_digest must each be a SHA-256")
	}
	if c.ProducerRevision == "" {
		return errors.New("census reading: producer_revision is empty")
	}
	if !raw.IsRepositoryName(c.CensusRepository) {
		return fmt.Errorf("census reading: census_repository %q is no owner/name, and a reading has one known scope", c.CensusRepository)
	}
	if !isUTC(c.CohortFrom) || !isUTC(c.CohortEnd) || !c.CohortFrom.Before(c.CohortEnd) {
		return errors.New("census reading: cohort_from and cohort_end must be UTC instants, cohort_from first")
	}
	if err := c.RequiredCheckCourse.validate(); err != nil {
		return fmt.Errorf("census reading: required_check_course: %w", err)
	}
	if err := c.validateDiscovery(); err != nil {
		return fmt.Errorf("census reading: %w", err)
	}
	if c.Rows == nil {
		return errors.New("census reading: rows is null")
	}
	for i, row := range c.Rows {
		if row.Repository != c.CensusRepository {
			return fmt.Errorf("census reading: row %s is not of census_repository %s", row.ID(), c.CensusRepository)
		}
		if i > 0 && c.Rows[i-1].Number >= row.Number {
			return fmt.Errorf("census reading: row %s follows %s: rows are in pull request order, one each", row.ID(), c.Rows[i-1].ID())
		}
		if err := row.validate(&c); err != nil {
			return fmt.Errorf("census reading: row %s: %w", row.ID(), err)
		}
	}
	return nil
}

func (c CensusCourse) validate() error {
	switch c.Status {
	case CourseCollected:
		if c.Digest == nil || !inputDigest(*c.Digest) || c.Source == nil || *c.Source == "" {
			return errors.New("a collected course names its source and its SHA-256")
		}
	case CourseNotCollected:
		if c.Digest != nil || c.Source != nil {
			return errors.New("a course not collected has a null source and digest")
		}
	default:
		return fmt.Errorf("status %q is not supported", c.Status)
	}
	return nil
}

func (c Census) validateDiscovery() error {
	if c.DiscoveryReasons == nil {
		return errors.New("discovery_reasons is null")
	}
	for i, reason := range c.DiscoveryReasons {
		if reason.Code == "" || reason.Source == "" || reason.Repository != "" && reason.Repository != c.CensusRepository {
			return fmt.Errorf("discovery reason %d lacks its code or source, or names a repository other than %s", i, c.CensusRepository)
		}
	}
	if !ascending(c.DiscoveryReasons, compareDiscoveryReason) {
		return errors.New("discovery_reasons are not ordered by repository, source and code, one each")
	}
	holds := func(code string) bool {
		return slices.ContainsFunc(c.DiscoveryReasons, func(r DiscoveryReason) bool { return r.Code == code })
	}
	switch c.DiscoveryStatus {
	case DiscoveryComplete:
		if len(c.DiscoveryReasons) > 0 {
			return errors.New("complete discovery has reasons")
		}
	case DiscoveryNotCollected:
		if !holds(ReasonDiscoveryNotCollected) || holds(ReasonDiscoveryIncomplete) {
			return fmt.Errorf("not_collected discovery names %s and not %s", ReasonDiscoveryNotCollected, ReasonDiscoveryIncomplete)
		}
	case DiscoveryIncomplete:
		if !holds(ReasonDiscoveryIncomplete) || holds(ReasonDiscoveryNotCollected) {
			return fmt.Errorf("incomplete discovery names %s and not %s", ReasonDiscoveryIncomplete, ReasonDiscoveryNotCollected)
		}
	default:
		return fmt.Errorf("discovery_status %q is not supported", c.DiscoveryStatus)
	}
	return nil
}

func (r CensusRow) validate(c *Census) error {
	if r.Number < 1 {
		return errors.New("number must be positive")
	}
	if r.Head != nil && !raw.IsCommitSHA(*r.Head) {
		return fmt.Errorf("head %q is no commit id", *r.Head)
	}
	if r.BaseAtReadiness != nil && *r.BaseAtReadiness == "" {
		return errors.New("base_at_readiness is empty, and an unknown base is null")
	}
	if r.Reason != nil && *r.Reason == "" {
		return errors.New("reason is empty")
	}
	if r.ReadyAt != nil && (!isUTC(*r.ReadyAt) || !isSecond(*r.ReadyAt)) {
		return errors.New("ready_at is no whole second in UTC")
	}
	switch r.Status {
	case CensusReady:
		if r.ReadyAt == nil {
			return errors.New("a ready row has no ready_at")
		}
		if r.ReadyAt.Before(c.CohortFrom) || !r.ReadyAt.Before(c.CohortEnd) {
			return fmt.Errorf("ready_at %s is outside the cohort [%s, %s)", r.ReadyAt.Format(time.RFC3339), c.CohortFrom.Format(time.RFC3339), c.CohortEnd.Format(time.RFC3339))
		}
		if r.Reason != nil {
			return errors.New("a ready row has a reason")
		}
		for _, entry := range r.Evidence.QueueEntries {
			if entry.At.Before(*r.ReadyAt) {
				return fmt.Errorf("queue entry %s comes before ready_at, which makes the row incomplete (queue_entry_before_ready)", entry.EventID)
			}
		}
	case CensusCarryIn:
		if r.ReadyAt != nil && !r.ReadyAt.Before(c.CohortFrom) {
			return errors.New("a carry_in row's ready_at must come before cohort_from")
		}
	case CensusNeverReady, CensusIncomplete:
		if r.ReadyAt != nil {
			return fmt.Errorf("a %s row has a ready_at", r.Status)
		}
	default:
		return fmt.Errorf("status %q is not supported", r.Status)
	}
	if r.Status != CensusReady && r.Reason == nil {
		return fmt.Errorf("a %s row has no reason", r.Status)
	}
	unreported := slices.IndexFunc(r.Evidence.RequiredChecks, func(c CheckEvidence) bool { return c.AppID == nil })
	switch {
	case (r.Status == CensusReady || r.Status == CensusCarryIn) && (r.Head == nil || r.BaseAtReadiness == nil):
		return fmt.Errorf("a %s row lacks its final head or its base at readiness", r.Status)
	case (r.Status == CensusReady || r.Status == CensusCarryIn) && *r.BaseAtReadiness != "main":
		return fmt.Errorf("a %s row must be into main, not %s", r.Status, *r.BaseAtReadiness)
	case (r.Status == CensusReady || r.Status == CensusCarryIn) && c.RequiredCheckCourse.Status != CourseCollected:
		return fmt.Errorf("a %s row stands on a required-check course that was not collected", r.Status)
	case (r.Status == CensusReady || r.Status == CensusCarryIn) && unreported >= 0:
		return fmt.Errorf("a %s row holds required check %s of no known App, and such a check has no run to meet its gate", r.Status, r.Evidence.RequiredChecks[unreported].Context)
	case r.Status == CensusNeverReady && r.Head == nil:
		return errors.New("a never_ready row lacks its final head, and a head no record proves is incomplete")
	case r.Reason != nil && *r.Reason == ReasonUnknownBaseAtReadiness && (r.Status != CensusIncomplete || r.BaseAtReadiness != nil):
		return fmt.Errorf("a row of %s is incomplete with a null base_at_readiness", ReasonUnknownBaseAtReadiness)
	case r.Reason != nil && *r.Reason == ReasonNotTargetBase && (r.Status != CensusNeverReady || r.BaseAtReadiness == nil):
		return fmt.Errorf("a row of %s is never_ready and names the base it is into", ReasonNotTargetBase)
	}
	return r.Evidence.validate()
}

func (e GateEvidence) validate() error {
	if e.Approvals == nil || e.CodeOwners == nil || e.QueueEntries == nil || e.RequiredChecks == nil {
		return errors.New("evidence lacks its approvals, code_owners, queue_entries or required_checks")
	}
	if e.RequiredApprovals != nil && *e.RequiredApprovals < 0 {
		return errors.New("evidence: required_approvals is negative")
	}
	for i, approval := range e.Approvals {
		if err := approval.validate(); err != nil {
			return fmt.Errorf("evidence: approval %d: %w", i, err)
		}
	}
	for i, owner := range e.CodeOwners {
		if owner.Owner == "" || owner.ReviewID != nil && !isDecimalID(*owner.ReviewID) {
			return fmt.Errorf("evidence: code owner %d lacks its owner or names no review id", i)
		}
	}
	for i, check := range e.RequiredChecks {
		if err := check.validate(); err != nil {
			return fmt.Errorf("evidence: required check %d: %w", i, err)
		}
	}
	if e.CodeScanning != nil {
		if e.CodeScanning.AppID == nil {
			return errors.New("evidence: code_scanning names no App, and a head with no CodeQL run has a null code_scanning")
		}
		if err := e.CodeScanning.validate(); err != nil {
			return fmt.Errorf("evidence: code_scanning: %w", err)
		}
	}
	for i, entry := range e.QueueEntries {
		if !isDecimalID(entry.EventID) || !isUTC(entry.At) {
			return fmt.Errorf("evidence: queue entry %d lacks its event id or its UTC time", i)
		}
	}
	switch {
	case !ascending(e.Approvals, func(a, b Approval) int {
		return cmp.Or(a.SubmittedAt.Compare(b.SubmittedAt), compareDecimalIDs(a.ReviewID, b.ReviewID))
	}):
		return errors.New("evidence: approvals are not ordered by submitted_at and review_id, one each")
	case !ascending(e.CodeOwners, func(a, b CodeOwner) int { return strings.Compare(a.Owner, b.Owner) }):
		return errors.New("evidence: code_owners are not ordered by owner, one each")
	case !ascending(e.RequiredChecks, func(a, b CheckEvidence) int {
		return cmp.Or(strings.Compare(a.Context, b.Context), compareAppIDs(a.AppID, b.AppID))
	}):
		return errors.New("evidence: required_checks are not ordered by context and app_id, one each")
	case !ascending(e.QueueEntries, func(a, b QueueEntry) int {
		return cmp.Or(a.At.Compare(b.At), compareDecimalIDs(a.EventID, b.EventID))
	}):
		return errors.New("evidence: queue_entries are not ordered by at and event_id, one each")
	}
	return nil
}

func (a Approval) validate() error {
	if !isDecimalID(a.ReviewID) || a.Reviewer == "" || !isUTC(a.SubmittedAt) {
		return errors.New("an approval names its review id, its reviewer and its UTC submitted_at")
	}
	switch {
	case a.Basis == BasisWritePermission && a.ReviewerType == "User":
		p := a.Permission
		if p == nil || a.Admission != nil || !slices.Contains([]string{"admin", "maintain", "write"}, p.Level) || !isUTC(p.ReadAt) || p.Timing != TimingCurrentOnly {
			return fmt.Errorf("review %s: a %s approval names the User's admin, maintain or write permission, its UTC read time and %s, and no admission", a.ReviewID, BasisWritePermission, TimingCurrentOnly)
		}
	case a.Basis == BasisQueueAdmission && a.ReviewerType == "Bot":
		if a.Permission != nil || a.Admission == nil || !isDecimalID(*a.Admission) {
			return fmt.Errorf("review %s: a %s approval names the admitting queue entry's event id and no permission", a.ReviewID, BasisQueueAdmission)
		}
	default:
		return fmt.Errorf("review %s: basis %q of a %q reviewer is not supported", a.ReviewID, a.Basis, a.ReviewerType)
	}
	return nil
}

func (c CheckEvidence) validate() error {
	if strings.TrimSpace(c.Context) == "" || c.CheckRunID != nil && !isDecimalID(*c.CheckRunID) {
		return errors.New("a check names its context and, where it ran, its run's id")
	}
	switch {
	case c.AppID != nil && !isDecimalID(*c.AppID):
		return fmt.Errorf("check %s: app_id %q is no App id: a known App's id is a decimal string, and an App no rule binds and no run names is null", c.Context, *c.AppID)
	case c.AppID == nil && (c.CheckRunID != nil || c.Conclusion != nil || c.CompletedAt != nil):
		return fmt.Errorf("check %s: a check of no known App has no run, conclusion or completion, since a run names its App", c.Context)
	}
	if (c.Conclusion == nil) != (c.CompletedAt == nil) || c.Conclusion != nil && (*c.Conclusion == "" || !isUTC(*c.CompletedAt) || c.CheckRunID == nil) {
		return fmt.Errorf("check %s: a completed run names its run, its conclusion and its UTC completion together", c.Context)
	}
	return nil
}

// compareAppIDs orders two checks' App ids: an unknown App, null, before every known one, and
// known ones by their numbers, so the checks of one context have one order.
func compareAppIDs(a, b *string) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	}
	return compareDecimalIDs(*a, *b)
}
