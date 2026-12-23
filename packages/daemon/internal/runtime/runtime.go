// Package runtime is the boundary between the daemon's supervision of an agent and the thing
// that actually runs it — a pane on the daemon's private tmux server today, a pod in a cluster
// at Stage 4.
//
// The boundary carries process facts only: a runtime spawns, stops, and observes processes, and
// says `Alive`, `Gone`, `NotRecordedProcess`, or `Uncertain` about them. What the agent inside
// the process is doing — that it connected, acknowledged a prompt, started or ended a turn — is
// the worker stream's to report, a peer source beside this one. Both reach the supervisor, which
// is the only place the two kinds of fact meet.
//
// The connection contract (`Conn`, `Conns`) lives here rather than in the stream package so that
// this package and its fake depend on methods rather than on the stream's structs; the stream's
// own connection satisfies it.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Runtime is what the supervisor has instead of a process table. Every method is about one
// agent's process, addressed by the locator the runtime itself minted, except `Release`, which is
// about a claim whether or not a process runs for it, `Observe` and `ReconcileOrphans`, which are
// about all of them, and `CleanupTree`, which is about a whole tree.
//
// A locator that no longer names the claim's current process — nothing is there, or something
// else is — is a process already stopped as far as `Suspend` and `Release` are concerned: neither
// acts on it, and neither returns an error for it. `Suspend` leaves a newer incarnation the runtime
// recorded for the claim alone. What a claim's process shares with the other processes of its
// issue or tree — a sandbox's issue pod, its volume and Secrets — outlives every claim's `Suspend`
// and `Release`, and only `CleanupTree` deletes it. A state the runtime cannot verify is an error,
// never "stopped".
type Runtime interface {
	// Spawn starts an agent and returns the locator that identifies the process it started —
	// including the incarnation, captured at spawn, that later observations are fenced against.
	// On an error the caller owns stopping any previous process of the claim, and Spawn has
	// stopped any process it started itself.
	Spawn(ctx context.Context, spec SpawnSpec) (Locator, error)
	// Resume starts the same agent again from the session the spec names, by its file
	// (ResumeSessionFile) or, for a claim that records no file of it, by its id (ResumeSession),
	// after waiting for the previous incarnation to be Gone. prev is the incarnation the caller
	// recorded, nil when it recorded none, and a hint: a runtime that finds a claim's process by the
	// claim's own place, as a sandbox finds a role's launcher in its issue's pod, waits out whatever
	// runs there even when prev is nil. A claim resumes the agent it recorded or none: a fresh agent
	// on a claim that had one is the failure the same-agent refusal exists to catch. A session the
	// runtime looked for and did not find is ErrSessionFileMissing, and a session store that could
	// not be asked at all is ErrSessionStore; every runtime answers both the same way, having
	// started nothing, and the caller tells them apart by what it does next (supervise's start). A
	// Resume by the id alone that the runtime could not send, because the pod's launcher has not
	// said it can look a session up by its id, is ErrSessionLookupUnavailable, having started
	// nothing; only the sandbox runtime answers it, and the caller's next Resume has the agent's own
	// command resolve the id (ResumeByAgent). An Oh My Pi Resume into a kept pod that cannot show
	// its Oh My Pi takes --resume-in-cwd is ErrResumeDirectoryUnknown, having started nothing; only
	// the sandbox runtime answers it, and the caller starts a fresh agent instead. On an error the
	// caller owns stopping prev (Suspend), and Resume has stopped any process it started itself.
	Resume(ctx context.Context, prev *Locator, spec SpawnSpec) (Locator, error)
	// Suspend stops the process gracefully, within the runtime's stop grace, and keeps everything
	// a later Resume needs: the agent's session, and whatever the runtime holds for the claim. The
	// relaunches that replace a live process — prompt retirement, the registration deadline, and
	// the replacement of a process found on a stale plugin, at a stale address, at a reviewer's
	// moved head, stalled past its backstop or in a controller turn past its bound — retire it with
	// Suspend first; a relaunch after a death calls none, since the process is gone and Spawn and
	// Resume never start a second process on the claim.
	Suspend(ctx context.Context, loc Locator) error
	// Release ends the claim, whether or not a process runs for it. The process k.Locator records,
	// while it is still the claim's, is sent a shutdown frame over the claim's connection and given
	// the runtime's stop grace to end itself; then it is gone, and the runtime forgets the claim.
	// What the claim's process shared with its issue or tree stays for CleanupTree. k.Locator is
	// nil when no process runs.
	Release(ctx context.Context, k Known) error
	// Probe is one observation of one locator, now. `Uncertain` is a verdict, not a failure: a
	// returned error means the runtime itself could not be asked, and an error is never a
	// statement about the process.
	Probe(ctx context.Context, loc Locator) (Observation, error)
	// Observe is the periodic sweep of every locator the runtime knows about. The channel closes
	// when ctx ends.
	Observe(ctx context.Context) (<-chan Observation, error)
	// ReconcileOrphans ends what this runtime owns that belongs to no known claim — what a crash
	// between spawning a process and persisting its locator leaves behind. known is every claim the
	// daemon has not retired; the located ones also join the watch. The daemon reads known before
	// it calls this, while claims may launch, so what the runtime itself launched and has not
	// released is never an orphan, known or not. What an earlier sweep adopted protects nothing: a
	// process no sweep's known set names any more is the orphan sweep's. An entry that fails
	// Validate is an error, and nothing of its claim is ended: tmux, which knows a claim's
	// processes only by the locators it is given, then ends nothing at all. The sandbox deletes no
	// issue Sandbox of a tree whose lifecycle is open or releasing: those are CleanupTree's alone; and
	// no controller Sandbox whose claim the store holds unretired when the delete is decided.
	// Repository caches are maintained separately by RepositoryCacheSweeper.
	ReconcileOrphans(ctx context.Context, known []Known, grace time.Duration) error
	// ProvisionsWorkspaces is whether the runtime provisions each claim's workspace where its
	// process runs (a pod's init containers, on the issue's own volume). When it does, the daemon
	// provisions and removes none on its own host.
	ProvisionsWorkspaces() bool
	// ProvisionBound is how much longer a launch may run before its agent's own process has even
	// started: zero for a runtime whose process starts the agent at once (tmux), and the Sandbox
	// runtime's own init-container budget (its two clones' and the issue's checkout's bounds
	// together) for a launch whose pod runs provisioning first, which that runtime's wait for the
	// pod's launcher allows past its boot timeout. The supervisor also adds it to the registration
	// deadline's base Boot×RegistrationIntervals bound while a claim is still StateLaunching.
	ProvisionBound() time.Duration
	// LaunchBound is the bound of one launch try — one Spawn or Resume call — of a pod the runtime
	// builds from the configuration's roles alone, on the runtime's own account, before the runtime
	// ends it with an error; a runtime may bound a try of a pod with more slots longer, counting
	// each. A try that never answers ends at its bound, is charged
	// to the claim's launch budget, and the next try runs. It is no shorter than a provisioning
	// pod's rightful wait (BootTimeout, ProvisionBound and the Sandbox runtime's own calls), and
	// zero for a runtime that states no bound: a tmux pane start is a local command with no cluster
	// wait, as ProvisionBound zero means no init phase. A try the caller's own context ends is not
	// the bound's: the supervisor reads its
	// context's error to tell the daemon's stop from a refusal, and charges that try nothing.
	LaunchBound() time.Duration
	// PodDrift is why the place k's process runs in no longer matches the configuration the
	// runtime would build it from now, one reason per facet, each with its kind (DriftKind) and a
	// short phrase an operator reads, and nil when nothing differs. Only a runtime whose processes
	// share a place fixed at its creation has any — the Sandbox runtime's issue pod, whose image,
	// reservation, operator volumes and mounts, disk, leak check, account, role overlays, secrets
	// broker enrollment, session store and gh directories are all fixed for the pod's life, and
	// which records the contract of the daemon that made it — and only for a claim that runs in
	// one: it answers nothing for a claim with no process, which records no place at all, and
	// nothing for the project controller's own pod, which has no issue workspace and nothing to
	// push. The daemon opens an update round only where a reason is of a kind that breaks
	// (DriftReasons.Breaks), or of the kind a start waits on, a role the place was built without
	// whose start or claim needs it (DriftKind.StartWaits, DriftReasons.OpensRound): the round asks
	// each role of that place to do the steps of its update message (supervise.UpdateTask) and
	// answer (api's claims/ready-for-update), and replaces the
	// place (ReplacePod) once every asked role has answered, no turn runs and no claim's activity
	// report holds it (internal/daemon's roundEnd.holding), or at the round's bound
	// (pod_update_grace_minutes) whatever the roles answered and whatever runs, a holding
	// suspension excepted. A place whose drift is only of kinds that drain, and that no start waits
	// on, keeps working as it is, however long, until a release of it.
	//
	// ErrPodGone is the place the locator records not being there, or being ended for something
	// other than this round's own replacement, which is neither drift nor a failure to ask:
	// nothing can be read of a place that is going, so nothing says it has drifted from nothing,
	// and the round open over it ends. Any other error means the runtime itself could not be
	// asked, and is never a statement that something drifted either.
	PodDrift(ctx context.Context, k Known) (DriftReasons, error)
	// PodRepository is the repository the place k's process runs in was built from: the
	// repository that place's own workspace fetch names, fixed at the place's creation as
	// everything else about it is. Only a runtime whose processes share such a place has an
	// answer — the Sandbox runtime's issue pod, which clones one repository into the issue's
	// workspace — and a runtime whose processes share no such place answers "". So does a claim
	// with no process, which records no place at all, and a place whose fetch names no
	// repository.
	//
	// It states what the place holds and compares nothing: the record of the repository an issue
	// works is the daemon's, so the daemon is what reads this answer against that record and
	// decides that a pod built from the repository the issue has left must be replaced
	// (internal/daemon's groupDrift), and what records it as the repository a process launched
	// into the place works (supervise's Claim.WorkingRepository). An error means the runtime
	// itself could not be asked, and is never a statement that the place was built from another
	// repository.
	PodRepository(ctx context.Context, k Known) (string, error)
	// ReplacePod ends the place k's process runs in, once its update round is over, and returns
	// when the runtime no longer has it. It creates nothing in its stead: every process it ends is
	// reported ended by the daemon's own act (Observation.Displaced), and the supervisor's resume
	// of the first of them builds the place again from the current configuration. It is a no-op
	// returning nil for a claim with no process, for a place already gone or already stopped, and
	// for a runtime with no such place to replace.
	//
	// due is the caller's own last word on whether the replacement is still due, asked under
	// whatever the runtime holds the place with and immediately before it ends anything: a
	// runtime that waits for the place's launch turn waits first and asks after, because what the
	// caller decided before the wait is exactly what the wait can outlive — a worker of the round
	// starting a turn, or a claim of the issue the caller had never read. nil from due is a
	// replacement still due, and the runtime goes on; any error is a replacement no longer due,
	// which the runtime returns having changed nothing, so the caller tells its own refusal from
	// a failure by the error it handed over. due is required: a replacement is the one call that
	// deletes an issue's disk, so every caller states what makes it still due rather than
	// leaving the question to a nil.
	ReplacePod(ctx context.Context, k Known, due func(context.Context) error) error
	// CleanupTree deletes what the runtime holds for tree beyond its claims' processes, once every
	// claim of the tree has retired and the tree's cleanup is reserved (store.CleanupReservedTree);
	// nil once nothing of it remains. A runtime that holds nothing per tree returns nil at once.
	CleanupTree(ctx context.Context, tree string) error
}

// RepositoryCacheSweeper is implemented by runtimes that keep repository caches.
// The daemon runs a pass after boot reconciliation and after each periodic orphan
// reconciliation. A pass logs individual cache failures for retry at the next pass
// and returns the context's error if it is cut short. Each launch still ensures
// its own repository's cache.
type RepositoryCacheSweeper interface {
	SweepRepositoryCaches(ctx context.Context) error
}

// ErrSessionFileMissing is a Resume whose session, named by spec.ResumeSessionFile or by the id
// spec.ResumeSession, is held by no store the runtime can resume it from: no folder the tmux
// runtime searched holds that session, or the session table the Kubernetes launcher reads has no
// row for it. The session is gone, not unreachable, so the caller starts a fresh agent in its
// place, charged nothing and reported (supervise's start).
// Nothing was started. Both runtimes answer this for that one fact, whatever else is configured —
// the operator's takeover of another runtime's claims (`runtime.tmux.take_over`) changes which
// sessions are found, never what a session found nowhere means.
var ErrSessionFileMissing = errors.New("the recorded session file is missing")

// ErrSessionStore is a Resume whose session store could not be asked: the table does not exist, or
// the store did not answer. It says nothing about the claim's session, so it is neither a missing
// session nor the claim's own failure: the caller keeps the session, charges nothing, and starts
// again every minute until the store answers (supervise's startWaitsForStore). Nothing was
// started.
var ErrSessionStore = errors.New("the session store could not be asked")

// ErrProjectReleased is an act the runtime refused because the daemon's project release holds
// every pod of the project until the daemon's next boot: the Sandbox
// runtime creates no Sandbox, patches none to Running, makes no repository cache or image probe
// and replaces no pod while it holds. Nothing was started. It is no fault of the claim's: a launch
// that raced the release's mark past the launch check meets it here, and the caller charges
// nothing for it (supervise's start), as it charges nothing for ErrSessionStore.
var ErrProjectReleased = errors.New("the project release holds every pod of the project until the daemon's next boot")

// ErrPreviousTreeInUse means another role still runs in the issue's previous Sandbox.
// Only a launch for the issue's current home waits for those roles to stop.
var ErrPreviousTreeInUse = errors.New("the issue's previous tree still holds its Sandbox")

// ErrAwaitingPodRound is a launch refused because the live pod it would keep cannot run its role
// until the pod's update round replaces it, and a launch never replaces a pod a round covers (the
// sandbox runtime's relaunch). For example, the pod may lack the required exchange identity,
// a newly defined role (AwaitsPodUpdate), or the configured session store. The caller charges
// nothing and tries again every minute until the pod it finds can run the role
// (supervise's startWaitsForPodRound). Nothing of the pod was touched and nothing was
// started. The Sandbox runtime refuses with an AwaitingPodRound, which names the pod the launch
// waits on.
var ErrAwaitingPodRound = errors.New("the launch waits for its pod's update round")

// AwaitingPodRound is ErrAwaitingPodRound with the pod it is about: Pod is the live pod the
// refused launch would keep, as the locator of a process of the refused claim in that pod is made
// (its namespace, its Sandbox's name, the pod's uid, its container and the launch's generation),
// so PodDrift and ReplacePod take it as they take the locator of a process there; Reason is the
// refusal's own sentence, which names the pod.
//
// The claim records no process while it waits, so the pod is what the daemon's update round has
// of it: the claim's machine keeps Pod (supervise's Claim.AwaitsPod) until a later try is
// not refused for want of the round, or the claim's process is let go (supervise's letGo: a
// suspension, a retirement or a failure of the claim), and the round opens over that pod and
// replaces it through this locator where no claim records a process in it (internal/daemon's
// groupPod, podProcess). Without it, a pod whose only claim is the one refused would never have a
// round, and the claim would be refused at every try.
type AwaitingPodRound struct {
	Pod    Locator
	Reason string
}

