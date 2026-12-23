package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Spawn starts a fresh agent for spec's claim, over whatever the claim's Sandbox already holds
// (decision 3a): a relaunch before the agent's first registration — the registration deadline, a
// death before registration, a retried launch, boot finishing a launch a crash interrupted — is a
// Spawn over an existing Sandbox. A spec that names a session to continue, by its file
// (ResumeSessionFile) or by its id (ResumeSession), or that asks the agent's own command to
// resolve one (ResumeByAgent), is refused before anything is touched: continuing a recorded agent
// is Resume's, and a fresh agent continues nothing. spec.Plugins travels with a claim that has
// registered a session (specs.SpawnSpec), which a Spawn's claim never has yet, and is cleared here
// anyway, so a Spawn installs nothing and a fresh pod always loads the image's copies. The one
// Spawn that keeps it is a fresh agent in place of a Resume this runtime refused with
// runtime.ErrResumeDirectoryUnknown (spec.InPlaceOfResume): that Resume's pod is kept, and its
// image's plugin is older than this daemon's, so the pair is installed there as a stale-plugin
// Resume installs it, and relaunch drops it where the launch replaces the pod.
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

// Resume starts the agent spec's claim recorded, again, from the session spec names by exactly one
// of its file (ResumeSessionFile) and its id (ResumeSession, for a claim that records no file of
// it): a spec naming neither has nothing to continue, and one naming both names two sessions. A
// spec that asks the agent's own command to resolve the id (ResumeByAgent) names that id, or it is
// refused: there is nothing for the agent to resolve. Each refusal comes before anything is
// touched. prev is a hint: the issue's Sandbox is found by name. A suspended Sandbox waits out its
// pod before restarting; an active issue pod starts only this role. The launcher checks the
// session file before starting the child, and looks a session named by its id alone up in the
// session table, so a missing retained session never becomes a fresh agent. A session named by its
// id alone is named only to a launcher whose hello said it can make that lookup: through any other,
// relaunch answers runtime.ErrSessionLookupUnavailable having sent nothing, and the caller's next
// Resume, with ResumeByAgent, names no session to the launcher and has Oh My Pi's own
// `--resume=<id>` resolve it (agentArgv, launcherCommand).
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
		return runtime.Locator{}, fmt.Errorf("sandbox runtime: resume: %w", err)
	}
	return r.relaunch(ctx, prev, spec)
}

