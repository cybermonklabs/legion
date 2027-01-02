package actors

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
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
	if err := r.moveOut(ctx, kind, key); err != nil {
		return fail("move its old Sandbox off the Agent Sandbox runtime", err)
	}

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
	if reason := codexHomeLost(owner, spec); reason != "" {
		return fail("keep the Codex session home", fmt.Errorf("its issue volume cannot be reused: %s", reason))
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
	prepared := loc
	if spec.PrepareTaskPodStart != nil {
		// The start is prepared with the connection of the role's launcher, as a pod's is: after a restart,
		// or after a start that failed once sent, the same launcher on a later connection that holds no
		// start of the generation can then prove that nothing of it was left (ReadPreparedTaskStart).
		connection := session.ConnectionIdentity()
		connection.PreparedAt = r.now().UTC()
		prepared.PreparedOn = &connection
		if err := spec.PrepareTaskPodStart(starting, prepared); err != nil {
			return fail("confirm the task in its selected role slot", errors.Join(runtime.ErrTaskPreparation, err))
		}
	}
	if spec.CheckProcessStart != nil {
		if err := spec.CheckProcessStart(starting); err != nil {
			return fail("check the issue before starting its role", err)
		}
	}
	var taken atomic.Bool
	var unresolved func(context.Context) error
	if spec.OrderProcessStart != nil {
		finish, err := spec.OrderProcessStart(starting, spec.Issue, func(context.Context) (bool, error) {
			return taken.CompareAndSwap(false, true), nil
		})
		if err != nil {
			return fail("order its start with the issue's stop", err)
		}
		defer func() { finish(unresolved) }()
	}
	if spec.OrderProcessStart != nil && !taken.CompareAndSwap(false, true) {
		return fail("start through its launcher", runtime.ErrProcessStartStopped)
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
		if stopErr != nil && spec.OrderProcessStart != nil {
			unresolved = r.retryIssuedStop(spec.Claim, owner.UID, spec.Generation)
		}
		if prepared.PreparedOn != nil && !errors.Is(err, runtime.ErrNoProcessStarted) {
			// The start may have reached the launcher. Its next connection is a later one than the start
			// was prepared on, so the daemon can prove the start's end there.
			session.Close()
		}
		return fail("start through its launcher", errors.Join(err, stopErr))
	}
	r.record(loc)
	r.nameSession(loc, spec, in.Session)
	return loc, nil
}

// retryIssuedStop is the stop that the issue's stop order sends again when a start it ordered got
// no answer and the stop after it failed too, so the generation may run: the same stop with a new
// ID. Only a closed owner record settles it with no stop, since the actor it named is deleted; a
// suspended actor keeps its processes in its snapshot, so its stop waits for its launcher.
func (r *Runtime) retryIssuedStop(token claim.Token, uid string, generation uint64) func(context.Context) error {
	return func(ctx context.Context) error {
		stopping, cancel := context.WithTimeout(ctx, launchBound+r.stopGrace)
		defer cancel()
		if _, connected := r.launchers.State(token, uid); !connected {
			_, live, err := r.owners.ByUID(stopping, uid)
			if err != nil {
				return err
			}
			if !live {
				return nil
			}
		}
		stop := r.stopFrame(generation)
		stop.ID += "-" + uuid.NewString()
		return r.launchers.Stop(stopping, token, uid, stop)
	}
}