// Error is ErrAwaitingPodRound's words followed by the refusal's own sentence.
func (e *AwaitingPodRound) Error() string { return ErrAwaitingPodRound.Error() + ": " + e.Reason }

// Is makes every AwaitingPodRound an ErrAwaitingPodRound: errors.Is(err, ErrAwaitingPodRound)
// holds for an err that is or wraps one.
func (e *AwaitingPodRound) Is(target error) bool { return target == ErrAwaitingPodRound }

// ErrSessionLookupUnavailable is a Resume by id (spec.ResumeSession, without spec.ResumeByAgent)
// that the runtime did not send, because the pod's launcher has not said that it can look a
// session up by its id (shimwire.LauncherHello.ResumesBySession). Nothing was started, and the
// caller may call Resume again with ResumeByAgent set, which has the agent's own command resolve
// the id instead (supervise's start). The sandbox runtime wraps it in an error that names the
// claim, the Sandbox and the pod uid.
var ErrSessionLookupUnavailable = errors.New("the pod's launcher cannot look a session up by its id")

// ErrResumeDirectoryUnknown is an Oh My Pi Resume the runtime refused because the place it would
// start the agent cannot show that its Oh My Pi takes --resume-in-cwd: the Sandbox runtime keeps a
// live issue pod on another image than the configured one whose record of its maker is below the
// task-branch adoption entry (sandbox.Contracts.BelowResumeInCWD). That entry's image already pins
// an Oh My Pi with the flag, and its probe requires the plugin to declare the maker's contract;
// later pins take it too, so pods alive at rollout at or above that entry resume with the flag.
// Every Oh My Pi resume carries it, since a resumed session otherwise runs in the directory it
// was saved in while that directory exists, and an Oh My Pi without it stops at the flag; a resume
// without the flag could run the agent in a stale directory. So the runtime sends neither, and nothing was
// started. The session is still in its store: the caller starts a fresh agent in the pod's launch
// directory in its place, charged nothing and reported in true words (supervise's start,
// SessionLossResumeDirectoryUnknown), and that Spawn carries SpawnSpec.InPlaceOfResume. The
// Sandbox runtime wraps it in an error that names the claim, the pod, its image and its record.
var ErrResumeDirectoryUnknown = errors.New("the pod cannot show that its Oh My Pi takes --resume-in-cwd")

// BreakingDrift is the mark a round's recorded reasons put at the start of each reason of a kind
// that breaks the pod (DriftKind.Drains false: no role can keep working in it), and nowhere else.
// The kind decides it, not the text: PodDrift gives
// each reason with its kind (DriftReasons), and DriftReasons.String writes the mark where the round
// records its reasons. A value a reason displays, an image name or an account among them, follows
// the reason's own first words, so it can hold the mark's words without making the drift one that
// breaks the pod. The kinds that break are declared once (DriftDeclarations): the Kubernetes
// service account the pod runs as (spec v23 of #5285: a role must not be able to keep a pod on an
// account the operator replaced by leaving its working copy dirty or its read failing), the
// exchange identity only where a launch into the pod is refused until its round replaces it (spec
// v26 of #5285, DriftExchangeIdentity; any other drift of it, DriftExchangeIdentityServed, drains),
// the enrollment, the session store, the two gh layouts from before contract 152, a recorded shape
// that cannot be read, a pod below the floor, a pod built from a repository the issue's record
// has left (DriftRepository, which the daemon decides itself: internal/daemon's repositoryDrift),
// and a pod whose shim and launcher ignore a workspace read's merged heads where the
// issue's record names one (DriftMergedHeads, which the daemon decides too: internal/daemon's
// mergedHeadsDrift). The daemon opens an update round over a pod at once for such a kind, and for the
// one kind a start waits on, a role the pod was built without whose start or claim waits for the
// pod (DriftRoles, DriftKind.StartWaits): that kind drains, so its reason carries no mark. A round
// records its reasons as one string at its open (DriftReasons.String, RoundReasons,
// supervise.Claim.UpdateReasons), with every marked reason
// first, so the string opens on the mark exactly where one of its reasons does (Breaks). A round
// whose reasons open on the mark replaces its pod whatever the read of its workspace finds, and
// tells the issue's architect what it took. Every other round — the project's controller's
// request, a round only a waiting start opened, or a round an older daemon opened that a sweep has
// not read yet — is one the pod's roles can keep working under, and a read that finds work, or that
// cannot be made, keeps that pod.
const BreakingDrift = "[breaks the pod] "

// CredentialRefreshCaller is the caller kind (githubrate.WithCaller) of the GitHub calls a
// runtime's refresh of its processes' credentials makes: each tick's mints of the roles' bundles,
// of the pods' provisioning tokens and of the repository caches' tokens. A read inside a mint that
// names a narrower kind keeps it (token mode's check of a released token, token_identity). The
// daemon's rate reading and its GitHub call series count those calls by it.
const CredentialRefreshCaller = "credential_refresh"

// OrphanSweepCaller distinguishes token mints from the repository cache pass, which runs after
// boot and on each orphan sweep tick, from the separate credential refresh pass.
const OrphanSweepCaller = "orphan_sweep"

// Breaks is whether reason is of a drift that breaks the pod: it opens on BreakingDrift. It reads
// a round's recorded reasons (RoundReasons): those open on the mark exactly where one of the
// round's reasons does, and the mark inside a displayed value further on says nothing.
func Breaks(reason string) bool { return strings.HasPrefix(reason, BreakingDrift) }

// RoundReasons is the one string an update round records of the reasons it is over
// (supervise.Claim.UpdateReasons), each one marked where its kind breaks (DriftReasons.Marked):
// each reason of a drift that breaks the pod (Breaks) first, then every other, each group in the
// order given, joined with ", ". The string opens on BreakingDrift exactly where a reason does
// (Breaks).
func RoundReasons(reasons []string) string {
	ordered := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		if Breaks(reason) {
			ordered = append(ordered, reason)
		}
	}
	for _, reason := range reasons {
		if !Breaks(reason) {
			ordered = append(ordered, reason)
		}
	}
	return strings.Join(ordered, ", ")
}

// TakenPod is what a launch's own replacement of an issue pod takes:
// the claim whose launch makes it, the issue, the pod ("" where the issue's Sandbox runs no pod of
// its own: a kept volume a launch deletes with its Sandbox), why the launch replaces the
// pod rather than keep it — the pod is not live, a facet of it fixed for its life moved, its
// Sandbox has another disk shape or a kept volume to reset, its launchers are not bound to it, or
// its stored template cannot be read — and what a read of the workspace through a launcher of the
// pod found before the replacement (Work), or why no read could be made (Err). The daemon records
// it before the replacement (LaunchTakes) and tells the issue's architect what such a replacement
// took once it is made (LaunchTook).
//
// Operation is the replacement's own identity, which the runtime makes for each replacement and
// hands in both calls: the daemon's record of it is keyed by it, never by the pod, so no later
// replacement of the same pod writes over it (GPT-6.1 Sol's point 3 on #5285 at fa9deb04). Act is
// what the act takes and the uid of its target (RecordedAct; GPT-6.1 Sol's point 4): the pod
// (PodAct), or the Sandbox and the kept volume it owns (VolumeAct).
//
// WithPod is an act that takes the volume (VolumeAct) of a Sandbox that runs PodUID, a live pod of
// its own, and so takes that pod with it: what the act took is the pod and the volume, and a
// record of the pod's own act (PodAct) is over with it (the Legion reviewer's Important 1 on #5285
// at acda4d1e).
type TakenPod struct {
	Operation string
	Claim     claim.Token
	Issue     string
	PodUID    string
	// Repository is the repository the pod cloned, or empty if it was not known.
	Repository string
	Why        string
	Act        RecordedAct
	WithPod    bool
	Work       WorkspaceWork
	Err        error
}

// Tells is whether the replacement may have taken work that origin does not hold: the read found
// such work, or no read could be made.
func (t TakenPod) Tells() bool { return t.Err != nil || t.Work.HoldsWork() }

// LaunchTakes is the daemon's record of a launch's own replacement of an issue pod, which the
// runtime hands it before the replacement takes anything (internal/daemon's recordLaunchTakes):
// the daemon keeps what the replacement is about to take, durably, so that the architect's notice
// of it goes out even where the launch or the daemon stops once the disk is taken (Sol's points 1
// and 2 on #5285). An error is the launch's, which then takes nothing. An error that is
// ErrPauseStopCovers is the record's refusal of the act: the launch keeps the pod and waits for
// its update round, charging nothing, as it does where its own reading of the stops finds one.
type LaunchTakes func(ctx context.Context, taken TakenPod) error

// ErrPauseStopCovers is the daemon's refusal of a replacement of an issue pod at the replacement's
// record (internal/store's RecordPodReplacement): an update round's replacement, or a launch's own
// (LaunchTakes). A stop of a project's pause whose record committed after the last reading of the
// stops before the act (for a launch's own, its PauseStopCovers) and before the record covers the
// pod the act takes, and the act was not decided over the clean read of every head of that pod's
// disk. The daemon wrote no record, and the act takes nothing.
var ErrPauseStopCovers = errors.New("a stop of a project's pause covers the pod the act would take, and the act was not decided over the clean read of every head of its disk")

// LaunchTook is the daemon's word of a launch's own replacement of an issue pod, which the runtime
// hands it once the act is made and confirmed (internal/daemon's tellLaunchTook): the pod gone,
// and, for an act that takes the volume (TakesVolume), the Sandbox of its target uid gone with the
// volume (GPT-6.1 Sol's point 4 on #5285 at fa9deb04). The daemon tells the issue's architect once
// what the replacement took, each commit and the working-copy change by name, or that no read could
// be made. It returns nothing: the replacement is made, and a notice the store does not take now
// stays on the daemon's record (LaunchTakes) until it does.
type LaunchTook func(ctx context.Context, taken TakenPod)

// Takes is what a destructive act on an issue's pod takes, which says what shows the act made
// (ActReader): the pod (TakesPod), or the kept volume the issue's Sandbox owns (TakesVolume).
type Takes string

const (
	// TakesPod is an act that takes the pod: the suspension of the issue's Sandbox over it, which
	// takes a disk that is the pod's own with it. Its target is the pod's uid.
	TakesPod Takes = "pod"
	// TakesVolume is an act that takes the kept volume the issue's Sandbox owns: the delete of that
	// Sandbox, which takes the volume with it. Its target is the Sandbox's uid.
	TakesVolume Takes = "volume"
)

// RecordedAct is a destructive act on an issue's pod that the daemon recorded before the runtime
// made it (internal/daemon's finishStanding): what it takes, and the uid of its target. A
// target is taken once, so every act recorded on one target is over once one of them is made
// (store.Store.FinishPodReplacement).
type RecordedAct struct {
	Takes  Takes
	Target string
}

// PodAct is the act that takes the pod of uid pod: the suspension of the issue's Sandbox over it.
func PodAct(pod string) RecordedAct { return RecordedAct{Takes: TakesPod, Target: pod} }

// VolumeAct is the act that takes the kept volume the issue's Sandbox of uid sandbox owns: the
// delete of that Sandbox.
func VolumeAct(sandbox string) RecordedAct { return RecordedAct{Takes: TakesVolume, Target: sandbox} }

// ActState is what the runtime reads of a recorded act (ActReader).
type ActState int

const (
	// ActUncertain is an act of which the runtime cannot say whether it was made: its record
	// stands for a later read.
	ActUncertain ActState = iota
	// ActNotMade is an act that was not made, and that nothing is making now.
	ActNotMade
	// ActMade is an act that was made.
	ActMade
)

// ActReader reads whether a recorded act on issue's pod was made (GPT-6.1 Sol's point 2 on #5285
// at fa9deb04, the Legion reviewer's point A). It takes the pod's launch turn without waiting for
// it, so no act on the pod runs while it reads, and answers ErrTurnBusy, calling nothing, where
// another holds the turn. Under the turn it reads the target from the cluster's API, never from a
// store that may be stale, and hands decide what that says (ActState); decide runs under the turn,
// and its error is the answer. A read that fails is the answer too, and decide is not called. The
// daemon asks it of a replacement it recorded before the runtime acted (internal/daemon's
// finishStanding): a replacement whose call failed, or whose daemon stopped, after its act
// landed is a replacement made, and one whose pod still runs is none. A runtime whose processes run
// in no pod implements nothing here.
type ActReader interface {
	ReadAct(ctx context.Context, issue string, act RecordedAct, decide func(context.Context, ActState) error) error
}

// ErrTurnBusy is ActReader asked while another holds the pod's launch turn: an act on the pod may
// be under way, so nothing is decided of it.
var ErrTurnBusy = errors.New("another holds the pod's launch turn")

// ActRead is what the cluster's API holds now of a recorded act on an issue's pod (ActState), read
// as ActReader reads it, under the pod's launch turn that the runtime already holds: the runtime
// hands it to a hook it runs under that turn (IssueSuspender's settle), where ActReader would
// answer ErrTurnBusy, since it takes the turn again. A read that fails is its error.
type ActRead func(ctx context.Context, act RecordedAct) (ActState, error)

// ErrPodGone is PodDrift asked about a place that is not there, or on its way out for an act
// that is not its round's: the Sandbox the locator records is gone, no pod of it is running, the
// pod running now is not the one the locator records, or the pod is being ended under it — the
// pod was replaced where it stood for a failure of its own, and its disk went with it.
//
// It is why PodDrift says that rather than answering no drift. The two readings are opposite
// where it matters: drift that cleared is a pod still running, which the round open over it
// replaces as it promised its workers it would, while a pod that is not there has taken whatever
// was unpushed on its disk with it, which the round's workers must be told of (internal/daemon's
// podWentWithoutItsRound). A caller that cannot tell them apart tells an issue nothing of the
// work it lost, and replaces a pod that is already gone.
//
// The round open over such a place ends at the sweep that reads this, and every sweep asks this
// before the round waits on a turn of its own, since each such wait is a wait on the pod.
// What was lost is read from the round's own record of the claims it asked and what each had
// done when it left, never from where a claim's process is now (internal/daemon's
// endRoundOverAGonePod, supervise's Claim.UpdateLeftRound), so the sweep that reads this need
// not come before the roles are relaunched into the pod that replaced this one.
var ErrPodGone = errors.New("the pod the locator records is not there")

// ErrReadPending answers a reading that waits on no read of the API server (WithStoredReads)
// where the runtime holds no answer yet: it has started that read off the caller's path, and a
// later reading takes its answer. It says nothing of the pod: no reason, no gone pod and no failed
// read.
var ErrReadPending = errors.New("the runtime holds no answer yet, and reads it off the caller's path")

