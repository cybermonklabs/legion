package actors

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// provisionPath is the PATH of the workspace provision: the worker image's, as a pod's init
// container has it.
const provisionPath = "/opt/legion/bin:/opt/omp/bin:/opt/codegraph/bin:/usr/local/bin:/usr/bin:/bin"

// reserveAttempts bounds the fresh names a spawn tries when another record holds the name it drew.
const reserveAttempts = 3

// Spawn starts a role's generation in its issue's actor, or in its project's controller actor:
// it creates and resumes the actor when it has none running, adopts the actor for its issue,
// and starts the generation through the role's launcher.
func (r *Runtime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	switch {
	case spec.ResumeSessionFile != "":
		return runtime.Locator{}, fmt.Errorf("spawn %s: a ResumeSessionFile is Resume's to set", spec.Claim)
	case spec.ResumeSession != "":
		return runtime.Locator{}, fmt.Errorf("spawn %s: a ResumeSession is Resume's to set", spec.Claim)
	case spec.ResumeByAgent:
		return runtime.Locator{}, fmt.Errorf("spawn %s: ResumeByAgent is Resume's to set, with a ResumeSession", spec.Claim)
	}
	if !spec.InPlaceOfResume {
		spec.Plugins = nil
	}
	return r.relaunch(ctx, nil, spec)
}

// Resume starts a role's generation that continues its recorded session, on Spawn's path. A prev
// of another actor is not read: the owner record names the issue's actor.
func (r *Runtime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	switch {
	case spec.ResumeSessionFile == "" && spec.ResumeSession == "":
		return runtime.Locator{}, fmt.Errorf("resume %s: no session file or session id to resume from", spec.Claim)
	case spec.ResumeSessionFile != "" && spec.ResumeSession != "":
		return runtime.Locator{}, fmt.Errorf("resume %s: the spec names both session file %s and session id %s; a resume continues one session",
			spec.Claim, spec.ResumeSessionFile, spec.ResumeSession)
	case spec.ResumeByAgent && spec.ResumeSession == "":
		return runtime.Locator{}, fmt.Errorf("resume %s: ResumeByAgent asks the agent to resolve a session id the spec does not name", spec.Claim)
	}
	if err := (runtime.Known{Claim: spec.Claim, Locator: prev}).Validate(); err != nil {
		return runtime.Locator{}, fmt.Errorf("actor runtime: resume: %w", err)
	}
	if spec.AgentProgram != "" && prev != nil && prev.Actor != nil {
		state, connected := r.launchers.State(spec.Claim, prev.Actor.UID)
		if connected && state.LastExit != nil && state.LastExit.Generation == prev.Actor.RoleGeneration &&
			state.LastExit.Code == shimwire.LauncherExitConversationUnknown {
			return runtime.Locator{}, runtime.ErrSessionFileMissing
		}
	}
	return r.relaunch(ctx, prev, spec)
}

