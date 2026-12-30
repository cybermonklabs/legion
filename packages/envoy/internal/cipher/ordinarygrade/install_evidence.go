package ordinarygrade

import (
	"context"
	"slices"
	"time"
)

// InstallPolicy is supplied by the broker adapter. Allows checks the authenticated actor,
// deployment scopes and exclusions before any reader can run. The numeric installation and
// protected reusable workflow coordinates constrain the facts the readers can use.
type InstallPolicy struct {
	Allows               func(InstallActor, InstallRequest) bool
	AllowsCurrent        func(context.Context, InstallActor, InstallRequest) bool
	MakerRepositoryID    int64
	MakerWorkflowID      int64
	GitHubInstallationID int64
	ProtectedWorkflow    string
	ProtectedWorkflowRef string
	ClearanceIssuers     []string
}

// InstallMakerRun comes from the protected maker workflow's own run and successful make result.
// Its target and deploy key must be established independently of mutable repository metadata.
type InstallMakerRun struct {
	RunID, RepositoryID, WorkflowID, Attempt int64
	RequestID, Operation, Event, Ref         string
	Status, Conclusion                       string
	TargetRepository                         string
	TargetRepositoryID, DeployKeyID          int64
	FinishedAt                               time.Time
}

// InstallLaunch comes from an independently authenticated installer record and current launch reservation.
type InstallLaunch struct {
	MakerRequestID string
	Identity       InstallIdentity
	Pins           InstallPins
	Actor          InstallActor
	After          string
	Held           bool
}

// InstallMakerReader reads the existing maker result and the exact bound installer record.
// A reader cannot use the incoming request, a mutable marker, or an unsigned caller-supplied
// attribute as evidence for either record.
type InstallMakerReader interface {
	ReadInstallMakerRun(ctx context.Context, makerRepositoryID, makerWorkflowID, runID int64) (InstallMakerRun, error)
	ReadInstallLaunch(ctx context.Context, makerRequestID string) (InstallLaunch, error)
}

// InstallClearance is the exact approved effect of one current migration operation.
type InstallClearance struct {
	OperationID            string
	Mode                   InstallMode
	Identity               InstallIdentity
	Pins                   InstallPins
	Actor                  InstallActor
	Issuer                 string
	PriorRevision          string
	Change                 string
	RegistrationID, LockID string
	IssuedAt, ExpiresAt    time.Time
}

// InstallClearanceReader reads one exact private, create-only object and returns the generation
// of the bytes it read. Its successful result establishes the object's issuer independently.
type InstallClearanceReader interface {
	ReadInstallClearance(ctx context.Context, key string) (InstallClearance, int64, error)
}

// InstallMigrationLock is independently verified current registration and lock custody.
// OwnerAuthorized records the repository owner's permission for this exact owner operation.
type InstallMigrationLock struct {
	OperationID            string
	Mode                   InstallMode
	Identity               InstallIdentity
	Actor                  InstallActor
	RegistrationID, LockID string
	Held, OwnerAuthorized  bool
}

// InstallMigrationLockReader checks the current registered run, operation and held lock or lease.
type InstallMigrationLockReader interface {
	ReadInstallMigrationLock(ctx context.Context, mode InstallMode, runUUID, operationID string) (InstallMigrationLock, error)
}

// InstallEvent is the authenticated repository activity and verified authority that performed it.
// A dedicated push requires the maker's deploy key. A migration requires the approved actor.
type InstallEvent struct {
	InstallationID, RepositoryID int64
	Repository, Ref              string
	Push                         InstallPush
	Type                         string
	DeployKeyID                  int64
	Actor                        InstallActor
}

// InstallCaller binds the actual workflow at an exact revision to its verified release, grader
// and image pins. The reader resolves the approved pins from their trusted sources and verifies
// the installed caller contents and blob. Request echoes and current-ref-only reads carry no proof.
type InstallCaller struct {
	RepositoryID, WorkflowID                int64
	Repository, Ref, Revision               string
	ExperimentID, Start                     string
	Pins                                    InstallPins
	ProtectedWorkflow, ProtectedWorkflowRef string
}