// relaunch ensures the claim's pod once, then starts only this role's worker-shim through its
// authenticated launcher. An existing healthy pod is never suspended or reinitialized when another
// role starts or one role recovers. A pod is not healthy when it cannot run the role as a pod
// created now would: it holds, for one of its roles, something fixed for its life that a pod created
// now is not handed and whose worker this daemon cannot ask to push its work first (movedInPod,
// the rule evaluate reads such a role StaleAddress by): it runs the layout before one container,
// one launcher container per role (movedLayout), whose workers predate the update round's
// contract, or its launchers dial a stream other than the one a pod created now is handed, and
// they never redial, so they never reach this daemon at all. The first role relaunched after one
// of these replaces it, and its siblings resume into the new pod.
//
// A live pod a round covers (roundCovers) that has merely drifted from the configuration — a
// container on another image, the kind's reservation, an operator volume or mount, the disk size,
// the ServiceAccount it runs as, the role's overlays, the secrets broker's enrollment,
// its leak check digest or the GitHub owners its gh volume projects a directory for
// (PodDrift) — is kept, whatever its age, and this role is started in it. Such a pod keeps working
// until a release of it where its drift only drains, and is replaced by an update round where the
// drift is of a kind that breaks it; the round first asks every role in it to do the steps of its
// update message (supervise.UpdateTask) and answer, and then ends the pod (ReplacePod): replacing
// it at a launch would end every role's turn in it and delete the issue's disk with everything
// unpushed on it (INFRA-484). A launch into a drifted pod is therefore an ordinary launch, the
// install of a stale-plugin pair (spec.Plugins, LEGION-164) included, which brings this launch's
// agent onto the current plugin without a fresh pod. Its role is started as the kept pod was
// built and not as the configuration now reads: two of those drift facets, the broker's
// enrollment and the role's overlays, are named in the role's own start command, and a process
// started against what its pod cannot carry refuses to run, never registers, and so never answers
// a round. The enrollment is read from the volumes of that pod's own stored template (keptBy,
// keptPod), and the role's PI_CONFIG_FILES is the entries the pod's record says it was made with
// (settingsOverlaysAnnotation; the configuration's, for a pod with no record), then its unit's
// arms' files, each where the pod can be shown to hold it (keptOverlays, overlayHolding). A
// launch that leaves any entry out says so in one line once its start is sent. A pod whose
// template says nothing this daemon can read is replaced at launch, as every drifted pod was
// before the round.
//
// A launch that would keep an issue pod with another session store waits for its update round.
// It names the pod without starting a role there, so a resumed pause can allow a replacement
// when only these launches still need the pod.
//
// A live pod built before this role, a role the deployment defined since, is kept too, and this
// role is not started in it: the launch writes nothing and waits for that pod's update round or
// its release (runtime.AwaitsPodUpdate). Such drift drains (runtime.DriftRoles): every role the pod
// was built with keeps working in it. A start waits on it all the same. A start with a row waits
// on its row (internal/daemon's roleWaitsForItsPod) and never reaches this launch; a launch with
// no row — a resume, a retry, the boot's launch of an unfinished claim — is refused here with a
// wait that names the pod (runtime.AwaitingPodRound), which the supervisor keeps on the claim and
// charges nothing for. Either way the wait ends with the daemon's update round over the pod,
// which replaces it. That round opens at once, unless a keep of the pod whose read came after the
// wait began still stands, and then the controller is told what the wait waits on
// (internal/daemon's podKeepStands). The round asks each role to push first, and its read of the
// workspace keeps a pod that holds work that origin lacks until that work is pushed.
//
// Such a pod is kept unless the update round over it is over by the daemon's rule for a round with
// no process in its pod (Options.RoundPodEnds, dispatch://INFRA-4109 R7): no role process runs in
// it, and nothing holds it — no suspension that holds (the operator's or the controller's), no
// project pause, and, before the round's bound, no role that holds the round's ask it has not
// answered. The round would replace such a pod a moment later, so a role started
// in it would have its first turn ended and be launched a second time, as INFRA-4455's tester was
// on 2026-11-19. The daemon is asked under the pod's launch
// turn, so the round's bound is read when the launch runs rather than when the role was resumed,
// and a yes has this launch make the round's own replacement: the Suspended patch names the pod
// under the round's mark (displacing, suspendAnnotating, roundReplacement), and the role starts
// in the new pod, as in any replacement. An error of that reading fails the launch as any step
// does.
//
// A live pod no round covers is replaced here for every kind of drift instead, as every launch did
// before the round existed: no round is ever opened over such a pod, so a launch that kept it
// would leave its role in a pod the configuration has left behind for ever (movedInPod,
// roundCovers). Every facet of the pod itself but the account reaches this launch as a moved
// address — the two whose worker cannot be reached at all and the four driftedInPod reads, which
// in a covered pod are a round's — and the shape its template was built from is read here
// (shapeDrift, the one reading PodDrift takes of a covered pod's shape). A launch installing a
// stale-plugin pair (spec.Plugins, LEGION-164) into such a pod, the project controller's, reads one
// key of that shape alone, the image (podImageDrift). A controller pod built on another image is
// replaced: the install puts the release's plugins under the agent and nothing more, so the kept
// pod would go on running another release's legion launcher as its process 1 and another
// release's Oh My Pi, where the fresh pod on the configured image carries the release's own of
// each, and so nothing is installed into it. A controller pod whose other facets alone drifted —
// its reservation, an operator volume or mount, its disk — is kept and the pair installed into it,
// as it always was: the install, not a fresh pod, is what brings that agent onto the current
// plugin, and the next launch that installs nothing replaces the pod for those facets. A pod
// replaced for any other reason in the same sweep still is. An issue pod is kept by an installing
// launch as by every launch, whatever of its shape moved, its image included, and the pair is
// installed into it, unless its update round is over (Options.RoundPodEnds, above): the
// installing launch then makes the round's own replacement, as every launch does, and installs
// nothing into the new pod.
//
// A ServiceAccount other than the configured one (accountDrift) is answered by whoever answers
// the pod's other drift. A launch into a pod a round covers keeps it for the account as for every
// other drift, and leaves it to that pod's round, which has every worker in it do the steps of its
// update message (supervise.UpdateTask) before the pod is ended. A launch into a pod no round
// covers replaces it for the account whatever it is installing, since no round will ever come for
// such a pod: the account is fixed for the pod's life, and until the pod is created afresh its
// agents go on holding the identity the old account grants, so an old account can be deleted only
// once every pod of it has gone.
//
// Replacing a live pod — its Sandbox Running, the pod its own, not ended, its init containers
// passed, and not a pod its node never started (neverStarted) — ends the process of every role
// still running in it, wherever its turn stood, so the Suspended patch that replaces it names it on
// the Sandbox in the same write (displacing, suspendAnnotating): evaluate then reports each of
// those roles ended by the daemon's replacement (Displaced), which the supervisor resumes uncharged
// (LEGION-729). A pod already ended, or never the Sandbox's, is named nothing displaced: its roles
// ended with it. Nor is a pod that never started, where no role ran: the launch that waited the
// pod's start bound on it (startBound) was charged, and the next one replaces it rather than
// waiting on it again. Where the Sandbox still runs and its own pod ended with a reason
// (runtime.PodEnd), the Suspended patch that replaces that pod records the end on the Sandbox
// instead, keyed by the pod's uid (suspendRecordingEnd): an eviction ends every role of the pod,
// and a role whose next check comes after this launch has replaced the pod reads the eviction
// from there (evaluate's endedPod), since the pod's own reason goes with the pod. Before each
// start the Sandbox records the addresses the generation is handed (recordAddresses). A new pod is
// provisioned by its kind (podKind.provision), under nothing but the pod's own launch turn: an
// issue pod has its workspace's provisioning token minted, the controller's pod needs nothing. A
// workflow claim passed its tree's lifecycle check before the call (supervise's checkLaunch), so
// the tree's cleanup, which waits for every claim of the tree to retire, lists whatever Sandbox
// this creates. Every Kubernetes request of the launch is sent again while the API server answers
// it overloaded, up to the launch's own deadline for it (launching, resend), so a server under load
// slows the launch rather than failing it.
// Once the launch holds the pod's turn it reads the plan under the read's own deadline (issueSlots,
// call), then bounds the try that follows on the runtime's own account (tryBound): a try that never
// answers ends at the bound with an error naming it,
// which the supervisor charges as a launch failure and tries again; one the caller's own context
// ends is not the bound's, and the supervisor charges it nothing. The cleanups of a failed try
// (suspendFailedLaunch, stopIssuedChild) run on the caller's context with bounds of their own,
// since the try's bound may be what ended it.
// On an error the caller owns stopping its previous process (runtime.Runtime's Spawn and Resume);
// relaunch stops only the child it may itself have started: a Start the launcher received but did
// not answer in time (stopIssuedChild). A launch installs its plugin pair (launcherCommand) only
// when spec.Plugins is set and the pod was kept rather than replaced: a pod replaced for any
// reason — a suspended Sandbox, a lost launcher binding, a failed init, a pod that never started, a
// moved address, an update round that is over, a controller pod built on another image — comes up
// on the configured image, which the boot gate holds to the daemon's contract, so its copies are
// already right; carrying the install onto a fresh pod would be installing over a pair already
// current. l.spec.Plugins is cleared in that case before launcherCommand builds its argv.
//
// An issue Sandbox whose disk shape is not the one this launch renders (supersededDisk) is
// replaced with the pod. It is one of the release before the pod-owned disk, which owns an
// `issue` claim template with no kept label. Or it owns no template where the launch keeps its
// volume (keptVolume). Or it owns a kept volume where the launch keeps none, or a kept volume of
// another storage class, size or access modes. volumeClaimTemplates is immutable in the CRD, so
// the only way to the launch's shape is to delete the Sandbox and create it again
// (replaceSupersededSandbox). That replacement carries the name the suspension wrote onto the
// Sandbox it creates, and keeps it in the runtime's hands while the issue has no Sandbox at all
// (stranded), so the roles that the replacement ended are read as displaced rather than dead, in
// the gap between the delete and the create too.
//
// The other disk shape alone ends no live pod whose shape record drifts (shapeDrift). Each change
// that moves an issue's disk shape moves that record too: keep_volume, the issue's sandbox, the
// microVM block's storage class and the disk's size. Each of those drains, so the pod keeps
// working on its own disk until a release of it (or a round for a kind that breaks ends it), and
// the launch after that, which finds no live pod, replaces the Sandbox. A live pod whose record
// does not drift is replaced here, with its Sandbox: that is the cutover from the release before
// the pod-owned disk. Every launch that replaces the pod, for any reason, replaces a Sandbox of
// the other shape with it, so the Running patch never writes a pod that mounts a claim its
// Sandbox does not own.
//
// A launch resets a kept volume in the same way (volumeReset): it replaces the Sandbox, and with it
// the claim, before it provisions. It does so where the stored pod shows that an init container
// failed on the volume for a cause local to it (localInitFailure). It does so too where the Sandbox
// carries the reset mark (volumeResetAnnotation), which ReplacePod or the release wrote when they
// took such a pod down. A launch that resets the volume for the pod's fault writes the mark too,
// before it deletes the Sandbox (suspendOver): in the patch that suspends a Running Sandbox
// (suspendRecordingEnd), and in a patch of its own for a Sandbox already Suspended. So
// a launch that stops before its delete leaves the reset to the next launch. A fault on a kept
// volume stays there for each later pod of the issue, and only a new volume cures it. Such a pod is
// not live, so the launch replaces it in any case. The Sandbox that the reset creates carries no
// mark (createSandbox).
//
// A Sandbox that a release kept carries the release's record that it deleted the Secrets of the
// Sandbox (secretsReleasedAnnotation). A launch that keeps such a Sandbox removes that record
// before it writes the first Secret (provision), so the record is never on a Sandbox that owns a
// Secret. A Sandbox that a replacement creates carries no record.
//
// A launch that builds its pod writes the gateway-class mark of its target: the create of a
// Sandbox carries the mark of a read of the target made just before it (createSandbox); the pod
// template is written whole while the Sandbox is Suspended, with the mark decideMark's rule
// decides from a read of the Sandbox and then of the target (writeLaunchTemplate); the mark is
// written again from fresh reads until a pass finds nothing to write, the launch's last read of the
// record (settleLaunchMark); and only then is the Sandbox set Running, fenced to that pass's mark
// (setLaunchRunning), so the pod starts with the mark of that last read or a newer one a change's
// own row wrote. A try that fails with a write of the mark refused or its answer lost tells the
// daemon of the target before it fails (Options.LaunchMarkRefused), whose row writes the mark at
// its own pace. A launch that keeps a live pod writes no template, so no mark.
//
// A Resume of a session by its id alone (spec.ResumeSession without ResumeByAgent) whose role's
// launcher has not said in its hello that it can look the id up ends once that launcher has
// connected, with an error wrapping runtime.ErrSessionLookupUnavailable that names the claim, its
// Sandbox and the pod, having stopped, recorded and sent nothing in the pod; the supervisor's next
// Resume, which has the agent's own command resolve the id, ensures the Sandbox, reads the launcher
// bindings and waits for the launcher again.
//
// A launch that replaces a pod a round covers on its own account — a pod that is not live with a
// pod of its own in a Sandbox not suspended, a moved facet (movedInPod), another disk shape
// (supersededDisk), unbound launchers (launcherBound), or a stored template it cannot read
// (keptBy) — takes a disk that may hold work no role pushed (R7 of #5285). Before
// the suspension it has a launcher of the pod read the issue's workspace where the pod is live and
// a connected launcher of it can read, and has the daemon record what the act takes
// (launchTaken, Options.LaunchTakes). Once the pod is gone, and the Sandbox too where the act
// deletes it with its kept volume, it hands the daemon what it took (Options.LaunchTook), which
// tells the issue's architect. A replacement that keeps the issue's kept volume and its Sandbox
// takes no disk and is handed nothing.
//
// Such a pod may be one in which a project's pause stopped a role, whose work may lie on a head no
// working copy and no bookmark reaches. Where a stop of a pause covers a pod the act would end —
// its live pod, or one of its own that is not live and not already being deleted, in a Sandbox
// not suspended (Options.PauseStopCovers) — the launch reads the stops before anything else
// (pauseStopRead). A live pod has a launcher of it read every head of its disk; a pod that is not
// live has no launcher to read it, so that read cannot be made. A read that finds work that origin
// lacks, or that cannot be made, keeps the pod: the launch writes, records and patches nothing,
// hands the daemon the keep (Options.PauseStopKept), and answers runtime.AwaitingPodRound naming
// the pod, so its claim waits for the pod's update round, which replaces the pod only over a clean
// read of every head too. A clean read lets the replacement go on, and is the read the daemon is
// told of (launchTaken). The launch logs the read either way, with the pod's uid, its scope and
// what it found. Where the daemon keeps the pod now (runtime.PauseStopKeepNow) — the issue's
// decline of the pod that such a keep wrote still stands, or a pause is in force and a sibling's
// machine is in a decision — the launch keeps the pod in the same way with no read
// (pauseStopKeptNow), so the claim's wait, tried again every minute, reads the disk once until
// something that can change what the read finds has happened. A pod already being deleted goes
// whatever the launch does, and the launch asks nothing of it. Where no stop covered a live pod at
// that first ask, a pause may stop a role in it while the launch makes its ordinary read
// (launchTaken), since a stop takes no launch turn: the launch reads the stops again after that
// read and before anything takes the pod, and a stop that covers the pod now keeps it in the same
// way, with a line that says the stop came during the read, as a keep now of the daemon's keeps it
// with its own line (pauseStopRecheck). Where the read before the replacement found work or could
// not be made, the daemon's record of what the act takes reads the stops once more in its own
// transaction (Options.LaunchTakes), and a stop that committed after the launch's last reading
// keeps the pod in the same way (pauseStopAtRecord). A replacement over a clean read writes no
// record, so for it that last reading under the launch turn is the last word, and a stop that
// commits between that reading and the suspension is not read
// (docs/kubernetes/pausing-a-project.md names this window).
func (r *Runtime) relaunch(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (locator runtime.Locator, failed error) {
	ctx = launching(ctx)
	var checkout workspace.Checkout
	var podKey string
	if spec.Session.Mode == "a2" || spec.Session.RuntimeHandle != "" {
		work, err := r.sessionWork.Resolve(ctx, &spec)
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, err)
		}
		if err := r.sessionWork.Compose(ctx, &spec, work); err != nil {
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, err)
		}
		checkout = handle.Checkout(work)
		if work.Checkout != nil && work.Checkout.PodKey != nil {
			podKey = *work.Checkout.PodKey
		}
	}
	l, err := r.prepareCheckout(spec, checkout, podKey)
	if err != nil {
		return runtime.Locator{}, err
	}
	r.forget(spec.Claim)
	release, err := r.lockPod(ctx, l.name)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("launch %s: take its pod's launch turn: %w", spec.Claim, err)
	}
	defer release()
	// Read the plan for the pod's extra slots once the launch holds the turn, so a launch that
	// waited out another's try reads it fresh, and tryBound counts the slots it adds.
	r.issueSlots(ctx, &l)
	tryBound := r.tryBound(l)
	bounded, cancel := context.WithTimeout(ctx, tryBound)
	defer cancel()
	// A try that fails with its pod's gateway-class mark still due (markDue) tells the daemon before
	// it fails (Options.LaunchMarkRefused), on a bound of its own, since the try's bound or the
	// caller's end may be what failed it, and once for the refusal it fails on (markDue.told),
	// whether a step's own failure told it or this try's return does; step 3 tells the daemon of
	// each write-back it goes on from as well (setLaunchRunning).
	// lostCreate is the uid of the Sandbox a read by its name found after a create whose answer was
	// lost (takeLostCreate), until the write of the pod template, the fresh write of the mark that
	// create's line promised, has landed: a step that fails before it ends the try with the mark due
	// on that Sandbox, so the daemon's row makes that write instead. lostCreateDue is that same
	// debt where the step that made the find then failed (ensureSandbox decoding the Sandbox,
	// finding it another project's, or waiting out a delete), so this try never read its uid: the
	// row then reads the Sandbox by its name. The return consumes the find whatever happens, so no
	// later try of the same name takes a debt that is not its own.
	var lostCreate types.UID
	var lostCreateDue bool
	tellDue := func(err error) error {
		var due *markDue
		if (lostCreate != "" || lostCreateDue) && !errors.As(err, &due) {
			err = dueMark(l, lostCreate, err)
		}
		if errors.As(err, &due) && !due.told && r.launchMarkRefused != nil {
			telling, cancel := call(context.WithoutCancel(ctx))
			r.launchMarkRefused(telling, due.target)
			cancel()
			due.told = true
		}
		return err
	}
	defer func() {
		if failed != nil && r.takeLostCreate(l.name) {
			lostCreateDue = true
		}
		failed = tellDue(failed)
	}()
	fail := func(step string, err error) (runtime.Locator, error) {
		return runtime.Locator{}, fmt.Errorf("launch %s: %s: %w", spec.Claim, step, boundRanOut(ctx, bounded, tryBound, tellDue(err)))
	}
	s, err := r.ensureSandbox(bounded, l)
	if err != nil {
		return fail("ensure its sandbox", err)
	}
	if r.takeLostCreate(l.name) {
		lostCreate = s.UID
	}
	pod := r.storedPod(s.Name)
	liveness := r.podLiveness(pod, s.UID, s.mode() == modeSuspended, ownsKeptVolume(s))
	live := liveness.live
	// A pod its node never started (neverStarted) is not live either: no launcher connects from it,
	// so a launch that kept it would wait out its start bound on it, be charged a launch failure,
	// and leave it for the next try to find again. It is replaced as a pod whose init failed is,
	// and names nothing displaced, since no role ever ran in it. The warning gives the pod's age,
	// how long its node has had it and the bound it was judged by, which is what says whether that
	// node is the one to look at. A pod with a kept volume gets the longer bound a move of its
	// volume needs (startBound). IssuePodContract reads a pod live by the same reading.
	if live && liveness.stuck {
		r.log.Warn("sandbox runtime: replacing a pod older than its start bound that its node has not made ready to start its containers",
			"pod", pod.Name, "uid", pod.UID, "node", pod.Spec.NodeName, "notStartedFor", liveness.unstarted.Round(time.Second),
			"scheduledFor", liveness.scheduledFor.Round(time.Second), "startBound", liveness.bound, "claim", spec.Claim)
		live = false
	}
	// A pod still before its launchers (beforeLaunchers) whose workspace-init fills a clone of
	// another repository than this launch's is not live for it either: the issue's repository moved
	// while the pod set up. No launcher of such a pod has run since its init containers last began,
	// so no role's process runs in it and none an update round could ask first; kept, it would go
	// on filling the clone of a repository the issue no longer names, from that repository's cache,
	// which may never become ready. It is replaced as a pod that never started is, naming nothing
	// displaced and with a reason of its own (notLive), and the pod in its place is built from this
	// launch, so it fills the issue's repository from that repository's cache. The two names of a
	// configured rename are one repository (r.renames), as the daemon's own repository drift reads
	// them. A pod past its launchers whose repository moved is its update round's to replace
	// (podupdate's repositoryReason), since its roles' work is on its disk. IssuePodContract and
	// livePod do not read this rule: they know no launch's repository, so for such a pod they answer
	// as for a live one until a launch replaces it.
	notLive := "the pod was not live"
	beforeRoleLaunch := live && beforeLaunchers(pod)
	if live && (l.checkout.Ref != "" || beforeRoleLaunch) && !l.spec.Repository.IsZero() {
		if from, named := fetchRepository(pod); named && !r.renames.Same(from.String(), l.spec.Repository.String()) {
			warning := "sandbox runtime: the pod has a different repository from the launch"
			if beforeRoleLaunch {
				warning = "sandbox runtime: replacing a pod still in workspace-init that fills a clone of another repository than its issue's"
			}
			r.log.Warn(warning,
				"pod", pod.Name, "uid", pod.UID, "podRepository", from.String(), "repository", l.spec.Repository.String(), "claim", spec.Claim)
			live = false
			if beforeRoleLaunch {
				notLive = "the pod has not started its launchers and fills a clone of " + from.String() + ", where the issue's repository is now " + l.spec.Repository.String()
			} else {
				notLive = "the pod has a clone of " + from.String() + ", but the launch requests " + l.spec.Repository.String()
			}
		}
	}
	_, accountDrifted := accountDrift(pod, l.kind.serviceAccount(r))
	installing := l.spec.Plugins != nil
	// A kept volume on which an init container failed for a cause local to it is reset: the launch
	// replaces its Sandbox as it replaces one of the other disk shape (volumeReset). A change of
	// the disk shape replaces the Sandbox too, so its reason comes first.
	replacement := r.supersededDisk(s, l)
	if replacement == "" {
		replacement = volumeReset(s, pod)
	}
	covered := roundCovers(l.kind)
	// A live pod no round covers is this launch's to replace for every kind of drift: every facet
	// of the pod itself but the account comes through movedInPod, the account is read here as
	// accountDrifted, and the shape its template was built from is read here too (roundCovers,
	// shapeDrift). A launch installing a stale-plugin pair into such a pod reads the image of that
	// shape alone (podImageDrift): it replaces a controller pod built on another image, whose
	// launcher and Oh My Pi no install reaches, and keeps a controller pod whose other facets alone
	// drifted, installing the pair into it.
	//
	// A pod running as a ServiceAccount other than the configured one is this launch's to
	// replace only where no round covers that pod (accountDrift, roundCovers), and then whatever
	// the launch is installing: no round will ever come for such a pod, the account is fixed for
	// the pod's life, and until the pod is created afresh its agents go on holding the identity
	// the old account grants. A pod a round covers is kept for the account as for its other
	// drift, and that round, which first has every worker in it do the steps of its update
	// message (supervise.UpdateTask), is what replaces it.
	//
	// A Sandbox of the other disk shape (replacement) ends a live pod only where the pod's shape
	// record does not drift, the cutover from the release before the pod-owned disk. A drifted
	// record keeps the pod working on its own disk until a release of it, the kinds a disk shape
	// moves all draining. A pod that this launch replaces for any other reason takes such a Sandbox
	// with it below. A reset comes with a pod that is not live: a pod whose init container failed,
	// or no pod after ReplacePod or the release.
	drifted := len(r.shapeDrift(s, l.shapeKey())) > 0
	// moved is read of a live pod alone, as the expression below read it before: a pod that is not
	// live may be no pod at all, and is replaced for that.
	moved := live && slices.ContainsFunc(l.roles, func(role claim.Role) bool { return len(r.movedInPod(pod, role)) > 0 })
	// forced is why this launch replaces the pod whether a round covers it or not: the pod is not
	// live, the Sandbox has a disk shape this launch does not render and the pod's shape record
	// does not drift, or a facet fixed for the pod's life moved. A pod no round covers is this
	// launch's to replace for every drift below as well.
	var forced string
	switch {
	case !live:
		forced = notLive
	case replacement != "" && !drifted:
		forced = "the issue's Sandbox has a disk shape that this launch does not render (" + string(replacement) + ")"
	case moved:
		forced = "a facet of the pod that is fixed for its life moved, so the launching role cannot start in that pod"
	}
	replace := forced != "" ||
		(!covered && (accountDrifted ||
			(!installing && (drifted ||
				len(r.leakCheckDrift(recordedLeakChecker(s.Spec.PodTemplate.Metadata.Annotations, s.Annotations, string(pod.UID)))) > 0)) ||
			(installing && podImageDrift(s, r.podShapes[l.shapeKey()]))))
	// took is why this launch replaces a pod a round covers on its own account, rather than as the
	// round's own replacement (R7 of #5285): forced, read before the pod's bindings and stored
	// template (below), or what those find. The daemon is told what such a replacement took
	// (Options.LaunchTook, launchTaken), which reads no workspace of a pod that is not live. The
	// daemon is told nothing of the replacement of a pod no round covers (took "").
	var took string
	if covered {
		took = forced
	}
	// A pod whose launchers are not bound to it is replaced by this launch on its own account
	// (launcherBound), so the bindings are read before the update round is asked of the pod: a
	// round's reading that keeps the pod, and tells the issue it stays, would be followed at once
	// by this launch's replacement of it (the Legion reviewer's point 10).
	//
	// A pod this launch would keep that was built without the slot the launching claim runs in
	// (claim.Token.Slot, its agent's name, a role's own or a plan agent's such as `implementer-2`)
	// or the role of its step (lacks, runtime.PodLacks over builtRoles of the pod's own spec: a pod
	// this launch would keep is live) has no launcher, Secret or volume of that slot, or none of
	// that role's own resources, so its bindings are not read for a replacement: replacing it would
	// end every role in it and delete the issue's disk with whatever they did not push. An update
	// round that is over still replaces it below, and otherwise the launch waits for the pod's round
	// or its release (runtime.AwaitsPodUpdate). A plan role takes no deployment overlays keyed
	// by its name, so it judges only its effective slot (runtime.JudgedRole). New starts use
	// its own or numbered own-role slot; legacy/injected aliases judge their actual slot too.
	slot, _ := spec.Claim.Slot()
	var lacks runtime.PodLack
	if !replace {
		judged := runtime.JudgedRole(spec.PlanRole, slot, spec.Role)
		lacks = runtime.JudgedLack(podLack(pod, slot, judged), judged, spec.Role)
	}
	if !replace && !lacks.Any() {
		unbound, err := r.launcherBound(bounded, s, pod, &l)
		if err != nil {
			return fail("read its pod's launcher bindings", err)
		}
		replace = unbound != ""
		if covered && replace {
			// One launcher bound wrongly says nothing of the others: a launcher of the pod that
			// is connected and authenticated for it can still read the workspace (launchTaken,
			// GPT-6.1 Sol's point 4 on #5285 at 0259f8af), and no read is made only where none
			// can make it. A stored template that names no role's launcher is judged by no role,
			// so the launch cannot tell what the pod carries, as where the template cannot be read
			// (keptBy, below); launcherBound says which.
			took = unbound
		}
	}
	// A controller pod whose Secret records a default owner its bundle no longer holds is replaced
	// by this launch rather than kept for a start its credential write would refuse
	// (controllerDefaultUnserved). Its kept volume stays with the Sandbox, as at any replacement of
	// a live pod, and the new pod's Secret records the bundle's default now (writeLauncherSecrets).
	if !replace {
		unserved, err := r.controllerDefaultUnserved(bounded, pod, l)
		if err != nil {
			return fail("read its controller's github credential", err)
		}
		if unserved {
			r.log.Warn("sandbox runtime: replacing the controller pod whose recorded github default its bundle no longer holds",
				"pod", pod.Name, "uid", pod.UID, "owner", l.gitHubDefault, "claim", spec.Claim)
			replace = true
		}
	}
	// A live pod a round covers that this launch would keep may be the pod of an update round
	// that is over: no role process runs in it, and nothing holds it, so the round is about to
	// replace it. A role started in it now would have its first turn ended by that replacement
	// and be launched a second time (dispatch://INFRA-4109 R7, INFRA-4455's tester). So the
	// daemon reads the round when the launch runs (Options.RoundPodEnds), and a round that is
	// over has its pod replaced here, as the round's own replacement and not a launch's: the
	// Sandbox is suspended under the round's mark, and the role starts in a new pod. A kept volume
	// stays with the Sandbox as it does at any replacement of a live pod, and a Sandbox of the other
	// disk shape is replaced below, as for any other replacement. The image rule of a launch
	// installing a stale-plugin pair (podImageDrift) reads only a pod no round covers, so it never
	// meets this one: an installing launch into a covered pod asks the daemon as any launch does,
	// and where the round is over it installs nothing into the new pod (below). A launch the
	// project release holds is refused before RoundPodEnds is asked, so the daemon does not read
	// the workspace or record a replacement for a launch that will be refused anyway.
	kind := launchReplacement
	if !replace && covered && r.roundPodEnds != nil {
		if err := r.releaseHolds("launch " + string(spec.Claim)); err != nil {
			return runtime.Locator{}, err
		}
		ends, err := r.roundPodEnds(bounded, spec.Claim, string(pod.UID))
		if err != nil {
			return fail("read the update round over its pod", err)
		}
		if ends {
			r.log.Info("sandbox runtime: this launch replaces the pod of an update round that its bound or its answers ended; the role starts in a new pod",
				"pod", pod.Name, "uid", pod.UID, "claim", spec.Claim)
			replace, kind = true, roundReplacement
		}
	}
	if !replace {
		// A pod it would keep that lacks the slot this claim runs in or the role of its step (lacks,
		// above) is not replaced, so the launch writes nothing and waits for the pod's update round
		// or its release (PodLacks, rolesDrift, slotsDrift). The refusal names the pod as
		// dispatchCredential's does, by the locator this launch's process in it would have had
		// (runtime.AwaitsPodUpdate, an AwaitingPodRound too), and what the pod was built without: the
		// supervisor charges nothing and keeps that pod on the claim, and the daemon's update round
		// reads the pod's drift through it and opens over it. A launch whose slot and role the pod was
		// built with goes on as before.
		if lacks.Any() {
			// A role that neither Legion, the issue's plan nor the deployment defines names no
			// App (namesApp). No future pod can build its slot, so refuse rather than wait.
			namesApp, err := r.namesApp(bounded, spec.Issue, spec.Role)
			if err != nil {
				return runtime.Locator{}, fmt.Errorf("launch %s: read the App of its role: %w", spec.Claim, err)
			}
			if !namesApp {
				return runtime.Locator{}, fmt.Errorf("launch %s: the pod %s of %s was built without %s, the role of its step, which the deployment no longer defines",
					spec.Claim, pod.UID, spec.Issue, spec.Role)
			}
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim,
				runtime.AwaitsPodUpdate(r.locatorForPod(l, pod.UID), spec.Issue, lacks.Names(slot, spec.Role)))
		}
		// The pod is kept, so this role is started as that pod was built rather than as the
		// configuration now reads (keptBy): a drifted pod carries neither an enrollment nor an
		// overlay mount the configuration gained after it was created, and a start naming either
		// would refuse to run and never register — never working in a pod kept until its release,
		// nor answering a round over drift that breaks the pod. So the role is told the overlays
		// the pod was made with that it can be shown to hold (keptOverlays). Where the stored
		// template says nothing the daemon can read, it cannot tell what the pod carries, and the
		// launch replaces the pod where it stands, which is what every launch into a drifted pod did
		// before the round existed.
		kept, readable := r.keptBy(s, string(pod.UID), l)
		if !readable {
			replace = true
			if covered {
				took = "the pod's stored template cannot be read, so the launch cannot tell what the pod carries"
			}
		} else {
			l.kept = &kept
			if err := l.keepWorkspace(); err != nil {
				return fail("locate the workspace its kept pod was built with", err)
			}
		}
	}
	// A review role the deployment or the issue's plan defines starts only in a kept pod whose
	// role-init prepares the recorded review commits for it (reviewRoleAwaitsCommits). Such a
	// launch is refused, before anything of the pod is touched, until the pod's update round
	// replaces it.
	if !replace {
		if err := r.reviewRoleAwaitsCommits(l, s, pod); err != nil {
			return runtime.Locator{}, err
		}
	}
	if !replace && covered {
		if _, moved := r.movedSessionStore(pod); moved {
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
				Pod:    r.locatorForPod(l, pod.UID),
				Reason: fmt.Sprintf("pod %s uses a different session store; its update round replaces it", pod.Name),
			})
		}
	}
	// Whether this launch keeps its pod is settled now, so under dispatch_token_broker so is its
	// Dispatch credential: none for a pod that carries an exchange identity, the transition token
	// for a kept pod built before it, or a refusal, before anything of the pod is touched, that
	// waits for that pod's update round (dispatchCredential). Its listener credential is settled
	// the same way where the daemon holds no Envoy bearer (listenerCredential).
	if err := r.dispatchCredential(&l, pod); err != nil {
		return runtime.Locator{}, err
	}
	if err := r.listenerCredential(&l, pod); err != nil {
		return runtime.Locator{}, err
	}
	// So is whether its Oh My Pi starts under an id the runtime chose (trades): prepare chose one
	// where the configuration trades, and a launch that keeps a pod that trades nothing drops it
	// here, once, so each reader of l.omp reads it alone (ompInputs), save agentArgv's first case,
	// which owns a resume of a session the claim records with no file (spec.ResumeSession) as the
	// one word `--resume=<id>` and needs no l.omp.resume. A launch that resumes by id, with no id
	// Oh My Pi can read as one, is refused here, before anything of the pod is touched, and a
	// launch that trades nothing resumes by its file as before (ompResumeRefusal).
	trades := l.trades(r)
	if r.captureSessionEvidence && !trades && !l.runsClaude() {
		// Staging must release old pods before opting in. Do not classify evidence-only
		// drift as breaking: that could let a replacement discard unrelated unpushed work.
		return runtime.Locator{}, r.awaitingPodRound(&l, pod, "capture_session_evidence needs a named Oh My Pi session; release or replace the old staging pod")
	}
	if !trades && reservedFreshSession(spec) == "" {
		l.omp = ompInputs{}
	}
	if err := l.ompResumeRefusal(); err != nil {
		return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, err)
	}
	// An Oh My Pi resume carries --resume-in-cwd (agentArgv). A pod this launch keeps that cannot
	// show its Oh My Pi takes the flag is refused the resume here, before anything of the pod is
	// touched: neither the flag nor a resume without it is sent (resumeDirectoryUnknown), and the
	// claim starts a fresh agent in the pod instead. A pod this launch makes runs the configured
	// image, which the boot probe held to the flag.
	if !replace {
		if err := r.resumeDirectoryUnknown(l, s, pod); err != nil {
			return runtime.Locator{}, err
		}
	}
	if installing && replace {
		// Replaced, a controller pod built on another image included: the fresh pod comes up on
		// the configured image, whose plugins are already current, so nothing is installed into it.
		l.spec.Plugins = nil
	}
	if replace {
		// A pod this launch would replace or make is refused while the project release holds
		// every pod, before a launcher of the pod reads its workspace for a launch's own
		// replacement (launchTaken), before the daemon records what that launch takes, and before
		// the live pod is suspended under it: the release reads and deletes that pod itself, and a
		// launch that ended its processes would leave it with nothing to read. A round's own
		// replacement was recorded in RoundPodEnds, which forgets that record where the mark was
		// set while it read the workspace. A mark set after RoundPodEnds read it clear is refused
		// here, and the record stands: the release settles it under the pod's launch turn before
		// it deletes the pod (SuspendIssue's settle, internal/daemon's settleReplacements).
		if err := r.releaseHolds("launch " + string(spec.Claim)); err != nil {
			return runtime.Locator{}, err
		}
		// A pod a round covers that this launch would replace on its own account (took) may be one in
		// which a project's pause stopped a role, whose work may lie on any head of its disk, under no
		// working copy and no bookmark. The pods the replacement ends are its live pod, and a pod of the
		// Sandbox's own that is not live, which the suspension takes with its disk
		// (suspendRecordingEnd), as endsPod reads them. Where a stop covers
		// such a pod (Options.PauseStopCovers), a launcher of a live pod reads every head of its disk
		// first, and a pod that is not live, which no launcher can read, is a read that cannot be made
		// (pauseStopRead): a read that finds work or cannot be made keeps the pod, and the launch, having
		// written, recorded and patched nothing, waits for the pod's update round; a clean read is the
		// read launchTaken hands the daemon. The round's own replacement (roundReplacement) has read the
		// disk on the daemon's side.
		act := "replace it (" + took + ")"
		stopChecked := took != "" && kind == launchReplacement && endsPod(s, pod, live)
		var stopped *runtime.WorkspaceWork
		if stopChecked {
			read, keep, err := r.pauseStopRead(bounded, l, pod, live, act)
			switch {
			case err != nil:
				return fail("read whether a stop of a project's pause covers its pod", err)
			case keep != nil:
				return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, keep)
			}
			stopped = read
		}
		taken := r.launchTaken(bounded, l, s, pod, kind, replacement, took, live, stopped)
		// Where no stop covered a live pod at that first ask, a pause may have stopped a role in it
		// while the launch read its disk (launchTaken's ordinary read) or after the ask: the stops are
		// read again once that read is made and before anything takes the pod, and a stop that covers
		// it now keeps the pod as the first keep does, since no read of every head was made
		// (pauseStopRecheck). A clean read of every head answers any stop already, so it is asked nothing
		// more, and a pod that is not live gets no ordinary read for a stop to come during.
		if stopChecked && live && stopped == nil {
			keep, err := r.pauseStopRecheck(bounded, l, pod, act, takenRead(taken))
			switch {
			case err != nil:
				return fail("read again whether a stop of a project's pause covers its pod", err)
			case keep != nil:
				return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, keep)
			}
		}
		// The daemon records what the replacement is about to take before anything takes it
		// (Options.LaunchTakes), so a launch, or a daemon, that stops once the disk is taken
		// still leaves the daemon its word of it (GPT-6.1 Sol's points 1 and 2 on #5285). A
		// record that cannot be written fails the launch, which then takes nothing. The record
		// reads the stops of the project's pauses again in its own transaction, and where a stop
		// that covers the pod committed after the launch's last reading of them it is refused
		// (runtime.ErrPauseStopCovers): the launch keeps the pod as the keeps above do, having
		// patched nothing, and its claim waits for the pod's update round (pauseStopAtRecord). A
		// replacement over a clean read writes no record (the daemon's recordLaunchTakes), so the
		// readings above are its last before the suspension, under this launch turn.
		if taken != nil && r.launchTakes != nil {
			if err := r.launchTakes(bounded, *taken); err != nil {
				if errors.Is(err, runtime.ErrPauseStopCovers) && pod != nil {
					return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, r.pauseStopAtRecord(l, pod, act, takenRead(taken)))
				}
				return fail("record what its replacement takes", err)
			}
		}
		switch {
		case live:
			suspended, err := r.suspendDisplacing(bounded, s, pod, kind)
			if err != nil {
				return fail("suspend its sandbox", err)
			}
			// The patch's own copy, which carries the annotation naming the replaced pod: a
			// launch that replaces the Sandbox (replacement) reads it from here onto the Sandbox
			// it creates (replaceSupersededSandbox).
			s = suspended
		case s.mode() != modeSuspended:
			if s, err = r.suspendRecordingEnd(bounded, s, pod); err != nil {
				return fail("suspend its sandbox", err)
			}
		default:
			// A Sandbox already Suspended takes no suspension patch that could carry the reset
			// mark, so a launch that resets its kept volume for the pod's fault writes the mark in
			// a patch of its own (suspendOver), before it waits the pod out and deletes the
			// Sandbox. A launch that stops before that delete thus leaves the reset to the next
			// launch. That patch ends no pod and names nothing beside the mark, and suspendOver
			// records nothing for a Sandbox already Suspended.
			if s, err = r.suspendOver(bounded, s, pod, daemonEnd{}); err != nil {
				return fail("mark its kept volume for the reset", err)
			}
		}
		old, err := r.awaitPodGone(bounded, s, replacement == "")
		if err != nil {
			return fail("wait out its previous pod", err)
		}
		if replacement != "" {
			if s, err = r.replaceSupersededSandbox(bounded, l, s, replacement); err != nil {
				return fail("replace its sandbox ("+string(replacement)+")", err)
			}
			if r.takeLostCreate(l.name) {
				lostCreate = s.UID
			}
		}
		// The daemon is told once the act is made and confirmed: the pod gone, and, where the act
		// takes the kept volume, the Sandbox that owned it gone, which deleteStoredSandbox waits
		// for (GPT-6.1 Sol's point 4 on #5285 at fa9deb04). A launch that stops before then leaves
		// the record the daemon wrote, which a sweep finishes or keeps from what the API server holds
		// of the act's target (ReadAct).
		if taken != nil && r.launchTook != nil {
			r.launchTook(ctx, *taken)
		}
		if s.Annotations[secretsReleasedAnnotation] != "" {
			if s, err = r.annotate(bounded, s, map[string]*string{secretsReleasedAnnotation: nil}); err != nil {
				return fail("remove the release's record that its secrets are deleted", err)
			}
			r.forgetTaken(s.Name)
		}
		if err := l.kind.provision(bounded, r, &l, s); err != nil {
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, boundRanOut(ctx, bounded, tryBound, tellDue(err)))
		}
		// The role Secret of each slot the old pod's template names that the new pod's roles lack,
		// whatever added it (sandboxRoles), goes before the template that names it does: once the new
		// template is written, no read of the Sandbox names that role again, and a kept volume's
		// Sandbox outlives its pod (deleteRoleSecrets).
		dropped := slices.DeleteFunc(templateRoles(s), func(role claim.Role) bool { return slices.Contains(l.roles, role) })
		if err := r.deleteRoleSecrets(bounded, s, dropped); err != nil {
			return fail("delete the Secrets of the roles its new pod drops", err)
		}
		if err := r.writeLauncherSecrets(bounded, s, &l); err != nil {
			return fail("write its launcher secrets", err)
		}
		// The template and the mode that starts the pod are written apart, with the gateway-class
		// mark settled between them: the whole template while the Sandbox is still Suspended
		// (writeLaunchTemplate), the mark again from fresh reads until a pass finds nothing to write
		// (settleLaunchMark), and only then the Running mode, fenced to that pass's mark
		// (setLaunchRunning). The live proof holds the launch on either side of the passes
		// (Options.LaunchAfterTemplate, LaunchBeforeRunning). A try that fails at any of the three
		// suspends the Sandbox again, as a failed Running patch always did.
		if err := r.writeLaunchTemplate(bounded, &l, s); err != nil {
			r.suspendFailedLaunch(ctx, spec.Claim, s)
			return fail("write its pod template", err)
		}
		// The template carries the mark of a read of the record, so a create whose answer was lost
		// owes the try no more (lostCreate): from here each step's own answer says whether the mark
		// is due.
		lostCreate = ""
		r.holdLaunch(bounded, r.launchAfterTemplate, l, s)
		last, want, err := r.settleLaunchMark(bounded, l, s)
		if err != nil {
			r.suspendFailedLaunch(ctx, spec.Claim, s)
			return fail("settle its gateway-class mark", err)
		}
		r.holdLaunch(bounded, r.launchBeforeRunning, l, s)
		if err := r.releaseHolds("launch " + string(spec.Claim) + ": set its sandbox running"); err != nil {
			return runtime.Locator{}, err
		}
		running, err := r.setLaunchRunning(bounded, l, last, want)
		if err != nil {
			r.suspendFailedLaunch(ctx, spec.Claim, s)
			return fail("set its sandbox running", err)
		}
		pod, err = r.awaitNewPod(bounded, running, old)
		if err != nil {
			r.suspendFailedLaunch(ctx, spec.Claim, s)
			return fail("wait for its new pod", err)
		}
		s = running
		if err := r.bindLauncherSecrets(bounded, s, l.roles, string(pod.UID)); err != nil {
			return fail("bind its role launchers to the new pod", err)
		}
	}
	loc := r.locatorForPod(l, pod.UID)
	// The start bound and whether the disk is a kept volume are read from the Sandbox the launch
	// ends on: after a replacement of another disk shape (replaceSupersededSandbox), the new Sandbox
	// whose volume the pod mounts.
	ended, deadline, err := r.awaitRoleLauncher(bounded, loc, r.startBound(s), ownsKeptVolume(s))
	if err != nil {
		return fail("wait for its role launcher", err)
	}
	starting, cancel := r.clock.WithDeadline(bounded, deadline.Add(r.terminationGrace))
	defer cancel()
	if ended {
		// The pod this launch waited on has ended — gone, replaced, terminal, or its init container
		// failed — so no role could start in it. Return its recorded pod: the supervisor's next
		// probe reads that pod's own end, which says what happened, rather than this launch being
		// charged a launcher timeout that end explains.
		r.join(loc)
		return loc, nil
	}
	// A session named by its id alone goes only to a launcher whose hello said it can look the id
	// up (launchers.resumesBySession). Any other would ignore the id and start Oh My Pi on the
	// argv's bare `--resume=<id>`, a launch the supervisor built as a lookup by the launcher and
	// not as the agent's own (ResumeByAgent), whose prompt says the workspace may have been
	// recreated. So the launch ends here, answering runtime.ErrSessionLookupUnavailable, which the
	// supervisor follows in the same try with a Resume that has the agent resolve the id. It ends
	// before anything is done in the pod: no earlier generation is stopped, no address is recorded,
	// no leak check is sent, and no start, so there is no issued child to stop
	// (stopIssuedChild). A spec with ResumeByAgent is held to nothing here: it names no
	// session to the launcher (launcherCommand), so any launcher the pod has can start it.
	if spec.ResumeSession != "" && !spec.ResumeByAgent && !r.launchers.resumesBySession(spec.Claim, loc.Sandbox.PodUID) {
		return fail("resume session "+spec.ResumeSession+" by its id", fmt.Errorf(
			"sandbox %s's pod %s: its launcher has not said in its hello that it can look a session up by its id, so it was sent nothing: %w",
			loc.Sandbox.Name, loc.Sandbox.PodUID, runtime.ErrSessionLookupUnavailable))
	}
	// A launcher still running an earlier generation of this role runs a process the supervisor has
	// already given up on: it is stopped before the new generation starts, so two generations of a
	// role never run side by side.
	if state, connected := r.launchers.state(spec.Claim, string(pod.UID)); connected && state.Child != nil && state.Child.Generation < spec.Generation {
		stale := state.Child.Generation
		if err := r.launchers.stop(starting, spec.Claim, string(pod.UID), r.stopFrame(stale)); err != nil {
			return fail(fmt.Sprintf("stop its earlier generation %d", stale), err)
		}
	}
	// Whether the start carries a Dispatch token is the launch's own decision (prepare's bearer,
	// dispatchCredential's transition token), recorded with the generation's addresses so a
	// restarted daemon counts it too (Runtime.DispatchTokens), and so is the role profile the
	// launch carries, the controller's record's LEGION_ROLE_PROFILE entry (launchRecord).
	carried := l.secrets[dispatchTokenKey] != ""
	if err := r.recordAddresses(starting, s, launcherOf(l.slot()), spec.Generation, l.enrolls(r), carried, spec.RoleProfile()); err != nil {
		return fail("record the addresses its generation is handed", err)
	}
	// The release's hold is read once more before the role starts, whether the pod was kept or
	// replaced: the claim's launching write came before this launch reached the runtime, so either
	// the release's mark is set before its stop set is read, which then holds this claim and stops
	// it, or this read sees the mark and the launch waits (runtime.ErrProjectReleased, uncharged).
	// Without it a launch into a kept pod that passed the launch gate just before the mark would
	// start its role after the release read its stop set, and the release would delete the pod
	// under it.
	if err := r.releaseHolds("launch " + string(spec.Claim) + ": start its role"); err != nil {
		return runtime.Locator{}, err
	}
	// The check's digest is decided against the exact launcher's served tarball. For a kept pod
	// whose template records none, record that digest only after the launcher that will receive
	// the push has connected, then tell this generation that same digest. A launcher replacement
	// during that sequence refuses this launch before its Start frame goes out; the retry makes the
	// decision for the replacement session.
	session, err := r.launchers.serveLeakCheck(starting, spec.Claim, string(pod.UID),
		func(_ *launcherSession, served leakguard.Served) (string, error) {
			if l.kept == nil || l.kept.recorded {
				return l.leakChecker(r), nil
			}
			if err := r.recordLeakCheckPushed(starting, s, string(pod.UID), served.ManifestSHA256); err != nil {
				return "", err
			}
			l.kept.checker, l.kept.recorded = served.ManifestSHA256, true
			return l.leakChecker(r), nil
		},
	)
	if err != nil {
		return fail("serve the shared public leak check", err)
	}
	// Write the kept pod's slot credential and hold off the refresher until the start is answered.
	if !replace {
		credential, release, err := r.writeLaunchCredential(starting, pod, l, session.credentialWait, deadline)
		defer release()
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, boundRanOut(ctx, bounded, tryBound, err))
		}
		l.gitHubCredential = credential
	}
	// The start sent carries what this launch learned from the cluster since prepare measured it,
	// so it is measured again here: a frame no launcher reads is refused as the prompt it is, which
	// supervise charges nothing, rather than failing in the writer as a charged launch failure.
	command := launcherCommand(l, r)
	if err := l.checkStartFrame(command); err != nil {
		return fail("measure its start frame", err)
	}
	// A pod of a kept volume is recorded with that volume before the role's start
	// (recordKeptPod). A record the store could not write refuses this launch before its Start
	// frame goes out, as the leak check's refusal does, so no role runs in a pod of a kept volume
	// the issue's update round has no record of; nothing was issued, so nothing is stopped.
	if err := r.launchers.recordKeptPod(starting, session); err != nil {
		return fail("record its pod with its kept volume", err)
	}
	if err := r.launchers.start(starting, spec.Claim, session, command); err != nil {
		return fail("start through its authenticated launcher", errors.Join(err, r.stopIssuedChild(ctx, spec.Claim, string(pod.UID), spec.Generation, err)))
	}
	if l.podKey != "" {
		r.log.Info("sandbox runtime: session pod placement",
			"claim", spec.Claim, "generation", spec.Generation, "requestedPodKey", l.podKey,
			"sandbox", l.name, "sharedPod", l.name == SandboxName(spec.Claim))
	}
	// A launch that keeps a pod lacking an entry a launch building the pod now would tell its role
	// says so once its start is sent, in one line naming every entry it left out, whatever its
	// source (keptPod.leftOut): the role runs without them until the pod is replaced. A launch
	// that builds its pod, or leaves nothing out, writes no such line, and nor does one that fails
	// before its start.
	if l.kept != nil && len(l.kept.leftOut) > 0 {
		r.log.Warn("sandbox runtime: the pod this launch keeps cannot be shown to hold these settings overlays, so its role starts without them until the pod is replaced",
			"issue", spec.Issue, "role", spec.Role, "generation", spec.Generation, "pod", pod.UID,
			"leftOut", l.kept.leftOut, "notCarried", l.kept.notCarried, "record", l.kept.overlaysRecord)
	}
	r.nameSession(loc, l)
	r.launchedDispatchToken(loc, carried)
	r.join(loc)
	return loc, nil
}

