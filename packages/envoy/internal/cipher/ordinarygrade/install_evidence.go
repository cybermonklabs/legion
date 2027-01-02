package ordinarygrade

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

// InstallPolicy is supplied by the broker adapter. Allows checks the authenticated actor and
// the deployment's allowed repositories before any reader can run. The numeric installation and
// protected reusable workflow coordinates constrain the facts the readers can use.
// SharedRepository (owner/name, compared without regard to case) is the one repository of shared
// launches, and SharedLauncherActorID the GitHub account ID whose branch creation there is a
// shared launch; 0 admits no shared launch.
type InstallPolicy struct {
	Allows                func(InstallActor, InstallRequest) bool
	GitHubInstallationID  int64
	ProtectedWorkflow     string
	ProtectedWorkflowRef  string
	SharedRepository      string
	SharedLauncherActorID int64
}

// InstallEvent is the repository activity that GitHub reports for the installation push. The
// reader fills the ref, push, type and actor from GitHub's activity answer. It reads with a token
// scoped to the request's repository ID, minted only after GitHub named that ID's repository as
// the request does; that mint is the binding of the request's repository name to its ID. ActorID
// is the account ID that GitHub names as the activity's actor, 0 where it names none. Activity is
// every row of the ref's activity that GitHub listed, newest first, from the newest through the
// last row of the page that holds the push, each with the ref and type GitHub names for it, and
// More reports that GitHub links older rows. For a shared launch, the reader also keeps the rows
// of each later page while the last row it read is not older than the push, within the pages it
// reads, so that every row of the push's timestamp is listed unless More is true.
type InstallEvent struct {
	Ref      string
	Push     InstallPush
	Type     string
	ActorID  int64
	Activity []InstallActivity
	More     bool
}

// InstallActivity is one row of a ref's activity as GitHub lists it: the ref and activity type
// GitHub names for the row, and its push.
type InstallActivity struct {
	Ref  string
	Type string
	InstallPush
}

// InstallCaller is the caller workflow file that GitHub reports at the pushed revision, and the
// numerical ID of the workflow at that path. The reader fills the path, blob and workflow ID from
// GitHub's answers, read at the request's pushed revision with a token as for InstallEvent.
type InstallCaller struct {
	WorkflowID int64
	Path, Blob string
}

// InstallRun is the attempt of a shared launch's caller run that GitHub reports for the request's
// run ID and attempt. The reader fills every field from GitHub's answer, read with a token as for
// InstallEvent: the run's ID and attempt, the IDs of its repository and of the repository its
// push came from, its workflow's ID, the event that started it, its branch and commit, and the
// time GitHub created the run (created_at, the same for every attempt).
type InstallRun struct {
	ID, Attempt                    int64
	RepositoryID, HeadRepositoryID int64
	WorkflowID                     int64
	Event, HeadBranch, HeadSHA     string
	Created                        string
}

// InstallGitHubReader reads the exact installation activity, the exact caller file and, for a
// shared launch, the caller's run, through the broker's own GitHub App installation, scoped to the
// request's repository ID.
type InstallGitHubReader interface {
	ReadInstallEvent(ctx context.Context, req InstallRequest) (InstallEvent, error)
	ReadInstallCaller(ctx context.Context, req InstallRequest) (InstallCaller, error)
	ReadInstallRun(ctx context.Context, req InstallRequest) (InstallRun, error)
}

// InstallStore atomically claims a verified operation for its run.
type InstallStore interface {
	ClaimOrdinaryGradeInstall(ctx context.Context, claim InstallClaim) (InstallAdmission, error)
}

// InstallEngine verifies an install request for a caller already authenticated by the broker.
// The installer's authenticated request is the authority for the operation. GitHub supplies the
// exact push and caller facts, and for a shared launch the launcher's account and the caller's
// run. The store admits at most one current operation for each run.
type InstallEngine struct {
	Policy InstallPolicy
	GitHub InstallGitHubReader
	Store  InstallStore
	Now    func() time.Time
}