// InstallGitHubReader provides only an exact installation event and one exact caller read.
type InstallGitHubReader interface {
	ReadInstallEvent(ctx context.Context, repositoryID int64, ref string, eventID int64) (InstallEvent, error)
	ReadInstallCaller(ctx context.Context, repositoryID int64, ref, revision, path string) (InstallCaller, error)
}

// InstallStore atomically claims a verified operation and reads recorded operations for replay.
type InstallStore interface {
	ClaimOrdinaryGradeInstall(ctx context.Context, claim InstallClaim) (InstallAdmission, error)
	FindOrdinaryGradeInstallOperation(ctx context.Context, runUUID, operationID string) (InstallAdmission, bool, error)
}

// InstallEngine verifies an install request for a caller already authenticated by the broker.
// Migration remains closed until a trusted exact-object reader and a live lock reader are supplied.
type InstallEngine struct {
	Policy        InstallPolicy
	Maker         InstallMakerReader
	Clearance     InstallClearanceReader
	MigrationLock InstallMigrationLockReader
	GitHub        InstallGitHubReader
	Store         InstallStore
	Now           func() time.Time
}

// Admit verifies current authority, exact pushed facts, and immutable claim ownership.
func (e *InstallEngine) Admit(ctx context.Context, actor InstallActor, req InstallRequest) (InstallAdmission, error) {
	if e == nil || req.Mode == InstallSharedLaunch || !req.valid() || !actor.valid() ||
		e.Policy.GitHubInstallationID <= 0 || !ValidInstallProtection(e.Policy.ProtectedWorkflow, e.Policy.ProtectedWorkflowRef) ||
		e.GitHub == nil || e.Store == nil || !e.InScope(ctx, actor, req) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	now := e.now()
	pushedAt := req.Push.At()
	if !forwardTime(now) || pushedAt.After(now) {
		return InstallAdmission{}, ErrInstallUnverified
	}

	var makerKeyID, generation int64
	var clearance InstallClearance
	if req.Mode == InstallDedicatedLaunch {
		makerKeyID = e.verifyMaker(ctx, actor, req, pushedAt)
		if makerKeyID <= 0 {
			return InstallAdmission{}, ErrInstallUnverified
		}
	} else {
		if e.Clearance == nil || e.MigrationLock == nil || len(e.Policy.ClearanceIssuers) == 0 {
			return InstallAdmission{}, ErrInstallUnverified
		}
		key := installClearanceKey(req)
		var err error
		clearance, generation, err = e.Clearance.ReadInstallClearance(ctx, key)
		readAt := e.now()
		if err != nil || generation <= 0 || !e.validClearance(clearance, actor, req, readAt, pushedAt) {
			return InstallAdmission{}, ErrInstallUnverified
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, clearance.ExpiresAt.Sub(readAt))
		defer cancel()
		prior, found, err := e.Store.FindOrdinaryGradeInstallOperation(ctx, req.RunUUID, req.OperationID)
		if err != nil {
			return InstallAdmission{}, err
		}
		if found && (prior.ClearanceGeneration != generation || prior.Install.InstallRequest != req || prior.Actor != actor) {
			return InstallAdmission{}, ErrInstallUnverified
		}
		if !e.verifyMigrationLock(ctx, clearance) || !clearance.current(e.now(), pushedAt) {
			return InstallAdmission{}, ErrInstallUnverified
		}
	}

	if ctx.Err() != nil {
		return InstallAdmission{}, ErrInstallUnverified
	}
	event, err := e.GitHub.ReadInstallEvent(ctx, req.RepositoryID, req.Ref, req.Push.EventID)
	if err != nil || ctx.Err() != nil || !e.validEvent(event, actor, req, makerKeyID) ||
		(req.Mode.migration() && !clearance.current(e.now(), pushedAt)) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	caller, err := e.GitHub.ReadInstallCaller(ctx, req.RepositoryID, req.Ref, req.Push.After, req.CallerPath)
	if err != nil || !e.validCaller(caller, req) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	if req.Mode.migration() && (!e.verifyMigrationLock(ctx, clearance) || !clearance.current(e.now(), pushedAt) || ctx.Err() != nil) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	if ctx.Err() != nil || (e.Policy.AllowsCurrent != nil && !e.InScope(ctx, actor, req)) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	return e.Store.ClaimOrdinaryGradeInstall(ctx, InstallClaim{
		Install: AdmittedInstall{InstallRequest: req, WorkflowID: caller.WorkflowID}, Actor: actor,
		InstallationID: event.InstallationID, ProtectedWorkflow: caller.ProtectedWorkflow,
		ProtectedWorkflowRef: caller.ProtectedWorkflowRef, EventType: event.Type, ClearanceGeneration: generation,
	})
}