// livePod is whether pod is the live pod of the Sandbox read as s, by the reading a launch keeps a
// pod by (podLiveness): live, and not stuck past its start bound. A launch keeps no other pod, and
// replaces only a live one by ending the roles in it (suspendOver, displacing). The one pod it
// replaces beside these, a pod still before its launchers that fills another repository than the
// launch's (relaunch), is not read here, since no launch's repository is known here: for it this
// answers live until a launch replaces it. PodLacks and PodSlotsDrift answer only for a live pod
// (livePodOf).
func (r *Runtime) livePod(s *sandbox, pod *corev1.Pod) bool {
	l := r.podLiveness(pod, s.UID, s.mode() == modeSuspended, ownsKeptVolume(s))
	return l.live && !l.stuck
}

// launchTaken is what a launch's own replacement of an issue pod a round covers takes (R7 of
// #5285), for the daemon's record and word of it (Options.LaunchTakes,
// LaunchTook), or nil where the launch takes no disk the daemon is to be told of: took is "" (the
// launch keeps the pod), or kind is a round's own replacement (roundReplacement, which the daemon
// makes and tells of itself). Each replacement has an operation identity of its own
// (runtime.TakenPod.Operation). Which disk it takes is what decides the rest (GPT-6.1 Sol's point 3
// on #5285 at 0259f8af, and its point 4 at fa9deb04):
//
//   - A Sandbox that is suspended, or that runs no pod of its own, has no pod for the launch to
//     take; what it can still hold is a volume it owns, which only a replacement of the Sandbox
//     deletes (replacement, a change of the disk shape or a kept volume's reset). Such a launch
//     takes that volume (runtime.TakesVolume, the Sandbox's uid its target), and no process runs
//     to read it, so it says no read could be made. It names the pod only where the Sandbox still
//     owns one: the pod a Sandbox names as displaced may be a pod of the Sandbox it replaced, which
//     never used this volume (the Legion reviewer's minor point 4). A launch that replaces no
//     Sandbox, or a Sandbox that owns no volume, takes nothing.
//   - A pod of the Sandbox's own takes its disk with it, unless the launch keeps the issue's volume
//     and its Sandbox (keepsVolume, replacement ""): the pod (runtime.TakesPod, the pod's uid its
//     target), or, where the launch replaces a Sandbox that owns a volume, that volume
//     (runtime.TakesVolume, the Sandbox's uid its target) with the pod (runtime.TakenPod.WithPod),
//     so that the finish of the act takes the records of the pod's own acts with it. A launcher of
//     the pod reads the issue's
//     workspace first (launcherWorkspaceWork): any launcher connected and authenticated for that
//     pod that says it reads a workspace, whatever the bindings of the other roles say. The read
//     leaves out the merged heads the launch's spec carries (runtime.SpawnSpec.MergedHeads) and
//     their ancestors, so the daemon is not told it took a merged pull request's final head as
//     work. The read
//     runs under the pod's launch turn, which it does not take: no turn voids it, and the launch
//     waits for nothing else. A read with no such launcher fails, and the daemon is told so. A pod
//     that is not live (live false) has no process in it to read, and no read is made. Where a stop
//     of a project's pause covers a live pod, the launcher has already read every head of its disk
//     and found nothing that origin lacks (stopped, pauseStopRead), and that read is the one the
//     daemon is told of, with no second, ordinary read made; stopped is nil where no such read was
//     made. A pod a stop covers that is not live, and not already being deleted, never reaches
//     here: no launcher can read every head of its disk, so the launch kept it (pauseStopRead).
func (r *Runtime) launchTaken(ctx context.Context, l launch, s *sandbox, pod *corev1.Pod, kind replacementKind,
	replacement sandboxReplacement, took string, live bool, stopped *runtime.WorkspaceWork) *runtime.TakenPod {
	if took == "" || kind == roundReplacement {
		return nil
	}
	ownsVolume := len(s.Spec.VolumeClaimTemplates) > 0
	if s.mode() == modeSuspended || !ownedBy(pod, s.UID) {
		if replacement == "" || !ownsVolume {
			return nil
		}
		taken := &runtime.TakenPod{Operation: uuid.NewString(), Claim: l.spec.Claim, Issue: l.spec.Issue,
			Why: "the launch replaces the issue's Sandbox and the volume it keeps (" + string(replacement) + ")",
			Act: runtime.VolumeAct(string(s.UID)),
			Err: errors.New("the issue's Sandbox runs no live pod, so no process can read the workspace on its volume")}
		if ownedBy(pod, s.UID) {
			taken.PodUID = string(pod.UID)
			taken.Repository = fetchRepositoryName(pod)
		}
		return taken
	}
	if l.keepsVolume() && replacement == "" {
		return nil
	}
	taken := &runtime.TakenPod{Operation: uuid.NewString(), Claim: l.spec.Claim, Issue: l.spec.Issue, PodUID: string(pod.UID), Why: took,
		Act: runtime.PodAct(string(pod.UID)), Repository: fetchRepositoryName(pod)}
	if replacement != "" && ownsVolume {
		// The launch deletes the Sandbox, and the volume with it, over the Sandbox's own pod, which
		// goes with them (runtime.TakenPod.WithPod).
		taken.Act, taken.WithPod = runtime.VolumeAct(string(s.UID)), true
	}
	if !live {
		taken.Err = errors.New("the pod is not live, so no process in it can read the workspace")
		return taken
	}
	if stopped != nil {
		taken.Work = *stopped
		return taken
	}
	taken.Work, taken.Err = r.launcherWorkspaceWork(ctx, l.spec.Issue, string(pod.UID), false, l.spec.MergedHeads)
	return taken
}

// The lines of a launch's reading of the stops of a project's pauses over a pod it would end: the
// read of every head of a pod a stop covers found nothing that origin lacks, and the act goes on
// (pauseStopRead); that read found work or could not be made, and the launch keeps the pod
// (pauseStopRead); a stop that covers the pod came during the launch's read, or after its first
// ask, and the launch, which made no read of every head, keeps the pod (pauseStopRecheck); the
// daemon's record of the replacement read a stop that covers the pod, committed after the launch's
// last reading, and the launch keeps the pod (pauseStopAtRecord); or the daemon keeps the pod now,
// and the launch keeps it with no read of every head (pauseStopKeptNow), a line at Debug alone,
// since a launch that waits for the pod's update round asks again every minute and the wait's
// first refusal is logged where the wait begins.
const (
	pauseStopReadCleanLine  = "sandbox runtime: a project's pause stopped a role in this pod, and the read of every head of its disk found nothing that origin lacks; the launch goes on with its act"
	pauseStopReadKeptLine   = "sandbox runtime: a project's pause stopped a role in this pod, and the read of every head of its disk found work that origin lacks or could not be made; the launch keeps the pod and waits for its update round"
	pauseStopDuringReadLine = "sandbox runtime: a project's pause stopped a role in this pod during the launch's read, after its first reading of the stops found none; no read of every head of the pod's disk was made, so the launch keeps the pod and waits for its update round"
	pauseStopAtRecordLine   = "sandbox runtime: a project's pause stopped a role in this pod after the launch's last reading of the stops, and the daemon's record of the replacement refused it; no read of every head of the pod's disk was made, so the launch keeps the pod and waits for its update round"
	pauseStopKeptNowLine    = "sandbox runtime: the daemon keeps this pod for a stop of a project's pause without a read of every head of its disk; the launch keeps the pod and waits for its update round"
)

// endsPod is whether pod, a pod of the Sandbox read as s, is one that an act of a launch's own
// would end, so that a stop of a project's pause that covers it is read first (pauseStopRead): the
// Sandbox's live pod (live), or a pod of its own that is not live and not already being deleted, in
// a Sandbox that is not suspended, which the suspension takes with its disk (suspendRecordingEnd).
// A pod already being deleted goes whatever the launch does, and the suspension of a Sandbox
// already Suspended is not the launch's. relaunch's replacement for a reason of its own and
// ensureSandbox's suspension of a Sandbox to relabel it, which it makes only of a Sandbox that is
// not suspended, read it alike.
func endsPod(s *sandbox, pod *corev1.Pod, live bool) bool {
	return live || (ownedBy(pod, s.UID) && s.mode() != modeSuspended && pod.DeletionTimestamp == nil)
}

// pauseStopCovered is whether a stop of a project's pause that stopped a role of l's issue covers
// pod, as the daemon answers it for l's claim by the pod's uid (Options.PauseStopCovers): no stop
// covers it, one does and a launcher reads every head of its disk first, or the daemon keeps the pod
// now. It answers that no stop covers the pod, asking nothing, where the runtime holds no such
// reading. An error is the reading's own failure. pauseStopRead asks it once and pauseStopRecheck
// again.
func (r *Runtime) pauseStopCovered(ctx context.Context, l launch, pod *corev1.Pod) (runtime.PauseStopAnswer, error) {
	if r.pauseStopCovers == nil {
		return runtime.PauseStopAnswer{}, nil
	}
	return r.pauseStopCovers(ctx, l.spec.Claim, l.spec.Issue, string(pod.UID))
}

// pauseStopRead is the launcher's read of every head of the disk of pod, a pod of l's issue that an
// act of the launch's own would end (act, in the words the refusal names it by: a replacement for a
// reason of the launch's own, relaunch's took, or the relabel's suspension of the Sandbox for the
// issue's new tree, ensureSandbox), where a stop of a project's pause that stopped a role of the
// issue covers that pod (Options.PauseStopCovers). live is whether the pod is live (livePod): a pod
// that is not live runs no launcher that could read its disk. Where the runtime holds no such
// reading, or no stop covers the pod, it answers nothing, and the act goes on: relaunch to its
// ordinary read of a live pod (launchTaken) and then to pauseStopRecheck, and the relabel to its
// patch, since it makes no read of its own. Where the daemon keeps the pod now
// (runtime.PauseStopKeepNow), it makes no read and answers that keep (pauseStopKeptNow).
//
// The read of a live pod goes through any launcher connected and authenticated for the pod that
// says it reads a workspace, whatever the bindings of the other roles say (launcherWorkspaceWork
// with allHeads), as launchTaken's ordinary read does, under the pod's launch turn, which it does
// not take, and it leaves out the merged heads the launch's spec carries
// (runtime.SpawnSpec.MergedHeads) and their ancestors, as that read does. A pod that is not live is
// a read that cannot be made, and none is sent. A read that
// finds work that no branch or tag on origin holds, or that cannot be made — a pod that is not
// live, no such launcher, or a reply that does not affirm the read of every head, as an older
// launcher gives — keeps the pod: the daemon is handed the keep, with the moment the read began
// and what it found (Options.PauseStopKept), so its answer to the next launch that asks keeps the
// pod with no read while nothing has happened that can change what the read finds, and the answer
// is the refusal (pauseStopKeep), which the launch returns having touched nothing. A clean read is
// the answer, for launchTaken to hand the daemon in place of an ordinary read of its own; it
// answers any stop, so the launch reads the stops no more. Either way one line names the pod's
// uid, the read's scope and what it found (launchRead.attrs). An error is the reading's own
// failure, which fails the launch before anything of the pod is touched.
func (r *Runtime) pauseStopRead(ctx context.Context, l launch, pod *corev1.Pod, live bool, act string) (*runtime.WorkspaceWork, *runtime.AwaitingPodRound, error) {
	answer, err := r.pauseStopCovered(ctx, l, pod)
	if err != nil {
		return nil, nil, err
	}
	switch answer.Outcome {
	case runtime.PauseStopNone:
		return nil, nil, nil
	case runtime.PauseStopKeepNow:
		return nil, r.pauseStopKeptNow(l, pod, act, answer.Why, launchRead{}), nil
	}
	uid := string(pod.UID)
	at := r.now()
	var work runtime.WorkspaceWork
	if live {
		work, err = r.launcherWorkspaceWork(ctx, l.spec.Issue, uid, true, l.spec.MergedHeads)
	} else {
		err = fmt.Errorf("pod %s is not live, so no launcher of it can read every head of its disk", pod.Name)
	}
	read := launchRead{made: true, allHeads: true, work: work, err: err}
	attrs := l.stopAttrs(pod, act, read)
	if err == nil && !work.HoldsWork() {
		r.log.Info(pauseStopReadCleanLine, attrs...)
		return &work, nil, nil
	}
	r.log.Warn(pauseStopReadKeptLine, attrs...)
	if r.pauseStopKept != nil {
		r.pauseStopKept(ctx, runtime.KeptPod{Claim: l.spec.Claim, Issue: l.spec.Issue, PodUID: uid, At: at, Work: work, Err: err})
	}
	why := fmt.Sprintf("the read of every head of its disk found work that origin lacks (%d commits, a working copy with a change: %t)", work.Count, work.Changed)
	if err != nil {
		why = "the read of every head of its disk could not be made: " + err.Error()
	}
	return nil, r.pauseStopKeep(l, pod, why, act), nil
}

// pauseStopRecheck is relaunch's second reading of the stops of a project's pauses over pod, the
// live pod of l's issue, where its first reading found none (pauseStopRead): after the ordinary
// read the launch made before act, read (launchTaken's, or none where the replacement keeps the
// issue's volume and its Sandbox, which takes no disk), and before anything of the pod is recorded
// or touched. A pause stops a role without the pod's launch turn, so a stop can come while the
// launch reads the disk. One that covers the pod now came during that read or after the first ask,
// and no read of every head was made, so it keeps the pod as pauseStopRead's keep does: the refusal
// (pauseStopKeep), and one line that says the stop came during the read and names the read made
// (launchRead.attrs). Where the daemon keeps the pod now (runtime.PauseStopKeepNow), as for a
// sibling whose machine is in a decision while a pause is in force, it keeps the pod the same way
// (pauseStopKeptNow). Where the runtime holds no reading, or no stop covers the pod, it answers
// nothing, and the act goes on. An error is the reading's own failure, which fails the launch
// before anything of the pod is touched. The relabel's suspension (ensureSandbox) makes no read of
// its own, so it asks once, and has no such second reading.
func (r *Runtime) pauseStopRecheck(ctx context.Context, l launch, pod *corev1.Pod, act string, read launchRead) (*runtime.AwaitingPodRound, error) {
	answer, err := r.pauseStopCovered(ctx, l, pod)
	if err != nil {
		return nil, err
	}
	switch answer.Outcome {
	case runtime.PauseStopNone:
		return nil, nil
	case runtime.PauseStopKeepNow:
		return r.pauseStopKeptNow(l, pod, act, answer.Why, read), nil
	}
	r.log.Warn(pauseStopDuringReadLine, l.stopAttrs(pod, act, read)...)
	why := "the stop came during the launch's ordinary read of its disk, after the launch's first reading of the stops found none, and no read of every head was made"
	if !read.made {
		why = "the stop came after the launch's first reading of the stops found none, and the launch made no read of every head of its disk"
	}
	return r.pauseStopKeep(l, pod, why, act), nil
}

// pauseStopKeptNow is the refusal of a launch that keeps pod rather than make act, because the
// daemon keeps it now, for why (runtime.PauseStopKeepNow): a stop of a project's pause covers the
// pod and the issue's decline of it stands, after a read that found work that origin lacks or could
// not be made, with nothing since that can change what a read finds; or a pause of the project is
// in force and a sibling claim's machine is in a decision, which can be the pause's stop of that
// claim, not yet published as owed or recorded. The launch makes no read of its own for it. It logs
// one line at Debug, which names the pod's uid, act, the read the launch made before the answer
// (read, none at the first reading) and why (pauseStopKeptNowLine): a launch that waits for the
// pod's update round asks again every minute, and the claim logs the wait at its first refusal. It
// answers runtime.AwaitingPodRound as pauseStopKeep does, so the claim waits for the pod's update
// round, charging nothing.
func (r *Runtime) pauseStopKeptNow(l launch, pod *corev1.Pod, act, why string, read launchRead) *runtime.AwaitingPodRound {
	r.log.Debug(pauseStopKeptNowLine, append(l.stopAttrs(pod, act, read), "reason", why)...)
	return &runtime.AwaitingPodRound{
		Pod: r.locatorForPod(l, pod.UID),
		Reason: fmt.Sprintf("the daemon keeps pod %s for a stop of a project's pause: %s, so the launch does not %s and makes no read of every head of its disk; the pod waits for its update round, which replaces it only over a clean read of every head",
			pod.Name, why, act),
	}
}

// pauseStopAtRecord is relaunch's keep of pod, the pod of l's issue whose replacement for act the
// daemon's record refused (runtime.ErrPauseStopCovers, Options.LaunchTakes): a stop of a project's
// pause that covers the pod committed after the launch's last reading of the stops
// (pauseStopRecheck, or pauseStopRead where the pod is not live) and before the daemon's record of
// what the replacement takes, which reads the stops in its own transaction. read is the read of
// what the launch was about to take (takenRead), an ordinary read or none, since a clean read of
// every head writes no record the daemon would refuse. It logs one line that names the pod's uid
// and that read, and answers the refusal (pauseStopKeep), which the launch returns having patched
// nothing.
func (r *Runtime) pauseStopAtRecord(l launch, pod *corev1.Pod, act string, read launchRead) *runtime.AwaitingPodRound {
	r.log.Warn(pauseStopAtRecordLine, l.stopAttrs(pod, act, read)...)
	return r.pauseStopKeep(l, pod, "the stop committed after the launch's last reading of the stops and before the daemon's record of the replacement, and no read of every head was made", act)
}

