package ordinarygrade

import (
	"context"
	"errors"
	"time"
)

// InstallPolicy is supplied by the broker adapter. Allows checks the authenticated actor and
// the deployment's allowed repositories before any reader can run. The numeric installation and
// protected reusable workflow coordinates constrain the facts the readers can use.
type InstallPolicy struct {
	Allows               func(InstallActor, InstallRequest) bool
	GitHubInstallationID int64
	ProtectedWorkflow    string
	ProtectedWorkflowRef string
}

// InstallEvent is the repository activity that GitHub reports for the installation push. The
// reader fills the ref, push and type from GitHub's activity answer. It reads with a token scoped
// to the request's repository ID, minted only after GitHub named that ID's repository as the
// request does; that mint is the binding of the request's repository name to its ID.
type InstallEvent struct {
	Ref  string
	Push InstallPush
	Type string
}

// InstallCaller is the caller workflow file that GitHub reports at the pushed revision, and the
// numerical ID of the workflow at that path. The reader fills the path, blob and workflow ID from
// GitHub's answers, read at the request's pushed revision with a token as for InstallEvent.
type InstallCaller struct {
	WorkflowID int64
	Path, Blob string
}

// InstallGitHubReader reads the exact installation activity and the exact caller file through
// the broker's own GitHub App installation, scoped to the request's repository ID.
type InstallGitHubReader interface {
	ReadInstallEvent(ctx context.Context, req InstallRequest) (InstallEvent, error)
	ReadInstallCaller(ctx context.Context, req InstallRequest) (InstallCaller, error)
}

// InstallStore atomically claims a verified operation for its run.
type InstallStore interface {
	ClaimOrdinaryGradeInstall(ctx context.Context, claim InstallClaim) (InstallAdmission, error)
}

// InstallEngine verifies an install request for a caller already authenticated by the broker.
// The installer's authenticated request is the authority for the operation. GitHub supplies the
// exact push and caller facts. The store admits at most one current operation for each run.
type InstallEngine struct {
	Policy InstallPolicy
	GitHub InstallGitHubReader
	Store  InstallStore
	Now    func() time.Time
}

// Admit verifies the authenticated actor's scope, the exact pushed facts, and the claim's
// place in its run's admissions.
func (e *InstallEngine) Admit(ctx context.Context, actor InstallActor, req InstallRequest) (InstallAdmission, error) {
	if e == nil || req.Mode == InstallSharedLaunch || !req.valid() || !actor.valid() ||
		e.Policy.GitHubInstallationID <= 0 || !ValidInstallProtection(e.Policy.ProtectedWorkflow, e.Policy.ProtectedWorkflowRef) ||
		e.GitHub == nil || e.Store == nil || !e.InScope(ctx, actor, req) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	now := e.now()
	if !forwardTime(now) || req.Push.At().After(now) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	event, err := e.GitHub.ReadInstallEvent(ctx, req)
	if err != nil || ctx.Err() != nil {
		return InstallAdmission{}, installReadError(ctx, err)
	}
	if !validEvent(event, req) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	caller, err := e.GitHub.ReadInstallCaller(ctx, req)
	if err != nil || ctx.Err() != nil {
		return InstallAdmission{}, installReadError(ctx, err)
	}
	if !validCaller(caller, req) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	return e.Store.ClaimOrdinaryGradeInstall(ctx, InstallClaim{
		Install: AdmittedInstall{InstallRequest: req, WorkflowID: caller.WorkflowID}, Actor: actor,
		InstallationID: e.Policy.GitHubInstallationID, ProtectedWorkflow: e.Policy.ProtectedWorkflow,
		ProtectedWorkflowRef: e.Policy.ProtectedWorkflowRef, EventType: event.Type,
	})
}

// InScope checks the deployment's static authorization for an installation. It performs no I/O.
func (e *InstallEngine) InScope(ctx context.Context, actor InstallActor, req InstallRequest) bool {
	return e != nil && ctx.Err() == nil && e.Policy.Allows != nil && e.Policy.Allows(actor, req)
}

func (e *InstallEngine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// installReadError keeps a refusal a refusal: GitHub reported the event or the caller missing,
// the repository ID outside the installation, or another name for it. Any other failure (a
// network error, a 5xx, a rate limit, a lease the broker's GitHub budget refused, an answer that
// cannot be decoded, an ended request) is unavailable evidence, which the route answers 503 so the
// installer retries, with the failure as its cause (UnknownEvidence).
func installReadError(ctx context.Context, err error) error {
	if errors.Is(err, ErrInstallUnverified) || errors.Is(err, ErrForwardDenied) {
		return err
	}
	if err == nil {
		err = ctx.Err()
	}
	return UnknownEvidence("read the admission's GitHub evidence", err)
}

// validEvent compares the facts GitHub's activity answer supplies. The reader takes the
// repository from the request, through the token's binding, so there is nothing of it to compare.
func validEvent(event InstallEvent, req InstallRequest) bool {
	if event.Ref != req.Ref || event.Push.EventID != req.Push.EventID || event.Push.Before != req.Push.Before ||
		event.Push.After != req.Push.After || !event.Push.At().Equal(req.Push.At()) {
		return false
	}
	return event.Type == installEventType(req.Mode)
}

func installEventType(mode InstallMode) string {
	switch {
	case mode == InstallDedicatedLaunch:
		return "branch_creation"
	case mode.migration():
		return "push"
	default:
		return ""
	}
}

// validCaller compares the facts GitHub's caller answers supply: the file's path and blob, and the
// ID of the workflow at that path.
func validCaller(c InstallCaller, req InstallRequest) bool {
	return c.Path == req.CallerPath && c.Blob == req.CallerBlob && c.WorkflowID > 0
}