// InScope checks the deployment's current producer authorization for an installation.
func (e *InstallEngine) InScope(ctx context.Context, actor InstallActor, req InstallRequest) bool {
	return e != nil && ctx.Err() == nil && e.Policy.Allows != nil && e.Policy.Allows(actor, req) &&
		(e.Policy.AllowsCurrent == nil || e.Policy.AllowsCurrent(ctx, actor, req))
}

// ActivationWindow rechecks the admitted migration's exact clearance and its
// generation at activation. The caller checks that the admission is still current.
func (e *InstallEngine) ActivationWindow(ctx context.Context, admission InstallAdmission) (time.Time, string) {
	req := admission.Install.InstallRequest
	if e == nil || e.Clearance == nil || admission.AdmissionID == "" || !req.Mode.migration() ||
		!admission.InstallClaim.Valid() || admission.InstallationID != e.Policy.GitHubInstallationID ||
		admission.ProtectedWorkflow != e.Policy.ProtectedWorkflow || admission.ProtectedWorkflowRef != e.Policy.ProtectedWorkflowRef ||
		!e.InScope(ctx, admission.Actor, req) {
		return time.Time{}, "activation_clearance_unavailable"
	}
	clearance, generation, err := e.Clearance.ReadInstallClearance(ctx, installClearanceKey(req))
	if err != nil || ctx.Err() != nil || generation <= 0 {
		return time.Time{}, "activation_clearance_unavailable"
	}
	if generation != admission.ClearanceGeneration {
		return time.Time{}, "activation_clearance_changed"
	}
	now := e.now()
	if !e.matchesClearance(clearance, admission.Actor, req) || !forwardTime(clearance.ExpiresAt) {
		return time.Time{}, "activation_clearance_unavailable"
	}
	if !now.Before(clearance.ExpiresAt) {
		return time.Time{}, "activation_clearance_expired"
	}
	if !clearance.current(now, req.Push.At()) {
		return time.Time{}, "activation_clearance_unavailable"
	}
	return clearance.ExpiresAt.UTC(), ""
}

func installClearanceKey(req InstallRequest) string {
	return "clearance/v1/" + req.RunUUID + "/" + req.OperationID + ".json"
}

