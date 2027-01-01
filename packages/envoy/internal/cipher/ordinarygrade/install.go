package ordinarygrade

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	// ErrInvalidInstallRequest identifies malformed or noncanonical installer input.
	ErrInvalidInstallRequest = errors.New("invalid_install_request")
	// ErrInstallUnverified identifies a refusal to admit the requested installation.
	ErrInstallUnverified = errors.New("install_unverified")
)

// InstallMode names the installer's operation. The broker checks the same scope and GitHub facts
// for every mode it admits; the mode sets the operation key and the type of GitHub activity that
// the push must be. A shared launch also needs its launcher's account and the caller's run, which
// GitHub reports. The broker reads no other record for any mode.
type InstallMode string

const (
	// InstallDedicatedLaunch is the push that creates the run's branch: GitHub activity of type
	// branch_creation. Its operation key is the maker request ID that the installer names. The
	// broker does not read the maker or its run.
	InstallDedicatedLaunch InstallMode = "dedicated_launch"
	// InstallSharedLaunch is the push that creates a shared run's progress branch,
	// refs/heads/runs/<experiment>/progress, in the configured shared repository, at the run's start:
	// GitHub activity of type branch_creation whose actor is the configured shared launcher's
	// account. The installer also names the caller's workflow run that GitHub started for that push,
	// and its attempt; the broker reads the run. Its operation key is the branch creation's activity
	// ID. Without a configured launcher account the broker refuses it.
	InstallSharedLaunch InstallMode = "shared_launch"
	// InstallPodMigration is a push to the existing branch: GitHub activity of type push. Its
	// operation key is the installer's operation ID. The broker does not check a workload lease.
	InstallPodMigration InstallMode = "pod_migration"
	// InstallOwnerMigration is checked as InstallPodMigration is. The broker does not check a
	// registration lock.
	InstallOwnerMigration InstallMode = "owner_migration"
)

const maxInstallRequestBytes = 16 << 10