// IssuePodReader reads which pod an issue's Sandbox holds now, asked by the issue alone: the uid
// of that pod, "" where the runtime holds no Sandbox of the issue or the Sandbox holds no pod, and
// read false where the runtime cannot say at all. It exists beside PodDrift because it needs no
// locator: an update round whose claims record no pod — every claim suspended, since a suspension
// lets the process go and its locator with it (supervise's letGo) — has no claim left to ask
// PodDrift through, and only the issue to ask by (internal/daemon's podlessRound). A pod other
// than the round's own, or none, is that round's pod gone, and the round ends. The round's own pod
// is replaced by the issue where nothing holds it (IssuePodReplacer), and otherwise, or with no
// answer, the round waits. A runtime whose processes run in no pod implements nothing here, and
// the daemon then reads no answer, which a round never needs from it, since such a runtime
// answers no drift and so opens no pod round.
type IssuePodReader interface {
	IssuePod(issue string) (pod string, read bool)
}

// MemoryKillReportWaiter joins a runtime's pending memory-kill report workers, including their loss
// warnings, after the runtime is cancelled. The daemon calls it during cleanup even if Observe
// never began. Runtimes without report workers need not implement it.
type MemoryKillReportWaiter interface {
	WaitMemoryKillReports()
}

// CallerPod is the pod of the project a request came from, as a runtime that runs pods reads it
// (the Sandbox runtime's PodAt): its uid, and whose claims can name it. An issue pod names its
// issue's exact key, read from the pod's own provisioning command, not from its issue label,
// which past 63 characters is shortened and hashed; the controller's pod is the controller's; a
// pod of neither kind, such as a repository cache, names no claim.
type CallerPod struct {
	UID        string
	Issue      string
	Controller bool
}

// ErrAwaitsPodUpdate is a launch of a claim into its issue's live pod that was built without the
// slot the claim runs in or the role of its step: the pod has no launcher, Secret or volume of
// that slot, or none of that role's own resources, and a launch that replaced it would end every
// role in it and delete the issue's disk with everything a role did not push. The launch writes
// nothing and answers this; the pod's update round, which asks each role in it to push first and
// replaces the pod only once its read of the workspace finds nothing that origin does not hold, or
// its release replaces it, and the claim starts in the new pod (IssuePodRoles). A runtime refuses
// such a launch with AwaitsPodUpdate, which is also an AwaitingPodRound naming the pod.
var ErrAwaitsPodUpdate = errors.New("the issue's pod was built without a slot or role this launch needs, and only its update round or its release replaces it")

// AwaitsPodUpdate is a runtime's refusal of a launch into the issue's live pod, which was built
// without lacks, what runtime.PodLacks found it was made without (the slot of the claim's agent,
// the role of its step, or both): an error that is ErrAwaitsPodUpdate, and also an AwaitingPodRound
// whose Pod is pod, the locator a process of the launch's claim in that pod would have had. The
// AwaitingPodRound's Reason names the pod, the issue and lacks, since ErrAwaitsPodUpdate's sentence
// before it says why the launch waits. A launch with no start row to wait on reaches the runtime
// this way — a resume, a retry, the boot's launch of an unfinished claim — and the supervisor then
// charges nothing, tries again every minute and keeps the pod on the claim (supervise's
// startWaitsForPodRound), so the daemon reads the pod's drift through that claim, a reason of
// DriftRoles, and opens the pod's update round as it does for a start that waits on its row.
// Charged as a launch failure, the claim would spend its launch budget on a pod a round can repair,
// record no pod, and open no round.
func AwaitsPodUpdate(pod Locator, issue, lacks string) error {
	uid := ""
	if pod.Sandbox != nil {
		uid = pod.Sandbox.PodUID
	}
	return fmt.Errorf("%w: %w", ErrAwaitsPodUpdate, &AwaitingPodRound{
		Pod:    pod,
		Reason: fmt.Sprintf("the pod %s of %s, built without %s", uid, issue, lacks),
	})
}

// PodLack is what an issue pod was built without of a launch whose claim runs in a slot on a step
// of a role (PodLacks): Slot is whether the pod lacks the slot of the claim's agent, a name no role
// need have (`implementer-2`), and Role whether it lacks the role of the step. For a claim named
// for its role, whose slot and role are one name, only Role is ever set.
type PodLack struct {
	Slot bool
	Role bool
}

// Any reports whether the pod lacks either name, so the launch waits for the pod's update round.
func (l PodLack) Any() bool { return l.Slot || l.Role }

// Names what the pod was built without, for a wait's text, given the slot and role it was asked of:
// the role's name alone where slot is that role; "<slot>, the slot of the claim's agent" and/or
// "<role>, the role of its step" where the two differ; and "" where it lacks neither.
func (l PodLack) Names(slot claim.Agent, role claim.Role) string {
	if claim.Role(slot) == role {
		if l.Role {
			return string(role)
		}
		return ""
	}
	switch {
	case l.Slot && l.Role:
		return string(slot) + ", the slot of the claim's agent, and " + string(role) + ", the role of its step"
	case l.Role:
		return string(role) + ", the role of its step"
	case l.Slot:
		return string(slot) + ", the slot of the claim's agent"
	}
	return ""
}

// PodLacks is PodLack for a pod whose lacks answers, for a name, whether it was built without it
// (the sandbox runtime's lackedRoles over builtRoles of the live pod's spec): the slot of the
// claim's agent (claim.Token.Slot) and the role of its step. An empty slot, a token that names no
// agent, asks the role alone. It is the one decision of what a pod lacks: the outbox's start waits
// on it before it creates a claim, and the Sandbox runtime refuses a launch into a kept pod on it,
// each naming what it answers. Each asks it of the role JudgedRole answers, so a role the issue's
// plan defines is judged by its slot.
func PodLacks(lacks func(name claim.Role) bool, slot claim.Agent, role claim.Role) PodLack {
	l := PodLack{Role: lacks(role)}
	if OtherSlot(slot, role) {
		l.Slot = lacks(claim.Role(slot))
	}
	return l
}

// IssuePodRoles answers what the issue's live pod lacks of a launch, from one observation of the
// pod: PodLacks is what the pod was built without of a launch whose claim runs in slot on a step
// of role (PodLacks, the package rule), and that pod's uid, so a replacement between two reads
// cannot pair an old pod's missing names with another pod's uid. A runtime with no pods (tmux)
// does not implement it.
type IssuePodRoles interface {
	PodLacks(issue string, slot claim.Agent, role claim.Role) (pod string, lack PodLack)
}

// PlanSlotsDrift answers the one reason an issue's pod drifts by that the issue's plan in force
// decides rather than the configuration: a plan that names an agent whose name no role has, such
// as `implementer-2`, whose slot the issue's live pod was built without (PodSlotsDrift), a reason
// of the kind DriftRoles, which drains and opens a round at once (DriftKind.StartWaits): the agent
// cannot start in that pod, and the round's read keeps a pod that holds work. It is asked by the
// issue and the uid of the pod the round reads (podUID), as IssuePodDrift is, and binds its answer
// to that pod: it answers nothing where the live pod's uid is not podUID, so a replacement between
// the round's read and this one does not carry a gone pod's slots onto the new one. It reads the
// plan from the store, so the daemon's sweep and its boot readings ask it once for each issue's
// pod; a read that fails is returned, and the caller reads the pod as unread, as it does any failed
// drift read. A runtime with no pods (tmux) does not implement it.
type PlanSlotsDrift interface {
	PodSlotsDrift(ctx context.Context, issue, podUID string) (DriftReasons, error)
}

// WorkerImageReader answers the image reference the role container of the issue's live pod runs,
// read from the informer's store, and false where the issue has no live pod. The worker lane's
// launch event names it (supervise's register). A runtime with no pods (tmux) does not implement
// it, and its launches name no image.
type WorkerImageReader interface {
	WorkerImageReference(issue string) (image string, found bool)
}

// IssuePodReviewCommits answers whether the issue's Sandbox holds a live pod in which role would
// wait for a role-init that prepares its recorded review commits, were role a review role on issue:
// that pod's uid, the one reason role waits by there (the Sandbox runtime's
// Contracts.ReviewRolesGap), and true. It reads no role's definition: whether role is a review role
// on issue (a role of type review the issue's plan defines) is the caller's to
// read, which internal/daemon's readPodPlanRoles reads only for a role this answers true for. The
// pod's record of its maker decides it, as that rule reads the record: a missing, an unreadable or
// a lower record; the image the pod runs decides nothing. A runtime with no pods (tmux) does not
// implement it.
type IssuePodReviewCommits interface {
	PodLacksReviewCommits(issue string, role claim.Role) (pod string, reason DriftReason, lacks bool)
}

// IssuePodMergedHeads answers whether the issue's Sandbox holds a live pod whose shim and launcher
// ignore merged heads of a workspace read, and that pod's uid.
// The daemon gives such a pod DriftMergedHeads when the issue's record names a merged head.
type IssuePodMergedHeads interface {
	PodLacksMergedHeads(issue string) (pod string, lacks bool)
}

// JudgedRole is the role a pod is judged by (PodLacks) for a launch in slot on a step of role.
// A plan role uses only its effective slot, including its own name or a numbered own-role name:
// it takes no deployment overlays keyed by the role. A legacy or injected alias also judges
// only the slot it actually names. Other roles additionally need their role's pod resources.
// The outbox, pod-update walk and Sandbox launch share this rule.
func JudgedRole(planned bool, slot claim.Agent, role claim.Role) claim.Role {
	if planned && OtherSlot(slot, role) {
		return claim.Role(slot)
	}
	return role
}

// JudgedLack names a plan role's missing numbered or alias slot as the slot, not as the step's role.
func JudgedLack(lack PodLack, judged, role claim.Role) PodLack {
	if judged != role {
		return PodLack{Slot: lack.Role}
	}
	return lack
}

// OtherSlot says whether a claim's slot has another name than its step's role, such as a
// numbered own-role agent (`implementer-2`) or a legacy/injected cross-role alias.
// New keyed steps on another role use that role's own claim (record.PlaceAgents).
// A role-named claim or an absent slot returns false.
func OtherSlot(slot claim.Agent, role claim.Role) bool {
	return slot != "" && claim.Role(slot) != role
}

// IssuePodDriftReader reads the drift of the pod issue's Sandbox holds, asked by the issue alone,
// as PodDrift reads it of a claim's pod: one reason per facet with its kind, nil when nothing
// differs, and ErrPodGone where the Sandbox holds no pod podUID or none at all. roles are the
// roles the pod is read for, and a role the pod was built without adds a reason of the kind
// DriftRoles. It exists beside PodDrift for an update round whose claims record no pod
// (internal/daemon's podlessRound): a round still open at a daemon's boot ends with no replacement
// where its pod's drift only drains, and such a round has no claim to ask PodDrift through. A
// runtime whose processes run in no pod implements nothing here.
type IssuePodDriftReader interface {
	IssuePodDrift(ctx context.Context, issue, podUID string, roles []claim.Role) (DriftReasons, error)
}

// IssuePodReplacer ends the pod of an update round that has no role process in it, asked by the
// issue alone, and returns when the runtime no longer has that pod. It is ReplacePod for a round
// with no claim left to name the pod through: every role of the pod is suspended or between
// launches, so no claim records a locator in it, and ReplacePod has no process to act through
// (internal/daemon's podlessRound and roundWithNoProcessInItsPod).
// Without it such a round holds the pod, and the issue's next launch goes into a pod that the
// round is about to replace.
//
// podUID is the round's own pod. The call is a no-op returning nil where the runtime holds no
// Sandbox of the issue, where the Sandbox is already suspended, and where the pod the Sandbox
// holds is not podUID: there is then no pod of that round to end. It creates nothing in its
// stead, as ReplacePod creates nothing: the issue's next launch builds a pod from the current
// configuration.
//
// due is the caller's last word, with ReplacePod's contract: it is asked under whatever the
// runtime holds the pod with and immediately before the runtime ends anything, nil goes on, and
// any error is returned having changed nothing. A runtime whose processes run in no pod
// implements nothing here.
type IssuePodReplacer interface {
	ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) error
}

// LaunchSessionNamer names the session a launch's agent starts or resumes under, where the
// runtime chose it before the agent started rather than leaving it to the agent to mint: a
// Claude Code role's, whose `--session-id` or `--resume <id>` the Sandbox runtime decides when it
// prepares the launch (claudeInputs), and an Oh My Pi role's whose pod trades an exchange
// identity, which it decides the same way (ompInputs): `--session-id <id>` for a launch that
// starts a session, `--resume <id>` for a resume by a recorded file, and the one word
// `--resume=<id>` for a resume of a session the claim records with no file. It answers for the
// incarnation loc records, and false for any other — an Oh My Pi launch that named no id (one
// into a kept pod that trades nothing, whose agent mints its id and reports it at its
// registration), a launch the runtime does not remember (a daemon restarted since), or an earlier
// incarnation. It is what lets the daemon register a role's chosen session for its pod at the
// shim's hello, before the agent registers (supervise's ensureRegistered). A runtime that names no
// session implements nothing here.
type LaunchSessionNamer interface {
	LaunchSession(loc Locator) (session string, named bool)
}

// PaneDataDirsNamer names the directories under which the claim token's own agent, running on
// backend, keeps the data of its harness, where the deployment runs its agents as a Unix user of
// their own: that user's HOME, the XDG_DATA_HOME its processes are given, and, for a Claude Code
// claim, that claim's own Claude Code directory and no other claim's (tmux.Runtime.PaneDataDirs).
// Each is an absolute path.
//
// It is what lets the supervisor refuse a registration whose session file stands under none of
// them, and one that names no file at all (supervise's checkSessionNames,
// claim.SessionFileOutsideThePanesData): the file a claim records is the path its own agent
// registered, and under such a user that agent is that user, so a file anywhere else is one the
// agent named and did not write. It answers nothing — no directory — for a deployment whose
// agents run as the daemon's own user, where a claim may record a file anywhere that user keeps
// its sessions and nothing is refused; a runtime that runs its agents as no user of their own
// (the Sandbox runtime, whose agents run in pods) implements nothing here.
type PaneDataDirsNamer interface {
	PaneDataDirs(token claim.Token, backend Backend) []string
}

// PaneUserHelloChecker is a runtime that runs its agents as a Unix user of their own and can
// hold a claim's shim out of the worker stream until it knows the claim's process runs as that
// user: the tmux runtime under runtime.tmux.pane_user (tmux.Runtime.CheckPaneUserHello), whose
// orphan reconciliation reads the user of each pane an earlier daemon left and replaces one that
// runs as another user. CheckPaneUserHello answers nil for a claim whose hello may be accepted, and
// otherwise why it waits; the daemon answers the hello with that error, which the worker stream
// answers by closing the connection unacked, so the shim redials (stream.HelloResolver). A runtime
// whose agents run as no user of their own implements nothing here.
type PaneUserHelloChecker interface {
	CheckPaneUserHello(token claim.Token) error
}