// stopAttrs is what each line of l's reading of the stops of a project's pauses over pod names, for
// act (pauseStopRead, pauseStopRecheck, pauseStopAtRecord, pauseStopKeptNow): the issue, the claim,
// the pod's name and uid, act, and read, the read of the pod's disk the launch made, sent the merged
// heads l's spec carries (launchRead.attrs).
func (l launch) stopAttrs(pod *corev1.Pod, act string, read launchRead) []any {
	uid := string(pod.UID)
	return append([]any{"issue", l.spec.Issue, "claim", l.spec.Claim, "pod", pod.Name, "uid", uid, "act", act}, read.attrs(uid, l.spec.MergedHeads)...)
}

// pauseStopKeep is the refusal of a launch that keeps pod, which a stop of a project's pause
// covers, for why, rather than make act (pauseStopRead, pauseStopRecheck, pauseStopAtRecord):
// runtime.AwaitingPodRound naming the pod by the locator this launch's process in it would have
// had (locatorFor), so the claim waits for the pod's update round, charging nothing, as a launch
// dispatchCredential refuses does. That round replaces the pod only over a clean read of every
// head too.
func (r *Runtime) pauseStopKeep(l launch, pod *corev1.Pod, why, act string) *runtime.AwaitingPodRound {
	return &runtime.AwaitingPodRound{
		Pod: r.locatorForPod(l, pod.UID),
		Reason: fmt.Sprintf("a project's pause stopped a role in pod %s, and %s, so the launch does not %s; the pod waits for its update round, which replaces it only over a clean read of every head",
			pod.Name, why, act),
	}
}

// launchRead is a read of a pod's disk that a launch made before an act of its own that ends the
// pod (pauseStopRead, pauseStopRecheck, pauseStopAtRecord): made false for none, allHeads for the
// launcher's read of every head (false for the ordinary read), and what it found (work) or the
// error it failed with (err).
type launchRead struct {
	made     bool
	allHeads bool
	work     runtime.WorkspaceWork
	err      error
}

// takenRead is the read of the pod's disk that taken, what a launch's own replacement takes
// (launchTaken), was decided over: its ordinary read, or none where taken is nil, a replacement
// that keeps the issue's volume and its Sandbox and takes no disk.
func takenRead(taken *runtime.TakenPod) launchRead {
	if taken == nil {
		return launchRead{}
	}
	return launchRead{made: true, work: taken.Work, err: taken.Err}
}

// attrs is the read of the disk of pod as a launch's lines name it, in the words the update
// round's lines name a read by (runtime.ReadAttrs, which internal/daemon's workspaceRead.attrs
// names its reads by too): "none" where no read was made, else what it found, who made it (the
// pod's launcher), its scope and the pod it read, then the working-copy commit, whether it held a
// change, the first work commits and how many there are in all, and mergedHeads, the merged heads
// the launch sent the read (runtime.SpawnSpec.MergedHeads), which no launcher's answer carries; or
// the error it failed with.
func (r launchRead) attrs(pod string, mergedHeads []string) []any {
	if !r.made {
		return []any{"workspaceRead", "none", "workspaceReadPod", pod}
	}
	work := r.work
	work.MergedHeads = mergedHeads
	return runtime.ReadAttrs("launcher", r.allHeads, pod, work, r.err)
}

// keptBy is what the live pod podUID of the Sandbox read as s was built with, for the role l starts
// in it: the enrollment decision for that role in that pod (enrollsIn, which reads the broker's
// volumes the pod carries), the settings overlays its role is told there and the arms it runs in
// (keptOverlays: the entries the pod's record holds, or for a pod with no record the
// configuration's, then the files of its unit's arms, each where the pod can be shown to hold
// it), and the leak check digest the pod records (recordedLeakChecker: its template's, else the
// one this daemon pushed into it, the one its install hashes to). A launch that keeps such a pod
// builds its start command from these rather than adding settings the pod cannot carry
// (launcherCommand, roleOperatorEnv, mainEnvironment). The role
// works without what the pod lacks — until a release of the pod where its drift only drains, or
// its update round where a kind of it breaks, whose update message (supervise.UpdateTask) it can
// do and answer — where a start naming what its pod cannot carry would refuse to run at all
// (keptPod, INFRA-484).
// The same enrollment decision writes the generation's address record (recordAddresses), so the
// record says what the start said.
//
// It reads the Sandbox's stored pod template, the build of the pod the controller made from it,
// and not the pod-shape annotation (podShapeAnnotation), which records the configuration the pod
// was built from rather than what its container holds, and which a pod created before the
// annotation existed does not carry. readable is false when the template
// holds no container for the role — a template of another shape, or one this daemon cannot read:
// the daemon then cannot tell what the pod carries, and relaunch replaces the pod.
//
// The pod's settings overlays record (settingsOverlaysAnnotation) is read here and nowhere else,
// once for the launch, and what the launch tells from it is on the answer for every later reader
// (keptPod.told, launch.overlays). A record that cannot be read for the role never makes readable
// false (keptOverlays): no pod is replaced for its record.
func (r *Runtime) keptBy(s *sandbox, podUID string, l launch) (keptPod, bool) {
	spec := s.Spec.PodTemplate.Spec
	slot := launcherOf(l.slot())
	seen, readable := roleMounts(spec, l.spec.Role)
	if !readable {
		return keptPod{}, false
	}
	checker, recorded := recordedLeakChecker(s.Spec.PodTemplate.Metadata.Annotations, s.Annotations, podUID)
	kept := keptPod{enrolled: r.enrollsIn(&spec, slot), trades: r.tradesIn(&spec, slot),
		checker: checker, recorded: recorded, virtual: s.Spec.PodTemplate.Metadata.Labels[labelWorkspace] == workspaceVirtual}
	r.keptOverlays(&kept, s, podUID, seen, l)
	return kept, true
}

// overlayEntry is one PI_CONFIG_FILES entry a launch that keeps a pod decides on (keptOverlays):
// file, and source, the key that names it, by which the launch names an entry it leaves out
// (keptPod.leftOut): operatorOverlaysSource, `role_config_files.<role>`, the key an arm's overlays
// stand under (armOverlaysField), or recordedOverlaySource. inRecord is whether the pod's record
// holds the entry, which is what tells one the daemon cannot see (overlayAnswer.told).
type overlayEntry struct {
	source, file string
	inRecord     bool
}

const (
	// operatorOverlaysSource names an entry of the operator's own PI_CONFIG_FILES
	// (runtime.kubernetes.pod env).
	operatorOverlaysSource = "pod.env " + settingsOverlays
	// recordedOverlaySource names an entry of a pod's record that the configuration no longer
	// names for the role, among the operator's entries or the role's own.
	recordedOverlaySource = "recorded"
	// overlayNotRecorded is why a launch that keeps a pod with a record leaves out an entry the
	// configuration names and the record does not: the role is told the entries the pod was made
	// for until the pod is replaced, so the entry is not told even where the pod holds a file at
	// it.
	overlayNotRecorded = "not in the pod's record"
)

// keptOverlays decides, once for the launch l that keeps the pod podUID of the Sandbox read as s,
// which settings overlays l's role is told in that pod, and writes the answer on kept: told,
// carried, leftOut, notCarried and overlaysRecord. seen are the mounts of the stored template's
// container for the role, as the role sees them (roleMounts).
//
// The candidates are the entries the pod was made for. A pod whose template carries a record
// holding the role (recordedOverlays) offers the role's recorded entries, the operator's and then
// its own, in the recorded order, whatever the configuration names now: an entry the
// configuration gained since is no candidate, and one it renamed or dropped still is. A pod with
// no record, made before the record existed, offers the configuration's entries as they read now,
// the operator's (operatorOverlays) and then the role's own (role_config_files), in that order.
// So does a pod whose record does not decode or holds no key for the role, which is logged once,
// naming the Sandbox and the pod. Either list is followed by the files of the arms l's unit was
// drawn into (runtime.SpawnSpec.Variants), each arm's in its own order.
//
// Each candidate is told where the pod can be shown to hold it. The held test reads the stored
// template (overlayHolding), and its answer decides together with whether the pod's record holds
// the entry (overlayAnswer.told), as a recorded entry of the role's or as an arm's file among the
// record's arms: only the record tells an entry under a mount whose content the template does not
// show. An arm is carried only where every one of its files is told.
//
// leftOut is everything the launch does not tell out of two lists, each file once: the
// candidates, each with the held test's reason, and the entries a launch building a pod now would
// tell this role — the configuration's operator entries, the role's own and the files of those
// arms — of which one that is no candidate is left out as overlayNotRecorded. So an entry added
// since a recorded pod was made, a renamed overlay's new path and an arm whose mount the pod lacks
// are each named. A changed order names nothing, and neither does a recorded entry the
// configuration dropped that the role is still told.
//
// A role the plan of the launch's issue defines (runtime.SpawnSpec.PlanRole) takes none of the
// settings the deployment keys by its name: it has no own entries, neither the configuration's
// (runtime.SpawnSpec.OwnConfigFiles) nor those the record holds for a deployment role of that name,
// and the record is read for the slot it runs in, the key the pod's build wrote for it
// (settingsOverlaysRecord over its slots).
func (r *Runtime) keptOverlays(kept *keptPod, s *sandbox, podUID string, seen []corev1.VolumeMount, l launch) {
	role, recordFor := l.spec.Role, l.spec.Role
	operator, own := r.operatorOverlays(), l.spec.OwnConfigFiles(r.roleConfigFiles)
	if l.spec.PlanRole {
		recordFor = launcherOf(l.slot())
	}
	configured := make([]overlayEntry, 0, len(operator)+len(own))
	for _, file := range operator {
		configured = append(configured, overlayEntry{source: operatorOverlaysSource, file: file})
	}
	for _, file := range own {
		configured = append(configured, overlayEntry{source: "role_config_files." + string(role), file: file})
	}
	recorded, arms, state, err := recordedOverlays(s.Spec.PodTemplate.Metadata.Annotations, recordFor)
	if l.spec.PlanRole {
		recorded.Own = nil
	}
	if err != nil {
		r.log.Warn("sandbox runtime: the settings overlays record of the pod this launch keeps cannot be read for its role; the role is told the configuration's entries that the pod can be shown to hold, as in a pod made before the record",
			"sandbox", s.Name, "pod", podUID, "role", role, "error", err)
	}
	kept.overlaysRecord = state
	candidates := configured
	if state == overlaysRecorded {
		candidates = make([]overlayEntry, 0, len(recorded.Operator)+len(recorded.Own))
		for _, files := range [2][]string{recorded.Operator, recorded.Own} {
			for _, file := range files {
				source := recordedOverlaySource
				if at := slices.IndexFunc(configured, func(named overlayEntry) bool { return named.file == file }); at >= 0 {
					source = configured[at].source
				}
				candidates = append(candidates, overlayEntry{source: source, file: file, inRecord: true})
			}
		}
	}
	volumes := s.Spec.PodTemplate.Spec.Volumes
	// left are the files of leftOut, which names each file once.
	var left []string
	leave := func(entry overlayEntry, why string) {
		if slices.Contains(left, entry.file) {
			return
		}
		left = append(left, entry.file)
		kept.leftOut = append(kept.leftOut, entry.source+" "+entry.file+": "+why)
	}
	tell := func(entry overlayEntry) bool {
		told, why := r.overlayHolding(seen, volumes, entry.file).told(entry.inRecord)
		if !told {
			leave(entry, why)
			return false
		}
		kept.told = append(kept.told, entry.file)
		return true
	}
	for _, entry := range candidates {
		tell(entry)
	}
	for _, variant := range l.spec.Variants {
		field, whole := armOverlaysField(variant), true
		for _, file := range variant.ConfigFiles {
			whole = tell(overlayEntry{source: field, file: file, inRecord: state == overlaysRecorded && slices.Contains(arms, file)}) && whole
		}
		if whole {
			kept.carried = append(kept.carried, variant)
		} else {
			kept.notCarried = append(kept.notCarried, variant.Experiment+"/"+variant.Name)
		}
	}
	for _, entry := range configured {
		if !slices.Contains(kept.told, entry.file) {
			leave(entry, overlayNotRecorded)
		}
	}
}

// armOverlaysField is the key the operator wrote variant's overlays under, as a drift of one of
// them (movedRoleOverlays) and a kept launch that leaves one out (keptOverlays) name it:
// memoryOverlayField for the `memory` block's own arm (runtime.Variant.MemoryBlock), else the
// arm's own ConfigFilesField. Every arm a launch or the runtime is handed carries both, as
// config.Project.ExperimentsDeclared sets them.
func armOverlaysField(variant runtime.Variant) string {
	if variant.MemoryBlock {
		return memoryOverlayField
	}
	return variant.ConfigFilesField
}

// dispatchCredential settles, for a brokered launch, the Dispatch credential l's generation
// carries, once relaunch knows whether l keeps pod, the live pod it found (l.kept), whose name is
// its Sandbox's (l.name). prepare gave no brokered launch a Dispatch token. A launch whose pod
// carries an exchange identity — every pod a brokered launch builds, since configure takes either
// setting only beside an exchange audience, and a kept pod built with that identity — keeps none,
// and its role trades the identity for a token of its own (launch.brokersDispatch,
// DISPATCH_TOKEN_BROKER). Under dispatch_token_broker, a launch that keeps a pod built before the
// identity has none to trade until the pod's update round replaces the pod (keptPod.trades), so it
// carries the transition token as DISPATCH_TOKEN in its start command's Files, the role reading it
// through DISPATCH_TOKEN_FILE; with no transition token named, the launch is refused
// (dispatchAwaitsPodRound) with runtime.AwaitingPodRound, which is runtime.ErrAwaitingPodRound
// naming the pod, and the supervisor waits for that round, charging nothing. The refusal names
// the pod by the locator this launch's process in it would have had (locatorFor). The supervisor
// keeps that locator on the claim, and the round opens over the pod and replaces it through that
// locator where no claim records a process there. A launch never replaces a pod a round covers,
// and the controller's pod, which no round covers, is never kept without the identity: its launch
// replaces it for that drift (movedInPod).
//
// A launch that carries the transition token is counted, and logged naming the claim, the pod and
// both counts, once its start is sent (launchedDispatchToken): those are the launches a deployment
// waits out before it removes dispatch_token_transition_file, and a launch that fails before its
// start never handed its role the token.
//
// pod is read only for a launch that keeps it, which is a launch that found it live: a launch
// that replaces its pod, or finds none, trades the identity the pod it builds carries.
func (r *Runtime) dispatchCredential(l *launch, pod *corev1.Pod) error {
	trades := l.trades(r)
	if r.dispatchAwaitsPodRound(trades) {
		return r.awaitingPodRound(l, pod, "dispatch_token_transition_file is not set")
	}
	if r.dispatch.Broker && !trades {
		l.secrets[dispatchTokenKey] = r.dispatch.Transition
	}
	return nil
}

// awaitsPodRound is whether a launch into a pod that trades as trades says (tradesIn) is refused
// until the pod's update round replaces it: the pod carries no identity the exchange trades, and
// its role would hold no required Dispatch or Envoy credential.
func (r *Runtime) awaitsPodRound(trades bool) bool {
	return r.dispatchAwaitsPodRound(trades) || r.listenerAwaitsPodRound(trades)
}

// dispatchAwaitsPodRound is awaitsPodRound's Dispatch part: the deployment sets
// dispatch_token_broker, names no dispatch_token_transition_file, and the pod carries no identity
// the exchange trades.
func (r *Runtime) dispatchAwaitsPodRound(trades bool) bool {
	return r.dispatch.Broker && r.dispatch.Transition == "" && !trades
}

// listenerAwaitsPodRound is awaitsPodRound's listener part: the daemon holds no Envoy bearer
// (Options.ListenerBroker), and the pod carries no identity the exchange trades.
func (r *Runtime) listenerAwaitsPodRound(trades bool) bool {
	return r.listenerBroker && !trades
}

// reviewRoleAwaitsCommits refuses l, the launch of a review role the deployment or the issue's plan
// defines that keeps pod, the live pod of s, where s's template records a maker below the
// ReviewRoles capability (Contracts.ReviewRolesGap): that pod's role-init prepares the recorded
// review commits, and tells LEGION_REVIEW_GIT, only for the built-in reviewer, so the role would
// start without them. The refusal is runtime.AwaitingPodRound naming the pod by the locator this
// launch's process in it would have had (locatorFor), with the rule's one reason: the supervisor
// waits for the pod's update round, charging nothing, and the round, which the daemon's sweep opens
// for the claim's role (internal/daemon's groupDrift), replaces the pod. The built-in reviewer and
// every role that is no review role are never refused here, nor is a pod at or above the capability.
func (r *Runtime) reviewRoleAwaitsCommits(l launch, s *sandbox, pod *corev1.Pod) error {
	if !l.reviewRole() {
		return nil
	}
	reason, below := r.contracts.ReviewRolesGap(templateContract(s.Spec.PodTemplate.Metadata.Annotations), l.spec.Role)
	if !below {
		return nil
	}
	return fmt.Errorf("launch %s: %w", l.spec.Claim, &runtime.AwaitingPodRound{
		Pod:    r.locatorForPod(l, pod.UID),
		Reason: fmt.Sprintf("%s. Pod %s lacks this capability. Its update round replaces the pod", reason.Text, l.name),
	})
}

// resumeDirectoryUnknown refuses an Oh My Pi resume, by file or by id, into the live pod s holds,
// which the launch keeps, when nothing shows that pod's Oh My Pi takes --resume-in-cwd, which every
// Oh My Pi resume carries (agentArgv). Two things show it. A pod that runs the configured image
// throughout runs the Oh My Pi this daemon's boot probe held to the flag
// (ImageProbe.RequireResumeInCWD). A pod whose template records a maker at or above the task-branch
// adoption entry also takes the flag (Contracts.BelowResumeInCWD): that entry's image already pins
// an Oh My Pi with the option, and the image probe requires its plugin to declare the maker's
// contract. Later pins take it too, so a pod alive at rollout at or above that entry resumes with
// the flag even on another image. Any other pod, on another image and recorded below that entry,
// recording none, or recording what is no number,
// may run an Oh My Pi without the flag, which would stop at it. A resume without the flag could
// run the session in the directory it was saved in, so neither is sent: the error wraps
// runtime.ErrResumeDirectoryUnknown, naming the pod, its image and its record, and the claim's
// machine starts a fresh agent in place of the resume (supervise's start). Nothing of the pod is
// touched and nothing is deleted. A Claude Code launch and a fresh launch are never refused here.
func (r *Runtime) resumeDirectoryUnknown(l launch, s *sandbox, pod *corev1.Pod) error {
	if l.runsClaude() || (l.spec.ResumeSessionFile == "" && l.spec.ResumeSession == "") {
		return nil
	}
	image, other := imageDrift(pod, r.image)
	if !other {
		return nil
	}
	raw, recorded := s.Spec.PodTemplate.Metadata.Annotations[contractAnnotation]
	if !r.contracts.BelowResumeInCWD(PodContract{Pod: string(pod.UID), Recorded: raw, Present: recorded}) {
		return nil
	}
	record := "records no maker's contract"
	if recorded {
		record = fmt.Sprintf("records its maker's contract as %q", raw)
	}
	return fmt.Errorf("launch %s: pod %s runs image %s, not the configured %s, and %s, below %d, the first contract whose pods' Oh My Pi is known to take --resume-in-cwd, so the launch resumes no session there: %w",
		l.spec.Claim, pod.UID, image, r.image, record, r.contracts.ResumeInCWD, runtime.ErrResumeDirectoryUnknown)
}

// listenerCredential refuses a launch whose role would have no credential for the Envoy listener.
// Where the daemon holds no Envoy bearer (Options.ListenerBroker), no launch carries ENVOY_TOKEN,
// and each role trades its pod's exchange identity for a broker token of its own; a launch that
// keeps a pod built before that identity (keptPod.trades) has neither, so its role could reach the
// listener for nothing until the pod's update round replaced the pod. It is refused with
// runtime.AwaitingPodRound naming the pod, before anything of the pod is touched, and the
// supervisor waits for that round, charging nothing, as dispatchCredential's refusal is waited out.
// There is no transition token for the listener: a deployment that cannot wait for its rounds
// keeps envoy_token_file until every pod carries the identity. As with dispatchCredential, pod is
// read only for a launch that keeps it, and the controller's pod is never kept without the
// identity.
func (r *Runtime) listenerCredential(l *launch, pod *corev1.Pod) error {
	if !r.listenerAwaitsPodRound(l.trades(r)) {
		return nil
	}
	return r.awaitingPodRound(l, pod, "envoy_token_file is not set, so its role would hold no credential for the Envoy listener")
}

// awaitingPodRound is the refusal of a launch that keeps pod, which carries no exchange identity,
// where its role would hold no credential for want of one: runtime.AwaitingPodRound, naming the pod
// by the locator this launch's process in it would have had (locatorFor), and why the identity is
// missed (missing) (dispatchCredential, listenerCredential).
func (r *Runtime) awaitingPodRound(l *launch, pod *corev1.Pod, missing string) error {
	return fmt.Errorf("launch %s: %w", l.spec.Claim, &runtime.AwaitingPodRound{
		Pod:    r.locatorForPod(*l, pod.UID),
		Reason: fmt.Sprintf("pod %s carries no exchange identity and %s; its update round replaces it", l.name, missing),
	})
}

// stopIssuedChild stops generation of token's launcher in podUID after its Start returned startErr,
// unless the launcher answered that Start with a refusal (startRefusal), which started nothing. A
// launch whose shared public leak check could not be installed never reaches it: serveLeakCheck
// refuses that launch before its Start is built. Nor does a launch whose pod of a kept volume the
// store could not record: recordKeptPod refuses it before its Start is sent
// (runtime.KeptPodUnrecorded).
// Any other error leaves the Start's outcome unknown: the launcher may have received it and begun
// the generation while its answer was still on its way. The Stop travels after the Start on the
// same connection, so the launcher handles it once it has handled the Start. It runs with its own
// bound, since the start's own deadline may be what ended it.
func (r *Runtime) stopIssuedChild(ctx context.Context, token claim.Token, podUID string, generation uint64, startErr error) error {
	var refused startRefusal
	if errors.As(startErr, &refused) {
		return nil
	}
	stopping, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.bootTimeout+r.terminationGrace)
	defer cancel()
	if err := r.launchers.stop(stopping, token, podUID, r.stopFrame(generation)); err != nil {
		return fmt.Errorf("stop generation %d, which its unanswered Start may have begun: %w", generation, err)
	}
	return nil
}

// boundRanOut is err with a note that the launch try's bound ran out, when it did: the bounded
// context has ended while the caller's own, parent, is alive, and err is a deadline exceeded. Any
// other err is returned as it is — a step's own deadline (apiTimeout's call, the start frame's
// grace), or the caller's context ending, which the supervisor tells apart by that context's own
// error and charges nothing.
func boundRanOut(parent, bounded context.Context, bound time.Duration, err error) error {
	if bounded.Err() != nil && parent.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w (the launch try's bound of %s ran out)", err, bound)
	}
	return err
}