func (r *Runtime) relaunch(ctx context.Context, _ *runtime.Locator, spec runtime.SpawnSpec) (loc runtime.Locator, failed error) {
	issued := false
	defer func() {
		if failed != nil && !issued {
			failed = runtime.NoProcessStarted(failed)
		}
	}()
	fail := func(step string, err error) (runtime.Locator, error) {
		return runtime.Locator{}, fmt.Errorf("launch %s: %s: %w", spec.Claim, step, err)
	}
	kind, key, err := ownerOf(r.project, spec.Claim)
	if err != nil {
		return fail("find its actor", err)
	}
	slot, _ := spec.Claim.Slot()
	switch {
	case kind == OwnerIssue && spec.Issue != key:
		return fail("find its actor", fmt.Errorf("its spec names the issue %s, and its claim the issue %s", spec.Issue, key))
	case kind == OwnerController && spec.Role != claim.RoleController:
		return fail("find its actor", fmt.Errorf("the controller's claim runs the %s role, not the %s", claim.RoleController, spec.Role))
	}
	slots := r.actorSlots(ctx, kind, key, slot, spec.Role)
	if !slices.Contains(slots, slot) {
		return fail("find its actor", fmt.Errorf("its slot %s is none of the slots its actor serves (%v): an issue actor's slots are its issue's roles and each plan agent, claim or start whose role names a GitHub App", slot, slots))
	}
	defer r.lock(key)()

	provisioning, cancel := context.WithTimeout(ctx, r.provisionBound)
	defer cancel()
	if spec.TaskPodUID != "" {
		live, ok, err := r.owners.Live(provisioning, kind, key)
		if err != nil {
			return fail("find its selected actor", err)
		}
		if !ok || live.Deleting() || live.UID != spec.TaskPodUID {
			return fail("keep the selected team actor", runtime.ErrTaskPodHeld)
		}
	}
	owner, err := r.ensureActor(provisioning, kind, key)
	if err != nil {
		return fail("create its actor", err)
	}
	if spec.TaskPodUID != "" && owner.UID != spec.TaskPodUID {
		return fail("keep the selected team actor", runtime.ErrTaskPodHeld)
	}
	link, err := r.ensureRunning(provisioning, owner)
	if err != nil {
		return fail("run its actor", err)
	}
	if err := r.adopt(provisioning, link, owner, spec, slots); err != nil {
		return fail("adopt its actor for "+key, err)
	}

	starting, stop := context.WithTimeout(ctx, launchBound)
	defer stop()
	session, err := r.launchers.Await(starting, spec.Claim, owner.UID)
	if err != nil {
		return fail("wait for its launcher's hello", err)
	}
	if state, connected := r.launchers.State(spec.Claim, owner.UID); connected && state.Child != nil && state.Child.Generation < spec.Generation {
		stale := state.Child.Generation
		if err := r.launchers.Stop(starting, spec.Claim, owner.UID, r.stopFrame(stale)); err != nil {
			return fail(fmt.Sprintf("stop its earlier generation %d", stale), err)
		}
	}
	if err := r.serveLeakCheck(starting, spec.Claim, owner.UID, session); err != nil {
		return fail("serve the shared public leak check", err)
	}
	gh, err := r.launchGitHub(starting, kind, key, owner, slot, spec, session)
	if err != nil {
		return fail("write its slot's gh files", err)
	}
	in := r.start
	in.Spec, in.Project, in.StopGrace, in.ActorUID, in.GitHubOwner = spec, r.projectToken, r.stopGrace, owner.UID, gh.owner
	in.Workspace, err = r.workspaceOf(kind, spec)
	if err != nil {
		return fail("name its workspace", err)
	}
	switch runtime.Of(spec.Backend) {
	case runtime.BackendClaude:
		in.Session = claudelaunch.NewSessionID()
	case runtime.BackendOmp:
		if in.AgentSecretsURL != "" && spec.AgentProgram == "" && spec.ResumeSession == "" && spec.ResumeSessionFile == "" {
			id, err := uuid.NewV7()
			if err != nil {
				return fail("choose its Oh My Pi session id", err)
			}
			in.Session = id.String()
		}
	}
	frame, err := actorstart.Frame(in)
	if err != nil {
		return fail("compose its start", err)
	}
	if runtime.Of(spec.Backend) != runtime.BackendCodex {
		if frame.SessionDSN, err = readSessionLogin(r.actors.DaemonDSNFile); err != nil {
			return fail("read the session store's login it starts with", err)
		}
	}
	if gh.owner != "" && session.CredentialWait {
		frame.GitHubCredential, err = gh.credential(starting, r.now())
		if err != nil {
			return fail("compose its start's wait for its gh files", err)
		}
	}
	loc = r.locatorFor(spec.Claim, spec.Role, owner, spec.Generation)
	loc.OutsideTask = spec.TaskScope
	if spec.PrepareTaskPodStart != nil {
		if err := spec.PrepareTaskPodStart(starting, loc); err != nil {
			return fail("confirm the task in its selected role slot", errors.Join(runtime.ErrTaskPreparation, err))
		}
	}
	issued = true
	if err := r.launchers.Start(starting, spec.Claim, session, frame); err != nil {
		var refused launcherconn.StartRefusal
		if errors.As(err, &refused) {
			issued = false
			return fail("start through its launcher", err)
		}
		stopping, cancel := context.WithTimeout(context.WithoutCancel(ctx), launchBound+r.stopGrace)
		defer cancel()
		stopErr := r.launchers.Stop(stopping, spec.Claim, owner.UID, r.stopFrame(spec.Generation))
		return fail("start through its launcher", errors.Join(err, stopErr))
	}
	r.record(loc)
	r.nameSession(loc, spec, in.Session)
	return loc, nil
}

// LeakCheckReader reads the shared public leak check at a tag: its body, its manifest digest and
// the frames that carry it to a launcher, as the Agent Sandbox runtime's reader does.
type LeakCheckReader interface {
	Get(ctx context.Context, tag string) (leakguard.Served, error)
}

const leakCheckHopBound = 2 * time.Minute