func (e *InstallEngine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *InstallEngine) verifyMaker(ctx context.Context, actor InstallActor, req InstallRequest, pushedAt time.Time) int64 {
	if e.Maker == nil || e.Policy.MakerRepositoryID <= 0 || e.Policy.MakerWorkflowID <= 0 {
		return 0
	}
	maker, err := e.Maker.ReadInstallMakerRun(ctx, e.Policy.MakerRepositoryID, e.Policy.MakerWorkflowID, req.MakerRunID)
	if err != nil || maker.RunID != req.MakerRunID || maker.RepositoryID != e.Policy.MakerRepositoryID ||
		maker.WorkflowID != e.Policy.MakerWorkflowID || maker.Attempt != 1 || maker.Ref != "refs/heads/main" ||
		maker.Event != "workflow_dispatch" || maker.Status != "completed" || maker.Conclusion != "success" ||
		maker.RequestID != req.MakerRequestID || maker.Operation != "make" || maker.TargetRepositoryID != req.RepositoryID ||
		maker.TargetRepository != req.Repository || maker.DeployKeyID <= 0 || !forwardTime(maker.FinishedAt) || maker.FinishedAt.After(pushedAt) {
		return 0
	}
	launch, err := e.Maker.ReadInstallLaunch(ctx, req.MakerRequestID)
	if err != nil || !launch.Held || launch.MakerRequestID != req.MakerRequestID || launch.Actor != actor ||
		launch.Identity != req.InstallIdentity || launch.Pins != req.InstallPins || launch.After != req.Push.After {
		return 0
	}
	return maker.DeployKeyID
}

func (e *InstallEngine) validClearance(c InstallClearance, actor InstallActor, req InstallRequest, now, pushedAt time.Time) bool {
	return e.matchesClearance(c, actor, req) && c.current(now, pushedAt)
}

func (e *InstallEngine) matchesClearance(c InstallClearance, actor InstallActor, req InstallRequest) bool {
	return c.OperationID == req.OperationID && c.Mode == req.Mode && c.Actor == actor && c.Identity == req.InstallIdentity &&
		c.Pins == req.InstallPins && c.PriorRevision == req.Push.Before && c.Change == InstallCallerChange &&
		installIdentifier(c.Issuer) && slices.Contains(e.Policy.ClearanceIssuers, c.Issuer) &&
		installIdentifier(c.RegistrationID) && installIdentifier(c.LockID)
}

func (c InstallClearance) current(now, pushedAt time.Time) bool {
	return forwardTime(c.IssuedAt) && forwardTime(c.ExpiresAt) && forwardTime(now) &&
		!pushedAt.Before(c.IssuedAt) && !pushedAt.After(now) && now.Before(c.ExpiresAt)
}

func (e *InstallEngine) verifyMigrationLock(ctx context.Context, c InstallClearance) bool {
	lock, err := e.MigrationLock.ReadInstallMigrationLock(ctx, c.Mode, c.Identity.RunUUID, c.OperationID)
	return err == nil && lock.Held && lock.Actor == c.Actor && lock.Mode == c.Mode && lock.Identity == c.Identity &&
		lock.OperationID == c.OperationID && lock.RegistrationID == c.RegistrationID && lock.LockID == c.LockID &&
		(c.Mode != InstallOwnerMigration || lock.OwnerAuthorized)
}

func (e *InstallEngine) validEvent(event InstallEvent, actor InstallActor, req InstallRequest, makerKeyID int64) bool {
	if event.InstallationID != e.Policy.GitHubInstallationID || event.RepositoryID != req.RepositoryID ||
		event.Repository != req.Repository || event.Ref != req.Ref || event.Push.EventID != req.Push.EventID ||
		event.Push.Before != req.Push.Before || event.Push.After != req.Push.After || !event.Push.At().Equal(req.Push.At()) {
		return false
	}
	if req.Mode == InstallDedicatedLaunch {
		return event.DeployKeyID == makerKeyID && event.Type == "branch_creation"
	}
	return event.Type == "push" && event.Actor == actor
}

func (e *InstallEngine) validCaller(c InstallCaller, req InstallRequest) bool {
	return c.RepositoryID == req.RepositoryID && c.Repository == req.Repository && c.Ref == req.Ref &&
		c.Revision == req.Push.After && c.ExperimentID == req.ExperimentID && c.Start == req.Start &&
		c.WorkflowID > 0 && c.Pins == req.InstallPins && c.ProtectedWorkflow == e.Policy.ProtectedWorkflow &&
		c.ProtectedWorkflowRef == e.Policy.ProtectedWorkflowRef
}