// relaunchCalls is the most bounded calls one replacing launch try makes between its waits —
// client requests, each bounded by apiTimeout once the limiter lets it go (requestConfig), the
// mints bounded by call, and the store reads and launcher frames bounded by their context alone,
// the try's — counted generously, every retry and rare branch included, since the bound they size
// (launchBound) must never be shorter than a legitimate try. Per try (relaunchPodCalls):
// ensureSandbox's Get, its Create, which reads its target's record first, or its relabel patch and
// that relabel's store read, and for a Sandbox being deleted the wait's last Get, past its
// deadline, and the Get and the Create after it, with its read of the record (7); the suspension
// patch, or for a Sandbox already Suspended the patch of the reset mark, which a try sends in its
// place (1); the Get of the pod the store does not yet hold, which the relabel's or the
// suspension's record of the daemon's end makes before its patch where the pod store lags the API
// (meanToEndPodOf), once a try at most, since the relabel leaves the Sandbox Suspended and the
// patch of a Sandbox already Suspended records nothing (1); awaitPodGone's confirming Get, which
// may begin just before its deadline (1); provision's token mint and its Secret upsert's Get,
// Delete and Create (4), and its repository cache's ensure (cacheEnsureCalls); the writes of the
// pod template and the mark: step 1's Get of the Sandbox, its read of the record, a raise of the
// record and its template patch (4), step 2's pass that writes, with the same four, and its pass
// that finds nothing to write, its Get and its read (6), and step 3's Running patch and, after that
// patch failed its test, its Get, the write-back and the Running patch again (4), and once more
// its Get and the write-back where that write-back failed its test because the Sandbox moved under
// it (2, launchWriteBackTries); awaitNewPod's confirming Get, which may begin just before its
// deadline too (1); the stop of an earlier generation (1); the address record patch (1); the Start
// frame (1) — 34, the cache's ensure apart.
// A try that replaces its Sandbox for another disk shape or a reset of its kept volume
// (replaceSupersededSandbox) still spends two calls more, and so sets the count at 36: its
// deleteStoredSandbox Get; deleteSandbox's Get of the pod before its delete (meanToEndPodOf),
// which it makes every time, since the store holds no pod once awaitPodGone has seen it go; the
// fenced Delete, awaitSandboxDeleted's confirming Get, and the Create with its read of the record
// (6) against the 4 of the 7 above that ensureSandbox's wait for a Sandbox being deleted spends.
// That try never takes that wait: a Sandbox that ensureSandbox waited out is gone, and the one it
// creates in its place already has the disk shape that the launch renders (sandboxManifest),
// carries no reset mark and has no pod, so the launch does not replace it.
// A try that keeps a Sandbox that a release kept sends one patch more, which removes the
// release's record that the Secrets are deleted (secretsReleasedAnnotation, annotate).
// Only a try that does not replace its Sandbox sends it, because the Sandbox that a replacement
// creates carries no record. And only a try whose Sandbox ensureSandbox found standing sends it,
// for the same reason, so that try never spends the 4 calls of the wait for a Sandbox being
// deleted. It thus spends 31 calls at the most, the cache's ensure apart, under the 36.
// Per launcher role of the pod (relaunchRoleCalls, times roles, the runtime's configured issue
// roles: Legion's six and each role the deployment defines): launcherBound's Secret Get (1);
// writeLauncherSecrets' credential mint and its upsert's Get, Delete and Create (4);
// bindLauncherSecrets' Get and Update, and both again on a conflict (4). The count is of the
// configured roles alone. A pod built with a role the deployment has since dropped spends two
// calls more for each such role, beyond this bound: launcherBound's Get of its Secret, and, where
// the try replaces the pod, deleteRoleSecrets' Delete of it.
func relaunchCalls(roles int) int { return relaunchPodCalls + relaunchRoleCalls*roles }

const (
	relaunchPodCalls  = 36 + cacheEnsureCalls
	relaunchRoleCalls = 9
	// cacheEnsureCalls is one ensure of a repository's cache (ensureRepositoryCache) at its most:
	// ensureCacheSandbox's Get and Create, the Get after a Create that found the name taken, and
	// for a Sandbox being deleted the wait's last Get and the Get and Create after it (6);
	// writeCacheSecret's token mint, its Secret's Get, and its upsert's Get, Delete and Create (5);
	// reconcileCachePod's suspension patch, the Get of the pod the store does not yet hold that
	// suspend's record of the daemon's end makes before it (meanToEndPodOf), awaitPodGone's
	// confirming Get and the Running patch (4).
	cacheEnsureCalls = 15
	// launchWriteBackTries is how many write-backs of the mark step 3 of a launch sends in all
	// (setLaunchRunning) where each fails its test because the Sandbox moved under it.
	launchWriteBackTries = 2
)

// launchBound is the base of a try's bound (tryBound): the longest one launch try of a pod of its
// roles alone may run once it holds its pod's launch turn, from the
// runtime's boot timeout, the longest start bound any of its pods gets (startBound),
// ProvisionBound and termination grace (LaunchBound): the sum of a replacing try's waits —
// ensureSandbox's wait for a Sandbox being deleted, awaitPodGone and awaitNewPod, the boot timeout
// each; provision's waits on its repository's cache (cacheWaits); awaitRoleLauncher's backstop;
// the termination grace the start frame has past the launcher deadline — and of its relaunchCalls
// calls, for a pod of roles roles, at apiTimeout each.
func launchBound(bootTimeout, startBound, provisionBound, terminationGrace time.Duration, roles int) time.Duration {
	waits := 3*bootTimeout + cacheWaits(bootTimeout) + launcherBackstop(startBound, bootTimeout, provisionBound) + terminationGrace
	return waits + time.Duration(relaunchCalls(roles))*apiTimeout
}

// tryBound is the bound of one launch try of l once it holds its pod's launch turn (relaunch): the
// runtime's launchBound, which counts the calls of every role of its issue pods, and the calls of
// one more slot (relaunchRoleCalls) at apiTimeout for each slot of l's pod that is no role of its
// kind — an agent name of the issue's plan, or l's own claim's slot (issueSlots).
func (r *Runtime) tryBound(l launch) time.Duration {
	roles := l.kind.roles(r.issueRoles)
	extra := 0
	for _, slot := range l.roles {
		if !slices.Contains(roles, slot) {
			extra++
		}
	}
	return r.launchBound + time.Duration(relaunchRoleCalls*extra)*apiTimeout
}

// cacheWaits is the most a launch try's provision waits on its repository's cache: the cache's
// turn (lockPod on its Sandbox), which at most one other ensure holds ahead of it in the worst case
// — a launch of another of the repository's issues, or the sweep — with that ensure's two waits and
// its cacheEnsureCalls calls, since an ensure after it finds the cache made; then this try's own
// ensure's two waits, ensureCacheSandbox's for a cache Sandbox being deleted and
// reconcileCachePod's awaitPodGone; then awaitCacheService. Each wait is the boot timeout.
func cacheWaits(bootTimeout time.Duration) time.Duration {
	return 2*bootTimeout + time.Duration(cacheEnsureCalls)*apiTimeout + 2*bootTimeout + bootTimeout
}

// launcherBackstop is await's own budget for a role launcher's wait (awaitRoleLauncher), given the
// pod's start bound, the boot timeout and ProvisionBound: the wait first sees the pod provisioning
// within the start bound of its start or never, no launcher deadline lies past the boot timeout
// plus ProvisionBound from that first sight (launcherDeadline), and two recheck intervals more let
// the wait's own check end it first.
func launcherBackstop(start, boot, bound time.Duration) time.Duration {
	return start + boot + bound + 2*recheckInterval
}

// startBound is how long a launch gives s's pod to start, where it counts the boot timeout for
// every other pod: neverStarted counts it from the pod's creation, and awaitRoleLauncher from the
// start of its wait until it first sees the pod provisioning. A Sandbox that owns a kept volume
// (ownsKeptVolume) gets the kept-volume bound (keptVolumeBound, keptVolumeAttachWait), or the boot
// timeout where that is longer: its pod may wait on its node until the volume detaches from the
// node that held it and attaches to the pod's. Every other Sandbox, the controller's included,
// gets the boot timeout.
func (r *Runtime) startBound(s *sandbox) time.Duration {
	return r.startBoundFor(ownsKeptVolume(s))
}

// startBoundFor is startBound for a Sandbox that owns a kept volume where keptVolume is set, as the
// stored object says (storedOwnsKeptVolume) where no Sandbox is decoded.
func (r *Runtime) startBoundFor(keptVolume bool) time.Duration {
	if keptVolume {
		return max(r.bootTimeout, r.keptVolumeBound)
	}
	return r.bootTimeout
}

// awaitRoleLauncher waits until loc's role launcher has connected, reporting false, or loc's pod
// has ended, reporting true, and returns the deadline the wait stood at when it stopped. The
// launcher starts only once workspace-init has finished (the controller's pod has none). The steps
// whose duration follows the repository's size run in workspace-init: the fill's stream from the
// repository cache, which no clock ends while it keeps receiving
// (workspace.CacheStreamLowSpeedBytes), its transfers with their retries, the restarts the grace
// covers (initRestartGrace), the fill's jj steps and the issue's checkout. They may take up to
// ProvisionBound from workspace-init's start, a sum that counts no term for the commands which keep
// CommandTimeout (ProvisionBound, manifest.go). So until the wait first sees the pod provisioning
// (workspace-init running, or between those restarts: provisioning) it gives the pod start, the
// pod's start bound (startBound), which covers the image pull and, for a kept volume, the volume's
// move; from then on, the boot timeout from the last moment it saw the pod provisioning, never past
// the boot timeout plus ProvisionBound from the first (launcherDeadline). A pod that never
// provisions waits its start bound alone, and the failure names that bound.
//
// Provisioning extends the deadline only while the repository cache the pod's fill reads can still
// serve it (cacheWontServe). workspace-init waits for that cache to be ready before it fills
// anything (workspace.CacheWaitTimeout), and the kubelet restarts it into the same wait
// (initRestartGrace), so a pod whose cache will not serve — one that crash-loops on a repository
// whose objects it cannot fetch, say, or whose pod is never scheduled — was otherwise waited on for
// the whole ProvisionBound at each try of the claim, the launch holding the machine that runs it and
// the pod's launch turn all the while. The rule reads only an attempt that can be waiting for
// nothing but the cache (fillWaitOf): one whose cache has not been ready at any moment since before
// it began, on a disk that is not a kept volume (keptVolume), which may hold an earlier pod's clone
// that workspace-init uses without the cache. The wait then gives up at the boot timeout after the
// last moment it saw the pod provisioning while the cache could still serve, or at the start bound
// from its own start where it never saw that, and says why.
func (r *Runtime) awaitRoleLauncher(ctx context.Context, loc runtime.Locator, start time.Duration, keptVolume bool) (bool, time.Time, error) {
	what := "role launcher " + string(loc.Claim)
	began := r.clock.Now()
	deadline := began.Add(start)
	var first time.Time
	ended := false
	// unserved is why the cache will not serve the pod's fill (cacheWontServe), "" while the wait has
	// seen no such cache.
	unserved := ""
	// await's own budget is only a backstop (launcherBackstop). The check below runs at every
	// informer event and recheckInterval after each check began (await), and it ends the wait
	// before it extends the deadline, so the pod is first seen provisioning within the start bound
	// of the wait's start or never, and no deadline lies past the start bound, the boot timeout and
	// ProvisionBound from the wait's start.
	backstop := launcherBackstop(start, r.bootTimeout, r.ProvisionBound())
	err := r.await(ctx, backstop, what, func(context.Context) (bool, error) {
		view, err := r.view(loc.Sandbox.Name)
		if fault.Kubernetes(fault.KubeResend, err).RecognizedTransient() && r.clock.Now().Before(deadline) {
			// A store whose list or watch the API server answers overloaded is waited out within the
			// wait's deadline, as the launch's own requests are (resend): the informer lists and
			// watches again by itself.
			return false, nil
		}
		if err != nil {
			return false, err
		}
		_, initExit := failedInit(view.pod)
		if view.pod != nil && string(view.pod.UID) == loc.Sandbox.PodUID &&
			initExit != nil && initExit.ExitCode == workspace.InitExitCheckoutMismatch {
			return false, fmt.Errorf("%w: %s", runtime.ErrCheckoutMismatch, initExit.Message)
		}
		if view.pod == nil || string(view.pod.UID) != loc.Sandbox.PodUID || terminal(view.pod) || initExit != nil {
			ended = true
			return true, nil
		}
		if _, ready := r.launchers.state(loc.Claim, loc.Sandbox.PodUID); ready {
			return true, nil
		}
		now := r.clock.Now()
		if !now.Before(deadline) {
			fetching := r.stillFetching(view.pod)
			if fetching != "" && unserved != "" {
				fetching += "; the wait gave the pod no more time once that cache " + unserved
			}
			return false, fmt.Errorf("timed out after %s waiting for %s%s", deadline.Sub(began), what, fetching)
		}
		if provisioning(view.pod) {
			if first.IsZero() {
				first = now
			}
			if !keptVolume {
				// The cache's moments are the API server's, so they are read against the wall clock
				// (r.now), as neverStarted reads a pod's.
				unserved = r.cacheWontServe(r.fillWaitOf(view.pod), r.now(), unserved)
			}
			if unserved == "" {
				deadline = launcherDeadline(first, now, r.bootTimeout, r.ProvisionBound())
			}
		}
		return false, nil
	})
	return ended, deadline, err
}

// cacheSeenFailing is cacheWontServe's answer for a cache seen failing.
const cacheSeenFailing = "was seen failing"

// cacheWontServe is why the repository cache a fill's attempt can only be waiting for (fill) will
// not serve it, given what the wait read before (held), or "" where it may still: cacheSeenFailing
// for a cache whose container the kubelet reports failing or whose pod failed (cacheFailing), held
// through the moments a crash-looping container runs between its back-offs, which read cloning; and
// that the cache had been starting for r.cacheStartBound (workspace.CacheStartTimeout, the share
// of CacheWaitTimeout its pod has to be scheduled and its volume bound) once it has. A cache that
// clones after starting, one ready since the attempt began, and an attempt no longer only waiting
// for the cache (fill.waiting false) clear it.
func (r *Runtime) cacheWontServe(fill fillWait, now time.Time, held string) string {
	switch {
	case !fill.waiting:
		return ""
	case fill.state == cacheFailing:
		return cacheSeenFailing
	case fill.state == cacheStarting && now.Sub(fill.since) >= r.cacheStartBound:
		return fmt.Sprintf("had been starting for %s, its pod not scheduled or its volume not bound", r.cacheStartBound)
	case fill.state == cacheCloning && held == cacheSeenFailing:
		return held
	}
	return ""
}

// launcherDeadline is when a wait for a role launcher gives up, having first seen its pod
// provisioning at first and last at last: the boot timeout after last, but no later than the boot
// timeout plus bound after first.
func launcherDeadline(first, last time.Time, boot, bound time.Duration) time.Time {
	deadline := last.Add(boot)
	if limit := first.Add(boot + bound); deadline.After(limit) {
		return limit
	}
	return deadline
}

// stillFetching is what a launch that gives up on pod says of it while workspace-init is still
// running, or coming back from one of the restarts the grace covers (initRestartGrace): with the
// state of the repository cache that fills the clone (fetchCacheState), since workspace-init's own
// failure, which names why it ran so long, has not come. Nothing for a pod past workspace-init.
func (r *Runtime) stillFetching(pod *corev1.Pod) string {
	status := initContainerStatus(pod, initContainer)
	if status == nil {
		return ""
	}
	doing := ""
	switch {
	case status.State.Running != nil:
		doing = " is still running"
	case initEnd(*status) != nil && startingAgain(pod, *status):
		doing = fmt.Sprintf(" is starting again, restarted %d times", status.RestartCount)
	default:
		return ""
	}
	return "; its " + initContainer + doing + r.fetchCacheState(pod)
}

// suspendFailedLaunch sets the Sandbox of a launch that failed once it wrote its pod template
// (writeLaunchTemplate) Suspended again, whichever of the template, the mark's passes and the
// Running patch failed it. The Running patch may have been applied even when its answer was an
// error, and a pod the controller made later would run a valid token for a claim the supervisor
// counts as failed. It is not cancelled with the caller, and it is bounded by apiTimeout: it is
// part of the launch, so it waits out an API server answering it overloaded (resend), but no
// longer than that, so a daemon stop never waits a boot timeout on it. That bound is the
// suspension patch's alone, since the suspension sends no other request: its record of the
// daemon's end reads the pod store alone (daemonEnd.storeOnly, meanToEndStoredPodOf). Every
// caller reaches it, in the usual case, with no pod in the store, so the API read the other acts
// make where the store lags (meanToEndPodOf) would come before the patch nearly every time, and a
// read slow to answer, or answered overloaded and sent again, could spend the bound and have the
// patch fail on it, leaving the Sandbox Running. A pod the store has not yet seen is the pod of a
// launch that failed before its role started, which no claim's locator names, so a record of its
// end would answer for no claim. A suspension that still fails is logged; the next relaunch
// suspends the Sandbox in any case.
//
// The suspension is sent as for a Running Sandbox, whatever s says, since the Running patch may
// have been applied, over the pod the store holds as it stands before the suspension
// (suspendOver). A pod that the patch made and whose init container failed on the kept volume for
// a cause local to it (volumeFault) thus leaves the reset mark (volumeResetAnnotation), as
// ReplacePod and the release leave it: the next launch reads no pod once the suspension has taken
// this one down, and it resets the volume on the mark. Every other failed launch sends the bare
// JSON patch of the mode alone (sendSuspended). Either way the daemon's end of a pod the store
// holds is recorded under daemonSuspendedAct, since this suspension names nothing beside the mode
// (daemonEnd).
func (r *Runtime) suspendFailedLaunch(ctx context.Context, token claim.Token, s *sandbox) {
	suspending, cancel := call(context.WithoutCancel(ctx))
	defer cancel()
	sent := *s
	sent.Spec.OperatingMode = modeRunning
	if _, err := r.suspendOver(suspending, &sent, r.storedPod(s.Name), daemonEnd{storeOnly: true}); err != nil {
		r.log.Error("sandbox runtime: could not suspend the sandbox of a failed launch", "claim", token, "err", err)
	}
}

// ensureSandbox is the claim's Sandbox read from the API, created Suspended when absent, with a
// template the launch's own template write replaces before any pod exists (writeLaunchTemplate).
// One being deleted is waited out first, bounded by the boot timeout; one by the claim's name that
// is not this project's is a refusal. A create whose answer was lost, or was overloaded or a
// conflict (followCreate), is followed by this read by its name, which takes the Sandbox the
// create made, or creates again; a try that ends before that read ends with the launch's mark due
// and no uid (markDue).
//
// A Sandbox fits a launch when it carries the tree label the launch's pod carries, none for the
// controller's pod. It is made for an issue, whose key, so its Sandbox's name, outlives a move to
// another tree: a child of a closed tree re-admitted as a root of its own finds the Sandbox its old
// tree left, labelled with that tree. Such a Sandbox is relabelled for this launch's tree and
// kept, once no stored claim of the issue in another tree may still run a process there
// (Store.IssueRunsElsewhere); the launch's template write rewrites its pod template, labels
// included, before any pod runs. Of the old tree's work, only a kept volume comes with it. An
// issue pod's own ephemeral volume (issuePod.disk) went with that pod, so the relabelled Sandbox's
// first pod brings a disk of its own and provisions the issue's workspace afresh. A kept volume
// (keptVolume) is the Sandbox's own claim, whose template carries no tree label, so it stays with
// the Sandbox and its next pod mounts it. One its old tree left Running — the old tree's close
// suspended every role of it, but the issue's suspension never ran, since the issue had moved — is
// suspended in the same patch, so the relaunch waits its pod out; that pod's end is recorded as the
// daemon's own before the patch (meanToEndPodOf), so its roles are charged as any end of the
// daemon's is. Where a stop of a project's pause covers that pod — live, or its own and not live
// and not already being deleted — the launch reads the stops first (pauseStopRead): a launcher of a
// live pod reads every head of its disk, and a pod that is not live is a read that cannot be made.
// A read that finds work or cannot be made keeps the pod, sends no patch at all and answers
// runtime.AwaitingPodRound naming the pod, and a clean read lets the patch go as before. A pod
// already being deleted goes whatever the launch does, and is asked nothing. The relabel asks once,
// since it makes no read of its own that a later stop could come during. One a claim of the old
// tree may still run in is a refusal, since replacing it would end that claim. An issue Sandbox of
// another disk shape than the launch renders (supersededDisk) reaches here and is returned as it
// is: one of the release before the pod-owned disk, or one that a change of keep_volume, the
// issue's sandbox or the volume's class, size or access modes left behind. The boot census lets it
// through and names it rather than refusing the daemon (treeVolumeLayout), and the relaunch
// replaces it, Sandbox and claim together, with or after its pod (replaceSupersededSandbox).
// Nothing here deletes a Sandbox. One it creates carries the name of the pod a replacement whose
// own Create failed left stranded (createSandbox), so the roles that replacement ended are read as
// displaced from it.
func (r *Runtime) ensureSandbox(ctx context.Context, l launch) (*sandbox, error) {
	deadline := r.clock.Now().Add(r.bootTimeout)
	// refused is the relabel the API server refused as invalid, and refusedAt the resourceVersion its
	// fence tested: a Sandbox read again still at that resourceVersion has not changed since, so the
	// refusal was the patch's own, and it is the answer.
	var refused error
	var refusedAt string
	// unanswered is a create whose fresh write follows (followCreate), until the read by its name
	// that write makes; overloaded counts the create's overloaded answers.
	var unanswered bool
	overloaded := 0
	tree := r.labels(l)[labelTree]
	for {
		u, err := r.sandboxClient().Get(ctx, l.name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
			created, err := r.createSandbox(ctx, l)
			if err == nil {
				return created, nil
			}
			if err := r.followCreate(ctx, l, err, &overloaded, deadline); err != nil {
				return nil, err
			}
			unanswered = true
			continue
		}
		if err != nil {
			if unanswered {
				return nil, dueMark(l, "", err)
			}
			return nil, err
		}
		if unanswered {
			r.foundCreated(l.name)
			unanswered = false
		}
		s, err := decodeSandbox(u)
		if err != nil {
			return nil, err
		}
		if s.Labels[labelProject] != r.project {
			return nil, fmt.Errorf("sandbox %s exists but is not project %s's (%s=%q)", l.name, r.project, labelProject, s.Labels[labelProject])
		}
		if s.DeletionTimestamp == nil {
			if s.Labels[labelTree] == tree {
				return s, nil
			}
			if refused != nil && s.ResourceVersion == refusedAt {
				return nil, fmt.Errorf("relabel sandbox %s for tree %s: %w", l.name, tree, refused)
			}
			// Fenced to the resourceVersion read, beside the uid patch tests: a relabel, a mode change,
			// or a delete begun since that read fails the test (422), and this launch reads the Sandbox
			// again within its deadline; a delete already completed answers 404 and fails the try.
			ops := []jsonPatchOp{
				{Op: "test", Path: "/metadata/resourceVersion", Value: s.ResourceVersion},
				{Op: "add", Path: labelPatchPath(labelTree), Value: tree},
			}
			if s.mode() != modeSuspended {
				running, err := r.store.IssueRunsElsewhere(ctx, r.project, l.spec.Issue, l.spec.Tree)
				if err != nil {
					return nil, fmt.Errorf("sandbox %s, made for tree %s: %w", l.name, s.Labels[labelTree], err)
				}
				if running != "" {
					home, err := r.store.IssueSandboxHome(ctx, r.project, l.spec.Issue)
					if err != nil {
						return nil, fmt.Errorf("read the home of sandbox %s: %w", l.name, err)
					}
					conflict := fmt.Errorf("sandbox %s, made for tree %s, does not fit this launch of tree %s and still runs roles (%s); it is relabelled once they stop",
						l.name, s.Labels[labelTree], tree, running)
					if home != "" && home == l.spec.Tree {
						return nil, fmt.Errorf("%w: %w", runtime.ErrPreviousTreeInUse, conflict)
					}
					return nil, conflict
				}
				// The suspension ends the old tree's pod, with its disk, and a project's pause may
				// have stopped a role in that pod whose work lies on a head no working copy and no
				// bookmark reaches. Where a stop of a pause covers the pod, live or its own and not
				// live, a launcher of a live pod reads every head of its disk first, and a pod that is
				// not live, which no launcher can read, is a read that cannot be made (pauseStopRead): a
				// read that finds work or cannot be made keeps the pod, and the launch sends no patch at
				// all, neither the relabel nor the suspension, and waits for the pod's update round. A pod
				// already being deleted goes whatever the launch does, and is asked nothing. The relabel
				// asks once: it makes no read of its own, so a stop made after this ask comes during no
				// read of the relabel's.
				pod := r.storedPod(s.Name)
				live := r.livePod(s, pod)
				if endsPod(s, pod, live) {
					_, keep, err := r.pauseStopRead(ctx, l, pod, live, "suspend its Sandbox to relabel it for the issue's new tree")
					switch {
					case err != nil:
						return nil, fmt.Errorf("sandbox %s, made for tree %s: read whether a stop of a project's pause covers its pod: %w", l.name, s.Labels[labelTree], err)
					case keep != nil:
						return nil, keep
					}
				}
				// The patch ends the old tree's pod, so its end is recorded as the daemon's first,
				// under the relabel's own act, and the patch sends the mode's operation, the one
				// suspend's bare patch sends (suspendedMode), among the relabel's operations.
				r.meanToEndPodOf(ctx, s, "the daemon suspended the pod's sandbox to relabel it for its issue's new tree")
				ops = append(ops, suspendedMode)
			}
			r.log.Info("sandbox runtime: relabelling a sandbox for its issue's new tree, keeping the Sandbox",
				"sandbox", l.name, "uid", s.UID, "tree", s.Labels[labelTree], "for", tree, "operatingMode", s.mode())
			relabelled, err := r.patch(ctx, s, ops...)
			if fault.Kubernetes(fault.KubeSandboxPatch, err).RecognizedTransient() && r.clock.Now().Before(deadline) {
				// The fence's test failed: the Sandbox changed since the read, or this patch, sent
				// again after an overloaded answer (resend), was already applied. Read it again and
				// decide from what it holds now; one still at the tested resourceVersion refused the
				// patch itself.
				refused, refusedAt = err, s.ResourceVersion
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("relabel sandbox %s for tree %s: %w", l.name, tree, err)
			}
			return relabelled, nil
		}
		r.log.Info("sandbox runtime: waiting out a sandbox being deleted", "sandbox", l.name, "uid", s.UID)
		gone := func(ctx context.Context) (bool, error) {
			current, err := r.sandboxClient().Get(ctx, l.name, metav1.GetOptions{})
			if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
				return true, nil
			}
			return err == nil && current.GetUID() != s.UID, err
		}
		if err := r.await(ctx, deadline.Sub(r.clock.Now()), fmt.Sprintf("sandbox %s (uid %s) to be deleted", l.name, s.UID), gone); err != nil {
			return nil, err
		}
	}
}