func (r *Runtime) serveLeakCheck(ctx context.Context, token claim.Token, uid string, session *launcherconn.Session) error {
	setting := r.start.LeakCheck
	refuse := func(what string, err error) error {
		return runtime.LeakCheckRefusal{Cause: leakguard.Cause(what, err)}
	}
	tag := session.LeakCheckTag
	if tag == "" || session.LeakCheckInstalled.Load() || !setting.Configured() {
		return nil
	}
	if r.leakCheck == nil {
		return refuse("the daemon runs with no GitHub App, so it cannot read "+setting.Repository.String(), nil)
	}
	served, err := r.leakCheck.Get(ctx, tag)
	if err != nil {
		if marked := appauth.LaunchFailure(err); errors.As(marked, new(*runtime.CredentialRefused)) || errors.As(marked, new(*runtime.CredentialWaits)) {
			return fmt.Errorf("read it at %s: %w", tag, marked)
		}
		return refuse(err.Error(), nil)
	}
	switch {
	case served.ManifestSHA256 == "":
		return refuse("the check the daemon read at "+tag+" has no manifest digest", nil)
	case !r.launchers.Current(session):
		return refuse("the actor's launcher reconnected before the shared public leak check could be pushed", nil)
	case served.ManifestSHA256 != setting.ManifestSHA256:
		return refuse(fmt.Sprintf("the check the daemon served at %s has manifest digest %s, but the role would be told %s",
			tag, served.ManifestSHA256, setting.ManifestSHA256), nil)
	}
	hop, cancel := context.WithTimeout(ctx, leakCheckHopBound)
	defer cancel()
	for _, frame := range served.Frames {
		answer, confirmed, err := r.launchers.RequestSession(hop, session, frame, launcherconn.SliceWaiter(frame.ID, frame.Index))
		if err != nil {
			if hop.Err() != nil && ctx.Err() == nil {
				return refuse(fmt.Sprintf("the actor's launcher did not answer the install of %s within %s", tag, leakCheckHopBound), nil)
			}
			return refuse(fmt.Sprintf("the actor's launcher did not answer the install of %s", tag), err)
		}
		result, ok := answer.(shimwire.LauncherLeakCheckResult)
		if !ok {
			return refuse(fmt.Sprintf("the actor's launcher answered slice %d of %s with a %s frame", frame.Index, tag, answer.FrameType()), nil)
		}
		if err := result.Validate(); err != nil {
			return refuse(fmt.Sprintf("the actor's launcher answered slice %d of %s with a malformed result", frame.Index, tag), err)
		}
		if !result.OK {
			return refuse(result.Error, nil)
		}
		if !result.Installed {
			continue
		}
		confirmed.LeakCheckInstalled.Store(true)
		r.log.Info("launcher leak check: the actor's launcher installed the shared public leak check the daemon read",
			"launcher", token, "actor", uid, "repository", setting.Repository.String(), "tag", tag,
			"manifest_sha256", served.ManifestSHA256, "bytes", len(served.Body), "slices", len(served.Frames))
		return nil
	}
	return refuse(fmt.Sprintf("the actor's launcher took every slice of %s without installing it", tag), nil)
}

var loginCache sync.Map

func readSessionLogin(file string) (shimwire.Secret, error) {
	if v, ok := loginCache.Load(file); ok {
		return v.(shimwire.Secret), nil
	}
	if file == "" {
		return "", errors.New("the runtime names no file of the session store's login (runtime.actors.daemon_session_dsn_file)")
	}
	body, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read the session store's login: %w", err)
	}
	login := strings.TrimSpace(string(body))
	switch {
	case login == "":
		return "", fmt.Errorf("the session store's login file %s is empty", file)
	case len(login) > shimwire.MaxSessionDSN || strings.ContainsAny(login, "\r\n\x00"):
		return "", fmt.Errorf("the session store's login file %s holds more than one line of at most %d bytes", file, shimwire.MaxSessionDSN)
	}
	loginCache.Store(file, shimwire.Secret(login))
	return shimwire.Secret(login), nil
}

// slots are the launcher slots of an actor of kind: the controller's alone, or every issue role.
func (r *Runtime) slots(kind OwnerKind) []claim.Agent {
	if kind == OwnerController {
		return []claim.Agent{claim.Agent(claim.RoleController)}
	}
	slots := make([]claim.Agent, 0, len(r.issueRoles))
	for _, role := range r.issueRoles {
		slots = append(slots, claim.Agent(role))
	}
	return slots
}

func (r *Runtime) workspaceOf(kind OwnerKind, spec runtime.SpawnSpec) (string, error) {
	if kind == OwnerController {
		return "", nil
	}
	return rolestart.WorkspaceDir(spec.Repository, spec.Issue)
}