// LaunchConfirmer is a runtime that keeps, on a cluster object of its own, the record of what each
// generation of the project controller was started with, the role profile among it, and marks
// that record confirmed once the daemon has accepted the generation's ready (internal/daemon's
// controllerKeeper.ready). The Sandbox runtime implements it over the controller's address record
// (`legion.dev/addresses-controller`), which a deployment reads for the profile its running
// controller came up on (docs/site/src/content/docs/legion/running-legion.md). A runtime that
// keeps no such record (tmux) implements nothing here, and the daemon confirms the generation's
// claim_launches row instead (store.Store.ConfirmLaunch).
//
// ConfirmLaunch confirms the record of loc's generation while it still names that generation:
// a record a later generation wrote, or none, is left as it is and answered with
// ErrLaunchRecordMovedOn, so a ready of an earlier generation never confirms a newer record. A
// record already confirmed for loc's generation is confirmed, and nil.
type LaunchConfirmer interface {
	ConfirmLaunch(ctx context.Context, loc Locator) error
}

// ErrLaunchRecordMovedOn is a LaunchConfirmer's answer for a record that no longer names the
// generation asked about, or that is gone: nothing is written, and nothing is wrong with the
// daemon or the cluster.
var ErrLaunchRecordMovedOn = errors.New("the launch record names another generation, or none")

// IssueSuspender stops an issue's pod once authorize, called under the runtime's issue launch
// lock, says the issue's durable close and its complete stored role population allow it (false
// finishes the close without acting). Once the pod is stopped, the issue's Sandbox is deleted
// with everything it owns — the role Secrets holding each launcher's token and credentials, and a
// kept volume (IssueReleaser) — and the call returns once the cluster no longer has it; a Sandbox
// already gone is success, so a retried close finishes. A close keeps nothing: the issue has left
// the workflow, and its next launch, if a person sets it todo again, makes the Sandbox again.
// Process-only runtimes have no shared issue resources to suspend.
//
// settle is what the caller has run under the same lock once the runtime has found a Sandbox of
// the issue to stop, just before its first write to that Sandbox or what it owns: each in order,
// handed the read of a recorded act on the issue's pod (ActRead), and the first error ends the
// suspension before any write. The project release passes one, which settles the records of the
// replacements of the issue's pod before it deletes the pod (internal/daemon's
// settleReplacements); every other caller passes none.
type IssueSuspender interface {
	SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
		settle ...func(context.Context, ActRead) error) error
}

// IssueReleaser stops an issue's pod for a release, which leaves the issue in the workflow: the
// idle release, and the release of a pod no claim of the issue can use. It is named apart from
// Runtime.Release, which ends one claim's process. It stops the pod once authorize, called under
// the runtime's issue launch lock, says the release still stands (false finishes the release
// without acting). Then it keeps what the issue's next pod can use: a Sandbox that owns the
// issue's kept volume stays, Suspended, with that volume, and the Secrets that the next launch
// writes again are deleted. Every other Sandbox is deleted, as IssueSuspender deletes it. A Sandbox
// already gone is success, so a retried release finishes. Process-only runtimes have no pod to
// release.
//
// It answers whether it released a Sandbox: true once it has stopped the pod of the issue's
// Sandbox and deleted or kept that Sandbox, false where it acted on nothing — authorize's false, a
// Sandbox already gone (deleted by hand or by an earlier teardown), or a kept Sandbox an earlier
// release already released, which runs no pod and owns no Secret.
//
// writing, where it is not nil, is called under the same lock once the runtime has found a Sandbox
// to release, just before its first write to that Sandbox or what it owns, and at most once; an
// error from it ends the release before any write. A release that answers true has called it, and
// one that acted on nothing has not.
type IssueReleaser interface {
	ReleaseIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
		writing func(context.Context) error) (released bool, err error)
}

// IssueVolumeReader says whether the issue's Sandbox holds a kept volume that it held already at
// since and that the issue's next launch keeps: the runtime's stored Sandbox of the issue owns a
// kept volume, was made before since, carries no reset mark, and has the disk shape that the
// configuration now renders for the issue. A Sandbox made at or after since holds a new volume,
// which holds nothing of a pod before it. The next launch deletes a Sandbox that carries the reset
// mark or that has another disk shape, with its volume. The daemon asks it of an update round's
// pod, with the time the round opened, once the pod is replaced or went before its round was over,
// to tell the issue whether the work its roles did not push is still on the volume. It asks it
// with the present time of the release of a pod no claim owns, where the release's decision turns
// on it (workflow.IdleDecision.TurnsOnKeptVolume), since that release keeps such a volume, reads
// nothing and is held by no failed read; and in the rename pass's live-pod rules, at each boot
// and each pod end, to keep the issue on the name its workspace on the volume is under. Every
// runtime that runs a pod per issue implements it, since the daemon's test of such a runtime
// (issuePods) needs it; one whose pods keep no volume answers false.
type IssueVolumeReader interface {
	IssueKeepsVolume(issue string, since time.Time) bool
}

// GatewayClassWriter writes the gateway-class mark (the pod-template label
// `legion.dev/gateway-class: high` and its fencing counter annotation) on one Sandbox's pod
// template, and finds at a daemon's boot every Sandbox of the project whose mark differs from what
// its target wants. The daemon's run of a gateway_class outbox row calls WriteGatewayClass and acts
// on its answer in the transaction that finishes the row: a refused write queues a follow-up naming
// the uid the write read, and an unpinned one a row naming the uid it read, so every patch of a row
// is fenced to one Sandbox. The daemon's boot calls SetGatewayClassBoot before its listing, so its
// runner of the rows runs while the listing applies, and GatewayClassDifferences once its listing
// has applied, queuing one row per difference. The Sandbox runtime implements it; tmux, whose
// processes run in no pod, implements nothing here, and under it a row finishes with no act.
type GatewayClassWriter interface {
	// WriteGatewayClass makes one write of target's mark: it reads target's Sandbox from the API
	// server, then what target wants (the record of its issue, or the boot's id for the
	// controller), and writes the mark that rule asks for in one patch fenced to the uid and the
	// counter it read. It takes no pod turn. A target that names no uid makes no patch and
	// answers GatewayClassUnpinned with the uid it read. A read of the Sandbox that Kubernetes
	// refused or whose answer was lost answers GatewayClassRefused for the uid target names, and a
	// write whose own bound ends, in a patch's retry or in a read of the record or a raise of its
	// counter, answers GatewayClassRefused for the uid it read. The error is a read of the record
	// or a raise of its counter that failed otherwise, or a read of the Sandbox that ctx ended,
	// never Kubernetes' answer to the patch, which the answer carries.
	WriteGatewayClass(ctx context.Context, target GatewayClassTarget) (GatewayClassWrite, error)
	// SetGatewayClassBoot sets bootID as the running boot's id, the counter every write of the
	// controller's mark carries from then on. A bootID not above 0 is an error and sets nothing.
	SetGatewayClassBoot(bootID int64) error
	// GatewayClassDifferences lists the project's Sandboxes and pods through the API server: it
	// answers one target for each Sandbox whose template's mark differs from what its target wants
	// (for the controller, the boot's id SetGatewayClassBoot set, an error where none is set), each
	// naming the uid read, and logs each pod whose own label differs from its Sandbox template's.
	// It writes nothing and raises no record's counter.
	GatewayClassDifferences(ctx context.Context) ([]GatewayClassTarget, error)
}

// GatewayClassTarget is the Sandbox one write of the gateway-class mark is for: exactly one of an
// issue key (the Sandbox its claims share, of this project's issue or of another project's, an
// operator's spawn), the project controller's Sandbox, or a Sandbox named by its name (an issue
// Sandbox that maps to no key, or a repository cache's or the image probe's). SandboxUID, where
// set, is the uid of the Sandbox the target's writer read: a write finds a Sandbox of another uid
// under the name gone, so a write prepared from one Sandbox never lands on its replacement.
type GatewayClassTarget struct {
	Issue      string
	Controller bool
	Sandbox    string
	SandboxUID string
}

// Validate is an error unless t names exactly one target.
func (t GatewayClassTarget) Validate() error {
	named := 0
	for _, set := range []bool{t.Issue != "", t.Controller, t.Sandbox != ""} {
		if set {
			named++
		}
	}
	if named != 1 {
		return fmt.Errorf("a gateway-class target names %d of an issue (%q), the controller (%t) and a Sandbox (%q), want exactly one",
			named, t.Issue, t.Controller, t.Sandbox)
	}
	return nil
}

// GatewayClassOutcome is what one write of the gateway-class mark did (GatewayClassWrite), a closed
// set the daemon's run of a row switches on.
type GatewayClassOutcome int

const (
	// GatewayClassWritten is a write Kubernetes accepted: the template carries the mark its target
	// wants.
	GatewayClassWritten GatewayClassOutcome = iota + 1
	// GatewayClassNothingToWrite is a template that already carried the mark its target wants, or a
	// newer one: no patch was sent.
	GatewayClassNothingToWrite
	// GatewayClassGone is a target whose Sandbox is gone: none of its name, one being deleted, or
	// one of another uid than the target names. Nothing was written.
	GatewayClassGone
	// GatewayClassRefused is a patch Kubernetes refused, or whose answer was lost: the write is
	// still due, and the caller's follow-up, naming GatewayClassWrite.SandboxUID, is its fresh
	// write.
	GatewayClassRefused
	// GatewayClassUnpinned is a target that named no uid: no patch was made, and the caller queues
	// a write naming GatewayClassWrite.SandboxUID, the uid read.
	GatewayClassUnpinned
)

func (o GatewayClassOutcome) String() string {
	switch o {
	case GatewayClassWritten:
		return "written"
	case GatewayClassNothingToWrite:
		return "nothing to write"
	case GatewayClassGone:
		return "gone"
	case GatewayClassRefused:
		return "refused"
	case GatewayClassUnpinned:
		return "unpinned"
	}
	return fmt.Sprintf("GatewayClassOutcome(%d)", int(o))
}

// GatewayClassWrite is the answer of one write of the gateway-class mark: what it did, and the uid
// of the Sandbox it read, which a refused or unpinned write's next row names. A gone write names
// the uid the target named, the Sandbox it was for.
type GatewayClassWrite struct {
	Outcome    GatewayClassOutcome
	SandboxUID string
}

// ProjectPods is what a project release needs of a runtime that runs the project's pods: every
// Sandbox of the project as the runtime watches it and as the
// API server lists it now, a read of an issue workspace's unpushed work through one role's shim,
// the read through the pod's launcher (PodWorkspaceReader) of a pod in which no role process runs,
// or only the reviewer's, which an earlier own-clone deployment may have started in a private
// clone of the issue, and the deletes of the
// Sandboxes that are no issue's. The issue pods themselves go through IssueSuspender. A runtime
// that runs no pod implements none of it, so the daemon on it refuses a release, and the assertion
// is made where the release is built, as IssueSuspender's is.
//
// Both deletes here refuse a Sandbox written since the delete was decided, where the runtime's own
// deletes keep it for the next orphan sweep: the release holds that sweep, and the sweep takes no
// cache or probe, so a Sandbox kept so would stand while the release reported it deleted.
type ProjectPods interface {
	IssueSuspender
	PodWorkspaceReader
	// ProjectSandboxes is every Sandbox of the project the runtime's store holds, in name order,
	// not counting one already being deleted.
	ProjectSandboxes(ctx context.Context) ([]ProjectSandbox, error)
	// ProjectSandboxesFromAPI is ProjectSandboxes as the API server lists them now rather than
	// as the runtime's store holds them, so a Sandbox the store has not heard of yet is in it.
	ProjectSandboxesFromAPI(ctx context.Context) ([]ProjectSandbox, error)
	// ReadUnpushed has token's shim read the issue's unpushed work in the workspace of read.Issue
	// (Conn.ReadUnpushed), under UnpushedReadTimeout. A read through the reviewer is refused: a
	// reviewer an earlier own-clone deployment started may still work in its private clone of the
	// issue, not the issue workspace.
	ReadUnpushed(ctx context.Context, read UnpushedRead, token claim.Token) (UnpushedWork, error)
	// DeleteProjectSandbox deletes the repository cache's or the image probe's Sandbox name, as
	// the runtime's own deletes of those do: under the pod's launch turn, fenced to the Sandbox
	// as the API holds it when the delete reads it, behind the session-volume guard, whose refusal
	// is the error. A Sandbox already gone is deleted. A Sandbox of any other kind is refused, and
	// so is one written between the read and the delete.
	DeleteProjectSandbox(ctx context.Context, name string) error
	// ReleaseProjectController is Runtime.Release of the controller's claim token, which deletes
	// the controller's Sandbox behind that delete's own volume guard, except that it reads the
	// Sandbox from the API server under the pod's launch turn and fences the delete to that copy,
	// and a Sandbox written since the delete was decided is refused rather than kept.
	ReleaseProjectController(ctx context.Context, token claim.Token) error
}

// ProjectSandboxKind is what one Sandbox of a project is for (ProjectSandbox.Kind).
type ProjectSandboxKind string

const (
	// ProjectSandboxIssue is an issue's pod, which runs the roles of that issue.
	ProjectSandboxIssue ProjectSandboxKind = "issue"
	// ProjectSandboxController is the project's controller pod.
	ProjectSandboxController ProjectSandboxKind = "controller"
	// ProjectSandboxCache is a repository cache's pod.
	ProjectSandboxCache ProjectSandboxKind = "cache"
	// ProjectSandboxProbe is an image probe's pod.
	ProjectSandboxProbe ProjectSandboxKind = "probe"
	// ProjectSandboxUnknown is a Sandbox of the project whose labels name none of the four, which
	// no act of the daemon made and none of them deletes.
	ProjectSandboxUnknown ProjectSandboxKind = "unknown"
)

// ProjectSandbox is one Sandbox of a project as the runtime's store holds it: its name and kind,
// the issue and tree its labels name (an issue pod's alone), the uid of the pod it owns now (""
// when it owns none that runs), and whether that pod runs the image the daemon's configuration
// names, every container of it included (false for a Sandbox with no such pod).
type ProjectSandbox struct {
	Name            string
	Kind            ProjectSandboxKind
	Issue           string
	Tree            string
	PodUID          string
	ConfiguredImage bool
}

type workspaceReadBudgetKey struct{}

// WithWorkspaceReadBudget gives a workspace read its own minimum command budget.
func WithWorkspaceReadBudget(ctx context.Context, budget time.Duration) context.Context {
	return context.WithValue(ctx, workspaceReadBudgetKey{}, budget)
}

// WorkspaceReadBudget is the larger of the read's requested budget and the runtime's default.
func WorkspaceReadBudget(ctx context.Context, defaultBudget time.Duration) time.Duration {
	if budget, ok := ctx.Value(workspaceReadBudgetKey{}).(time.Duration); ok {
		return max(budget, defaultBudget)
	}
	return defaultBudget
}

type storedReadsKey struct{}

// WithStoredReads marks ctx as a reading that waits on no read of the cluster's API server: the
// pod-update walk's, which decides every issue after the one it reads. A runtime answers such a
// reading from what it holds, starts a read it lacks off the caller's path, and answers
// ErrReadPending until that read has landed. landed, where it is not nil, is called once such a
// read lands that answers what was pending, so the caller can read again then.
func WithStoredReads(ctx context.Context, landed func()) context.Context {
	if landed == nil {
		landed = func() {}
	}
	return context.WithValue(ctx, storedReadsKey{}, landed)
}