// sandboxReplacement is why a launch deletes its issue's Sandbox and creates it again
// (replaceSupersededSandbox), as the line that the replacement logs names it. The empty reason is
// no replacement. Each reason is its own text, so a reason that names a part of the pod, such as
// an init container, is a value built from that name.
type sandboxReplacement string

// The reasons that a Sandbox's disk shape gives (diskShapeChange).
const (
	// replacedFromPreviousRelease is an issue Sandbox of the release before the pod-owned disk: it
	// owns an `issue` claim template that carries no kept label (keptTemplate).
	replacedFromPreviousRelease sandboxReplacement = "a Sandbox of the release before the pod-owned disk"
	// replacedToKeepVolume is a Sandbox that owns no claim template, where the launch keeps its
	// volume (keptVolume).
	replacedToKeepVolume sandboxReplacement = "the launch now keeps a volume"
	// replacedToKeepNone is a Sandbox that owns a kept volume, where the launch keeps none.
	replacedToKeepNone sandboxReplacement = "the launch now keeps no volume"
	// replacedForVolumeChange is a Sandbox that owns a kept volume of another storage class, size
	// or access modes than the launch renders.
	replacedForVolumeChange sandboxReplacement = "the volume's class, size or access modes changed"
)

// volumeReset is why a launch resets the kept volume of the issue Sandbox s, whose stored pod is
// pod, or "" when it does not. It resets a Sandbox that owns a kept volume (ownsKeptVolume) when
// pod shows that an init container failed on that volume for a cause local to it (volumeFault), or
// when s carries the reset mark (volumeResetAnnotation). ReplacePod and the release write that mark
// when they take such a pod down, because the launch after them reads no pod. The reason names the
// init container, its exit code and its pod, in the same words as the mark.
func volumeReset(s *sandbox, pod *corev1.Pod) sandboxReplacement {
	fault := volumeFault(s, pod)
	if fault == "" && ownsKeptVolume(s) {
		fault = s.Annotations[volumeResetAnnotation]
	}
	if fault == "" {
		return ""
	}
	return sandboxReplacement("an init container failed on the kept volume: " + fault)
}

// volumeFault is the reset mark (volumeResetAnnotation) for pod on the issue Sandbox s: the init
// container that failed on the kept volume of s for a cause local to that volume
// (localInitFailure), its exit code and the pod's uid. It is "" for a Sandbox that owns no kept
// volume (ownsKeptVolume), for a pod that is not the Sandbox's own, and for a pod that shows no
// such failure.
func volumeFault(s *sandbox, pod *corev1.Pod) string {
	if !ownsKeptVolume(s) || !ownedBy(pod, s.UID) {
		return ""
	}
	container, ended := localInitFailure(pod)
	if ended == nil {
		return ""
	}
	return fmt.Sprintf("%s exited %d in pod %s", container, ended.ExitCode, pod.UID)
}

// supersededDisk is why the issue Sandbox s does not have the disk shape that the launch l
// renders (podKind.disk), by diskShapeChange, or "" when it has that shape. The launch's kind is
// this Sandbox's: ensureSandbox finds it by the claim's own name, and podKindOf reads an issue
// pod's kind from an issue's labels. The project controller's Sandbox owns its `issue` template by
// design: the working root that its launcher runs in outlives its pods, so the claim that holds it
// must outlive them too. So it is never replaced for this reason.
func (r *Runtime) supersededDisk(s *sandbox, l launch) sandboxReplacement {
	if _, issue := l.kind.(issuePod); !issue {
		return ""
	}
	want, _ := l.kind.disk(r, l)
	return diskShapeChange(s.Spec.VolumeClaimTemplates, want)
}

// diskShapeChange is why an issue Sandbox that owns the claim templates held does not have the
// disk shape of want, the templates that its issue's launch renders (issuePod.disk), or "" when it
// has that shape. It is the one comparison of the two: a launch asks it (supersededDisk), and the
// boot census asks it for each issue Sandbox that it accepts (treeVolumeLayout).
//
// A launch that keeps no volume renders no template, so every template held differs. A launch that
// keeps a volume (keptVolume) renders one `issue` template that carries the kept label
// (keptTemplate), the launch's storage class, its size and its access modes. The comparison reads
// those and nothing else (sameClaimTemplate). It reads no other label: the project and issue labels
// of a template are those of its Sandbox. The vendored CRD sets no default under
// volumeClaimTemplates, so a stored template reads back as it was written.
func diskShapeChange(held, want []volumeClaimTemplate) sandboxReplacement {
	if slices.EqualFunc(held, want, sameClaimTemplate) {
		return ""
	}
	kept := holdsKeptVolume(held)
	switch {
	case len(held) == 0:
		return replacedToKeepVolume
	case !kept:
		return replacedFromPreviousRelease
	case len(want) == 0:
		return replacedToKeepNone
	default:
		return replacedForVolumeChange
	}
}

// sameClaimTemplate is whether the claim templates a and b declare the same disk: the same name,
// the same kept label (labelVolume), the same storage class as text, the same requested size by
// value (resource.Quantity.Cmp, so 20480Mi is 20Gi), and the same access modes as a set.
func sameClaimTemplate(a, b volumeClaimTemplate) bool {
	return a.Metadata.Name == b.Metadata.Name &&
		a.Metadata.Labels[labelVolume] == b.Metadata.Labels[labelVolume] &&
		storageClassOf(a.Spec) == storageClassOf(b.Spec) &&
		a.Spec.Resources.Requests.Storage().Cmp(*b.Spec.Resources.Requests.Storage()) == 0 &&
		sameAccessModes(a.Spec.AccessModes, b.Spec.AccessModes)
}

// sameBuiltTemplate is whether stored, a Sandbox's spec.podTemplate as the API server holds it, is
// the template built, apart from the gateway-class mark (writeLaunchTemplate): each decoded as a
// corev1.PodTemplateSpec, with the gateway-class label and the counter annotation dropped from
// each, the two compared as the API machinery compares objects (equality.Semantic, which takes a
// quantity by its value and an empty map or slice for a missing one). A matching mark proves
// nothing of the rest of a template, since a row writes the mark alone; the API server stores a
// Sandbox's template as it was written, adding no default (testdata/patch-answers/README.md, which
// TestABuiltTemplateEqualsItsStoredFormApartFromTheMark holds this comparison to).
func sameBuiltTemplate(built, stored podTemplate) bool {
	a, aok := unmarkedTemplate(built)
	b, bok := unmarkedTemplate(stored)
	return aok && bok && equality.Semantic.DeepEqual(a, b)
}

// unmarkedTemplate is t as a corev1.PodTemplateSpec, through its JSON, with neither the
// gateway-class label nor the counter annotation, or false where t does not round-trip.
func unmarkedTemplate(t podTemplate) (corev1.PodTemplateSpec, bool) {
	var spec corev1.PodTemplateSpec
	raw, err := json.Marshal(t)
	if err != nil || json.Unmarshal(raw, &spec) != nil {
		return corev1.PodTemplateSpec{}, false
	}
	delete(spec.Labels, labelGatewayClass)
	delete(spec.Annotations, gatewayClassSeqAnnotation)
	return spec, true
}

// storageClassOf is the storage class a claim names, "" for none.
func storageClassOf(spec corev1.PersistentVolumeClaimSpec) string {
	if spec.StorageClassName == nil {
		return ""
	}
	return *spec.StorageClassName
}

// sameAccessModes is whether a and b hold the same access modes, in any order and any number of
// times.
func sameAccessModes(a, b []corev1.PersistentVolumeAccessMode) bool {
	for _, mode := range a {
		if !slices.Contains(b, mode) {
			return false
		}
	}
	for _, mode := range b {
		if !slices.Contains(a, mode) {
			return false
		}
	}
	return true
}

// replaceSupersededSandbox deletes the issue Sandbox s, for reason, and creates in its place one
// of the disk shape that the launch renders (sandboxManifest: Suspended, owning the kept `issue`
// template where the launch keeps its volume and no template otherwise), which it returns for the
// rest of the launch to run against. reason is a change of the disk shape (supersededDisk) or the
// reset of a kept volume (volumeReset). spec.volumeClaimTemplates is immutable in the CRD, so no
// patch changes the templates, and delete-and-create is the only way to another shape or to a new,
// empty volume. The launch holds the pod's launch turn and has already waited the Sandbox's pod
// out, so no process of the issue runs while its Sandbox is away. The delete is the foreground one
// that every Sandbox delete is (deleteSandbox), so garbage collection deletes the claim the old
// Sandbox owned, if any, and the role Secrets it owned, before the Sandbox is gone. That claim
// holds the issue's whole workspace, which the next pod provisions again. That is why this runs
// before provision and writeLauncherSecrets and not after: the provisioning Secret and every role
// Secret of this launch are written against the new Sandbox and owned by it, where ones written
// first would be deleted with the old one. It logs one line that names the issue, the Sandbox, the
// old uid, the claim of the issue's volume (IssueClaimName) and reason.
//
// The one piece of the predecessor's metadata that travels is the pod it names as displaced
// (displacedAnnotation): the other roles of the pod this launch just replaced are read as ended by
// the daemon rather than dead only while their Sandbox names that pod (observe's names), and at
// the cutover from the release before the pod-owned disk every running issue's launch comes
// through here. Once the foreground delete's garbage collection is done and the object is gone,
// no Sandbox of the name exists to name it until the create lands, and the observer, which takes
// no launch turn, reads a sibling role's end in that gap as readily as after
// it — a gap of a confirming read and a create when all goes well, and one a failed Create holds
// open until the issue's next launch makes the Sandbox again. So the name is put in the runtime's
// own keeping (stranded) before the delete is sent — the Sandbox carries it until it is gone, so no
// instant is uncovered — and createSandbox sets it on the Sandbox it creates and drops it once the
// API server holds that one. It is taken from s, not from this launch's suspension alone: a
// launch that suspended the pod and failed before the delete left the name on the Sandbox, and the
// next launch, finding the pod already gone, replaces that Sandbox without suspending anything. A
// round's suspension (ReplacePod) leaves the name on the Sandbox in the same way, and the launch
// after the round finds no pod to suspend.
// A daemon that restarts inside the gap has neither, and reads those roles' ends as deaths. No
// other annotation travels, the reset mark (volumeResetAnnotation) among them, so the Sandbox that
// a reset creates is not reset again for the pod that failed on the volume it replaced.
//
// A create whose answer was lost, or was overloaded or a conflict (followCreate), is followed by a
// read of the Sandbox by its name: the one found is the one the create made, and the launch goes
// on with its uid; where none is found, it creates again. A try that ends before that read ends
// with the launch's mark due and no uid (markDue).
func (r *Runtime) replaceSupersededSandbox(ctx context.Context, l launch, s *sandbox, reason sandboxReplacement) (*sandbox, error) {
	r.log.Info("sandbox runtime: replacing the issue's Sandbox, with any volume claim it owns",
		"issue", l.spec.Issue, "sandbox", l.name, "uid", s.UID, "claim", IssueClaimName(l.spec.Claim), "reason", string(reason))
	if named := s.Annotations[displacedAnnotation]; named != "" {
		r.strand(l.name, named)
	}
	if err := r.deleteStoredSandbox(ctx, l.name); err != nil {
		return nil, err
	}
	deadline := r.clock.Now().Add(r.bootTimeout)
	overloaded := 0
	for {
		created, err := r.createSandbox(ctx, l)
		if err == nil {
			return created, nil
		}
		if err := r.followCreate(ctx, l, err, &overloaded, deadline); err != nil {
			return nil, fmt.Errorf("create sandbox %s: %w", l.name, err)
		}
		found, ok, err := r.readMarkSandbox(ctx, l.name)
		if err != nil {
			return nil, dueMark(l, "", fmt.Errorf("read sandbox %s by its name after its create: %w", l.name, err))
		}
		switch gone := r.markGone(found, ok, ""); {
		case gone == "":
			r.foundCreated(l.name)
			return found, nil
		case ok:
			return nil, dueMark(l, "", fmt.Errorf("sandbox %s, read by its name after its create, is %s", l.name, gone))
		}
	}
}

// createSandbox creates l's Sandbox as sandboxManifest makes it, naming on it the pod held for its
// name as displaced (stranded), and drops that record once the API server holds a Sandbox of the
// name: from then the object answers, where a restarted daemon reads it too, and the record would
// only outlive the gap it was kept for. A Create answered AlreadyExists drops it as well — an
// earlier create of the launch the server applied, under the launch turn nothing else of this
// daemon creates the name — since evaluate never reads the record while a Sandbox exists, and one
// kept past that would be set on whatever Sandbox the name is next created as, after an issue's
// close and re-admission, naming a pod that Sandbox never ran. A Sandbox found by its name after a
// create whose answer was lost drops it too (foundCreated). Any other failure keeps it: the name
// may still hold no Sandbox, and the roles the replacement ended are read as displaced until one
// exists. sandboxManifest carries no annotations of its own, so this sets the one key rather than
// the manifest threading it. So a Sandbox that this creates carries no reset mark
// (volumeResetAnnotation).
//
// The create is a write of the gateway-class mark: its template carries the mark of a read of the
// launch's target made just before it (readGatewayMark). It is sent once, through the mark client
// with MaxRetries(0) and outside resend, so every answer is the launch's: a create that carries the
// label logs markWrittenLine, and an answer other than success logs one Warn line with the mark's
// fields, saying that a fresh write follows. Its error is that answer, as a createAnswer, which its
// caller follows (followCreate), or a read of the target that failed before anything was sent.
func (r *Runtime) createSandbox(ctx context.Context, l launch) (*sandbox, error) {
	if err := r.releaseHolds("create sandbox " + l.name); err != nil {
		return nil, err
	}
	want, err := r.readGatewayMark(ctx, &l)
	if err != nil {
		return nil, err
	}
	manifest := r.sandboxManifest(l)
	held, _ := r.strandedPod(l.name)
	if held != "" {
		manifest.Annotations = map[string]string{displacedAnnotation: held}
	}
	object, err := encodeSandbox(manifest)
	if err != nil {
		return nil, err
	}
	body, err := object.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("encode sandbox %s: %w", l.name, err)
	}
	created, err := markAnswered(r.marks.Post().Namespace(r.namespace).Resource(sandboxGVR.Resource).Body(body).MaxRetries(0).Do(ctx))
	if held != "" && (err == nil || fault.Kubernetes(fault.KubeSandboxCreate, err).RecognizedTransient()) {
		r.unstrand(l.name)
	}
	var uid string
	if err == nil {
		uid = string(created.UID)
	}
	fields := append(markFields(l.name, uid, want),
		"value", classValue(want.high()), "counter", strconv.FormatInt(want.counter(), 10), "cause", want.cause())
	if err != nil {
		r.warnMarkRefusal(err, fields)
		return nil, &createAnswer{err: err}
	}
	if want.high() {
		r.log.Info(markWrittenLine, fields...)
	}
	return created, nil
}

// createAnswer is Kubernetes' answer to a create of a launch's Sandbox other than its success, or
// the error that stood for an answer that never came (createSandbox), as its caller follows it
// (followCreate).
type createAnswer struct{ err error }

func (a *createAnswer) Error() string { return a.err.Error() }
func (a *createAnswer) Unwrap() error { return a.err }

// followCreate is what follows a create of l's Sandbox that answered err (createSandbox), bounded by
// deadline. A lost answer, an overload, and AlreadyExists, the answer to a create after one whose
// answer was lost and which the server applied, are followed by a fresh write of the create: after
// an overload's backoff (resend's, Options.BusyBackoff), the caller reads the Sandbox by its name
// and takes the one it finds, or creates again, and nil says so. Any other refusal ends the try, as
// do a bound that leaves no room for that read and an end of ctx: the error then carries the
// launch's mark due with no uid (markDue), which the daemon's row of it writes once it pins the
// Sandbox it reads. An error of createSandbox that is no answer to a create, a read of the target
// that failed before anything was sent, is the try's as it is.
func (r *Runtime) followCreate(ctx context.Context, l launch, err error, overloaded *int, deadline time.Time) error {
	var created *createAnswer
	if !errors.As(err, &created) {
		return err
	}
	busy := fault.Kubernetes(fault.KubeResend, err).RecognizedTransient()
	if answered(err) && !busy && !fault.Kubernetes(fault.KubeSandboxCreate, err).RecognizedTransient() {
		return dueMark(l, "", err)
	}
	var wait time.Duration
	if busy {
		*overloaded++
		wait = backoff.Wait(r.busyBackoff, *overloaded)
	}
	if ctx.Err() != nil || !r.clock.Now().Add(wait).Before(deadline) {
		return dueMark(l, "", err)
	}
	if wait > 0 {
		if slept := backoff.Sleep(ctx, wait); slept != nil {
			return dueMark(l, "", errors.Join(err, slept))
		}
	}
	return nil
}