// ensureActor returns the owner's live record with its actor's UID: it records a fresh name, then
// creates the actor, and binds the UID Agent Substrate gave it.
func (r *Runtime) ensureActor(ctx context.Context, kind OwnerKind, key string) (Owner, error) {
	template := r.actors.IssueTemplate
	if kind == OwnerController {
		template = r.actors.ControllerTemplate
	}
	var owner Owner
	for attempt := 1; ; attempt++ {
		name, err := newActorName(kind, key)
		if err != nil {
			return Owner{}, err
		}
		owner, _, err = r.owners.Reserve(ctx, Owner{Atespace: r.atespace, Name: name, Kind: kind, Key: key, Template: template})
		if errors.Is(err, ErrNameTaken) && attempt < reserveAttempts {
			continue
		}
		if err != nil {
			return Owner{}, fmt.Errorf("record actor %s/%s: %w", r.atespace, name, err)
		}
		break
	}
	if owner.UID != "" {
		r.keep(owner)
		return owner, nil
	}
	actor, err := r.substrate.CreateActor(ctx, owner.Atespace, owner.Name, owner.Template)
	if err != nil {
		// The name was recorded before the call, so an actor of that name is this record's, from
		// this call or an earlier one whose answer was lost. Agent Substrate's CreateActor takes no
		// request ID, so one read by name is the only way to learn its UID.
		found, readErr := r.substrate.GetActor(ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name})
		if readErr != nil {
			return Owner{}, fmt.Errorf("create actor %s/%s from template %s: %w", owner.Atespace, owner.Name, owner.Template, errors.Join(err, readErr))
		}
		r.log.Info("actor runtime: CreateActor answered an error, and the recorded name holds an actor: the record takes it",
			"actor", owner.Name, "uid", found.UID, "createError", err)
		actor = found
	}
	bound, err := r.owners.Bind(ctx, owner.Atespace, owner.Name, actor.UID)
	if errors.Is(err, ErrOwnerClosed) {
		deleteErr := r.substrate.DeleteActor(ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: actor.UID})
		if deleteErr != nil {
			deleteErr = fmt.Errorf("and its delete failed: %w", deleteErr)
		}
		return Owner{}, fmt.Errorf("bind actor %s/%s (uid %s): its record was closed while it was created, so the daemon deleted it: %w",
			owner.Atespace, owner.Name, actor.UID, errors.Join(err, deleteErr))
	}
	if err != nil {
		return Owner{}, fmt.Errorf("bind actor %s/%s (uid %s): %w", owner.Atespace, owner.Name, actor.UID, err)
	}
	r.keep(bound)
	return bound, nil
}

// ensureRunning returns the actor's launcher link: the one it has open, or the one its launcher
// opens after the daemon writes its egress policy and resumes it.
func (r *Runtime) ensureRunning(ctx context.Context, owner Owner) (*launcherconn.Link, error) {
	if link := r.links.Link(owner.UID, owner.UID); link != nil && !link.Closed() {
		return link, nil
	}
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	if err := r.substrate.PutEgressPolicy(ctx, ref, r.rules); err != nil {
		return nil, fmt.Errorf("write the egress policy of actor %s: %w", owner.Name, err)
	}
	wait := ctx
	_, resumeErr := r.substrate.ResumeActor(ctx, ref)
	if resumeErr != nil {
		// A resume of an actor that runs can be refused while its launcher reconnects: wait for the
		// link a while before the refusal counts.
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(ctx, launchBound)
		defer cancel()
	}
	link, err := r.links.Await(wait, owner.UID, owner.UID)
	if err != nil {
		if resumeErr != nil {
			return nil, fmt.Errorf("resume actor %s: %w", owner.Name, resumeErr)
		}
		return nil, fmt.Errorf("wait for the launcher of actor %s: %w", owner.Name, err)
	}
	return link, nil
}