// StoredReads is whether ctx is a reading WithStoredReads marked, and the call it asks for once a
// pending read lands.
func StoredReads(ctx context.Context) (landed func(), stored bool) {
	landed, stored = ctx.Value(storedReadsKey{}).(func())
	return landed, stored
}

// WorkspaceWorkReader asks one live claim's process whether the issue workspace every claim of the
// issue shares holds work that no branch or tag on origin holds. A pod update round makes it before
// each replacement it makes through a claim, and replaces the pod only over a read that found
// nothing, unless the round is over a drift that breaks the pod (a kept volume is no exception).
// The idle release and
// the close of a left pod with a live claim make it before they take the pod, and take it only
// when the read finds no work. The caller names the live claim by its token, not its role:
// multiple claims of one role can run in the same issue pod.
// Its shim reads the workspace with the jj it already works with. This includes a current reviewer,
// whose local edits must be counted before the pod is taken; for a legacy or unrecorded-contract
// reviewer whose shim answers clean, the Sandbox runtime also reads the ordinary issue workspace
// through another reader of the pod its process runs in, so an earlier own-clone generation cannot
// hide issue-workspace work. The read keeps nothing of the work; the one thing it writes is jj's
// snapshot of the working copy
// (Conn.WorkspaceWork). mergedHeads are the final heads of the issue's merged pull requests that
// the issue's record names (internal/store's MergedHeads), which the read leaves out with their
// ancestors (shimwire.WorkspaceWork.MergedHeads): a squash merge leaves such a head on no branch of
// origin once GitHub deletes the branch, while the pod's clone keeps it visible, and a working copy
// left on it would otherwise read as work. More heads than shimwire.MaxWorkspaceWorkMergedHeads, or
// a head that is not a commit id, is the read's error, never an answer of no work. A runtime whose
// processes share no workspace implements nothing here.
//
// A role's shim that cannot read the workspace (ErrShimCannotReadWorkspace) does not end the read:
// the runtime reads through the pod's launcher where its hello said it reads a workspace, with the
// same mergedHeads. All roles of a pod run one image, so after that refusal no shim of another role
// is asked. A read after a legacy reviewer's clean answer also asks the shim of another role whose
// process runs in that pod, with the same mergedHeads. The answer names the pod
// it was read in (WorkspaceWork.PodUID). Where the runtime knows that no reader of the pod can read
// it, the error is a *NoWorkspaceReaderError. Every other error is a read that could not be made,
// and the caller asks again later.
type WorkspaceWorkReader interface {
	WorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (WorkspaceWork, error)
}

// PodWorkspaceReader asks the issue pod's launcher, which runs in the pod whether or not a role
// process does, to read the issue workspace. Normally it makes WorkspaceWorkReader's read;
// allHeads asks instead for the read of a disk a project's pause holds unused
// (workspace.ReadAllWork, which says what it counts), and a reply that does not affirm that read is
// an error. Either read leaves out mergedHeads and their ancestors, as WorkspaceWorkReader's does.
// The release of a pod no claim owns and the close of a left pod
// with no live claim make it before they delete a disk, and an update round before a replacement
// it makes by issue or at a launch, since no role's shim runs there to read
// through. The project release reads so, before it deletes the pod, a pod no read through a role's
// shim reached, where no role process runs or only the reviewer's does (internal/daemon's
// launcherRead, ProjectPods). A launch's own replacement reads through a launcher of the pod it
// names (internal/runtime/sandbox's launchTaken), with the heads its spec carries
// (SpawnSpec.MergedHeads). The pod read is the one the runtime holds for the issue now. A pod whose
// connected launchers all said nothing of reading a workspace has no reader: that is a
// *NoWorkspaceReaderError. A pod with no connected, ready launcher, a pod the runtime cannot name,
// and a launcher that refuses are each an ordinary error. None of them is an answer of no work.
// A runtime whose processes run in no pod implements nothing here.
type PodWorkspaceReader interface {
	PodWorkspaceWork(ctx context.Context, issue string, allHeads bool, mergedHeads []string) (WorkspaceWork, error)
}

// ErrShimCannotReadWorkspace is a role's shim that cannot read the issue workspace. The shim was
// built before the read, so it sent the `workspace-work` frame on to Oh My Pi, and Oh My Pi
// refused the frame in a `response` frame with `success: false`. The type of that frame is the
// answer, never the words in it (internal/stream's Conn.WorkspaceWork). The connection keeps that
// answer: each later read on the same connection fails at once with this error, and sends no
// frame. A new connection of the same claim is asked again once.
//
// A shim that knows the frame and refuses in a `workspace-work-result` frame (its jj read failed)
// is not this. Neither is a malformed answer, a timeout, a closed connection or a cancelled
// context. Each of those is a read that could not be made, and the caller asks again later.
var ErrShimCannotReadWorkspace = errors.New("the role's shim cannot read the workspace")

// ErrNoWorkspaceReader is a read of the issue workspace that no reader of the issue's pod can
// make: no launcher of the pod said in its hello that it reads a workspace, and no role's shim in
// the pod can read it. All roles of a pod run one image, so a shim of the pod that refused the
// read by its frame (ErrShimCannotReadWorkspace) speaks for every shim of the pod. Where none did
// (a read through the reviewer, whose shim reads its own clone), the pod has no shim that reads
// only when no other role's claim records a process in it. Each NoWorkspaceReaderError is this
// (errors.Is).
var ErrNoWorkspaceReader = errors.New("no reader in the issue's pod can read its workspace")

// NoWorkspaceReaderError is ErrNoWorkspaceReader for the pod it is about. Issue is the issue whose
// workspace was to be read, and PodUID the pod in which no reader can read it. Evidence has one
// sentence for each reader that the runtime could not use: each role's shim that refused the
// read by its frame (its claim and Oh My Pi's words), and each connected, ready launcher of the
// pod whose hello said nothing of reading a workspace (its token). A connected launcher of the
// pod is what tells the runtime that the pod has no reader: where none is connected and ready, the
// runtime cannot tell yet, and the read is an ordinary error. So is a read in which no shim
// refused by its frame while a role's process in the pod has a shim the runtime cannot ask, for
// example one with no connection yet.
//
// ShimRefused is whether a role's shim of the pod refused the read by its frame, so that Evidence
// holds that shim's refusal: the shims of the pod are older than the read. Where it is false, no
// shim was asked: no role process runs in the pod, or the read went through the reviewer and no
// other role's process runs in the pod. A start of a role of the issue in that pod then reads the
// workspace through that role's shim, where that shim knows the read.
type NoWorkspaceReaderError struct {
	Issue       string
	PodUID      string
	Evidence    []string
	ShimRefused bool
}

// Error names the issue, the pod and each sentence of the evidence.
func (e *NoWorkspaceReaderError) Error() string {
	return fmt.Sprintf("read %s's workspace: %v: pod %s: %s", e.Issue, ErrNoWorkspaceReader, e.PodUID, strings.Join(e.Evidence, "; "))
}

// Is makes every NoWorkspaceReaderError an ErrNoWorkspaceReader: errors.Is(err,
// ErrNoWorkspaceReader) holds for an err that is or wraps one.
func (e *NoWorkspaceReaderError) Is(target error) bool { return target == ErrNoWorkspaceReader }

// WorkspaceWork is what one read of an issue's workspace found (WorkspaceWorkReader,
// PodWorkspaceReader). Work is a commit under a workspace's working copy, a local bookmark, a
// local tag or a side head the clone made that no branch or tag on origin holds, and that is none
// of the merged heads the read was given nor an ancestor of one. A commit with no change and no
// description is no work. An otherwise-unreferenced side head origin held when it entered the clone
// is not counted either (workspace.ReadWork).
type WorkspaceWork struct {
	// Head is the commit id of the working copy the read was made in.
	Head string
	// Changed is that working-copy commit holding a change: it is not empty.
	Changed bool
	// Commits are the first work commit ids, newest first, at most
	// shimwire.MaxWorkspaceWorkCommits of them.
	Commits []string
	// Count is how many work commits there are in all, those Commits lists included.
	Count int
	// PodUID is the pod whose workspace the read was made in. A read through the pod's launcher
	// names it (PodWorkspaceReader), with its error too once it has chosen the pod, and so does a
	// read through a role (WorkspaceWorkReader), the role's recorded pod; "" where the runtime
	// cannot say. A read is evidence of that pod alone: a pod that took its place since holds
	// another disk.
	PodUID string
	// MergedHeads are the merged heads the read was sent (shimwire.WorkspaceWork.MergedHeads), nil
	// for a read sent none; a shim or launcher built before the field ignores them. The daemon sets
	// them on a read that succeeded, from the heads it sent (internal/daemon's readWithMergedHeads),
	// so a line that names what the read found names the heads it was weighed against too
	// (declineReason and workspaceRead.attrs); no reader sets them.
	MergedHeads []string
	// OriginHeld are the commits the read's first answer listed as work that a branch or a tag on
	// origin names as the runtime read origin after it, in the order it found them: the pod clone's
	// own view of origin is its last fetch, which misses a ref pushed since, so the runtime read the
	// workspace again leaving each of them out with its ancestors, beside MergedHeads (the Kubernetes
	// runtime's leaveOutOriginHeld). nil where it left nothing out.
	OriginHeld []string
}

// HoldsWork is whether the read found work: a change in the working copy, or a commit origin does
// not hold.
func (w WorkspaceWork) HoldsWork() bool { return w.Changed || w.Count > 0 }

// ReadAttrs is a read of an issue's workspace as the lines of an act after it name it: what it
// found (workspaceRead: "found work", "found no work" or "failed"), who made it (by: the role, or
// "launcher" for the pod's launcher), its scope (shimwire.ReadScope of allHeads) and the pod it
// read, then the working-copy commit, whether it held a change, the first work commits and how
// many there are in all, the merged heads the read was sent (WorkspaceWork.MergedHeads) and the
// commits the runtime left out because origin's branches or tags hold them
// (WorkspaceWork.OriginHeld), so a reader can tell which commits kept the pod and against which
// heads; or the error it failed with.
// The update round's lines and the release's (internal/daemon's workspaceRead.attrs) and a
// launch's own (internal/runtime/sandbox's launchRead.attrs) name a read by it, so each names a
// read in the same words.
func ReadAttrs(by string, allHeads bool, pod string, work WorkspaceWork, err error) []any {
	scope := shimwire.ReadScope(allHeads)
	if err != nil {
		return []any{"workspaceRead", "failed", "workspaceReadBy", by, "workspaceReadScope", scope, "workspaceReadPod", pod,
			"workspaceReadError", err.Error()}
	}
	found := "found no work"
	if work.HoldsWork() {
		found = "found work"
	}
	return []any{"workspaceRead", found, "workspaceReadBy", by, "workspaceReadScope", scope, "workspaceReadPod", pod,
		"workspaceHead", work.Head, "workspaceChanged", work.Changed, "workspaceCommits", work.Commits, "workspaceCommitCount", work.Count,
		"workspaceMergedHeads", work.MergedHeads, "workspaceOriginHeld", work.OriginHeld}
}

// ErrWorkspaceSideHeadsNotRead means an older reader answered clean without affirming that its read
// included side heads. Its answer cannot establish that the pod holds no work.
var ErrWorkspaceSideHeadsNotRead = errors.New("workspace reader did not affirm that its read counted side heads")

// WorkspaceWorkOf is the read that a reader's answer to a `workspace-work` request carries, for
// each caller that asks one: internal/stream's Conn.WorkspaceWork, through a role's shim, and
// internal/runtime/sandbox's read through a pod's launcher. An answer
// the wire refuses (shimwire.WorkspaceWorkResult.Validate) is err; a reader's refusal is refused,
// its reason, which the wire requires to be set. A clean ordinary answer from a reader that did not
// affirm side-head coverage is ErrWorkspaceSideHeadsNotRead, never an answer of no work. An older
// reader's work-bearing answer is still work. The caller names the pod where it knows it
// (WorkspaceWork.PodUID).
func WorkspaceWorkOf(answer shimwire.WorkspaceWorkResult) (work WorkspaceWork, refused string, err error) {
	if err := answer.Validate(); err != nil {
		return WorkspaceWork{}, "", err
	}
	if !answer.OK {
		return WorkspaceWork{}, answer.Error, nil
	}
	if !answer.SideHeads && !answer.AllHeads && !answer.Changed && answer.Count == 0 {
		return WorkspaceWork{}, "", ErrWorkspaceSideHeadsNotRead
	}
	return WorkspaceWork{Head: answer.Head, Changed: answer.Changed, Commits: answer.Commits, Count: answer.Count}, "", nil
}

// KeptPodStart is a role's start in the pod of podUID whose Sandbox owns the issue's kept volume
// and was created at keptSince, as the daemon's store makes it (store.Store.StartKeptPod, bound to
// the daemon's project where the daemon wires it). It records that pod with its volume for the
// issue's update round (store.Store.PodHoldsEarlierWork): a kept volume outlives its pod, so a
// later pod of the same volume holds on its disk what the roles of an earlier pod of it left
// unpushed. A call for an issue the daemon's project does not record records nothing.
//
// The runtime calls it at every role's start in a pod whose Sandbox owns a kept volume, and starts
// no role there while the call fails: it refuses that start with KeptPodUnrecorded before the
// start is sent.
type KeptPodStart func(ctx context.Context, issue, podUID string, keptSince time.Time) error

// KeptPodUnrecorded is a role's start refused because the daemon's store could not record the
// role's pod with the issue's kept volume (KeptPodStart). PodUID is the pod, KeptSince is when the
// API server created the pod's Sandbox, which names the volume, and Err is the store's error. An
// end of the issue's update round over a later pod of that volume reads the record for whom it
// names (store.Store.PodHoldsEarlierWork), so a role that ran in a pod the store does not record
// could leave work on the volume that no end names it for. The runtime refuses with it before it
// sends the start, so no process of the role was started, and the supervisor charges it as a launch
// failure: its text is the claim's last start failure, and where the launches run out, the sentence
// of the claim's failure and the held notice's start failure.
type KeptPodUnrecorded struct {
	PodUID    string
	KeptSince time.Time
	Err       error
}

func (e KeptPodUnrecorded) Error() string {
	return fmt.Sprintf("pod %s of the kept volume made %s could not be recorded for the issue's update round, so no role starts in it: %v",
		e.PodUID, e.KeptSince.UTC().Format(time.RFC3339), e.Err)
}

func (e KeptPodUnrecorded) Unwrap() error { return e.Err }