// foundCreated drops the pod kept for the Sandbox name as displaced (stranded) once a read by the
// name finds the Sandbox a create whose answer was lost made, as createSandbox drops it once the
// API server holds a Sandbox of the name, and records that find for the launch's try
// (takeLostCreate): that create's line promised a fresh write of the mark, which the try's write of
// the pod template makes, so a step that fails before it ends the try with the mark due.
func (r *Runtime) foundCreated(name string) {
	if held, _ := r.strandedPod(name); held != "" {
		r.unstrand(name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lostCreates == nil {
		r.lostCreates = map[string]bool{}
	}
	r.lostCreates[name] = true
}

// takeLostCreate is whether a read by the Sandbox name found the Sandbox of a create whose answer
// was lost since the last call (foundCreated), and forgets it: relaunch takes it after each step
// that creates, and the try carries the mark due on that Sandbox until its pod template lands.
func (r *Runtime) takeLostCreate(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	found := r.lostCreates[name]
	delete(r.lostCreates, name)
	return found
}

// readGatewayMark reads what l's target wants now (launchWant) and puts that mark on l's template,
// answering what it read: high at the running boot's id for the controller's pod, the record's
// class and counter for an issue with a record, and no label at counter 0 for a key with none. It
// is the mark the create of l's Sandbox carries (createSandbox); the template the launch writes
// over it takes the mark decideMark's rule decides from a read of the Sandbox
// (writeLaunchTemplate). An unset boot id, or a read of the record that fails, fails the launch's
// try rather than writing a guessed mark or counter 0.
func (r *Runtime) readGatewayMark(ctx context.Context, l *launch) (markWant, error) {
	want, err := r.launchWant(ctx, *l)
	if err != nil {
		return markWant{}, err
	}
	l.gatewayMark = gatewayMark{high: want.high(), seq: want.counter()}
	return want, nil
}

// launchWant is what l's target wants of its pod's template, read now: high at the running boot's
// id for the controller (rule (c)), which reads no record, and for an issue its record (rule (a)),
// or no label where this project holds none (rule (b)).
func (r *Runtime) launchWant(ctx context.Context, l launch) (markWant, error) {
	if _, controller := l.kind.(controllerPod); controller {
		return r.controllerWant()
	}
	return r.issueWant(ctx, l.spec.Issue)
}

// launchTarget is l's target of the gateway-class mark, naming uid: the controller, whose launch
// names no issue (validateControllerShape), or the issue's key.
func launchTarget(l launch, uid types.UID) runtime.GatewayClassTarget {
	if _, controller := l.kind.(controllerPod); controller {
		return runtime.GatewayClassTarget{Controller: true, SandboxUID: string(uid)}
	}
	return runtime.GatewayClassTarget{Issue: l.spec.Issue, SandboxUID: string(uid)}
}

// markDue is the error a launch's try fails on while the gateway-class mark of its pod is still
// due: Kubernetes refused a write of the mark the launch made, or its answer was lost, and no later
// write of the launch landed the mark. relaunch tells the daemon of target
// (Options.LaunchMarkRefused) before the try fails, so the daemon's row of it writes the mark at
// its own pace, but where told is set: the refusal the try ends on is a write-back step 3 already
// told the daemon of as it went on (setLaunchRunning).
type markDue struct {
	target runtime.GatewayClassTarget
	err    error
	told   bool
}

func (e *markDue) Error() string { return e.err.Error() }
func (e *markDue) Unwrap() error { return e.err }

// dueMark is err as the error of a try that ends with l's mark due on its Sandbox of uid (none for
// a create that left no Sandbox the launch read).
func dueMark(l launch, uid types.UID, err error) error {
	return &markDue{target: launchTarget(l, uid), err: err}
}

// dueAfter is err as the error of a try that ends while due, the answer of the launch's last write
// of the mark that no later write landed, is not nil: with l's mark due on its Sandbox of uid
// (dueMark), and err as it is otherwise. A try that ends because the Sandbox is gone
// (errLaunchSandboxGone) owes it no mark.
func dueAfter(l launch, uid types.UID, due, err error) error {
	if due != nil && !errors.Is(err, errLaunchSandboxGone) {
		return dueMark(l, uid, err)
	}
	return err
}

// holdLaunch calls hook, one of the live proof's holds of a launch (Options.LaunchAfterTemplate,
// LaunchBeforeRunning), with l's target on its Sandbox s, where the proof set one.
func (r *Runtime) holdLaunch(ctx context.Context, hook func(context.Context, runtime.GatewayClassTarget), l launch, s *sandbox) {
	if hook != nil {
		hook(ctx, launchTarget(l, s.UID))
	}
}

// errLaunchSandboxGone is a launch's Sandbox, read by the launch, gone: none of its name, one
// being deleted, or one of another uid (launchRead).
var errLaunchSandboxGone = errors.New("the launch's Sandbox is gone")

// launchRead reads the launch's Sandbox s from the API server (readMarkSandbox), never from the
// informer, whose copy may lag the launch's own patch: the Sandbox as it stands, or
// errLaunchSandboxGone where it is gone, being deleted or of another uid, which the line of a
// Sandbox gone names.
func (r *Runtime) launchRead(ctx context.Context, s *sandbox) (*sandbox, error) {
	read, found, err := r.readMarkSandbox(ctx, s.Name)
	if err != nil {
		return nil, fmt.Errorf("read sandbox %s: %w", s.Name, err)
	}
	if gone := r.markGone(read, found, string(s.UID)); gone != "" {
		r.logMarkGone(s.Name, string(s.UID), gone)
		return nil, fmt.Errorf("sandbox %s (uid %s): %w: %s", s.Name, s.UID, errLaunchSandboxGone, gone)
	}
	return read, nil
}

// waitOverloaded waits resend's backoff after the nth overloaded answer to a launch's write of the
// mark (Options.BusyBackoff), before the fresh write that follows it, or answers why it cannot: ctx
// ends first, or its deadline, the try's bound, leaves no room for the wait.
func (r *Runtime) waitOverloaded(ctx context.Context, nth int) error {
	wait := backoff.Wait(r.busyBackoff, nth)
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Add(wait).Before(deadline) {
		return fmt.Errorf("the try's bound leaves no room for the backoff of %s after an overloaded answer", wait)
	}
	return backoff.Sleep(ctx, wait)
}

// templateWrite is the mark the whole template of a launch carries for decision, decideMark's over
// a template that carried m: the class and counter a set writes; for a removal by rule (b), no
// label at counter 0, the counter of a target with no record, below every record's; and where
// decision writes nothing, the label and the counter m read, 0 where it read none.
func templateWrite(m templateMark, decision markWrite) markWrite {
	switch decision.op {
	case markSet:
		return decision
	case markRemove:
		return markWrite{op: markSet}
	}
	return markWrite{op: markSet, high: m.high(), seq: max(m.seq, 0)}
}

// writeLaunchTemplate is step 1 of a launch that builds its pod, over s, its Sandbox, which is
// Suspended on every path that reaches here: ensureSandbox and replaceSupersededSandbox create a
// Sandbox Suspended, ensureSandbox's relabel of one an old tree left Running suspends it in the
// same patch, and relaunch suspends a Sandbox it found Running and waits its pod out first, so no
// pod is made from the template until step 3 (setLaunchRunning).
// It reads the Sandbox from the API server and then what its target wants (launchWant), decides
// the mark by decideMark's rule for the target's kind (markDecision: rule (a)'s raise of the
// record, rule (b)'s removal, rule (c)'s high at the boot's id), and writes the whole template with
// that mark (templateWrite) in one JSON patch of /spec/podTemplate alone, fenced to the uid and the
// counter it read, or the resourceVersion (markFence). A write that changes the mark logs
// markWrittenLine; one that keeps the mark it read logs none, and step 2 logs that the template
// carries the mark the record needs.
//
// A matching mark is no proof that the whole template landed, since a row can write the same
// label and counter over the old template: where the patch failed its test or got no definite
// answer (a lost answer, or an overload, after resend's backoff for it), the launch reads the
// Sandbox again and writes the whole template again, with the mark decideMark decides from that
// read, until a read shows the template it built apart from the mark (sameBuiltTemplate). A failed
// test after which the Sandbox reads unmoved was the patch's own refusal; it, every other refusal,
// and a read or a bound that ends the try while a write is unanswered each end the try with the
// mark due (markDue). Step 2 reads the Sandbox afresh, so this answers no copy of it.
func (r *Runtime) writeLaunchTemplate(ctx context.Context, l *launch, s *sandbox) error {
	overloaded := 0
	// built is the template last sent; fenced is the read whose patch failed its test, until the
	// next read; due is the answer of the last write while no read showed the template built.
	var built *podTemplate
	var fenced *sandbox
	var due error
	for {
		read, err := r.launchRead(ctx, s)
		if err != nil {
			return dueAfter(*l, s.UID, due, err)
		}
		if built != nil && sameBuiltTemplate(*built, read.Spec.PodTemplate) {
			return nil
		}
		if fenced != nil && unmoved(fenced, read) {
			return dueMark(*l, s.UID, due)
		}
		want, err := r.launchWant(ctx, *l)
		if err != nil {
			return dueAfter(*l, s.UID, due, err)
		}
		m := markOf(read)
		decision, want, err := r.markDecision(ctx, m, want)
		if err != nil {
			return dueAfter(*l, s.UID, due, err)
		}
		carried := templateWrite(m, decision)
		l.gatewayMark = gatewayMark{high: carried.high, seq: carried.seq}
		template := r.podTemplate(*l)
		built, fenced = &template, nil
		fields := append(markFields(read.Name, string(read.UID), want), "value", carried.value(), "counter", carried.counter(), "cause", want.cause())
		_, err = r.sendMark(ctx, read, append(markFence(read, m, decision.op == markRemove),
			jsonPatchOp{Op: "add", Path: "/spec/podTemplate", Value: template}))
		if err == nil {
			if decision.op != markNone {
				r.log.Info(markWrittenLine, fields...)
			}
			return nil
		}
		due = err
		switch r.markAnswer(read, err, fields) {
		case markGoneAtPatch:
			return err
		case markFenced:
			fenced = read
		case markOverloaded:
			overloaded++
			if waited := r.waitOverloaded(ctx, overloaded); waited != nil {
				return dueMark(*l, s.UID, errors.Join(err, waited))
			}
		default:
			if answered(err) {
				return dueMark(*l, s.UID, err)
			}
		}
	}
}

// settleLaunchMark is step 2 of a launch that builds its pod: it reads the Sandbox s and then what
// the target wants, and writes by decideMark's rule (writeMark), again after each write it makes,
// until a pass finds nothing to write, which logs that the template carries the mark the record
// needs. That pass holds the launch's last read of the record (the controller's reads none: its
// last pass finds high at the boot's id or above), and it answers that pass's read and what the
// target wanted at it. A failed test reads again at once, unless the read shows the Sandbox
// unmoved, the patch's own refusal; an overload reads again after resend's backoff for it; any
// other refusal or a lost answer, and a bound or a read that ends the try while a write is
// unanswered, end the try with the mark due (markDue).
func (r *Runtime) settleLaunchMark(ctx context.Context, l launch, s *sandbox) (*sandbox, markWant, error) {
	overloaded := 0
	var fenced *sandbox
	var due error
	for {
		read, err := r.launchRead(ctx, s)
		if err != nil {
			return nil, markWant{}, dueAfter(l, s.UID, due, err)
		}
		if fenced != nil && unmoved(fenced, read) {
			return nil, markWant{}, dueMark(l, s.UID, due)
		}
		want, err := r.launchWant(ctx, l)
		if err != nil {
			return nil, markWant{}, dueAfter(l, s.UID, due, err)
		}
		attempt, err := r.writeMark(ctx, read, want)
		if err != nil {
			return nil, markWant{}, dueAfter(l, s.UID, due, err)
		}
		fenced = nil
		switch attempt.outcome {
		case markUnneeded:
			return attempt.sandbox, attempt.want, nil
		case markLanded:
			due = nil
		case markGoneAtPatch:
			return nil, markWant{}, attempt.answer
		case markFenced:
			due, fenced = attempt.answer, attempt.sandbox
		case markOverloaded:
			due = attempt.answer
			overloaded++
			if waited := r.waitOverloaded(ctx, overloaded); waited != nil {
				return nil, markWant{}, dueMark(l, s.UID, errors.Join(due, waited))
			}
		default:
			return nil, markWant{}, dueMark(l, s.UID, attempt.answer)
		}
	}
}

// setLaunchRunning is step 3 of a launch that builds its pod, the write that starts the pod:
// it sets last, the read of step 2's last pass, Running in a JSON patch of /spec/operatingMode that
// tests last's uid and mark (runningOps), sent again while the API server answers it overloaded
// (resend), as every request of a launch is. Where that test fails, it reads the Sandbox again, and
// never the record, which the launch reads no more after its last pass: a counter above the last
// pass's is a newer write, and the same counter and label at another resourceVersion is that
// pass's mark, so it sets Running testing what it read; a lower counter or none, or another label,
// is a removal that took the last pass's mark off, so it writes that mark back, fenced as every
// write of the mark is, logging its line, and tries again. Where the write-back fails its test,
// the Sandbox may have moved between its read and the write-back, as a controller's status report
// of the new generation moves it: its line says that a fresh write follows, and the launch tells
// the daemon of its target there (Options.LaunchMarkRefused), whose row, a fresh write, reads the
// Sandbox and the record again and logs what it finds, at its own pace, whatever the launch then
// comes to. The loop reads the Sandbox again at once; where that read finds it unmoved since the
// write-back's read, the failed test was the write-back's own and the try ends there, with the
// mark due (markDue) and already told, and otherwise the loop goes on from that read as from any
// other, writing the last pass's mark back again where it is still off, up to launchWriteBackTries
// write-backs in all, or setting Running on a newer mark. Where the write-back is refused
// otherwise, or its answer is lost, or it failed its test that many times, its line says that a
// fresh write follows, and the try ends there, before any pod starts, with the mark due, which
// relaunch tells the daemon of: a row queued for an earlier write-back may have finished before
// this one was refused. A failed test of the Running patch after which the Sandbox reads unmoved
// was the patch's own refusal, and any other failure of the Running patch ends the try as it
// always did. It answers the Sandbox the Running patch left, which the launch's wait for its pod
// reads (awaitNewPod).
func (r *Runtime) setLaunchRunning(ctx context.Context, l launch, last *sandbox, want markWant) (*sandbox, error) {
	settled, fence := markOf(last), last
	var due error
	backs, backFenced := 0, false
	for {
		// After a write-back that failed its test (backFenced) the loop reads the Sandbox again at
		// once and sends no Running patch first: that patch, fenced to the write-back's read, could
		// land over a template the write-back never changed where the last pass carried no counter.
		if !backFenced {
			patched, err := resend(ctx, r, "patch sandboxes "+last.Name, func() (*sandbox, error) {
				return r.sendMark(ctx, fence, runningOps(fence, settled))
			})
			if err == nil {
				return patched, nil
			}
			if !testFailed(err) {
				return nil, dueAfter(l, last.UID, due, err)
			}
			due = err
		}
		read, err := r.launchRead(ctx, last)
		if err != nil {
			return nil, dueAfter(l, last.UID, due, err)
		}
		if unmoved(fence, read) {
			if backFenced {
				// The write-back's own refusal, which the loop told the daemon of as it went on.
				return nil, &markDue{target: launchTarget(l, last.UID), err: due, told: true}
			}
			return nil, due
		}
		now := markOf(read)
		if now.seq > settled.seq || (now.seq == settled.seq && now.labelled == settled.labelled && now.label == settled.label) {
			settled, fence, due, backFenced = now, read, nil, false
			continue
		}
		// The last pass carried no counter only where it found no label of a target with no
		// record (rule (b)), whose mark the write-back puts back by taking the label off.
		back := markWrite{op: markSet, high: settled.high(), seq: settled.seq}
		if !settled.counted {
			back = markWrite{op: markRemove}
		}
		fields := append(markFields(read.Name, string(read.UID), want), "value", back.value(), "counter", back.counter(), "cause", want.cause())
		written, err := r.sendMark(ctx, read, markOps(read, now, back))
		if err != nil {
			switch r.markAnswer(read, err, fields) {
			case markGoneAtPatch:
				return nil, err
			case markFenced:
				if backs++; backs < launchWriteBackTries {
					// The line says a fresh write follows, and the try goes on, so the launch tells
					// the daemon here; each write-back that ends the try is told on the way out
					// (relaunch), since a row queued for this one may finish first. The drainer
					// merges the words of one target that are still waiting (launchMarks.refused),
					// so a word that adds nothing costs a map write.
					if r.launchMarkRefused != nil {
						telling, cancel := call(context.WithoutCancel(ctx))
						r.launchMarkRefused(telling, launchTarget(l, read.UID))
						cancel()
					}
					fence, due, backFenced = read, err, true
					continue
				}
			}
			return nil, dueMark(l, last.UID, err)
		}
		r.log.Info(markWrittenLine, fields...)
		settled, fence, due, backFenced = markOf(written), written, nil, false
	}
}

// runningOps are the operations of step 3's patch over s, whose template carries m, after the test
// of s's uid that sendMark puts first: the test of m's counter, or of s's resourceVersion where m
// carries none (markFence), the test of the label high where m carries it, and the Running mode.
func runningOps(s *sandbox, m templateMark) []jsonPatchOp {
	ops := markFence(s, m, false)
	if m.high() {
		ops = append(ops, jsonPatchOp{Op: "test", Path: markLabelPath, Value: gatewayClassHigh})
	}
	return append(ops, jsonPatchOp{Op: "add", Path: "/spec/operatingMode", Value: modeRunning})
}

// strand keeps uid as the pod the Sandbox name names as displaced while that Sandbox is away
// (stranded), moving the record's generation (strandedGen).
func (r *Runtime) strand(name, uid string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stranded[name] = uid
	r.strandedGen++
}

// strandedPod is the pod kept for the Sandbox name as displaced (stranded), "" when none is,
// beside the record's generation as of that read (strandedGen).
func (r *Runtime) strandedPod(name string) (string, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stranded[name], r.strandedGen
}

// unstrand drops what is kept for the Sandbox name (stranded), moving the record's generation
// (strandedGen).
func (r *Runtime) unstrand(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.stranded, name)
	r.strandedGen++
}

// awaitPodGone waits within one boot timeout for the Sandbox's pod to leave the store and
// confirms its absence with a GET. It returns the UIDs of all owned pods it saw at that name.
// Before setting the same Sandbox Running again, pass confirmSuspension and the Sandbox returned
// by the suspension patch (or the current Sandbox if it was already Suspended). An earlier Running
// reconcile can still create a pod after a GET finds none. Agent Sandbox v1.0.3 reconciles each
// Sandbox in order. Suspended=True for the current generation means the controller found no pod
// after those earlier reconciles. The confirming GET then checks that no owned pod remains.
func (r *Runtime) awaitPodGone(ctx context.Context, s *sandbox, confirmSuspension bool) (map[types.UID]bool, error) {
	suffix := " to be gone"
	if confirmSuspension {
		suffix = " to be gone and the controller to confirm its suspension"
	}
	what := "the pod of sandbox " + s.Name + suffix
	old := map[types.UID]bool{}
	gone := func(ctx context.Context) (bool, error) {
		if pod := r.storedPod(s.Name); ownedBy(pod, s.UID) {
			old[pod.UID] = true
			return false, nil
		}
		if confirmSuspension {
			held, err := r.storedObject(s.Name)
			if err != nil || held == nil || held.GetUID() != s.UID || !suspensionObserved(held, s.Generation) {
				return false, err
			}
		}
		pod, err := r.kube.CoreV1().Pods(r.namespace).Get(ctx, s.Name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubePodGet, err).Class == fault.Gone {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if ownedBy(pod, s.UID) {
			old[pod.UID] = true
			return false, nil
		}
		return true, nil
	}
	err := r.await(ctx, r.bootTimeout, what, gone)
	return old, err
}

// suspensionObserved reads only the mode and status; decoding the pod template on each wake
// while the old pod goes is unnecessary.
func suspensionObserved(s *unstructured.Unstructured, generation int64) bool {
	current := s.GetGeneration()
	mode, _, _ := unstructured.NestedString(s.Object, "spec", "operatingMode")
	if current < generation || mode != modeSuspended || s.GetDeletionTimestamp() != nil {
		return false
	}
	value, _, _ := unstructured.NestedFieldNoCopy(s.Object, "status", "conditions")
	conditions, _ := value.([]any)
	for _, entry := range conditions {
		c, _ := entry.(map[string]any)
		if c["type"] == conditionSuspended && c["status"] == string(metav1.ConditionTrue) {
			observed, _ := c["observedGeneration"].(int64)
			return observed == current
		}
	}
	return false
}

// awaitNewPod waits, bounded by the boot timeout, for a pod the Sandbox owns that is none of old
// and is not being deleted: the pod the Running patch made. s is the Sandbox as that patch left
// it, and the wait also holds until the Sandbox store has reached its generation (the API server
// bumps it on every spec write) and shows it Running, so nothing that reads the stores right
// after the launch — a Probe, a Suspend — sees its pod and not its Sandbox, or any copy from before
// the patch: the Suspended one it was created as, or, for a relaunch over a Running Sandbox, the
// Running one from before the relaunch. The store can still hold a pod that the API server has
// deleted or is deleting. So the wait reads the pod from the API server once before it takes it,
// as awaitPodGone does before it says a pod is gone. A pod that the API server does not hold,
// holds under another uid or is deleting joins old, and the wait goes on. After an eviction the
// controller makes the pod again for the Running Sandbox. A relaunch whose store has not yet seen
// that pod finds no live pod and suspends the Sandbox. When the controller deletes the pod before
// awaitPodGone's read, old does not hold its uid, and after the Running patch the store can still
// show it as it was made (TestARelaunchTakesNoPodThatTheAPIServerDeletedAndThePodStoreStillHolds).
func (r *Runtime) awaitNewPod(ctx context.Context, s *sandbox, old map[types.UID]bool) (*corev1.Pod, error) {
	var found *corev1.Pod
	what := fmt.Sprintf("a new pod of sandbox %s and its Running patch in the Sandbox store", s.Name)
	err := r.await(ctx, r.bootTimeout, what, func(ctx context.Context) (bool, error) {
		pod := r.storedPod(s.Name)
		if !ownedBy(pod, s.UID) || old[pod.UID] || pod.DeletionTimestamp != nil {
			return false, nil
		}
		stored, err := r.storedSandbox(s.Name)
		if err != nil || stored == nil || stored.UID != s.UID {
			return false, err
		}
		if stored.Generation < s.Generation || stored.mode() != modeRunning {
			return false, nil
		}
		held, err := r.kube.CoreV1().Pods(r.namespace).Get(ctx, s.Name, metav1.GetOptions{})
		if err != nil && fault.Kubernetes(fault.KubePodGet, err).Class != fault.Gone {
			return false, err
		}
		if err != nil || held.UID != pod.UID || held.DeletionTimestamp != nil {
			old[pod.UID] = true
			return false, nil
		}
		found = pod
		return true, nil
	})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("%w; %s", err, r.waitedOut(ctx, s))
	}
	return found, err
}

// waitedOut is what the daemon's own stores say about a launch that ran out of time: the Sandbox's
// Ready condition, where the controller reports why it made no pod, and the pod's phase where one
// exists and the wait was for something else. A pod still Pending carries its events too, as an
// unschedulable pod's verdict does (observe's evaluate): a pod whose disk the kubelet cannot
// provision — one waiting behind a predecessor's claim the garbage collector has not reaped —
// reports nothing but Pending, and the FailedBinding event is the whole of the reason. A timeout
// that says only how long it waited sends an operator to the cluster for a condition the daemon
// was already holding.
func (r *Runtime) waitedOut(ctx context.Context, s *sandbox) string {
	stored, err := r.storedSandbox(s.Name)
	switch {
	case err != nil:
		return fmt.Sprintf("the Sandbox store could not be read for %s: %v", s.Name, err)
	case stored == nil:
		return fmt.Sprintf("the Sandbox store holds no %s", s.Name)
	}
	detail := fmt.Sprintf("sandbox %s is %s at generation %d", s.Name, stored.mode(), stored.Generation)
	if ready := stored.condition(conditionReady); ready != nil {
		detail += fmt.Sprintf("; Ready=%s %s: %s", ready.Status, ready.Reason, ready.Message)
	}
	pod := r.storedPod(s.Name)
	if !ownedBy(pod, s.UID) {
		return detail + "; it has no pod"
	}
	detail += fmt.Sprintf("; its pod %s is %s", pod.UID, phaseOf(pod))
	if pod.Status.Phase == corev1.PodPending {
		detail += fmt.Sprintf("; events: %s", r.events(ctx, pod))
	}
	return detail
}

// writeLauncherSecrets makes, for each launcher role of the pod (l.roles), a role-private Secret
// holding a fresh launcher token. It runs only before a pod a launch makes starts, so the launchers
// of such a pod authenticate with tokens no pod of an earlier launch held. A pod Agent Sandbox
// makes again outside a launch, after an eviction or a node loss, projects the same Secrets, so
// its launchers hold the tokens of the pod it replaced, which is gone; it is bound to them at its
// launchers' first hello (bindAtHello), and keeps the default owner they record. A controller's
// launch replaces such a pod where its bundle no longer holds that owner
// (controllerDefaultUnserved), since nothing but this function writes the default. A role's launch
// credentials travel in its launcher's start command instead (launcherCommand). The Secret also
// carries the role's GitHub
// credential, its gh bundle (gitHubBundles): each directory of that role's own bundle as its
// hosts.yml and config.yml (GitHubHostsKey, GitHubConfigKey), the bundle's configured renames
// (GitHubPairsKey, empty where the project has none that resolve), the deployment's trusted list
// (PrepushRepositoriesKey, empty where it trusts none) and the default owner (GitHubDefaultKey),
// which its container projects at GHConfigDir.
//
// The Secret holds the role's own directories, which its gh volume projects (l.gitHubDirs,
// gitHubBundles), and the refresher keeps them current (refreshGitHubCredential).
// Record the launching slot's role and generation. Every other slot's process ended with
// the old pod, so it has no launch record until it starts.
func (r *Runtime) writeLauncherSecrets(ctx context.Context, s *sandbox, l *launch) error {
	bundles, err := r.gitHubBundles(ctx, l)
	if err != nil {
		return err
	}
	launching := l.slot()
	for _, role := range l.roles {
		token, err := launcherToken()
		if err != nil {
			return err
		}
		bundle := bundles[role]
		data := map[string][]byte{
			LauncherTokenFile:      []byte(token),
			GitHubDefaultKey:       []byte(bundle.Default),
			GitHubPairsKey:         []byte(ghconfig.RenderPairs(bundle.Pairs)),
			PrepushRepositoriesKey: []byte(r.prepushRepositories),
		}
		for _, dir := range bundle.DirNames() {
			rendered := bundle.Dirs[dir]
			data[GitHubHostsKey(dir)], data[GitHubConfigKey(dir)] = []byte(rendered.Hosts), []byte(rendered.Config)
		}
		meta := r.secretMeta(s, *l, roleSecretName(s.Name, role))
		if meta.Annotations == nil {
			meta.Annotations = map[string]string{}
		}
		launched := ""
		if claim.Agent(role) == launching {
			launched = launchedRecord(l.spec.Generation, l.spec.Role)
		}
		meta.Annotations[launchedRoleAnnotation] = launched
		if err := r.upsertSecret(ctx, corev1.Secret{
			ObjectMeta: meta,
			Type:       corev1.SecretTypeOpaque,
			Data:       data,
		}); err != nil {
			return err
		}
		if bundle.Default == "" {
			r.log.Info("sandbox runtime: no GitHub owner to act for; the role's gh acts as nobody", "sandbox", s.Name, "role", role)
			continue
		}
		written := bundle.Dirs[bundle.Default]
		r.log.Info("sandbox runtime: github credential written", "sandbox", s.Name, "role", role, "app", written.App,
			"expiresAt", written.ExpiresAt, "dirs", l.gitHubDirs[role])
	}
	return nil
}

// gitHubBundles mints each launcher role's gh bundle for the issue's repository
// (Options.GitHubBundles) and records on l each role's own directories, which its gh volume
// projects, and the bundles' default, every agent's GH_CONFIG_DIR. A mint that fails, a bundle
// Validate refuses, and a role whose bundle names another default fail the launch, naming the
// role, since a pod whose gh holds no token would start every role unable to reach GitHub. The
// one exception is the controller of a project with no GitHub owner to mint for
// (runtime.ErrNoGitHubOwner, its App installed on no account): it runs with gh acting as nobody,
// as `legion controller start` does there, its bundle empty — no directory, no default — and its
// gh directory an empty one (volumes).
//
// Each role projects the directories of its own bundle, which its own Secret holds, so no role
// loses an owner another role of the pod lacks: the roles of an issue pod run as two Apps whose
// installations answer for themselves, and an architect's bundle names the repositories of its
// whole tree, where a phase role's names its issue's. The default is the one directory every role
// must hold: GH_CONFIG_DIR names it for every agent of the pod, so a role whose own default is
// not the pod's fails the launch, which would leave that role's Secret recording a directory its
// container never reads from (refreshGitHubCredential). A lease GitHub refuses costs that owner's
// directory alone (appauth's mintBundle). The bundle fails only where the directory left out is
// the one it was asked for, the default that GH_CONFIG_DIR names (appauth's bundleDefault). Every
// role that reaches here therefore holds the directory it works its issue's repository in.
//
// The controller's bundle is asked for by owner (Options.ControllerCredential), the one function
// a controller's bundle is made from here, by this launch and by the refresh of the pod it makes
// (refreshGitHubCredential). The launch asks for no owner, which takes the first DIRECTORY of the
// bundle, sorted (appauth's bundleDefault), and records it as the pod's default. That is usually
// an owner the review App is installed on that the mint answered for, but a configured rename
// also puts the pair's `from` owner in the bundle as an alias directory (bundleDirs), and such a
// name can sort first and be taken; a controller works no repository, so its every directory is
// read-only.
//
// An issue pod's slot's bundle is the one builtSlotBundle gives it. The launch spec supplies the
// role of the starting claim. One memo shares a bundle between slots that use
// the same App and repository. Each is asked for on the launch's issue, whose plan can define the
// slot's role and then decides its App (appauth.RoleApps.Of).
func (r *Runtime) gitHubBundles(ctx context.Context, l *launch) (map[claim.Role]ghconfig.Bundle, error) {
	l.gitHubDirs, l.gitHubDefault = map[claim.Role][]string{}, ""
	bundles := make(map[claim.Role]ghconfig.Bundle, len(l.roles))
	dirs := make(map[claim.Role][]string, len(l.roles))
	var holders map[slotKey]slotHolder
	var launching claim.Agent
	if slices.ContainsFunc(l.roles, func(role claim.Role) bool { return role != claim.RoleController }) {
		var err error
		holders, err = r.slotHolders(ctx, []string{l.spec.Issue})
		if err != nil {
			r.log.Warn("sandbox runtime: a pod's build cannot read the stored claims; its other slots hold their own names' Apps until their launches",
				"sandbox", l.name, "err", err)
			holders = map[slotKey]slotHolder{}
		}
		launching = l.slot()
		holders[slotKey{sandbox: l.name, slot: launching}] = slotHolder{role: l.spec.Role, generation: l.spec.Generation}
	}
	memo := r.newGitHubBundles()
	for i, role := range l.roles {
		minting, cancel := call(ctx)
		var bundle ghconfig.Bundle
		var err error
		if role == claim.RoleController {
			bundle, err = r.controllerCredential(minting, "")
		} else {
			bundle, err = r.builtSlotBundle(minting, memo, l, holders, launching, role)
		}
		cancel()
		switch {
		case role == claim.RoleController && errors.Is(err, runtime.ErrNoGitHubOwner):
			bundle, err = ghconfig.Bundle{}, nil
		case err == nil:
			err = bundle.Validate()
		}
		if err != nil {
			return nil, fmt.Errorf("write the github credential for %s: %w", role, err)
		}
		if i == 0 {
			l.gitHubDefault = bundle.Default
		}
		bundles[role], dirs[role] = bundle, bundle.DirNames()
	}
	for _, role := range l.roles {
		if bundles[role].Default != l.gitHubDefault {
			return nil, fmt.Errorf("write the github credential for %s: its default owner %s is not the pod's %s",
				role, bundles[role].Default, l.gitHubDefault)
		}
	}
	l.gitHubDirs = dirs
	return bundles, nil
}

// builtSlotBundle reads each slot's App on the issue, including a plan role's type-selected App.
// Without a running holder, a plan slot uses its own role from Store.PlanAgents: its stored
// claim's role, or before that claim exists its first current step's role. An undefined holder
// falls back to that own role, then the slot's name, except that the launching claim's own slot
// must refuse its undefined role. Other plan-read and mint errors refuse the build.
func (r *Runtime) builtSlotBundle(ctx context.Context, memo *appauth.Bundles, l *launch, holders map[slotKey]slotHolder, launching claim.Agent, role claim.Role) (ghconfig.Bundle, error) {
	slot := slotOf(role)
	first, planned := l.agentRoles[slot]
	if _, runs := holders[slotKey{sandbox: l.name, slot: slot}]; !runs && planned {
		return memo.Bundle(ctx, l.spec.Issue, first, l.spec.Repository)
	}
	app := r.slotAppRole(holders, l.name, slot, "")
	bundle, err := memo.Bundle(ctx, l.spec.Issue, app, l.spec.Repository)
	if !errors.Is(err, appauth.ErrRoleNotDefined) {
		return bundle, err
	}
	if planned {
		return memo.Bundle(ctx, l.spec.Issue, first, l.spec.Repository)
	}
	if slot == launching {
		return bundle, err
	}
	return memo.Bundle(ctx, l.spec.Issue, launcherOf(slot), l.spec.Repository)
}

// secretMeta is a pod's Secret's metadata: the pod's labels, the Sandbox as owner, and the
// annotations its kind gives every Secret of the pod (podKind.secretAnnotations).
func (r *Runtime) secretMeta(s *sandbox, l launch, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name: name, Namespace: r.namespace, Labels: r.labels(l), Annotations: l.kind.secretAnnotations(l),
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox", Name: s.Name, UID: s.UID,
		}},
	}
}