// adoption is the launcher_adopt of the owner's actor for spec: each of slots, no launcher token
// (each role says hello with the actor token), the cipher token route, from which
// the launcher keeps the actor token for Cipher's audience where each role's login reads a pod's
// projected token, and the issue's workspace and its provision, or the controller's tree root.
// The provision is told what a pod's workspace-init is told (sandbox initEnvironment): the git
// origin's base URL that spec's roles are told and the CA bundle of their launch secrets, which the
// clone's origin then names, and the branches of the issue's running tasks, whose working copies a
// fresh disk restores.
func (r *Runtime) adoption(ctx context.Context, owner Owner, spec runtime.SpawnSpec, slots []claim.Agent) (shimwire.LauncherAdopt, error) {
	roles := map[string]shimwire.LauncherAdoptRole{}
	for _, slot := range slots {
		roles[string(slot)] = shimwire.LauncherAdoptRole{GH: r.adoptedGitHub(owner, slot)}
	}
	frame := shimwire.LauncherAdopt{Issue: owner.Key, Workspace: rolestart.TreeRoot, Roles: roles, Actor: true,
		CipherTokenURL: r.actors.TokenRoutes.Cipher}
	if owner.Kind == OwnerController {
		return frame, nil
	}
	dir, err := rolestart.WorkspaceDir(spec.Repository, spec.Issue)
	if err != nil {
		return shimwire.LauncherAdopt{}, err
	}
	frame.Repo, frame.DefaultBranch, frame.Workspace = spec.Repository.String(), spec.DefaultBranch, dir
	frame.InitArgv = []string{r.start.Legion, "workspace-init", "provision", "--issue", spec.Issue, "--repo", spec.Repository.String(),
		"--default-branch", spec.DefaultBranch, "--root", rolestart.TreeRoot, "--credential-helper", workspace.GitHubCredentialHelper}
	frame.InitEnv = []string{"PATH=" + provisionPath, "HOME=" + launcher.Home, "TMPDIR=/tmp"}
	base := spec.Env[workspace.GitBaseURLVariable]
	if base != "" {
		frame.InitEnv = append(frame.InitEnv, workspace.GitBaseURLVariable+"="+base)
	}
	if r.taskBranches != nil {
		branches, err := r.taskBranches(ctx, spec.Issue)
		if err != nil {
			return shimwire.LauncherAdopt{}, fmt.Errorf("read the branches of the running tasks of %s: %w", spec.Issue, err)
		}
		if len(branches) > 0 {
			frame.InitEnv = append(frame.InitEnv, workspace.TaskBranchesEnv+"="+strings.Join(branches, "\n"))
		}
	}
	if r.tokens == nil {
		return shimwire.LauncherAdopt{}, fmt.Errorf("the workspace provision of %s has no GitHub token: the actor runtime was built with no token source", spec.Issue)
	}
	token, err := r.tokens.Token(ctx, spec.Repository)
	if err != nil {
		return shimwire.LauncherAdopt{}, fmt.Errorf("mint the provisioning token for %s: %w", spec.Repository, err)
	}
	frame.Provision = map[string]string{launcher.ProvisionTokenFile: token}
	if ca := spec.Secrets[workspace.GitOriginCASecret]; ca != "" && base != "" {
		frame.Provision[workspace.GitOriginCASecret] = ca
	}
	return frame, nil
}

// adopt sends the actor its adoption for spec, naming slots and each slot its launcher serves,
// unless its launcher took the same one on this connection, and waits for the provision of its
// workspace.
func (r *Runtime) adopt(ctx context.Context, link *launcherconn.Link, owner Owner, spec runtime.SpawnSpec, slots []claim.Agent) error {
	frame, err := r.adoption(ctx, owner, spec, withServed(slots, link.Roles()))
	if err != nil {
		return err
	}
	digest, err := launcherconn.FrameDigest(frame)
	if err != nil {
		return err
	}
	if !link.TookDigest(digest) {
		result, err := link.Adopt(ctx, frame)
		if err != nil {
			return err
		}
		if !result.OK {
			return fmt.Errorf("the launcher of actor %s refused it: %s", owner.Name, result.Error)
		}
	}
	if owner.Kind == OwnerIssue {
		r.mu.Lock()
		r.repos[owner.Key] = spec.Repository
		r.mu.Unlock()
	}
	return nil
}

func (r *Runtime) nameSession(loc runtime.Locator, spec runtime.SpawnSpec, fresh string) {
	session := fresh
	switch {
	case spec.ResumeSession != "":
		session = spec.ResumeSession
	case spec.ResumeSessionFile != "" && runtime.Of(spec.Backend) == runtime.BackendClaude:
		slot, _ := spec.Claim.Slot()
		session, _ = claudelaunch.ResumeSession(rolestart.ClaudeConfigDir(slot), spec.ResumeSessionFile)
	case spec.ResumeSessionFile != "":
		session = spec.ResumeSessionID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if session == "" {
		delete(r.sessions, loc.Claim)
		return
	}
	r.sessions[loc.Claim] = launchedSession{incarnation: loc.Incarnation, session: session}
}