// MemoryGuardKilled is the daemon's reading of one process an issue pod's launcher ended with
// SIGKILL because the pod was near its memory limit, or, in a microVM pod, one that the pod's own
// kernel stopped because the pod ran out of memory (the report's Cause,
// shimwire.MemoryKillCauseKernel, or shimwire.MemoryKillCauseKernelProtected for a process that
// runs the role's session), which the launcher's guest watch names
// (shimwire.LauncherMemoryKill): the launcher sends the report on the connection of the role whose
// process it was, and the daemon tells that role why the process is gone. The session gives it the
// issue key, the claim token of the role the connection authenticated for, the uid of the pod the
// launcher runs in and the report; the three are the session's own and never the report's, so a
// launcher cannot name another role, issue or pod.
//
// It takes the wire's own frame rather than a shape of this package's: shimwire imports nothing
// of the daemon's own packages but internal/redact, which imports nothing of the daemon's, so the
// import is acyclic, and a second copy of the report would be one more shape to keep in step for
// no reader that needs it.
//
// The runtime queues valid reports in receipt order per launcher, independently of its connection.
// It logs each error and retries the same report with its authenticated identity, bounding every
// attempt, until success, daemon shutdown or 24 hours from arrival. Shutdown and expiry log each
// pending report as lost; nothing acknowledges the frame or persists the queue across a restart.
type MemoryGuardKilled func(ctx context.Context, issue string, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) error

// ControllerMemoryGuardKilled is the daemon's reading of one process the controller pod's launcher
// ended with SIGKILL because the pod was near its memory limit, which the memory guard of a gVisor
// controller pod does, or, in a microVM controller pod, one that the pod's own kernel stopped
// because the pod ran out of memory (the report's Cause, shimwire.MemoryKillCauseKernel, or
// shimwire.MemoryKillCauseKernelProtected for a process that runs the controller's session), which
// the launcher's guest watch names (shimwire.LauncherMemoryKill): the controller's own pod runs the
// guard or the guest watch as an issue pod in the same sandbox does, and the daemon tells the
// project's controller which of its programs ended and why. The session gives it the claim token
// its connection authenticated for, the uid of the pod the launcher runs in and the report, the
// first two the session's own and never the report's. The controller's pod is of no issue, so
// there is no issue to name, and MemoryGuardKilled, whose note is told to a role of an issue, has
// nothing to take it with.
//
// It takes the wire's own frame for the reason MemoryGuardKilled does, with the same ordered,
// connection-independent retries and identified losses at shutdown or 24 hours from arrival.
type ControllerMemoryGuardKilled func(ctx context.Context, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) error

// VolumeReported is the daemon's reading of one sweep of an issue pod's volume, as the cache
// trimmer in that pod's launcher process reported it: the launcher sends at most one such frame
// per sweep that ended with the volume still above its low mark, none for a sweep the settings
// stopped, and one when the trimmer has switched itself off after three faults
// (shimwire.LauncherVolumeReport). The session gives it the issue key, the uid of the pod the
// launcher runs in and the report; the trimmer's own identifier, which is what makes a restarted
// roles container a new counting line for the daemon's notice bounds, is inside the report.
//
// It takes the wire's own frame rather than a shape of this package's: shimwire imports nothing
// of the daemon's own packages but internal/redact, which imports nothing of the daemon's, so
// this import is acyclic, and a third near-copy of the report — the wire's, the runtime's and the
// record's — would be three shapes to keep in step where two are already the price of a durable
// notice.
//
// A store that does not answer is logged and the report is dropped there. The launcher cannot
// hold it again once the daemon has read it, and it is not asked to: the trimmer sweeps on, and
// the next sweep that ends above the low mark reports the volume again, under the same trimmer
// and the episode it is then in, so the state a dropped report would have told reaches the
// architect from a later one, as far as the notice bounds let that one through (workflow's
// volumeNoticeHeldBy; internal/runtime/sandbox's volumeReported). The report that the trimmer
// switched itself off is its last, and one dropped here is not sent again.
type VolumeReported func(ctx context.Context, issue, podUID string, report shimwire.LauncherVolumeReport) error

// RoundPodEnds is the daemon's reading of the pod update round over a live issue pod a launch
// would keep: whether the round open over podUID, the live pod of token's issue, has ended by the
// daemon's rule for a round with no role process in its pod (internal/daemon's
// roundPodEndsAtLaunch). The runtime asks it under the pod's launch turn.
// A yes has the launch replace the pod as the round's own replacement and start its role in a new
// pod, so the role is launched once rather than into a pod the round is about to replace. An error
// fails the launch as any of its steps does.
type RoundPodEnds func(ctx context.Context, token claim.Token, podUID string) (bool, error)

// PauseStopCovers is the daemon's reading of the stops of a project's pauses that stopped a role of
// issue (internal/daemon's pauseStopCovers) for podUID, a pod of issue's Sandbox that the launch of
// token's claim would end for a reason of its own (a live pod, or one that is not live and not
// already being deleted). A stop covers the pod where it names that pod, or names no pod yet. The
// stops are the store's stopped rows, of any pause, ended or open, and the stops the machines of
// the issue's claims owe the store, from the moment a machine makes one. The runtime asks it under
// the pod's launch turn, and the answer is one of three (PauseStopAnswer): no stop covers the pod;
// a stop covers it, so a launcher of the pod reads every head of its disk first and the launch keeps
// the pod where that read finds work or cannot be made, as it cannot for a pod that is not live,
// which runs no launcher; or the launch keeps the pod now, with no read, for the reason the answer
// gives. A launch that makes a read of its own before its act (a replacement's ordinary read of a
// live pod) asks again after that read where its first answer was that no stop covers the pod, and
// a stop that covers it then keeps the pod, since the stop came during a read that was not of every
// head. An error fails the launch as any of its steps does.
type PauseStopCovers func(ctx context.Context, token claim.Token, issue, podUID string) (PauseStopAnswer, error)

// PauseStopAnswer is the daemon's answer to a launch's question of PauseStopCovers: its outcome,
// and for PauseStopKeepNow why the launch keeps the pod. The zero answer is PauseStopNone.
type PauseStopAnswer struct {
	Outcome PauseStopOutcome
	// Why is why the launch keeps the pod with no read, in words that follow "the daemon keeps the
	// pod: " (PauseStopKeepNow), and "" for the other outcomes.
	Why string
}

// PauseStopOutcome is which of three things the daemon's answer to PauseStopCovers says of a pod.
type PauseStopOutcome int

const (
	// PauseStopNone is a pod no stop of a project's pause covers: the launch's act goes on as it
	// would with no stop.
	PauseStopNone PauseStopOutcome = iota
	// PauseStopReadEveryHead is a pod a stop covers whose disk a launcher of the pod reads every
	// head of before the act, which goes on only where that read finds nothing that origin lacks.
	PauseStopReadEveryHead
	// PauseStopKeepNow is a pod the launch keeps now, with no read, for PauseStopAnswer.Why: a
	// stop covers it and the issue's decline of the pod stands, after a read that found work that
	// origin lacks or could not be made, so a read now would find the same; or a pause of the
	// project is in force and a sibling claim's machine is in a decision, which can be the
	// pause's stop of that claim, not yet published as owed or recorded.
	PauseStopKeepNow
)

// PauseStopKept is the daemon's record of a launch's keep of a pod a stop of a project's pause
// covers, over the launcher's read of every head of its disk that found work that origin lacks or
// could not be made (internal/daemon's recordPauseStopKept): the issue's decline of the pod, which
// tells nobody, as an update round's keep over that read records it. While that decline stands, the
// daemon answers the next launch that asks of the pod PauseStopKeepNow, so a launch that waits for
// the pod's update round, and is tried again every minute, reads the disk again only once something
// that can change what the read finds has happened: a live claim of the issue starts a turn, a
// claim's process is started again, the issue has another pod, or, for a read that could not be
// made, the retry time passes. The runtime calls it under the pod's launch turn, once for each such
// read. It returns nothing: the launch keeps the pod whatever becomes of the record, and the daemon
// logs a record the store does not take.
type PauseStopKept func(ctx context.Context, kept KeptPod)

// KeptPod is a launch's keep of a pod a stop of a project's pause covers (PauseStopKept): the claim
// whose launch kept it, its issue, the pod's uid, the moment the launcher's read of every head of
// the pod's disk began, and what that read found (Work) or the error it failed with (Err), a pod
// that is not live among them.
type KeptPod struct {
	Claim  claim.Token
	Issue  string
	PodUID string
	At     time.Time
	Work   WorkspaceWork
	Err    error
}

// RegistrationDeadline is the registration deadline's base Boot×RegistrationIntervals bound plus
// grace: the supervisor's armRegistration calls it with ProvisionBound before a claim's hello and
// with zero after, so the one computation is the deadline's.
func RegistrationDeadline(boot time.Duration, intervals int, grace time.Duration) time.Duration {
	return boot*time.Duration(intervals) + grace
}

// Known is one claim as a runtime is told of it — each entry of the orphan sweep's known set, and
// the claim Release ends: the claim, and its process when one runs.
type Known struct {
	Claim claim.Token
	// Locator is the claim's process; nil when none runs — suspended, failed, or never launched.
	Locator *Locator
}

// Validate is the agreement every runtime checks before it acts on a Known: a claim, and, when
// there is a locator, a valid one of that same claim. A pair that disagreed would have a runtime
// end one claim's objects while it stopped another claim's process.
func (k Known) Validate() error {
	if k.Claim == "" {
		return errors.New("known claim: no claim token")
	}
	if k.Locator == nil {
		return nil
	}
	if err := k.Locator.Validate(); err != nil {
		return fmt.Errorf("known claim %s: %w", k.Claim, err)
	}
	if k.Locator.Claim != k.Claim {
		return fmt.Errorf("known claim %s: its locator is claim %s's process", k.Claim, k.Locator.Claim)
	}
	return nil
}

// SpawnSpec is everything a runtime needs to start one agent: which claim it is, what it is
// working on, and the environment, secrets, and prompt it starts with. The claim token travels
// with the process because the runtime addresses the agent's connection by it — `Suspend` and
// `Release` send a shutdown frame over `Conns.Conn(loc.Claim)` — and because a locator without it
// could not be matched to the claim it belongs to.
//
// Nothing in it is a place on one runtime's disk. Repository is the issue's repository, the zero
// Repository for a configuration with none, and each runtime locates the issue's
// workspace under its own root. DefaultBranch is that repository's default branch as GitHub names
// it, a branch name used verbatim (release/v7.1): the base each runtime provisions an issue with no
// branch at; "" exactly when Repository is zero. Env is the agent's plain variables; Secrets never travel as
// values — each is written to a 0600 file and reaches the process as a `<NAME>_FILE` pointer — and
// carries only what is the claim's to carry: a credential every agent of the deployment shares,
// like the Dispatch bearer, is a runtime option. ResumeSessionFile is set only by `Resume`, and it
// names the transcript the same agent continues from. ResumeSessionID is set with it, to the
// session id the claim recorded beside that file ("" for a claim that recorded none): the id the
// Sandbox runtime resumes an Oh My Pi role by (`--resume <id>`) where its pod trades an exchange
// identity (its launch's ompInputs). A Sandbox launch whose pod trades nothing resumes by the
// file and reads no id; the tmux runtime resumes by the file and reads the id to hold a carry
// under a pane user to the session the claim recorded (tmux's theDaemonsOwnPaneSession).
// ResumeSession is the session id a `Resume` continues when the claim records no file of it: it
// is set only by supervise's Machine.start, in its branch that resumes a session by its id, and
// only when ResumeSessionFile (and so
// ResumeSessionID) is empty; a Sandbox launch that trades resumes under that id too. ResumeByAgent
// is read only with ResumeSession: the agent's own command resolves the id
// (`--resume=<ResumeSession>`), and the runtime names no session and no file to the pod's
// launcher. Machine.start sets it only on the second `Resume` of a try whose first `Resume`
// answered ErrSessionLookupUnavailable.
// Plugins, set only under Kubernetes (specs.SpawnSpec, LEGION-164), carries the plugin pair a
// stale-plugin relaunch installs into the kept pod before Oh My Pi starts, in place of the
// image's own copies; nil for every launch that installs nothing — every tmux launch, and every
// Kubernetes launch that is not replacing a process on another plugin contract. The tmux runtime
// ignores it: a pane always resumes on the plugin installed on the daemon's host, which the boot
// gate already holds to the daemon's contract. A Spawn installs no pair, so a fresh agent loads
// the image's copies, save one that carries InPlaceOfResume: supervise's Machine sets it on the
// Spawn of a fresh agent in place of a Resume the runtime refused with ErrResumeDirectoryUnknown,
// and on that agent's later launches until it is ready, and the spec builder then sets Plugins to
// the current pair. Such a Spawn installs the pair into the kept pod as a stale-plugin Resume
// does, so the fresh agent registers on the daemon's contract and no stale-plugin relaunch, which
// would be another Resume the runtime refuses, follows it. A launch that replaces the pod installs
// nothing either way, and a Resume reads no InPlaceOfResume. Variants are the arms of the
// project's declared experiments this launch's unit was drawn into, in the order the project's
// file declares the experiments (internal/daemon's specs reads them): such a launch names each
// variant's overlays last in PI_CONFIG_FILES, in that order, and ends its system prompt with each
// variant's instructions in that same order; empty for a launch in no experiment and for the
// controller, which runs in no tree. IssueTrailer is the issue key this pane stamps into its
// commits, as the `Dispatch: <KEY>` trailer the agent's jj overlay writes (LEGION_ISSUE_TRAILER,
// which each runtime sets itself): the claim's own issue when the project names its repository in
// `commit_issue_trailer_repos` (which internal/daemon's specs reads); "" for a repository the
// project does not name, for a launch with no repository, and for the controller, which works
// neither. Backend is the harness the process runs (`worker_backends`, or Oh My Pi for a role
// the plan of Issue defines; Backends); "" is Oh My Pi (Of). ReviewHead and ReviewBase are the
// commits a review role's launch is given, the reviewer's or that of a role of type review the
// plan of Issue defines (plan.RoleCommits): the recorded head of the pull request internal/daemon's
// recordedReviewPR selects (the task pull request of the step the claim's agent runs as its role,
// or the issue's pull request
// where its agent runs no step) and that pull request's base tip read from the forge
// (internal/daemon's specs reads them, reviewCommits); "" for every other role, for a review claim
// whose agent runs a step of another role, and for a launch with no repository. The Sandbox
// runtime tells a pod's review role them as workspace.ReviewHeadEnv and workspace.ReviewBaseEnv,
// and its role-init fills any of them the shared object store lacks before its shim starts
// (internal/launcher's prepareReviewObjects). The tmux runtime ignores them: the daemon fills them
// itself and puts the variables in Env before the launch (internal/daemon's reviewerEnvironment).
// Neither moves the issue workspace's checkout. They are the commits of this launch alone: a
// review role whose recorded head has moved since is started again, on its session, at the new
// head (supervise's ReviewHeadMoved). Model is the model the harness runs, the `model` a role of
// the plan of Issue names; "" is the profile's own: Oh My Pi's `@default` role (OhMyPiModel), and
// no model named to Claude Code. PlanRole is whether Role is a role the plan in force of Issue
// defines: such a launch takes none of the settings the deployment keys by a role's name, so a
// runtime names none of the overlays `role_config_files` names.
// MergedHeads are the final heads of the issue's merged pull requests at launch.
// A runtime.PodWorkspaceReader receives them before replacing the issue pod, so its
// workspace-taken notice does not count merged heads as work taken by the replacement.
// Other runtimes carry none. PhaseCommits is the launch's one answer to whether Role commits in
// its phase on Issue, which also says whether Role is a review role given ReviewHead and
// ReviewBase (plan.ReviewWorker). internal/daemon's specs sets it for each worker's launch.
// supervise's Machine.spawnSpec keeps the answer the builder gave, reads it itself where the
// builder gave none (the controller's launch, or a test builder's), and so writes one into every
// spec it hands a runtime. The Sandbox runtime takes it from the spec and reads it nowhere else: it
// refuses a spec that carries none. Other runtimes do not read it.
type SpawnSpec struct {
	Claim             claim.Token
	Project           string
	Tree              string
	Issue             string
	Role              claim.Role
	Generation        uint64
	BootToken         string
	Env               map[string]string
	Secrets           map[string]string
	Prompt            PromptParts
	Repository        ghrepo.Repository
	DefaultBranch     string
	ResumeSessionFile string
	ResumeSessionID   string
	ResumeSession     string
	ResumeByAgent     bool
	Plugins           *PluginInstall
	InPlaceOfResume   bool
	Variants          []Variant
	IssueTrailer      string
	Backend           Backend
	ReviewHead        string
	ReviewBase        string
	Model             string
	MergedHeads       []string
	PlanRole          bool
	PhaseCommits      PhaseCommits
}