// upsertSecret writes want, creating it, updating the Sandbox's own Secret by its name, or
// replacing one that is not the Sandbox's (writeSecret). A create refused as already done, or an
// update refused as a conflict, is read and written once more: a launch's write the server applied
// and answered overloaded is sent again (resend) and refused that way, so what it left is read
// before the launch goes on from it, as bindLauncherSecrets reads again after a conflict.
func (r *Runtime) upsertSecret(ctx context.Context, want corev1.Secret) error {
	err := r.writeSecret(ctx, want)
	if fault.Kubernetes(fault.KubeSecretUpsert, err).RecognizedTransient() {
		err = r.writeSecret(ctx, want)
	}
	return err
}

func (r *Runtime) writeSecret(ctx context.Context, want corev1.Secret) error {
	secrets := r.kube.CoreV1().Secrets(r.namespace)
	existing, err := secrets.Get(ctx, want.Name, metav1.GetOptions{})
	switch {
	case fault.Kubernetes(fault.KubeSecretGet, err).Class == fault.Gone:
		_, err = secrets.Create(ctx, &want, metav1.CreateOptions{})
		return err
	case err != nil:
		return err
	case ownedBySandbox(existing.OwnerReferences, want.OwnerReferences[0].UID):
		existing.Labels, existing.OwnerReferences, existing.Data, existing.StringData = want.Labels, want.OwnerReferences, want.Data, nil
		if existing.Annotations == nil {
			existing.Annotations = map[string]string{}
		}
		for key, value := range want.Annotations {
			existing.Annotations[key] = value
		}
		_, err = secrets.Update(ctx, existing, metav1.UpdateOptions{})
		return err
	default:
		uid := existing.UID
		if err := secrets.Delete(ctx, want.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}); err != nil &&
			fault.Kubernetes(fault.KubeSecretDelete, err).Class != fault.Gone {
			return err
		}
		_, err = secrets.Create(ctx, &want, metav1.CreateOptions{})
		return err
	}
}

func launcherToken() (string, error) {
	var bytes [32]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("mint launcher token: %w", err)
	}
	return hex.EncodeToString(bytes[:]), nil
}

func ownedBySandbox(refs []metav1.OwnerReference, uid types.UID) bool {
	for _, ref := range refs {
		if ref.UID == uid {
			return true
		}
	}
	return false
}

// lockPod takes a pod's launch turn, keyed by its Sandbox's name, an issue pod's and the project
// controller's alike: one relaunch, issue suspension, release or orphan deletion of a pod, or one
// binding of its launchers at a hello (bindAtHello), at a time holds it. Role starts in a healthy
// pod share it only while they select a launcher command; the pods of one tree's issues take turns
// of their own, never one another's.
func (r *Runtime) lockPod(ctx context.Context, sandbox string) (func(), error) {
	return r.takeTurn(ctx, r.podTurns, sandbox)
}

// tryLockPod takes a pod's launch turn where nothing holds it, and takes nothing and reports false
// where something does (lockPod).
func (r *Runtime) tryLockPod(sandbox string) (func(), bool) {
	turn := r.turnOf(r.podTurns, sandbox)
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, true
	default:
		return nil, false
	}
}

// takeTurn waits for key's turn in turns, a map r.mu guards, until ctx ends; the returned func
// gives the turn back.
func (r *Runtime) takeTurn(ctx context.Context, turns map[string]chan struct{}, key string) (func(), error) {
	turn := r.turnOf(turns, key)
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// turnOf is key's turn in turns, a map r.mu guards, made where key has none yet: a channel of one
// slot, held while it is full.
func (r *Runtime) turnOf(turns map[string]chan struct{}, key string) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	turn, ok := turns[key]
	if !ok {
		turn = make(chan struct{}, 1)
		turns[key] = turn
	}
	return turn
}

// jsonPatchOp is one RFC 6902 operation.
type jsonPatchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// labelPatchEscape escapes a label key as an RFC 6901 JSON pointer token: `~` as `~0`, `/` as `~1`.
var labelPatchEscape = strings.NewReplacer("~", "~0", "/", "~1")

// labelPatchPath is the JSON pointer of one of a Sandbox's labels, its key escaped as RFC 6901
// requires (`~` as `~0`, then `/` as `~1`): an `add` there sets the label, replacing its value.
func labelPatchPath(key string) string {
	return "/metadata/labels/" + labelPatchEscape.Replace(key)
}

// displacedAnnotation names, on a Sandbox, the uid of the last live pod of it the daemon replaced
// (relaunch). A process recorded in that pod ended by the daemon's own act once the pod is going
// (evaluate's displaced). It lives with the Sandbox, so a restarted daemon reads it as well. Both
// acts that replace a live pod write it: the roles of a pod a launch replaced are the daemon's own
// ends as much as the roles of one an update round replaced.
//
// roundDisplacedAnnotation names the pod a Sandbox was suspended to replace for its update round,
// and only the round's own replacements write it: ReplacePod, ReplaceIssuePod, and a launch into
// the pod of a round that is over (relaunch, Options.RoundPodEnds). It is what tells the round's
// own replacement, in flight between its suspension and the pod's end, from a launch's replacement
// of the same pod for a reason of the launch's own, which takes the pod's disk with whatever its
// workers have not pushed: the two are the same suspension naming the same pod under
// displacedAnnotation, and only the round's may be read as a pod that is there and has not drifted
// (PodDrift).
const (
	displacedAnnotation      = "legion.dev/displaced-pod"
	roundDisplacedAnnotation = "legion.dev/round-displaced-pod"
)

// endedPodAnnotation names, on a Sandbox, the uid of the last pod of it a launch replaced after
// that pod had ended with a reason of its own (relaunch's suspendRecordingEnd), and
// endedPodEndAnnotation holds that end as runtime.PodEnd builds it: the pod's reason and the
// kubelet's message, bounded. The two are written in one patch and read together (endedPod). An
// eviction ends every role of the pod, and the roles' checks run one after another, so a sibling's
// launch can replace the evicted pod before a role's check has read it; the pod's own reason goes
// with the pod, and this is where every role recorded in it reads that end afterwards. Keyed by
// uid, a record of an earlier pod says nothing of a role recorded in a later one. It lives with the
// Sandbox, so a restarted daemon reads it as well, as it reads displacedAnnotation. A Sandbox a
// migrating launch deletes and creates again (replaceSupersededSandbox) does not carry it over.
const (
	endedPodAnnotation    = "legion.dev/ended-pod"
	endedPodEndAnnotation = "legion.dev/ended-pod-end"
)

// replacementKind is which of the two acts that replace a live pod a suspension is made for: a
// launch that cannot use the pod it found, or the update round of that pod, once it is over —
// made by ReplacePod or ReplaceIssuePod, or by a launch that found the round over (relaunch).
type replacementKind bool

const (
	launchReplacement replacementKind = false
	roundReplacement  replacementKind = true
)

// suspendDisplacing sets the Sandbox read as s Suspended to replace its live pod for kind, naming
// the pod as the one that suspension replaces and recording first that the daemon means to end it,
// under the act of that replacement (displacement, suspendOver): the annotation this same write
// sets answers for the roles of that pod, and the record answers for the pod's end itself, so both
// read as the daemon's own. The record names the uid the displacement carries, which is the uid
// the annotation names (meanToEndPod), and not the store's pod when the record is written, so the
// two always name one pod. A pod that failed on the Sandbox's kept volume would leave the reset
// mark in the same patch; a live pod shows no failed init container, so a launch's replacement
// writes none. It returns the Sandbox as the patch left it, the one copy that carries the name: a
// migrating launch reads it from there onto the Sandbox it creates in its place
// (replaceSupersededSandbox).
func (r *Runtime) suspendDisplacing(ctx context.Context, s *sandbox, pod *corev1.Pod, kind replacementKind) (*sandbox, error) {
	return r.suspendOver(ctx, s, pod, displacement{uid: pod.UID, kind: kind})
}

// displacing is the annotations of a suspension that replaces the live pod uid for kind: uid as
// the displaced pod (displacedAnnotation), and for a round's replacement as the round's too
// (roundDisplacedAnnotation), which a launch's replacement for a reason of its own never writes.
// Sent in the one merge patch that suspends the Sandbox (suspendAnnotating), they are applied with
// the suspension or not at all, so a refused suspension names no pod. The patch's copy of the
// Sandbox is the one that carries the name: a migrating launch reads it from there onto the
// Sandbox it creates in its place (replaceSupersededSandbox). A launch's replacement, for a reason
// of its own or as the round's, ReplacePod and ReplaceIssuePod send them through suspendDisplacing
// (relaunch, replaceRoundPod) as a displacement, beside which suspendOver adds the reset mark where
// the pod failed on a kept volume (volumeResetAnnotation, volumeFault).
func displacing(uid types.UID, kind replacementKind) map[string]*string {
	displaced := string(uid)
	annotations := map[string]*string{displacedAnnotation: &displaced}
	if kind == roundReplacement {
		annotations[roundDisplacedAnnotation] = &displaced
	}
	return annotations
}

// suspensionNames is what an act that suspends a Sandbox names on it beside the mode: the
// annotations it writes (annotations), and the record of the daemon's end of the pod that it
// writes before the patch that suspends the Sandbox is sent (meanToEnd). There are three. A live
// pod's replacement (displacement) records that pod's end under the act of the replacement, and a
// pod's own end (ownEnd) records nothing, since that pod ended of its own; each writes its
// annotations whatever it holds. The daemon's own end of the pod in no words of its own
// (daemonEnd) writes no annotation and records the end under daemonSuspendedAct. suspendOver
// calls meanToEnd once for each suspension it sends, whichever patch that is. Two suspensions take
// none of them: suspend's, which records under daemonSuspendedAct and sends the bare JSON patch of
// the mode (sendSuspended), and the relabel of a Sandbox its issue's old tree left Running, which
// records the end under an act of its own and sends the mode's operation (suspendedMode) among
// the relabel's operations (ensureSandbox).
type suspensionNames interface {
	// meanToEnd records that the daemon means to end the pod the suspension of the Sandbox s takes
	// down, the one the kind carries or the one s owns, read from the store or else from the API
	// server on ctx (meanToEndPodOf), or records nothing (meanToEndPod).
	meanToEnd(ctx context.Context, r *Runtime, s *sandbox)
	// annotations is the suspension's annotations, in a map of their own, which suspendOver adds
	// the reset mark to.
	annotations() map[string]*string
}

// displacement names, on the Sandbox whose live pod uid a suspension replaces for kind, the
// annotations displacing gives, and records that pod's end under the act of that replacement.
type displacement struct {
	uid  types.UID
	kind replacementKind
}

// meanToEnd records the end of the pod uid, the live pod the suspension replaces and the one its
// annotations name (suspendDisplacing, displacing), under the act of that replacement.
func (d displacement) meanToEnd(_ context.Context, r *Runtime, _ *sandbox) {
	act := "a launch replaced the pod"
	if d.kind == roundReplacement {
		act = "an update round replaced the pod"
	}
	r.meanToEndPod(string(d.uid), act)
}

func (d displacement) annotations() map[string]*string { return displacing(d.uid, d.kind) }

// ownEnd names, on the Sandbox whose pod uid ended of its own before a suspension replaced it, that
// pod (endedPodAnnotation) and its end as runtime.PodEnd builds it (endedPodEndAnnotation). It
// records nothing, since nothing of the daemon's ended that pod.
type ownEnd struct {
	uid types.UID
	end string
}

func (ownEnd) meanToEnd(context.Context, *Runtime, *sandbox) {}

func (e ownEnd) annotations() map[string]*string {
	ended, end := string(e.uid), e.end
	return map[string]*string{endedPodAnnotation: &ended, endedPodEndAnnotation: &end}
}

// daemonEnd names nothing beside the mode: the daemon's own end of the pod in no words of its
// own. It records that end under daemonSuspendedAct, for the pod the Sandbox owns when the record
// is written (meanToEndPodOf), and it writes no annotation, so suspendOver sends the bare JSON
// patch of the mode for it (sendSuspended) unless the pod calls for the reset mark.
type daemonEnd struct {
	// storeOnly records the end of the pod the store holds alone, with no read of the API server
	// (meanToEndStoredPodOf): a failed launch's suspension, whose one bound is its patch's
	// (suspendFailedLaunch).
	storeOnly bool
}

func (e daemonEnd) meanToEnd(ctx context.Context, r *Runtime, s *sandbox) {
	if e.storeOnly {
		r.meanToEndStoredPodOf(s, daemonSuspendedAct)
		return
	}
	r.meanToEndPodOf(ctx, s, daemonSuspendedAct)
}

func (daemonEnd) annotations() map[string]*string { return map[string]*string{} }

// suspendRecordingEnd sets the Sandbox read as s Suspended to replace pod, which is not live: it
// ended, it is not the Sandbox's, or there is none. A pod of the Sandbox's own whose end carries a
// reason (runtime.PodEnd) has that end recorded in the same JSON merge patch (ownEnd), so the API
// server applies the suspension and the record together or neither, and nothing records that end
// as the daemon's, since the pod ended of its own. A pod that failed on the Sandbox's kept volume
// for a cause local to it (volumeFault) has the reset mark (volumeResetAnnotation) written in that
// same patch (suspendOver), as ReplacePod writes it. The launch resets such a volume only after the
// pod is gone (replaceSupersededSandbox). A launch that stops before that delete thus leaves the
// mark, and the next launch, which reads no pod or one that is being deleted, resets the volume on
// it (volumeReset). Any other pod is suspended over naming nothing (daemonEnd), so the daemon's end
// of the pod the Sandbox owns is recorded under daemonSuspendedAct (meanToEndPodOf) whether or not
// the reset mark makes the patch a merge patch: a pod whose init container keeps failing shows no
// reason, and its end, with no record, would read as one from outside the pod (suspend).
func (r *Runtime) suspendRecordingEnd(ctx context.Context, s *sandbox, pod *corev1.Pod) (*sandbox, error) {
	var names suspensionNames = daemonEnd{}
	if ownedBy(pod, s.UID) {
		if end := runtime.PodEnd(pod.Status.Reason, pod.Status.Message); end != "" {
			names = ownEnd{uid: pod.UID, end: end}
		}
	}
	return r.suspendOver(ctx, s, pod, names)
}

// suspendOver sets the Sandbox read as s Suspended to take pod down, and writes on it the
// annotations names gives. pod is the Sandbox's pod as it stands before the suspension, or nil for
// none. Where pod failed on the Sandbox's kept volume for a cause local to it (volumeFault), the
// reset mark (volumeResetAnnotation) is written with them: the launch after the suspension reads
// no pod, or one that is being deleted, and resets the volume on the mark (volumeReset). It is the
// one writer of the mark, for every act that takes a pod of a kept volume down: a launch that
// replaces a pod that is not live (suspendRecordingEnd, relaunch), a launch that failed after its
// Running patch (suspendFailedLaunch), the update round's ReplacePod, and the release
// (endIssuePod).
//
// names is what the act names beside the mode (suspensionNames): a live pod's replacement
// (suspendDisplacing), a pod's own end (suspendRecordingEnd), or nothing (daemonEnd), for the
// daemon's own end of the pod in no words of its own, recorded under daemonSuspendedAct: an
// issue's close and release (endIssuePod), a launch's suspension of a pod whose end carries no
// reason to record (suspendRecordingEnd), a failed launch's suspension (suspendFailedLaunch), and
// a launch that writes the reset mark on a Sandbox already Suspended (relaunch). The end is
// recorded by names alone (meanToEnd), before the patch is sent, and never from the reset mark, so
// the mark, which turns a suspension that names nothing into a merge patch, leaves what is
// recorded as the suspension without it would have recorded.
//
// A Sandbox that is not Suspended has the end recorded once (meanToEnd), and then takes the bare
// JSON patch of the mode, which records nothing, where there is no annotation to write
// (sendSuspended), and otherwise one merge patch of the mode and the annotations (suspendAnnotating).
// A Sandbox already Suspended takes a merge patch of the annotations alone
// (annotate), of those it does not carry with the same value already, and no write where there is
// none; it records nothing, since no such patch ends the pod. It returns the Sandbox as any patch
// left it, or s where it wrote none.
func (r *Runtime) suspendOver(ctx context.Context, s *sandbox, pod *corev1.Pod, names suspensionNames) (*sandbox, error) {
	annotations := names.annotations()
	if fault := volumeFault(s, pod); fault != "" {
		annotations[volumeResetAnnotation] = &fault
	}
	if s.mode() != modeSuspended {
		names.meanToEnd(ctx, r, s)
		if len(annotations) == 0 {
			return r.sendSuspended(ctx, s)
		}
		return r.suspendAnnotating(ctx, s, annotations)
	}
	for key, value := range annotations {
		if held, carried := s.Annotations[key]; carried && value != nil && held == *value {
			delete(annotations, key)
		}
	}
	if len(annotations) == 0 {
		return s, nil
	}
	return r.annotate(ctx, s, annotations)
}

// suspendAnnotating sets the Sandbox read as s Suspended and sets each of annotations on it, in
// one merge patch (mergePatch): the API server applies both or neither.
func (r *Runtime) suspendAnnotating(ctx context.Context, s *sandbox, annotations map[string]*string) (*sandbox, error) {
	return r.mergePatch(ctx, s, modeSuspended, annotations)
}

// annotate sets each of annotations on the Sandbox read as s, and removes each whose value is nil,
// in one merge patch that changes nothing else (mergePatch).
func (r *Runtime) annotate(ctx context.Context, s *sandbox, annotations map[string]*string) (*sandbox, error) {
	return r.mergePatch(ctx, s, "", annotations)
}

// mergePatch is the one JSON merge patch of the Sandbox read as s: it sets each of annotations on
// it and removes each whose value is nil, and sets its mode to mode where mode is not "". A merge
// patch sets those keys whatever other annotations the Sandbox carries, or none, and changes
// nothing else. It carries s's uid, which the API server refuses to change on a live object, so a
// Sandbox deleted and created again in between is never written: the fence recordAddresses keeps.
// It returns the Sandbox as the patch left it.
func (r *Runtime) mergePatch(ctx context.Context, s *sandbox, mode string, annotations map[string]*string) (*sandbox, error) {
	patch := map[string]any{"metadata": map[string]any{"uid": string(s.UID), "annotations": annotations}}
	if mode != "" {
		patch["spec"] = map[string]any{"operatingMode": mode}
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return nil, err
	}
	patched, err := r.sandboxClient().Patch(ctx, s.Name, types.MergePatchType, body, metav1.PatchOptions{})
	if err != nil {
		return nil, err
	}
	return decodeSandbox(patched)
}

// patch applies ops to the Sandbox read as s, as one JSON patch whose first operation tests s's
// uid, so a Sandbox deleted and recreated in between is never written. A JSON patch, not a merge
// patch: `add` replaces the pod template whole, where a merge patch would keep every key of the
// previous template the new one leaves out.
func (r *Runtime) patch(ctx context.Context, s *sandbox, ops ...jsonPatchOp) (*sandbox, error) {
	body, err := sandboxPatchBody(s.UID, ops)
	if err != nil {
		return nil, err
	}
	u, err := r.sandboxClient().Patch(ctx, s.Name, types.JSONPatchType, body, metav1.PatchOptions{})
	if err != nil {
		return nil, err
	}
	return decodeSandbox(u)
}

func sandboxPatchBody(uid types.UID, ops []jsonPatchOp) ([]byte, error) {
	return json.Marshal(append([]jsonPatchOp{{Op: "test", Path: "/metadata/uid", Value: string(uid)}}, ops...))
}