// Admit verifies the authenticated actor's scope, the exact pushed facts, and the claim's
// place in its run's admissions. A shared launch is refused before any read unless the policy
// names a launcher account and the request's repository is the shared repository; GitHub must then
// name that account as the branch creation's actor, and report the caller's run that the request
// names. Admit then reads the ref's activity again, so that every push GitHub recorded before it
// created the run is listed, and that activity must place the run at the branch creation alone
// (placedRun). A dedicated launch in the shared repository is refused before any read.
func (e *InstallEngine) Admit(ctx context.Context, actor InstallActor, req InstallRequest) (InstallAdmission, error) {
	if e == nil || !req.valid() || !actor.valid() ||
		e.Policy.GitHubInstallationID <= 0 || !ValidInstallProtection(e.Policy.ProtectedWorkflow, e.Policy.ProtectedWorkflowRef) ||
		e.GitHub == nil || e.Store == nil || !e.InScope(ctx, actor, req) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	shared := req.Mode == InstallSharedLaunch
	inShared := e.Policy.SharedRepository != "" && strings.EqualFold(req.Repository, e.Policy.SharedRepository)
	if shared && (e.Policy.SharedLauncherActorID <= 0 || !inShared) || req.Mode == InstallDedicatedLaunch && inShared {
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
	if !validEvent(event, req) || shared && event.ActorID != e.Policy.SharedLauncherActorID {
		return InstallAdmission{}, ErrInstallUnverified
	}
	caller, err := e.GitHub.ReadInstallCaller(ctx, req)
	if err != nil || ctx.Err() != nil {
		return InstallAdmission{}, installReadError(ctx, err)
	}
	if !validCaller(caller, req) {
		return InstallAdmission{}, ErrInstallUnverified
	}
	install := AdmittedInstall{InstallRequest: req, WorkflowID: caller.WorkflowID}
	if shared {
		run, err := e.GitHub.ReadInstallRun(ctx, req)
		if err != nil || ctx.Err() != nil {
			return InstallAdmission{}, installReadError(ctx, err)
		}
		if !validRun(run, req, caller) {
			return InstallAdmission{}, ErrInstallUnverified
		}
		later, err := e.GitHub.ReadInstallEvent(ctx, req)
		if err != nil || ctx.Err() != nil {
			return InstallAdmission{}, installReadError(ctx, err)
		}
		if !validEvent(later, req) || later.ActorID != event.ActorID || !placedRun(later, req.Push.After, installTime(run.Created)) {
			return InstallAdmission{}, ErrInstallUnverified
		}
		install.LauncherActorID = event.ActorID
	}
	return e.Store.ClaimOrdinaryGradeInstall(ctx, InstallClaim{
		Install: install, Actor: actor,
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

// installReadError keeps a refusal a refusal: GitHub reported the event, the caller or the run
// missing, the repository ID outside the installation, or another name for it. Any other failure
// (a network error, a 5xx, a rate limit, a lease the broker's GitHub budget refused, an answer
// that cannot be decoded, an ended request) is unavailable evidence, which the route answers 503
// so the installer retries, with the failure as its cause (UnknownEvidence).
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
	case mode == InstallDedicatedLaunch, mode == InstallSharedLaunch:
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

// validRun compares the facts GitHub's answer for a shared launch's run attempt supplies: the run
// and attempt the request names, in the request's repository, of a push from that repository, of
// the caller's workflow, started by a push, on the request's branch at the pushed commit.
func validRun(run InstallRun, req InstallRequest, caller InstallCaller) bool {
	branch, ok := strings.CutPrefix(req.Ref, "refs/heads/")
	return ok && run.ID == req.CreationRunID && run.Attempt == req.CreationRunAttempt &&
		run.RepositoryID == req.RepositoryID && run.HeadRepositoryID == req.RepositoryID &&
		run.WorkflowID == caller.WorkflowID && run.Event == "push" && run.HeadBranch == branch &&
		run.HeadSHA == req.Push.After
}

// placedRun reports whether the ref's activity that GitHub listed places a run of head, which
// GitHub created at created, at the event's push and at no other. The rows must first pass the
// forward path's checks of one history of the ref: each row is of the event's ref, has a positive
// activity ID and is a row a forward takes (validForwardPush: a known activity type, a time,
// commits of 40 hexadecimal digits, all zeros before a branch creation alone and after a branch
// deletion alone); no two rows share an activity ID and no row is newer than the row above it
// (distinctOrderedForwardRows); each row's before is the after of the row below it
// (chainedForwardRows); and the rows of each timestamp allow no other order (orderedForwardTimes),
// since GitHub gives no order within a timestamp. When GitHub links older rows, the oldest listed
// row must be older than the event, so that every row of the event's timestamp and the row below
// them are listed. The run is then placed as the forward path places one (placeForwardRun): a push
// holds a run of the commit it produced that GitHub created no earlier than the push and no later
// than the ref's next activity, and the newest push holds a later run. Exactly one push must hold
// it, and that push must be the event. So a run of an earlier push of the same commit, or of a
// later one after the branch was deleted and created again, is not placed.
func placedRun(event InstallEvent, head string, created time.Time) bool {
	rows := make([]ForwardPush, 0, len(event.Activity))
	for _, row := range event.Activity {
		push := ForwardPush{ID: strconv.FormatInt(row.EventID, 10), Before: row.Before, After: row.After, Type: row.Type, At: row.At()}
		if row.Ref != event.Ref || row.EventID <= 0 || !validForwardPush(push) {
			return false
		}
		rows = append(rows, push)
	}
	if len(rows) == 0 || !distinctOrderedForwardRows(rows, rows[0].At) || !chainedForwardRows(rows) ||
		!orderedForwardTimes(rows, time.Time{}) || event.More && !rows[len(rows)-1].At.Before(event.Push.At()) {
		return false
	}
	return placeForwardRun(rows, head, created, created) == strconv.FormatInt(event.Push.EventID, 10)
}