// PhaseCommits is a launch's answer to whether its role commits to its issue's shared working copy
// in its phase (plan.RoleCommits): Commits, where Known. The zero value is no answer.
type PhaseCommits struct {
	Known   bool
	Commits bool
}

// OhMyPiDefaultModel is `@default`, Oh My Pi's own name for its `default` model role: the model an
// Oh My Pi launch names where its spec names none (SpawnSpec.OhMyPiModel).
const OhMyPiDefaultModel = "@default"

// OhMyPiModel is the model an Oh My Pi launch of s names with `--model`: Model where the spec names
// one, else OhMyPiDefaultModel, the `default` model role, which the settings the launch runs under
// set (a pane's profile, which the launch prefix picks: `omp_launch_prefix`,
// `env OMP_PROFILE=… --`; a pod's operator overlay). Both runtimes name it on every launch, not the
// resuming one alone: the operator's current role is resolved per launch, and a resumed session
// without the flag runs the session file's recorded model. From Oh My Pi 18.18.6 of the fork
// (upstream oh-my-pi #18534), a resumed launch under this role alias appends a replacement
// `model_change` for its resolved model, which later launches without the flag read; that
// replacement is the role as it stood at the launch that wrote it, so it stands in for no later
// launch's flag. A settings set with no `default` role is not refused here: Oh My Pi launches
// silently on a built-in model instead, which is the deployment's to notice
// (deploy/kubernetes/operator-route/README.md, "Changing a role's model"). Every other place that
// names the model refers here for why.
func (s SpawnSpec) OhMyPiModel() string {
	if s.Model != "" {
		return s.Model
	}
	return OhMyPiDefaultModel
}

// OwnConfigFiles is the overlays `role_config_files` names for the launch's role (byRole, a
// runtime's copy of that setting): none for a role the plan in force of Issue defines (PlanRole),
// which takes none of the settings the deployment keys by its name. Each runtime takes a launch's
// own entries of PI_CONFIG_FILES from it.
func (s SpawnSpec) OwnConfigFiles(byRole map[claim.Role][]string) []string {
	if s.PlanRole {
		return nil
	}
	return byRole[s.Role]
}

// RoleProfileVariable records the catalog a launch runs. The daemon always supplies rebuilt.
// Older launch specifications and stored rows can still name legacy.
const RoleProfileVariable = "LEGION_ROLE_PROFILE"

// LegacyRoleProfile is the profile of a launch told none: every launch of a release before
// `role_profile` ran today's roles, so a record of such a launch that names no profile reads as
// this one (the controller's address record, a claim_launches row), and a launch whose spec
// carries none runs it (RoleProfile).
const LegacyRoleProfile = "legacy"

// RebuiltRoleProfile is the role catalog every new daemon launch runs.
const RebuiltRoleProfile = "rebuilt"

// RoleProfile is the catalog this launch records. The omitted value describes an old launch,
// which ran legacy; the daemon's current spec builder explicitly records rebuilt.
func (s SpawnSpec) RoleProfile() string {
	if profile := s.Env[RoleProfileVariable]; profile != "" {
		return profile
	}
	return LegacyRoleProfile
}

// Variant is one arm of one declared experiment a launch runs in (SpawnSpec.Variants): the
// experiment's name and the arm's, as the draw recorded them (config.Experiment.Name,
// config.Variant.Name), the Oh My Pi settings overlays the arm names (config.Variant.ConfigFiles)
// and the key the operator wrote those overlays under (config.Variant.ConfigFilesField). An arm
// that names no overlay adds nothing to PI_CONFIG_FILES, so a launch carrying only such arms names
// the overlays a unit in no experiment gets; its prompt still ends with the copy of any
// instructions those arms name (PromptParts.VariantInstructions). Only an arm that names
// neither file is the control the others are measured against, and a launch carrying such arms
// alone is the launch a unit in no experiment gets.
//
// A launch's prompt names the daemon's own copy of each instructions file separately
// (PromptParts.VariantInstructions), including when a kept pod lacks an arm's overlays.
//
// ConfigFilesField is what a refusal and a pod's drift name the arm's overlays by, so both name
// the key an operator can find in the file rather than a path each reader works out for itself:
// `projects.<KEY>.memory.config_files` for the arm the `memory` block declares, which a drift
// names `memory.config_files` instead (MemoryBlock). The
// declared list sets it on every arm that may carry overlays (config.Project.ExperimentsDeclared):
// each arm of an `experiments` key, and the `memory` block's own arm whether or not the block
// names `config_files`. It is read only where the arm names overlays, so the block's control arm,
// which names none and stands under no key of its own, leaves it empty.
//
// MemoryBlock is whether the arm is one the project's `memory` block declares
// (config.Variant.MemoryBlock), which config.Project.ExperimentsDeclared decides and this carries.
// It is for a pod's drift report (internal/runtime/sandbox's movedRoleOverlays), which names a
// moved overlay of the block's own arm `memory.config_files <file>`, the spelling it had before
// any experiment was declared, and every other arm's by ConfigFilesField.
//
// Roles is the issue roles the arm's experiment reaches (config.Experiment.Roles), nil for every
// issue role: a role it leaves out never starts on the arm's overlays, so the readers of every
// tail a role may start on pass the arm over for that role (Reaches, RoleOverlayValues).
type Variant struct {
	Experiment       string
	Name             string
	ConfigFiles      []string
	ConfigFilesField string
	MemoryBlock      bool
	Roles            []claim.Role
}

// Reaches is whether a launch of role may start on this arm's overlays: every issue role where
// the arm's experiment names no roles, and only the roles it names where it names some.
func (variant Variant) Reaches(role claim.Role) bool {
	return variant.Roles == nil || slices.Contains(variant.Roles, role)
}

// VariantOverlays are the Oh My Pi settings overlays of variants as one PI_CONFIG_FILES tail:
// each variant's own files in its own order, the variants in theirs, which for a launch's
// variants is the order the project's file declares the experiments. Both runtimes name it after
// the operator's overlays and the role's own, so a variant's file outranks both; a list of
// variants that names no file at all answers none, so a launch under a project whose declared
// variants name no overlay is told the value it was told before any experiment was declared.
func VariantOverlays(variants []Variant) []string {
	var files []string
	for _, variant := range variants {
		files = append(files, variant.ConfigFiles...)
	}
	return files
}

// RoleOverlayValue is one whole PI_CONFIG_FILES tail a role may start on, after the operator's
// own overlays: Files is the role's own overlays and then the overlays of one arm it may be
// drawn into, and Variant is that arm, nil where the value is the role's own files alone.
type RoleOverlayValue struct {
	Variant *Variant
	Files   []string
}

// RoleOverlayValues are every distinct PI_CONFIG_FILES tail a role starts on, in declared order:
// own, the role's own overlays (`role_config_files`), followed by the overlays of each of
// variants, the arms of every experiment the project declares, that names any — one value per
// arm, never one value holding two arms' files, since the union of two arms is a configuration
// no launch produces. An arm that names no overlay adds no value of its own, because its roles
// start on the role's own files, which the role's own value already is, and neither does an arm
// whose experiment leaves the role out of its `roles` (Variant.Reaches). A role no arm reaches
// answers that one value, which is the value every role was told before any experiment existed.
//
// The controller runs in no tree, so it is in no arm and answers its own files alone whatever
// the project declares. A value two arms produce alike is answered once, and a value holding no
// file at all is answered not at all: there is nothing for a reader of it to read.
//
// Both readers of a whole value ask this: the boot gate, which starts the image's Oh My Pi on
// each (internal/daemon's checkPaneRoleOverlays), and the image probe's manifest, which passes
// each to the probe pod (runtime/sandbox's probeManifest). What a launch is told is another
// question — it names the arms its own unit was drawn into, not every declared one — and
// VariantOverlays answers that one.
func RoleOverlayValues(role claim.Role, own []string, variants []Variant) []RoleOverlayValue {
	var values []RoleOverlayValue
	if role != claim.RoleController {
		for i, variant := range variants {
			if len(variant.ConfigFiles) > 0 && variant.Reaches(role) {
				values = append(values, RoleOverlayValue{Variant: &variants[i], Files: slices.Concat(own, variant.ConfigFiles)})
			}
		}
	}
	if len(values) == 0 {
		values = []RoleOverlayValue{{Files: own}}
	}
	read := make(map[string]struct{}, len(values))
	distinct := values[:0]
	for _, value := range values {
		joined := strings.Join(value.Files, ":")
		if _, done := read[joined]; done || len(value.Files) == 0 {
			continue
		}
		read[joined] = struct{}{}
		distinct = append(distinct, value)
	}
	return distinct
}

// PluginInstall is the plugin pair a Kubernetes launch installs before Oh My Pi starts, and the
// contract the installed pi-legion must declare. Each of PiLegion and PiEnvoy is the daemon's own
// resolution of `runtime.kubernetes.plugins` (an exact version, an absolute tarball path, or an
// http(s) URL the pod can read) or, when the file names none, the binary's linked pair — never an
// npm dist-tag or a range. Contract is this daemon's api.DaemonAPIVersion: the install's own check
// refuses to start the agent when the installed pi-legion declares another number.
type PluginInstall struct {
	PiLegion, PiEnvoy string
	Contract          int
}

// PluginScope is the npm scope of the two plugins a launch installs, PiLegionPackage and
// PiEnvoyPackage (runtime/sandbox's installBlock). A registry tarball URL of one holds it as a
// path segment of its own, and it is the one segment holding an "@" a plugin source's URL may
// carry (config's readPluginSource): any other is where a credential pasted as the URL's user
// lands.
const PluginScope = "@sjawhar"

// PiLegionPackage and PiEnvoyPackage are the npm names of the plugins PluginInstall pins.
const (
	PiLegionPackage = PluginScope + "/pi-legion"
	PiEnvoyPackage  = PluginScope + "/pi-envoy"
)

// PromptParts are the pieces of the agent's system prompt, in the one order the runtime
// concatenates them into exactly one text (ComposePrompt), which the agent reads from the one
// file its one `--append-system-prompt` names — one, because a second occurrence of the flag
// replaces the first rather than adding to it: the role prompt files, the repository's role
// file, the sentence that tells the agent which claim it is, an owner's plan guidance, the
// operator's deployment instructions, and the instructions of each variant the launch runs in.
// RepositoryRole is the text of the repository's `.legion/roles/<role>.md` as the daemon read it
// for the launch, "" for a launch that reads none or whose repository holds none (internal/daemon's
// specs.repositoryRole). PlanGuidancePath is the daemon's own copy of the deployment's plan
// guidance (config.WritePlanGuidance) for an owner's launch, and "" for every other launch and for
// every launch of a deployment that sets none. VariantInstructions names the daemon's copies of
// the arms' instructions files in experiment declaration order.
type PromptParts struct {
	RolePromptPaths            []string
	RepositoryRole             string
	Addressing                 string
	PlanGuidancePath           string
	DeploymentInstructionsPath string
	VariantInstructions        []VariantInstruction
}

type VariantInstruction struct {
	Experiment string
	Arm        string
	Path       string
	LiveTrial  bool
}

// ObservationKind is what a runtime can say about a process.
type ObservationKind string

const (
	// Alive: the process the locator recorded is running — its identity re-checked, not merely
	// its slot occupied.
	Alive ObservationKind = "alive"
	// Gone: the process the locator recorded is not running. Nothing is there.
	Gone ObservationKind = "gone"
	// NotRecordedProcess: something is there, and it is not the process the locator recorded —
	// a reissued pane id, a reissued pid, a locator that outlived its tmux server.
	NotRecordedProcess ObservationKind = "not_recorded_process"
	// Uncertain: the runtime could not learn anything that proves the process alive or gone. It
	// is a fourth verdict precisely so that it is never read as either: the supervisor re-arms
	// the probe and counts the streak, and changes no state on it.
	Uncertain ObservationKind = "uncertain"
	// StaleAddress: the process the locator recorded is running, but holds an address a process
	// launched now is not handed — one of the addresses a runtime hands every new process from the
	// daemon's configuration (the worker stream it dials, the daemon's API, NATS, Envoy, Dispatch,
	// the secrets broker) moved since this one was launched, as each does when the daemon restarts
	// with its key changed (the worker stream's: `advertise_host`, `bind` when no `advertise_host` is
	// set, `worker_stream_port`). The Sandbox runtime reports it, since a pod's argv and environment
	// are fixed at its launch; for the project controller it also reports the role profile it was
	// launched on (RoleProfileVariable), which its address record names, and under tmux, which keeps
	// no address record, the daemon's controller keeper reports that one from the controller's
	// claim_launches row (internal/daemon's controllerKeeper). The detail names each address that
	// moved. The supervisor's response is its own (supervise's repoint, and AfterTurn). Distinct from
	// a "stale" event (Handle's own fence vocabulary, an observation of an incarnation the claim no
	// longer holds): this one names the claim's current, live incarnation.
	StaleAddress ObservationKind = "stale_address"
)

// PodEndReading is what a runtime read about the cause of the end of the pod a process ran in:
// that something outside the pod ended it, or that an act of the daemon's own did. A runtime that
// read neither carries the empty value, and an end of neither reading is charged exactly as it
// was before this reading existed.
//
// It is one value with three states rather than a pair of bools because an end is read in one
// place, and each consumer of the reading chooses by this one value. Its members are named for
// the reading itself and never for what the daemon does about it — a name like "uncharged" or
// "waived" would have to be renamed the first time such an end is charged differently.
type PodEndReading string