// codexHomeLost is why a Codex start that continues its session home cannot run in the owner's
// actor, or "" when it can. A resume from a session file, or a start whose Codex home an earlier
// generation made, reads that home from the actor's volume. An actor that never ran, as one whose
// record this spawn or an earlier one just created, has an empty volume: its record names no
// volume and no worker, which Agent Substrate names at its first resume. The Agent Sandbox runtime
// refuses such a start into a pod on a new volume with the same error (sandbox relaunch).
func codexHomeLost(owner Owner, spec runtime.SpawnSpec) string {
	continues := spec.ResumeSessionFile != "" || (spec.CodexHomeGeneration != 0 && spec.CodexHomeGeneration < spec.Generation)
	if runtime.Of(spec.Backend) != runtime.BackendCodex || !continues || len(owner.Volumes) != 0 || owner.WorkerPool != "" {
		return ""
	}
	return fmt.Sprintf("actor %s was just created and has never run, so its volume holds no Codex session home", owner.Name)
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

func readSessionLogin(file string) (shimwire.Secret, error) {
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

// ensureActor returns the owner's live record with its actor's UID: it records a fresh name and
// the request ID of its create, then creates the actor with that ID, and binds the UID Agent
// Substrate gave it (createRecorded).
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
		owner, _, err = r.owners.Reserve(ctx, Owner{Atespace: r.atespace, Name: name, RequestID: uuid.NewString(),
			Kind: kind, Key: key, Template: template})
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
	bound, err := r.createRecorded(ctx, owner)
	if err != nil {
		return Owner{}, err
	}
	r.keep(bound)
	return bound, nil
}

// errCreateAborted marks a CreateActor that Agent Substrate refused: the create is aborted, and
// its record is closed with no actor.
var errCreateAborted = errors.New("the create was refused, so its record is closed with no actor")

// createRecorded creates the actor of a record that holds no UID, with the request ID that the
// record holds, and binds the UID of the response. A create that may have started is settled by
// the same create alone: the one with the same request ID returns the actor that the first one
// made. So the create goes again until Agent Substrate answers it (resend), and a ctx that ends
// first leaves the record as it is (errNoAnswer); the actor's next step sends the same create
// again. The owner reads no actor to learn what became of its create. A refusal, ErrExists too,
// aborts the create: the record is closed with no actor (errCreateAborted), and the next spawn
// records a new name. An actor whose record was closed while it was created is deleted by its UID.
// The caller holds the owner's key lock.
func (r *Runtime) createRecorded(ctx context.Context, owner Owner) (Owner, error) {
	var created substrate.Actor
	err := r.resend(ctx, owner, "CreateActor", func(ctx context.Context) error {
		actor, err := r.substrate.CreateActor(ctx, owner.Atespace, owner.Name, owner.Template, owner.RequestID)
		created = actor
		return err
	})
	switch {
	case errors.Is(err, errNoAnswer):
		return owner, fmt.Errorf("create actor %s/%s from template %s: %w", owner.Atespace, owner.Name, owner.Template, err)
	case err != nil:
		refused := fmt.Errorf("create actor %s/%s from template %s: %w: %w", owner.Atespace, owner.Name, owner.Template, errCreateAborted, err)
		closed, closeErr := r.owners.CloseUnbound(ctx, owner.Atespace, owner.Name)
		if closeErr != nil {
			return owner, errors.Join(refused, fmt.Errorf("close its record: %w", closeErr))
		}
		return closed, refused
	}
	bound, err := r.owners.Bind(ctx, owner.Atespace, owner.Name, created.UID)
	if errors.Is(err, ErrOwnerClosed) {
		ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: created.UID}
		deleteErr := r.resend(ctx, owner, "DeleteActor", func(ctx context.Context) error {
			return r.substrate.DeleteActor(ctx, ref)
		})
		if errors.Is(deleteErr, substrate.ErrGone) {
			deleteErr = nil
		}
		if deleteErr != nil {
			deleteErr = fmt.Errorf("and its delete failed: %w", deleteErr)
		}
		return owner, fmt.Errorf("bind actor %s/%s (uid %s): its record was closed while it was created, so the daemon deletes it: %w",
			owner.Atespace, owner.Name, created.UID, errors.Join(err, deleteErr))
	}
	if err != nil {
		return owner, fmt.Errorf("bind actor %s/%s (uid %s): %w", owner.Atespace, owner.Name, created.UID, err)
	}
	return bound, nil
}

// ensureRunning returns the actor's launcher link that its connection serves. It first finishes a
// transition that the owner's record holds (settle); a rescue holds the actor until its pod's
// removal is confirmed. An actor that its record holds running and whose launcher has a link needs
// nothing more once its connection serves the link. Any other is resumed: the record takes the
// resume before the call, and says the actor runs only once its launcher serves the link.
func (r *Runtime) ensureRunning(ctx context.Context, owner Owner) (*launcherconn.Link, error) {
	records, err := r.sleepRecords()
	if err != nil {
		return nil, err
	}
	owner, sleep, err := r.settle(ctx, records, owner)
	if err != nil {
		return nil, err
	}
	if !sleep.Suspended && r.links.Link(owner.UID, owner.UID) != nil {
		serving, cancel := context.WithTimeout(ctx, launchBound)
		link, err := r.links.Await(serving, owner.UID, owner.UID)
		cancel()
		if err == nil {
			return link, nil
		}
	}
	link, _, err := r.resume(ctx, records, owner, sleep)
	return link, err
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