var (
	installRunUUID        = regexp.MustCompile(`^[0-9a-f]{32}$`)
	installMakerRequestID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	installOperationID    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,127}$`)
	installExperimentID   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	installBranch         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)
	installRepository     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	installImage          = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(/[a-z0-9][a-z0-9._-]*)+@sha256:[0-9a-f]{64}$`)
	installTimestamp      = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?Z$`)
)

// InstallActor is the stable actor resolved by the HTTP Proof authenticator. Operator is the
// person the session acts for now (requests.SessionPrincipal.Person), "" for none: a person's own
// session carries no subject, and a session that acts for no person carries no operator, so an
// actor needs one of the two.
type InstallActor struct {
	Kind, Issuer, Subject, SessionID, Operator string
}

func (a InstallActor) valid() bool {
	return installIdentifier(a.Kind) && (a.Subject != "" || a.Operator != "") &&
		(a.Subject == "" || installIdentifier(a.Subject)) && (a.Operator == "" || installIdentifier(a.Operator)) &&
		(a.Issuer == "" || installIdentifier(a.Issuer)) && (a.SessionID == "" || installIdentifier(a.SessionID))
}

// InstallIdentity binds an experiment and its MLflow run to a repository and branch.
type InstallIdentity struct {
	// The experiment ID in the Linux registry.
	ExperimentID string `json:"experiment_id"`
	// The numerical MLflow experiment ID.
	MLflowExperimentID int64 `json:"mlflow_experiment_id"`
	// The exact MLflow run UUID.
	RunUUID string `json:"run_uuid"`
	// The GitHub repository owner and name.
	Repository string `json:"repository"`
	// The numerical GitHub repository ID.
	RepositoryID int64 `json:"repository_id"`
	// The full Git ref of the experiment's progress branch.
	Ref string `json:"ref"`
	// The verified starting commit from the install handoff.
	Start string `json:"start"`
}

// InstallPins are the expected installed caller and resolved release and grader inputs.
type InstallPins struct {
	// The pinned grading release slug.
	Release string `json:"release"`
	// The commit of the published release wrapper.
	ReleaseWrapper string `json:"release_wrapper"`
	// The payload commit resolved from the release wrapper.
	ReleaseCommit string `json:"release_commit"`
	// The grading image URI pinned by its digest.
	GradingImage string `json:"grading_image"`
	// The reviewed reusable workflow commit at installation.
	WorkflowSHA string `json:"workflow_sha"`
	// The installed caller workflow path within the repository.
	CallerPath string `json:"caller_path"`
	// The installed caller workflow's Git blob ID.
	CallerBlob string `json:"caller_blob"`
}

// InstallPush names the exact repository activity of the installation push.
type InstallPush struct {
	// The ref's commit before the installation push.
	Before string `json:"before"`
	// The ref's commit after the installation push.
	After string `json:"after"`
	// The numerical GitHub activity ID of the push.
	EventID int64 `json:"event_id"`
	// The verified UTC push time.
	Timestamp string `json:"timestamp"`
}

// At parses the install activity timestamp as UTC with at most microsecond precision.
func (p InstallPush) At() time.Time { return installTime(p.Timestamp) }

// installTime parses a GitHub timestamp as UTC with at most microsecond precision, and answers
// the zero time for any other text.
func installTime(value string) time.Time {
	if !installTimestamp.MatchString(value) {
		return time.Time{}
	}
	return readForwardTime(value)
}

// InstallRequest is the closed installer handoff. OperationID is required for migrations, and the
// creation run and its attempt for a shared launch.
type InstallRequest struct {
	InstallIdentity
	InstallPins
	// The installation or migration mode used to verify the handoff.
	Mode InstallMode `json:"mode"`
	// The exact ref transition that installed the caller.
	Push InstallPush `json:"push"`
	// The maker request ID that the installer names for a dedicated launch, its operation key.
	MakerRequestID string `json:"maker_request_id,omitempty"`
	// The maker run ID that the installer names for a dedicated launch. The broker does not read it.
	MakerRunID int64 `json:"maker_run_id,omitempty"`
	// The operation identifier for a migration.
	OperationID string `json:"operation_id,omitempty"`
	// The ID of the caller's workflow run that GitHub started for a shared launch's branch creation.
	// The installer chooses it after the push; the broker reads the run.
	CreationRunID int64 `json:"creation_run_id,omitempty"`
	// The attempt of that run that the installer names. The broker reads that attempt.
	CreationRunAttempt int64 `json:"creation_run_attempt,omitempty"`
}

// OperationKey returns the immutable operation identifier within an MLflow run. A shared launch's
// is its branch creation's activity ID after "shared_launch:", which no installer's operation ID
// can be, since those take no colon.
func (r InstallRequest) OperationKey() string {
	switch r.Mode {
	case InstallDedicatedLaunch:
		return r.MakerRequestID
	case InstallSharedLaunch:
		return string(InstallSharedLaunch) + ":" + strconv.FormatInt(r.Push.EventID, 10)
	default:
		return r.OperationID
	}
}

// AdmittedInstall augments the handoff with the independently verified caller workflow ID.
type AdmittedInstall struct {
	InstallRequest
	// The independently verified numerical ID of the caller workflow.
	WorkflowID int64 `json:"workflow_id"`
	// The GitHub account ID that GitHub names as the creator of a shared launch's branch, which the
	// broker's configuration names as the shared launcher; 0 for every other mode.
	LauncherActorID int64 `json:"launcher_actor_id,omitempty"`
}

// InstallClaim is the verified operation and the immutable facts needed to authorize its reuse.
// The claim constructor is in InstallEngine. Adapters must pass verified claims alone to the store.
type InstallClaim struct {
	// The installation handoff and the verified caller workflow ID.
	Install              AdmittedInstall `json:"install"`
	Actor                InstallActor    `json:"-"`
	InstallationID       int64           `json:"-"`
	ProtectedWorkflow    string          `json:"-"`
	ProtectedWorkflowRef string          `json:"-"`
	EventType            string          `json:"-"`
}

// Valid checks that a claim has every field required for storage and forwarding.
// A dedicated launch is the branch's creation. A migration is a push to the existing branch. A
// shared launch is the branch's creation by the launcher's account, which the claim names, and
// only a shared launch names one.
func (c InstallClaim) Valid() bool {
	return c.Install.valid() && c.Actor.valid() && c.Install.WorkflowID > 0 && c.InstallationID > 0 &&
		ValidInstallProtection(c.ProtectedWorkflow, c.ProtectedWorkflowRef) &&
		c.EventType != "" && c.EventType == installEventType(c.Install.Mode) &&
		c.Install.LauncherActorID >= 0 && (c.Install.Mode == InstallSharedLaunch) == (c.Install.LauncherActorID > 0)
}

// InstallAdmission names the stored claim. Observation tickets have their own identifiers.
type InstallAdmission struct {
	// The handle of the stored verified admission.
	AdmissionID string `json:"admission_id"`
	InstallClaim
}

// DecodeInstallRequest takes one bounded, case-sensitive JSON object with the exact fields for its mode.
func DecodeInstallRequest(body io.Reader) (InstallRequest, error) {
	var request InstallRequest
	if body == nil {
		return request, ErrInvalidInstallRequest
	}
	data, err := io.ReadAll(io.LimitReader(body, maxInstallRequestBytes+1))
	if err != nil || len(data) > maxInstallRequestBytes || !utf8.Valid(data) ||
		!decodeForwardJSON(data, &request, true) || !request.valid() {
		return InstallRequest{}, ErrInvalidInstallRequest
	}
	var object, push map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || !validInstallJSONKeys(object) ||
		json.Unmarshal(object["push"], &push) != nil || !validInstallJSONKeys(push) {
		return InstallRequest{}, ErrInvalidInstallRequest
	}
	_, makerRequest := object["maker_request_id"]
	_, makerRun := object["maker_run_id"]
	_, operation := object["operation_id"]
	_, creationRun := object["creation_run_id"]
	_, creationAttempt := object["creation_run_attempt"]
	if makerRequest != (request.Mode == InstallDedicatedLaunch) || makerRun != makerRequest || operation != request.Mode.migration() ||
		creationRun != (request.Mode == InstallSharedLaunch) || creationAttempt != creationRun {
		return InstallRequest{}, ErrInvalidInstallRequest
	}
	return request, nil
}

func validInstallJSONKeys(object map[string]json.RawMessage) bool {
	for key, value := range object {
		if strings.ToLower(key) != key || bytes.Equal(value, []byte("null")) {
			return false
		}
	}
	return len(object) > 0
}

func (m InstallMode) migration() bool { return m == InstallPodMigration || m == InstallOwnerMigration }

func (r InstallRequest) valid() bool {
	branch, ok := strings.CutPrefix(r.Ref, "refs/heads/")
	if !installExperimentID.MatchString(r.ExperimentID) || r.MLflowExperimentID <= 0 ||
		!installRunUUID.MatchString(r.RunUUID) || r.RunUUID == "00000000000000000000000000000000" ||
		!installRepository.MatchString(r.Repository) || !validForwardRepo(r.Repository) || r.RepositoryID <= 0 ||
		!ok || !installBranch.MatchString(branch) ||
		!validForwardRef(r.Ref) || branch == "saved" || strings.HasPrefix(branch, "saved/") ||
		!forwardCommit(r.Start) || !validForwardSegment(r.Release) || !forwardCommit(r.ReleaseWrapper) ||
		!forwardCommit(r.ReleaseCommit) || len(r.GradingImage) > 512 || !installImage.MatchString(r.GradingImage) ||
		!forwardCommit(r.WorkflowSHA) || !validForwardWorkflow(r.CallerPath) || !forwardCommit(r.CallerBlob) ||
		!forwardCommit(r.Push.After) || r.Push.Before == r.Push.After || r.Push.EventID <= 0 || !forwardTime(r.Push.At()) {
		return false
	}
	if r.Mode != InstallSharedLaunch && (r.CreationRunID != 0 || r.CreationRunAttempt != 0) {
		return false
	}
	switch r.Mode {
	case InstallDedicatedLaunch:
		return r.Push.Before == forwardZero && r.OperationID == "" && r.MakerRunID > 0 &&
			installMakerRequestID.MatchString(r.MakerRequestID) && r.MakerRequestID != "00000000-0000-0000-0000-000000000000"
	case InstallSharedLaunch:
		return r.Push.Before == forwardZero && r.OperationID == "" && r.MakerRunID == 0 && r.MakerRequestID == "" &&
			r.CreationRunID > 0 && r.CreationRunAttempt > 0 && branch == "runs/"+r.ExperimentID+"/progress" &&
			r.Push.After == r.Start
	case InstallPodMigration, InstallOwnerMigration:
		return forwardCommit(r.Push.Before) && installOperationID.MatchString(r.OperationID) && r.MakerRunID == 0 && r.MakerRequestID == ""
	default:
		return false
	}
}

func installIdentifier(value string) bool {
	return value != "" && len(value) <= 512 && printableForwardASCII(value)
}

// ValidInstallProtection checks the full reusable workflow path and protected tag ref.
func ValidInstallProtection(workflow, ref string) bool {
	owner, rest, ownerOK := strings.Cut(workflow, "/")
	repo, path, repoOK := strings.Cut(rest, "/")
	return ownerOK && repoOK && validForwardRepo(owner+"/"+repo) && validForwardWorkflow(path) &&
		strings.HasPrefix(ref, "refs/tags/") && validForwardRef(ref)
}