const (
	// PodEndNotOurs: something outside the pod ended it. The cluster evicted, preempted or shut
	// down the pod (its DisruptionTarget condition, or one of the reasons the cluster gives such
	// an end; the kubelet's `Evicted` counts only with the condition, and not when its message
	// names a container of the pod over its request, the pod's own use: sandbox's
	// evictedOverRequest, DeathMemoryRequest, DeathDiskRequest), or the pod, not yet terminal, was
	// deleted under a deletion timestamp that no intent of the daemon's accounts for; a pod
	// already terminal is read from its status alone. The process did nothing the daemon can see
	// wrong, so the supervisor continues each role of that pod in its own session, charging
	// neither a death nor a launch failure however often such ends come, and sends each the task it
	// owed again (supervise's judge, endedFromOutside, displaced). It covers every claim the
	// runtime observes, the project controller's included: the reading is of the cause of the end,
	// not of the kind of pod.
	PodEndNotOurs PodEndReading = "pod_end_not_ours"
	// PodEndOurs: an act of the daemon's own ended the pod — an issue's close or an idle release's
	// teardown, a tree's cleanup or the orphan sweep, an update round's replacement or a
	// relaunch's. Such an end is charged exactly as it is without the reading: the daemon's own
	// replacements already answer for themselves (Displaced), and a close or a cleanup has
	// suspended or released the claim before its pod goes.
	PodEndOurs PodEndReading = "pod_end_ours"
)

// DeathCauseKind is which of the causes the daemon tells a role in plain words a runtime read of
// the end of a process (DeathCause). Each is a death the role's own work can cause and can stop
// causing, so the supervisor charges it and says what it was, with its numbers, in the role's next
// task and in the notices of a claim it fails (supervise's deathCause).
type DeathCauseKind string

const (
	// DeathMemoryLimit: the issue pod's one container, `roles`, ended OOMKilled, so it used more
	// than its memory limit. DeathCause.Limit is that limit, as the pod's spec holds it.
	DeathMemoryLimit DeathCauseKind = "memory_limit"
	// DeathMemoryRequest: the kubelet evicted the pod for node memory pressure, and its message
	// named a container of the pod using more memory than the container requested: the pod's own
	// memory use, though the pod was under its limit (sandbox's evictedOverRequest).
	// DeathCause.Container, Use and Request are the container, its use and its request as that
	// message gave them.
	DeathMemoryRequest DeathCauseKind = "memory_request"
	// DeathDiskLimit: the kubelet evicted the pod, with no DisruptionTarget condition, for passing
	// a disk limit of its own: the pod's ephemeral-storage limit, a container's or an emptyDir's
	// sizeLimit. DeathCause.Limit is that limit, from the kubelet's message or, where the message
	// holds one of the kubelet's limit sentences and its limit does not parse, from the pod's spec.
	// DeathCause.TestDatabaseCounted says whether the limit counted the pod's test database.
	DeathDiskLimit DeathCauseKind = "disk_limit"
	// DeathDiskRequest: the kubelet evicted the pod for node disk pressure, and its message named
	// a container of the pod using more ephemeral storage than the container requested. What the
	// kubelet counts as a container's use there is its own disk, its writable layer and its logs,
	// which holds nothing of $TMPDIR, on the issue's volume, and nothing of an emptyDir volume,
	// whose use its message names no container for. That is the pod's own disk use, though the pod
	// was under its limit (sandbox's evictedOverRequest). DeathCause.Container, Use and Request are
	// the container, its use and its request as that message gave them.
	DeathDiskRequest DeathCauseKind = "disk_request"
)

// DeathCause is what a runtime read of the cause of a process's end where it is one of the
// DeathCauseKind causes, with the quantities that kind names, in bytes, and for a disk limit
// whether it counted the pod's test database; the zero value, Kind "", is every other end. The
// quantities are the runtime's parse of what the cluster wrote, never its text, so the words the
// daemon builds from them are the daemon's own.
type DeathCause struct {
	Kind DeathCauseKind
	// Limit is the memory limit of DeathMemoryLimit and the disk limit of DeathDiskLimit.
	Limit int64
	// Container, Use and Request are DeathMemoryRequest's and DeathDiskRequest's: the container
	// the kubelet's message named, which is a container of the pod's spec, and what the message
	// gave as its use and its request of the resource the node was short of.
	Container    string
	Use, Request int64
	// TestDatabaseCounted is DeathDiskLimit's: the pod kept its own test database on a volume the
	// kubelet's ephemeral-storage limit counts, an emptyDir. It is false for a pod whose test
	// database is on a disk of its own (runtime.kubernetes.test_postgres_disk), which the limit
	// does not count, and for a pod that runs none. Where it is true, the role's next task names
	// the test database among what the limit counts (supervise's endDied). It is read from the
	// ended pod's own spec and not from the deployment's setting, since a pod made before the
	// setting changed keeps the volume it was made with.
	TestDatabaseCounted bool
}

// Observation is one runtime fact about one process, with the moment it was observed and, for a
// verdict that needs one, the detail an operator reads.
type Observation struct {
	Locator Locator
	Kind    ObservationKind
	At      time.Time
	Detail  string
	// Displaced is a Gone or NotRecordedProcess of a process that ended through no fault of its
	// own. The Sandbox runtime reports it when the daemon itself replaced the process's pod while
	// the process ran, to launch another role there — a replacement of a live issue or controller
	// pod on another image or running as another ServiceAccount, one holding a worker stream,
	// secrets broker enrollment or session database URL key a pod created now is not handed, or one
	// whose role launcher Secret no longer binds it. The tmux runtime reports it, under
	// `runtime.tmux.take_over`, for a process another runtime recorded, which this daemon takes over
	// and cannot see. The process did nothing wrong, so the supervisor resumes its session at once,
	// charging nothing, rather than count a death. It is a field rather than a shape of Detail,
	// which is prose for an operator and nothing else.
	Displaced bool
	// AfterTurn is a StaleAddress whose every moved address leaves the process working: the role
	// profile it was launched on alone (RoleProfileVariable), which changes the prompt, the start
	// message and the inbound filter of the controller's next launch and reaches nothing the
	// process calls. The supervisor relaunches such a process once no turn of it runs, where it
	// relaunches one at any other stale address at once, mid-turn (supervise's judge, repoint): an
	// address the process can no longer reach would only fail the turn it is in. It is false on
	// every other observation.
	AfterTurn bool
	// OutOfMemory is a Gone whose pod's one container — the container every role of the issue runs
	// in — the kubelet ended for running out of memory. The end was the pod's, not the role's work:
	// the turn it cut off was stopped by the pod running out of memory, whatever that turn was
	// doing, and the work that filled the pod may have been another role's. The supervisor sends
	// the role's task again behind a note saying so. Only the Sandbox runtime reports it, since a
	// pod is the only thing the kubelet ends this way. It is a field rather than a shape of Detail
	// for the reason Displaced is: Detail is prose for an operator and nothing else.
	OutOfMemory bool
	// EndReading is what the runtime read about the cause of the end of the pod this process ran
	// in, on a Gone or a NotRecordedProcess of a process that ran in one; "" on every other
	// observation, and on an end the runtime read neither way. Only the Sandbox runtime reports
	// it, since a pod is the only thing either reading is of. The words the reading was made from
	// and the reason the cluster gave for it, where it gave one, are in Detail and in the one line
	// the runtime logs for the pod's end; this field is what the supervisor decides on, a field
	// rather than a shape of Detail for the reason Displaced is.
	EndReading PodEndReading
	// Cause is what the runtime read of the cause of the end, on a Gone or a NotRecordedProcess,
	// where that end is one the daemon tells a role in plain words (DeathCause), and the zero
	// value on every other observation. Only the Sandbox runtime reports it. It is read where the
	// end is (the container's terminated state, and the pod's end as the informer delivered it),
	// so it is carried when the pod has left the store before the claim is checked, and it is a
	// field rather than a shape of Detail for the reason Displaced is.
	Cause DeathCause
	// PodEnd is the pod's own reason for the end and the kubelet's message with it, as
	// `<reason>: <message>`, the reason alone where there is no message, and empty where the pod
	// carries no reason: `Evicted: The node was low on resource: ephemeral-storage. ...` is the
	// one that costs an issue its work. It is a field rather than a shape of Detail for the
	// reason Displaced is: Detail is prose for an operator and nothing else. The Detail the
	// Sandbox runtime writes beside a pod end holds this same reason and message, and after them
	// a tail of the role's log and the container's, over many lines and the role's own in words
	// a role chose: it reads a container's own log to its logTailBytes and the issue pod's one
	// container's, which every role writes to, to its sharedLogBytes, and quotes at most
	// logTailLines of the role's lines and as many of the container's own from what it read.
	//
	// An eviction ends every role of the pod, and a sibling's launch can replace the ended pod
	// before a role's next check reads it. Where that launch finds the Sandbox not yet
	// suspended, the Sandbox runtime records the ended pod's end on its Sandbox, keyed by the
	// pod's uid, in the write that suspends it, so a role recorded in that pod reads the same
	// PodEnd once the pod is gone or another has taken its name, a restarted daemon included
	// (sandbox's endedPodAnnotation), until the end of a later pod is recorded in its place: the
	// Sandbox holds one. A launch that finds the Sandbox already suspended records nothing, and a
	// Sandbox a migrating launch deletes and creates again does not carry the record over.
	//
	// Detail is kept whole on the claim, behind its verdict (supervise.Claim.LastDeathCause), and
	// reaches a notice two ways: whole, as the `death` of the failure record a claim that failed
	// with a cause carries (workflow's noticeFailure), and as its first line alone, quoted, cut
	// at PodEndRunes and without the header of the log tail, in the tree architect's worker-died
	// reason, which carries no failure record, for a claim that failed because its process died
	// and holds no pod end (workflow's deathReason). Where there is one, that reason names this
	// field in Detail's place: the pod's cause once, on one line, and nothing of the log.
	//
	// It is bounded at PodEndRunes, which is a kubelet message with room to spare: the eviction
	// message above is 120 runes, and the longest the kubelet writes names each resource it
	// reclaimed. A longer one is cut at that bound with an ellipsis, once the URL rule has read it
	// whole (PodEnd).
	PodEnd string
}

// PodEndRunes bounds Observation.PodEnd: a few hundred runes, which is a kubelet's reason and
// message whole and nothing of a log. The bound exists because the field is what a worker-died's
// reason names whole, on the one line the architect reads (workflow's deathReason), beside the
// supervisor's sentence and, where it names one, the first line of the runtime's account of the
// death, each cut to this same bound before it is quoted (workflow's quoteBounded), so what the
// reason carries of each is bounded by this number rather than by the size a node's message or a
// provider's happened to have. The claim keeps the runtime's whole account beside it
// (supervise.Claim.LastDeathCause); this field is the part of it a reason carries.
const PodEndRunes = 400

// PodEnd is reason and message as Observation.PodEnd holds them, bounded at PodEndRunes: the
// reason alone when there is no message, "" when there is no reason, and a value cut at the
// bound with an ellipsis when the two together pass it. The joined text is cut by redact.Runes,
// which gives it whole through the URL rule (redact.URLCredentials) before the cut, so a URL the
// cut falls inside has lost its userinfo and its query already: a cut made first could end inside
// a URL's userinfo, before its "@", and leave the start of a user name or a password where the
// rule the claim keeps the value under (storetext.FarSideText) reads it as the URL's host. Both
// the runtime that observes a pod and any test that asserts on the field build the value here, so
// one rule decides what a claim and a notice carry.
func PodEnd(reason, message string) string {
	if reason == "" {
		return ""
	}
	end := reason
	if message != "" {
		end += ": " + message
	}
	return redact.Runes(end, PodEndRunes)
}

// GitIdentity is the author a worker's commits carry.
type GitIdentity struct {
	Name  string
	Email string
}

// Env is the six variables that make a process commit as id: JJ_USER/JJ_EMAIL, which jj reads
// over every config scope, and the Git author and committer pairs for plain git.
func (id GitIdentity) Env() map[string]string {
	return map[string]string{
		"JJ_USER": id.Name, "JJ_EMAIL": id.Email,
		"GIT_AUTHOR_NAME": id.Name, "GIT_AUTHOR_EMAIL": id.Email,
		"GIT_COMMITTER_NAME": id.Name, "GIT_COMMITTER_EMAIL": id.Email,
	}
}

// RoleIdentitiesVariable is the table of every role's git identity that the daemon writes into
// each workflow role's process environment (spec.Env, which a tmux pane and a pod's role carry):
// the value RoleIdentities spells, which the author step of `legion jj` reads
// (ReadRoleIdentities) before a push, to set the author of a commit a push sends from the role
// its first Legion-Role trailer names, where the step's rules let it. A controller's process has
// none. An operator may not set it (PaneVariableRefusal, the pod's own list), and it is no
// runtime-owned name, since ValidateSpawnSpec refuses a spec.Env name a runtime owns.
const RoleIdentitiesVariable = "LEGION_ROLE_IDENTITIES"

// roleIdentity is one role's identity in the table, as the JSON spells it.
type roleIdentity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// RoleIdentities is the value of RoleIdentitiesVariable for identities: one JSON object from each
// role to {"name": …, "email": …}, the identity that sets that role's JJ_USER and JJ_EMAIL, keys
// sorted. A table may hold a subset of the roles.
func RoleIdentities(identities map[claim.Role]GitIdentity) string {
	table := make(map[claim.Role]roleIdentity, len(identities))
	for role, id := range identities {
		table[role] = roleIdentity(id)
	}
	// A map of string keys to two strings always encodes, its keys in sorted order.
	encoded, _ := json.Marshal(table)
	return string(encoded)
}

// ReadRoleIdentities reads the table, value, as RoleIdentities writes it. It answers the table and
// "", or why value cannot be used: empty, not one JSON object of identities (trailing data after
// the object included), a key that is no role (claim.IsRole), or a name or an email that is empty
// or holds a line break. A key of the role grammar outside Legion's six is a key the reader takes,
// and an identity may hold fields it does not know, which it passes over: a role's image may run a
// `legion` of another release than the daemon's, and a key or a field another daemon writes must
// not turn its step off. The reason names no value, so the line it goes into stays one line.
func ReadRoleIdentities(value string) (map[claim.Role]GitIdentity, string) {
	if value == "" {
		return nil, "empty"
	}
	var read map[string]*roleIdentity
	if err := json.Unmarshal([]byte(value), &read); err != nil || read == nil {
		return nil, "not a JSON object of each role's name and email"
	}
	table := map[claim.Role]GitIdentity{}
	for _, name := range slices.Sorted(maps.Keys(read)) {
		role, identity := claim.Role(name), read[name]
		switch {
		case !claim.IsRole(role):
			return nil, fmt.Sprintf("a table with %q, which is no role", name)
		case identity == nil || identity.Name == "":
			return nil, "a table with an empty name for " + name
		case identity.Email == "":
			return nil, "a table with an empty email for " + name
		case strings.ContainsAny(identity.Name, "\r\n"):
			return nil, "a table with a line break in the name of " + name
		case strings.ContainsAny(identity.Email, "\r\n"):
			return nil, "a table with a line break in the email of " + name
		}
		table[role] = GitIdentity(*identity)
	}
	return table, ""
}
