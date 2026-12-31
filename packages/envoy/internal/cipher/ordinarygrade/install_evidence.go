package ordinarygrade

import (
	"context"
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

// InstallEvent is the repository activity that GitHub reports for the installation push.
// The reader fills each field from GitHub's answer, not from the request.
type InstallEvent struct {
	InstallationID, RepositoryID int64
	Repository, Ref              string
	Push                         InstallPush
	Type                         string
}

// InstallCaller is the caller workflow file that GitHub reports at the pushed revision,
// and the numerical ID of the workflow at that path. The reader fills each field from
// GitHub's answer, not from the request.
type InstallCaller struct {
	RepositoryID, WorkflowID              int64
	Repository, Ref, Revision, Path, Blob string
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
	if err != nil || ctx.Err() != nil || !e.validEvent(event, req) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	caller, err := e.GitHub.ReadInstallCaller(ctx, req)
	if err != nil || ctx.Err() != nil || !validCaller(caller, req) {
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

func (e *InstallEngine) validEvent(event InstallEvent, req InstallRequest) bool {
	if event.InstallationID != e.Policy.GitHubInstallationID || event.RepositoryID != req.RepositoryID ||
		event.Repository != req.Repository || event.Ref != req.Ref || event.Push.EventID != req.Push.EventID ||
		event.Push.Before != req.Push.Before || event.Push.After != req.Push.After || !event.Push.At().Equal(req.Push.At()) {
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

func validCaller(c InstallCaller, req InstallRequest) bool {
	return c.RepositoryID == req.RepositoryID && c.Repository == req.Repository && c.Ref == req.Ref &&
		c.Revision == req.Push.After && c.Path == req.CallerPath && c.Blob == req.CallerBlob && c.WorkflowID > 0
}
