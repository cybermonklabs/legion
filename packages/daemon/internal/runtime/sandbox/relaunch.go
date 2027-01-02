package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/commitid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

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
	if spec.AgentProgram != "" && prev != nil && prev.Sandbox != nil {
		state, connected := r.launchers.State(spec.Claim, prev.Sandbox.PodUID)
		if connected && state.LastExit != nil && state.LastExit.Generation == prev.Sandbox.Generation &&
			state.LastExit.Code == shimwire.LauncherExitConversationUnknown {
			if runtime.Of(spec.Backend) == runtime.BackendOmp {
				return runtime.Locator{}, fmt.Errorf("resume %s: the session database does not have its Oh My Pi conversation %s, and Legion opens no other one in its place; `legion claims retry --claim %s --fresh-session` starts a new one",
					spec.Claim, cmp.Or(spec.ResumeSession, spec.ResumeSessionID, spec.ResumeSessionFile), spec.Claim)
			}
			return runtime.Locator{}, runtime.ErrSessionFileMissing
		}
	}
	return r.relaunch(ctx, prev, spec)
}

func (r *Runtime) relaunch(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (locator runtime.Locator, failed error) {
	issued := false
	defer func() {
		if failed != nil && !issued {
			failed = runtime.NoProcessStarted(failed)
		}
	}()
	ctx = launching(ctx)
	preflight, _ := ctx.Value(harnessStartKey{}).(*harnessStart)
	var snapshot [][]corev1.EnvVar
	recovery := runtime.HarnessRecoveryFrom(ctx)
	if recovery != nil {
		if prev == nil || prev.Sandbox == nil || prev.Sandbox.PodUID != recovery.PodUID || prev.Sandbox.Generation != recovery.Receipt.StoppedGeneration ||
			spec.Claim != recovery.Claim || spec.Generation != recovery.FailedGeneration+1 || recovery.Receipt.Harness.Tool != string(runtime.Of(spec.Backend)) {
			return runtime.Locator{}, errors.New("cannot recover a harness for another role, pod or generation")
		}
		var prior []corev1.EnvVar
		for _, pair := range recovery.Receipt.Harness.Environment() {
			name, value, _ := strings.Cut(pair, "=")
			prior = append(prior, corev1.EnvVar{Name: name, Value: value})
		}
		snapshot = append(snapshot, prior)
		preflight = nil
	} else if preflight != nil && preflight.generation == spec.Generation && preflight.claim == spec.Claim {
		snapshot = append(snapshot, preflight.selection)
	} else {
		preflight = nil
	}
	previousUntouched := true
	defer func() {
		if failed != nil && previousUntouched && preflight != nil && preflight.id != "" {
			failed = &runtime.HarnessStartPreserved{Previous: preflight.previous, Cause: failed}
		}
	}()
	l, err := r.prepare(spec, snapshot...)
	if err != nil {
		return runtime.Locator{}, err
	}
	taskPod := spec.TaskPodUID != ""
	if l.name == "" {
		return runtime.Locator{}, fmt.Errorf("resolve the launch's sandbox: %w", runtime.ErrSiblingInUse)
	}
	turn := SandboxName(spec.Claim)
	release, err := r.lockPod(ctx, turn)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("launch %s: take its pod's launch turn: %w", spec.Claim, err)
	}
	defer release()
	// A launch that waited for its issue's own Sandbox's turn while another launch of the issue
	// adopted a warm pod launches into that warm pod, under the warm pod's turn, which the adopting
	// launch held until its end.
	if adopted := r.sandboxOf(spec.Claim); adopted == "" {
		return runtime.Locator{}, fmt.Errorf("confirm the launch's sandbox: %w", runtime.ErrSiblingInUse)
	} else {
		if adopted != turn {
			unlock, err := r.lockPod(ctx, adopted)
			if err != nil {
				return runtime.Locator{}, fmt.Errorf("launch %s: take its warm pod's launch turn: %w", spec.Claim, err)
			}
			defer unlock()
		}
		l.name = adopted
	}
	// Read the plan for the pod's extra slots once the launch holds the turn, so a launch that
	// waited out another's try reads it fresh, and tryBound counts the slots it adds.
	r.issueSlots(ctx, &l)
	tryBound := r.tryBound(l)
	bounded, cancel := context.WithTimeout(ctx, tryBound)
	defer cancel()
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
		if errors.Is(failed, runtime.ErrAwaitingPodRound) {
			switch {
			case taskPod:
				failed = fmt.Errorf("%w: %v", runtime.ErrTaskPodHeld, failed)
			case spec.WaitForPodRound:
				failed = errors.Join(runtime.ErrTaskPodHeld, failed)
			}
		}
		failed = appauth.LaunchFailure(tellDue(failed))
	}()
	fail := func(step string, err error) (runtime.Locator, error) {
		return runtime.Locator{}, fmt.Errorf("launch %s: %s: %w", spec.Claim, step, boundRanOut(ctx, bounded, tryBound, tellDue(err)))
	}
	// A new issue of a repository the virtual block keeps warm pods of takes a ready one, which
	// this launch then holds the turn of, rather than making its own (adoptGuest).
	var s *sandbox
	adopts := false
	if taskPod {
		s, err = r.storedSandbox(l.name)
		if err != nil {
			return fail("read the executing team's sandbox", err)
		}
		if s == nil {
			return fail("read the executing team's sandbox", runtime.ErrTaskPodHeld)
		}
	} else {
		guestRelease, err := r.adoptGuest(bounded, &l)
		if err != nil {
			return fail("adopt a warm pod", err)
		}
		if guestRelease != nil {
			defer guestRelease()
			adopts = true
		}
		if _, issue := l.kind.(issuePod); issue && l.name == SandboxName(spec.Claim) && len(spec.Issue) <= maxNameLength {
			assigned, err := r.assignedGuest(bounded, spec.Issue)
			if err != nil {
				return fail("confirm the issue assignment", err)
			}
			if assigned != nil {
				return fail("keep the issue assignment", runtime.ErrSiblingInUse)
			}
		}
		s, err = r.ensureSandbox(bounded, l)
		if err != nil {
			if guestRelease != nil {
				r.settleRefusedAdoption(ctx, l, err)
			}
			return fail("ensure its sandbox", err)
		}
	}
	if ownsScopedVolume(s) && !l.spec.KeepIssueVolume {
		l.spec.KeepIssueVolume = true
		l.microVM = l.microVM.retainingVolume()
	}
	if l.virtual != nil && keptVolume(l.kind, l.microVM, false) && ownsKeptVolume(s) {
		l.virtual = nil
		r.workspaceCache(&l)
		if err := l.kind.prepare(&l); err != nil {
			return fail("locate the workspace on its kept volume", err)
		}
		if err := l.checkStartFrame(launcherCommand(l, r)); err != nil {
			return fail("measure its start frame on the kept volume", err)
		}
	}
	r.limitExisting(&l, s)
	if r.takeLostCreate(l.name) {
		lostCreate = s.UID
	}
	nativeTaskStart := !taskPod && !spec.WaitForPodRound && spec.PrepareTaskPodStart != nil
	var pod *corev1.Pod
	if nativeTaskStart {
		s, err = r.pinnedIssueSandbox(bounded, s)
		if err != nil {
			return fail("read the issue sandbox for its native task start", err)
		}
	}
	if s.mode() != modeSuspended && ownedBy(pod, s.UID) && r.frozen(pod) {
		if pod, err = r.apiPod(bounded, s.Name); err != nil {
			return fail("read its pod, whose launcher no longer answers", err)
		}
		if ownedBy(pod, s.UID) && r.frozen(pod) {
			if s, err = r.endFrozenPod(bounded, s, pod); err != nil {
				return fail("end its pod, whose launcher no longer answers", err)
			}
		}
	}
	if !taskPod && (spec.WaitForPodRound || nativeTaskStart) {
		pod, err = r.pinnedIssuePod(bounded, s)
		if err != nil {
			return fail("read the issue pod for its task start", err)
		}
	} else {
		pod, err = r.apiPod(bounded, s.Name)
		if err != nil {
			return fail("identify its current pod", err)
		}
	}
	if taskPod && (pod == nil || string(pod.UID) != spec.TaskPodUID || !r.livePod(s, pod) || beforeLaunchers(pod)) {
		return fail("keep the selected team pod", runtime.ErrTaskPodHeld)
	}
	if s.Labels[labelPool] == poolGuest && !poolGuestSpec(s.Spec.PodTemplate.Spec) && !s.issuedGuest() && s.Annotations[launcherImageAnnotation] == "" {
		return fail("identify the installed guest credentials", runtime.ErrSiblingInUse)
	}
	if s.issuedGuest() {
		if taskPod || prev != nil || recovery != nil || spec.ResumeSession != "" || spec.ResumeSessionFile != "" || spec.InPlaceOfResume {
			return fail("resume the assigned pod", runtime.ErrSiblingInUse)
		}
		s, pod, err = r.resumeIssuedGuest(bounded, l, s, pod)
		if err != nil {
			return fail("confirm the issued guest credentials", guestFailure(err))
		}
	}
	liveness := r.podLiveness(pod, s.UID, s.mode() == modeSuspended, ownsKeptVolume(s))
	live := liveness.live
	if live && liveness.stuck {
		r.log.Warn("sandbox runtime: replacing a pod older than its start bound that its node has not made ready to start its containers",
			"pod", pod.Name, "uid", pod.UID, "node", pod.Spec.NodeName, "notStartedFor", liveness.unstarted.Round(time.Second),
			"scheduledFor", liveness.scheduledFor.Round(time.Second), "startBound", liveness.bound, "claim", spec.Claim)
		live = false
	}
	if live && spec.TaskScope {
		repo, named := fetchRepository(pod)
		if taskPod && !named {
			return fail("read the executing team's repository", runtime.ErrTaskPodHeld)
		}
		if named && !r.renames.Same(repo.String(), l.spec.Repository.String()) {
			if !taskPod || spec.TaskRepositoryCredential == nil {
				return fail("locate the outside task workspace", fmt.Errorf("the executing team's pod holds %s, and the task needs %s", repo, l.spec.Repository))
			}
			l.virtual = nil
			if err := l.kind.prepare(&l); err != nil {
				return fail("locate the outside task workspace", err)
			}
		}
	}
	guest := live && poolGuestSpec(pod.Spec)
	rebuilding := s.rebuildingGuest()
	recreated := false
	if s.mode() == modeRunning && pod != nil && !terminal(pod) && firstAdoption(s) && poolGuestSpec(s.Spec.PodTemplate.Spec) {
		uid, mode := string(pod.UID), s.Annotations[launcherImageAnnotation]
		recreated = !provisioningFor(mode, uid, l.spec.Issue) && mode != boundGuest+uid
	}
	if recreated || rebuilding {
		resuming := prev != nil || recovery != nil || spec.ResumeSession != "" || spec.ResumeSessionFile != "" || spec.InPlaceOfResume
		prepared := preflight != nil && (preflight.id != "" || preflight.previous.Sandbox != nil)
		if resuming || prepared || rebuilding && s.mode() != modeSuspended || recreated && !guest {
			return fail("confirm the pending warm assignment", runtime.ErrSiblingInUse)
		}
	}
	coldGuest := false
	if guest {
		if err := r.checkCodexPodIdentity(l, pod); err != nil {
			return runtime.Locator{}, err
		}
	}
	if guest && !taskPod {
		_, moved := r.movedStream(pod, runtime.IssuePodContainer)
		if firstAdoption(s) {
			if recovery != nil || preflight != nil && preflight.id != "" || prev != nil && prev.Sandbox != nil && prev.Sandbox.PodUID == string(pod.UID) || !recreated && !r.unstartedGuest(l, s, pod) {
				return fail("confirm the pending warm assignment", runtime.ErrSiblingInUse)
			}
			coldGuest = recreated || moved || !slices.Equal(l.roles, builtRoles(pod.Spec)) ||
				!r.renames.Same(s.Annotations[annotationPoolRepo], l.spec.Repository.String())
		}
		if !moved && !coldGuest {
			if err := r.completeAdoption(bounded, &l, s, pod); err != nil {
				return fail("complete its warm pod's adoption", err)
			}
			if !adopts {
				if err := r.awaitsReports(spec, pod); err != nil {
					return fail("keep the adopted warm pod for its reports", err)
				}
			}
		}
	}
	// A pod still before its launchers (beforeLaunchers) whose workspace-init fills a clone of
	// another repository than this launch's is not live for it either: the issue's repository moved
	// while the pod set up. Kept, it would go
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
	if live && beforeLaunchers(pod) && !holdsRolesWork(pod) && !l.spec.Repository.IsZero() {
		if from, named := fetchRepository(pod); named && !r.renames.Same(from.String(), l.spec.Repository.String()) {
			r.log.Warn("sandbox runtime: replacing a pod still in workspace-init that fills a clone of another repository than its issue's",
				"pod", pod.Name, "uid", pod.UID, "podRepository", from.String(), "repository", l.spec.Repository.String(), "claim", spec.Claim)
			live = false
			notLive = "the pod has not started its launchers and fills a clone of " + from.String() + ", where the issue's repository is now " + l.spec.Repository.String()
		}
	}
	_, accountDrifted := accountDrift(pod, l.kind.serviceAccount(r))
	installing := l.spec.Plugins != nil
	var replacement sandboxReplacement
	if !l.spec.KeepIssueVolume {
		replacement = r.supersededDisk(s, l)
		if replacement == "" {
			replacement = volumeReset(s, pod)
		}
	}
	if replacement != "" && l.runsCodexBridge() && (spec.ResumeSessionFile != "" ||
		(spec.CodexHomeGeneration != 0 && spec.CodexHomeGeneration < spec.Generation)) {
		return fail("keep the Codex session home", fmt.Errorf("its issue volume cannot be reused: %s", replacement))
	}
	covered := roundCovers(l.kind)
	liveVirtual := live && pod.Labels[labelWorkspace] == workspaceVirtual
	shape := l.shapeKey()
	if live && shape.sandbox == SandboxMicroVM {
		shape.virtual = liveVirtual
		_, issue := l.kind.(issuePod)
		shape.limited = issue && !liveVirtual && r.limitsKeptVolumes() && refusedKept(s)
	}
	drifted := len(r.shapeDrift(s, shape)) > 0
	judgedRoles := l.roles
	if taskPod {
		judgedRoles = []claim.Role{launcherOf(l.slot())}
	}
	moved := live && slices.ContainsFunc(judgedRoles, func(role claim.Role) bool { return len(r.movedInPod(pod, role)) > 0 })
	var forced string
	switch {
	case coldGuest:
		forced = "the unstarted warm pod's stream, repository or role layout changed"
	case !live:
		forced = notLive
	case replacement != "" && !drifted && !(liveVirtual && replacement == replacedToKeepVolume):
		forced = "the issue's Sandbox has a disk shape that this launch does not render (" + string(replacement) + ")"
	case moved:
		forced = "a facet of the pod that is fixed for its life moved, so the launching role cannot start in that pod"
	}
	replace := forced != "" ||
		(!covered && (accountDrifted ||
			(!installing && (drifted ||
				len(r.leakCheckDrift(recordedLeakChecker(s.Spec.PodTemplate.Metadata.Annotations, s.Annotations, string(pod.UID)))) > 0)) ||
			(installing && podImageDrift(s, r.podShapes[l.shapeKey()]))))
	var took string
	if covered {
		took = forced
	}
	slot, _ := spec.Claim.Slot()
	var lacks runtime.PodLack
	if !replace || nativeTaskStart && live {
		judged := runtime.JudgedRole(spec.PlanRole, slot, spec.Role)
		lacks = runtime.JudgedLack(podLack(pod, slot, judged), judged, spec.Role)
	}
	waitForSlot := nativeTaskStart && live && lacks.Any()
	if !replace && !waitForSlot && l.runsCodexBridge() {
		_, otherImage := imageDrift(pod, r.image)
		if !ownsKeptVolume(s) || otherImage {
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
				Pod:    r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
				Reason: fmt.Sprintf("pod %s needs the configured worker image and a kept issue volume before Codex can start", pod.Name),
			})
		}
	}
	if !replace && !lacks.Any() {
		unbound, err := r.launcherBound(bounded, s, pod, &l)
		if err != nil {
			return fail("read its pod's launcher bindings", err)
		}
		replace = unbound != ""
		if covered && replace {
			took = unbound
		}
	}
	if !replace && !waitForSlot {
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
	kind := launchReplacement
	if !taskPod && !spec.WaitForPodRound && (!replace || waitForSlot) && covered && r.roundPodEnds != nil {
		if err := r.releaseHolds("launch " + string(spec.Claim)); err != nil {
			return runtime.Locator{}, err
		}
		ends, err := r.roundPodEnds(bounded, spec.Claim, string(pod.UID), l.spec.Repository)
		if err != nil {
			return fail("read the update round over its pod", err)
		}
		if ends {
			r.log.Info("sandbox runtime: this launch replaces the pod of an update round that its bound or its answers ended; the role starts in a new pod",
				"pod", pod.Name, "uid", pod.UID, "claim", spec.Claim)
			replace, kind = true, roundReplacement
		}
	}
	if !replace || waitForSlot && kind != roundReplacement {
		if lacks.Any() {
			if taskPod {
				return fail("keep the selected role slot", runtime.ErrTaskPodHeld)
			}
			namesApp, err := r.namesApp(bounded, spec.Issue, spec.Role)
			if err != nil {
				return runtime.Locator{}, fmt.Errorf("launch %s: read the App of its role: %w", spec.Claim, err)
			}
			if !namesApp {
				return runtime.Locator{}, fmt.Errorf("launch %s: the pod %s of %s was built without %s, the role of its step, which neither Legion nor the issue's plan defines",
					spec.Claim, pod.UID, spec.Issue, spec.Role)
			}
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim,
				runtime.AwaitsPodUpdate(r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation), spec.Issue, lacks.Names(slot, spec.Role)))
		}
		kept, readable := r.keptBy(s, string(pod.UID), l)
		if !readable {
			replace = true
			if covered {
				took = "the pod's stored template cannot be read, so the launch cannot tell what the pod carries"
			}
		} else {
			l.kept = &kept
			physicalRepo := l.spec.Repository
			from, named, err := r.checkoutRepository(bounded, s, pod)
			if err != nil {
				return fail("read the repository its kept pod was built with", err)
			}
			retained := l.spec.KeepIssueVolume && !kept.virtual
			switch {
			case named && (strings.EqualFold(from.String(), physicalRepo.String()) || retained && r.renames.Same(from.String(), physicalRepo.String())):
				physicalRepo = from
			case named && retained:
				return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
					Pod:    r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
					Reason: fmt.Sprintf("pod %s holds the retained checkout of %s and the role needs a checkout of %s", pod.Name, from, l.spec.Repository),
				})
			}
			if err := l.keepWorkspace(physicalRepo); err != nil {
				return fail("locate the workspace its kept pod was built with", err)
			}
		}
	}
	if !replace {
		if err := r.checkCodexPodIdentity(l, pod); err != nil {
			return runtime.Locator{}, err
		}
		if err := r.reviewRoleAwaitsCommits(l, s, pod); err != nil {
			return runtime.Locator{}, err
		}
	}
	if !replace && covered {
		if _, moved := r.movedSessionStore(pod); moved {
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
				Pod:    r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
				Reason: fmt.Sprintf("pod %s uses a different session store; its update round replaces it", pod.Name),
			})
		}
	}
	if err := r.dispatchCredential(&l, pod); err != nil {
		return runtime.Locator{}, err
	}
	if err := r.listenerCredential(&l, pod); err != nil {
		return runtime.Locator{}, err
	}
	trades := l.trades(r)
	if r.captureSessionEvidence && !trades && l.runsOMPBridge() {
		return runtime.Locator{}, r.awaitingPodRound(&l, pod, "capture_session_evidence needs a named Oh My Pi session; release or replace the old staging pod")
	}
	if !trades && l.runsOMPBridge() {
		l.omp = ompInputs{}
	}
	if err := l.ompResumeRefusal(); err != nil {
		return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, err)
	}
	if !replace {
		if err := r.resumeDirectoryUnknown(l, s, pod); err != nil {
			return runtime.Locator{}, err
		}
	}
	if installing && replace {
		l.spec.Plugins = nil
	}
	if !replace && !installing && l.resumesOMP() && r.anotherContract(s, l.shapeKey()) {
		l.spec.Plugins = r.plugins
	}
	if recovery != nil && (replace || pod == nil || string(pod.UID) != recovery.PodUID) {
		return fail("recover its previous harness", errors.New("the pod that holds the executable is no longer available"))
	}
	if replace {
		if taskPod {
			return fail("keep the selected team pod", runtime.ErrTaskPodHeld)
		}
		guardReplacement := nativeTaskStart || spec.WaitForPodRound && covered
		if guardReplacement {
			s, pod, err = r.readJudgedIssuePod(bounded, s, pod)
			if err != nil {
				return fail("keep the judged issue pod and sandbox", err)
			}
			standing := r.podLiveness(pod, s.UID, false, ownsKeptVolume(s))
			if spec.WaitForPodRound && standing.live && !standing.stuck && !beforeLaunchers(pod) {
				return fail("keep the live issue pod for its update round", &runtime.AwaitingPodRound{
					Pod:    r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
					Reason: took,
				})
			}
		}
		if live && covered && kind == launchReplacement {
			if err := r.awaitsReports(spec, pod); err != nil {
				return fail("keep the live issue pod for its reports", err)
			}
		}
		if s.issuedGuest() {
			if !coldGuest || !guest || !firstAdoption(s) || s.Annotations[launcherImageAnnotation] != boundGuest+string(pod.UID) {
				return fail("keep the pod issued these credentials", runtime.ErrSiblingInUse)
			}
			recreated = true
		}
		if !coldGuest && r.selectedHarnessKeepsLivePod(l, s, pod, preflight) {
			return fail("replace its pod", fmt.Errorf("a selected harness must be prepared in the replacement pod; %w", runtime.ErrSiblingInUse))
		}
		if err := r.releaseHolds("launch " + string(spec.Claim)); err != nil {
			return runtime.Locator{}, err
		}
		if live && kind == launchReplacement {
			if err := r.checkScopedDisplacementCache(bounded, l, s, pod); err != nil {
				return fail("check the repository cache for its replacement", err)
			}
		}
		if recreated || rebuilding {
			if replacement != "" {
				return fail("keep the assigned warm guest", runtime.ErrSiblingInUse)
			}
			if err := r.checkUnenrolledGuest(bounded, l, s); err != nil {
				return fail("check the unstarted warm assignment", guestFailure(err))
			}
		} else {
			r.forget(spec.Claim)
		}
		taken := launchTaken(&l, s, pod, kind, replacement, took)
		if taken != nil && r.launchTakes != nil {
			if err := r.launchTakes(bounded, *taken); err != nil {
				return fail("record what its replacement takes", err)
			}
		}
		if guardReplacement {
			s, pod, err = r.readJudgedIssuePod(bounded, s, pod)
			if err != nil {
				return fail("keep the judged issue pod and sandbox after recording its replacement", err)
			}
		}
		var names suspensionNames = daemonEnd{}
		step := "suspend its sandbox"
		previousUntouched = false
		switch {
		case recreated:
			s, err = r.suspendRecreatedGuest(bounded, l, s, pod)
			if err != nil {
				return fail("confirm the pending warm assignment", guestFailure(err))
			}
		case live:
			if kind == roundReplacement {
				if err := r.evictRoundPod(bounded, s.Name, pod.UID); err != nil {
					return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
						Pod:    r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
						Reason: "the eviction of the update round's pod did not land: " + err.Error(),
					})
				}
			}
			names = displacement{uid: pod.UID, kind: kind}
		case s.mode() != modeSuspended:
			names = suspensionEnd(s, pod)
		default:
			step = "reconcile its suspended Sandbox"
		}
		if s, err = r.suspendOver(bounded, s, pod, names, guardReplacement); err != nil {
			return fail(step, err)
		}
		old, err := r.awaitPodGone(bounded, s, replacement == "")
		if err != nil {
			if nativeTaskStart && pod != nil && s.Annotations[frozenPodAnnotation] == string(pod.UID) {
				return fail("wait out its previous pod", fmt.Errorf("%w: %v", runtime.ErrTaskPodHeld, err))
			}
			return fail("wait out its previous pod", r.podFailed(ctx, s, spec.Claim, "", err))
		}
		if recreated || rebuilding {
			s, err = r.finishGuestSuspension(bounded, &l, s)
			if err != nil {
				return fail("confirm the suspended warm assignment", guestFailure(err))
			}
		}
		if replacement != "" {
			if s, err = r.replaceSupersededSandbox(bounded, l, s, replacement); err != nil {
				return fail("replace its sandbox ("+string(replacement)+")", err)
			}
			r.limitExisting(&l, s)
			if r.takeLostCreate(l.name) {
				lostCreate = s.UID
			}
		}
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
		dropped := slices.DeleteFunc(templateRoles(s), func(role claim.Role) bool { return slices.Contains(l.roles, role) })
		if err := r.deleteRoleSecrets(bounded, s, dropped); err != nil {
			return fail("delete the Secrets of the roles its new pod drops", err)
		}
		if err := r.writeLauncherSecrets(bounded, s, &l); err != nil {
			return fail("write its launcher secrets", err)
		}
		if err := r.writeLaunchTemplate(bounded, &l, s); err != nil {
			r.suspendFailedLaunch(ctx, spec.Claim, s, nativeTaskStart)
			return fail("write its pod template", err)
		}
		lostCreate = ""
		r.holdLaunch(bounded, r.launchAfterTemplate, l, s)
		last, want, err := r.settleLaunchMark(bounded, l, s)
		if err != nil {
			r.suspendFailedLaunch(ctx, spec.Claim, s, nativeTaskStart)
			return fail("settle its gateway-class mark", err)
		}
		r.holdLaunch(bounded, r.launchBeforeRunning, l, s)
		if l.guestSecrets != nil {
			if err := r.checkGuestProvision(bounded, last, l); err != nil {
				return fail("confirm new guest credentials", guestFailure(err))
			}
		}
		if err := r.releaseHolds("launch " + string(spec.Claim) + ": set its sandbox running"); err != nil {
			return runtime.Locator{}, err
		}
		running, err := r.setLaunchRunning(bounded, l, last, want)
		if err != nil {
			r.suspendFailedLaunch(ctx, spec.Claim, s, nativeTaskStart)
			return fail("set its sandbox running", err)
		}
		pod, err = r.awaitNewPod(bounded, running, old)
		if err != nil {
			err = r.podFailed(ctx, running, spec.Claim, "", err)
			if nativeTaskStart {
				s = running
			}
			r.suspendFailedLaunch(ctx, spec.Claim, s, nativeTaskStart)
			return fail("wait for its new pod", err)
		}
		s = running
		if l.guestSecrets != nil {
			s, err = r.bindIssuedGuest(bounded, s, pod, l.guestSecrets)
			if err != nil {
				return fail("bind launchers to the assigned pod", guestFailure(err))
			}
		} else if err := r.bindLauncherSecrets(bounded, s, l.roles, string(pod.UID)); err != nil {
			return fail("bind its role launchers to the new pod", err)
		}
	}
	loc := r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation)
	loc.OutsideTask = spec.TaskScope
	if taskPod {
		loc.Sandbox.TaskRepository = spec.Repository.String()
	}
	ended, deadline, err := r.awaitRoleLauncher(bounded, loc, s, spec.Role, nativeTaskStart)
	if err != nil {
		if !podServes(r.storedPod(s.Name)) {
			err = r.podFailed(ctx, s, spec.Claim, loc.Sandbox.PodUID, err)
		}
		return fail("wait for its role launcher", errors.Join(err, r.endAfterFailedStart(ctx, loc, err)))
	}
	starting, cancel := r.clock.WithDeadline(bounded, deadline.Add(r.terminationGrace))
	defer cancel()
	if ended {
		if recovery != nil || (preflight != nil && preflight.id != "") {
			previousUntouched = false
			return fail("resume the recorded client", runtime.ErrHarnessUnconfirmed)
		}
		if cause := endedInStart(r.storedPod(s.Name), loc.Sandbox.PodUID); cause != nil {
			if cause = r.podFailed(ctx, s, spec.Claim, loc.Sandbox.PodUID, cause); errors.Is(cause, runtime.ErrPodFailed) {
				return fail("wait for its role launcher", cause)
			}
		}
		if taskPod {
			return fail("keep the selected team pod", runtime.ErrTaskPodHeld)
		}
		if spec.WaitForPodRound || nativeTaskStart {
			return fail("keep the selected issue pod", runtime.ErrTaskPodHeld)
		}
		r.forget(spec.Claim)
		r.join(loc)
		return loc, nil
	}
	// Recheck the pinned pod after the launcher wait, before publishing a
	// launch record or sending credentials. Check it again before task setup.
	if spec.WaitForPodRound && !taskPod {
		current, err := r.pinnedIssuePod(starting, s)
		if err != nil {
			return fail("recheck pinned pod before launch", err)
		}
		if current == nil || string(current.UID) != loc.Sandbox.PodUID || !r.livePod(s, current) {
			return fail("recheck pinned pod before launch", runtime.ErrTaskPodHeld)
		}
	}
	if spec.AgentProgram == "" && spec.ResumeSession != "" && !spec.ResumeByAgent && runtime.Of(spec.Backend) != runtime.BackendClaude &&
		!r.launchers.ResumesBySession(spec.Claim, loc.Sandbox.PodUID) {
		return fail("resume session "+spec.ResumeSession+" by its id", fmt.Errorf(
			"sandbox %s's pod %s: its launcher has not said in its hello that it can look a session up by its id, so it was sent nothing: %w",
			loc.Sandbox.Name, loc.Sandbox.PodUID, runtime.ErrSessionLookupUnavailable))
	}
	preparingLauncher, err := r.launchers.Await(starting, spec.Claim, string(pod.UID))
	if err != nil {
		return fail("read its role launcher's capabilities", err)
	}
	if preparingLauncher.DefaultOMP == nil && !r.launchers.installedImage(s, string(pod.UID)) {
		return fail("confirm its role launcher's image default", runtime.ErrHarnessUnconfirmed)
	}
	harness, err := r.launchHarness(l.harnesses, l.spec.Backend, preparingLauncher.DefaultOMP)
	if err != nil {
		return fail("read its selected harness", err)
	}
	if l.spec.AgentProgram == shimwire.AgentProgramClaudeCode && (harness != nil || l.selectedHarness("CLAUDE")) {
		if harness == nil || harness.Tool != "claude" || !preparingLauncher.PreparedAgentClaude {
			return fail("checking the selected agent client", runtime.ErrHarnessUnconfirmed)
		}
	}
	var preparation string
	if preflight != nil && preflight.id != "" && (harness == nil || preflight.harness != *harness) {
		return fail("use its prepared executable", errors.New("the role's selected harness changed during the start"))
	}
	var replaceEarlier *shimwire.LauncherStop
	if harness != nil {
		l.prepareDefaultOMP = l.runsOMP() && !l.selectedHarness("OMP")
		if recovery != nil {
			if preparingLauncher.ID() != recovery.LauncherID || !preparingLauncher.MatchesCredential(recovery.Credential) ||
				*harness != recovery.Receipt.Harness || recovery.Revoked != nil && recovery.Revoked.Err() != nil {
				return fail("verify retained launcher", runtime.ErrHarnessUnconfirmed)
			}
			preparation = recovery.Receipt.ID
		} else if preflight != nil && preflight.id != "" {
			if !sameHarnessLauncher(preflight.session, preparingLauncher) {
				return fail("use its prepared executable", runtime.ErrHarnessUnconfirmed)
			}
			preparation = preflight.id
		} else {
			preparation, err = r.launchers.PrepareHarness(starting, preparingLauncher, spec.Generation, *harness, r.harnessFetchEnvironment(l.harnesses))
			if err != nil {
				return fail("prepare its selected executable", err)
			}
		}
		if recovery == nil {
			defer func() {
				if failed != nil {
					r.launchers.DiscardHarness(ctx, preparingLauncher, spec.Generation, preparation)
				}
			}()
		}
	} else if !taskPod {
		r.forget(spec.Claim)
	}
	if err := r.checkRoleCredential(starting, s, preparingLauncher); err != nil {
		return fail("confirm the role launcher credential", err)
	}
	state, connected := r.launchers.State(spec.Claim, string(pod.UID))
	if taskPod && (!connected || state.Child != nil) {
		return fail("keep the selected role slot", runtime.ErrTaskPodHeld)
	}
	if preparation == "" && !spec.Claim.IsController() && connected && state.Child != nil && (state.Child.Generation >= spec.Generation || prev != nil && prev.Sandbox != nil && prev.Sandbox.PodUID == preparingLauncher.PodUID && prev.Sandbox.Generation != state.Child.Generation) {
		return fail("confirm the previous role generation", runtime.ErrSiblingInUse)
	}
	if s.issuedGuest() && (!connected || state.Child != nil || state.LastStart != nil || state.LastExit != nil) {
		return fail("confirm the assigned role has not started", runtime.ErrSiblingInUse)
	}
	if preparation != "" && (!connected || state.Child != nil && state.Child.Generation >= spec.Generation) {
		return fail("confirm its launcher is idle or serves an earlier generation", runtime.ErrHarnessUnconfirmed)
	}
	if connected && state.Child != nil && state.Child.Generation < spec.Generation {
		if recovery != nil {
			return fail("recover its previous harness", errors.New("the launcher reports a running role"))
		}
		stop := r.stopFrame(state.Child.Generation)
		if preparation != "" {
			if prev != nil && (prev.Sandbox == nil || prev.Sandbox.PodUID != string(pod.UID) || prev.Sandbox.Generation != stop.Generation) {
				return fail("confirm the generation this prepared start is replacing", runtime.ErrHarnessUnconfirmed)
			}
			replaceEarlier = &stop
		} else {
			if err := r.checkLaunchDelivery(starting, s, preparingLauncher); err != nil {
				return fail("confirm authority to stop its earlier generation", err)
			}
			current, ok := r.launchers.State(spec.Claim, preparingLauncher.PodUID)
			if !ok || current.Child == nil || current.Child.Generation != stop.Generation || !r.launchers.Current(preparingLauncher) {
				return fail("confirm its earlier generation", runtime.ErrHarnessUnconfirmed)
			}
			previousUntouched = false
			if err := r.launchers.StopSession(starting, preparingLauncher, stop); err != nil {
				return fail(fmt.Sprintf("stop its earlier generation %d", stop.Generation), err)
			}
		}
	}
	carried := l.secrets[dispatchTokenKey] != ""
	recordAddresses := func(ctx context.Context) error {
		return r.recordAddresses(ctx, s, launcherOf(l.slot()), spec.Generation, l.enrolls(r), carried, spec.RoleProfile(), preparingLauncher, preparation != "")
	}
	firstGuestStart := guest && !replace && replaceEarlier == nil && firstAdoption(s)
	publish := runtime.HarnessCredentialFrom(starting)
	if replaceEarlier == nil {
		if publish != nil {
			return fail("confirm the serving generation before recording its replacement", runtime.ErrHarnessUnconfirmed)
		}
		if !firstGuestStart {
			if err := recordAddresses(starting); err != nil {
				return fail("record the addresses its generation is handed", err)
			}
		}
	}
	if err := r.releaseHolds("launch " + string(spec.Claim) + ": start its role"); err != nil {
		return runtime.Locator{}, err
	}
	session, err := r.launchers.serveLeakCheck(starting, spec.Claim, string(pod.UID),
		func(_ *launcherconn.Session, served leakguard.Served) (string, error) {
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
	if task := spec.TaskWorktree; task != nil && !session.TaskWorktrees {
		err := errors.New("the authenticated role launcher cannot open an assigned task worktree")
		if task.Revision != "" {
			err = &workspace.TaskCheckoutUnavailable{Revision: task.Revision, Err: err}
		}
		return fail("prepare its assigned worktree", err)
	}
	if preparation != "" && (!sameHarnessLauncher(preparingLauncher, session) || !r.launchers.Current(session)) {
		return fail("use its prepared executable", runtime.ErrHarnessUnconfirmed)
	}
	var projectedGitHub *shimwire.LauncherGitHubFiles
	var owners []string
	if !replace || l.spec.TaskRepositoryCredential != nil {
		staging := replaceEarlier != nil
		credential, held, release, err := r.launchCredential(starting, pod, &l, session, preparation != "" || s.issuedGuest(), deadline)
		defer release()
		if err != nil {
			return fail("prepare its slot's GitHub access", err)
		}
		l.gitHubCredential = credential
		projected := slotSecretProjection(pod, launcherOf(l.slot())) != nil
		if held.staged != nil && (!s.issuedGuest() || held.update || preparation != "") || staging {
			projectedGitHub, err = r.preparedGitHubFiles(pod, l.slot(), session, credential, held, guest, staging)
			if err != nil {
				if staging {
					return fail("protect its serving GitHub access", err)
				}
				return fail("verify its slot's GitHub access", err)
			}
		}
		writeGitHub := func(ctx context.Context) error {
			if !held.update {
				return nil
			}
			if s.issuedGuest() {
				next, err := r.rotateGuestSecret(ctx, s, session.PodUID, held.staged, func() bool {
					state, ok := r.launchers.State(session.Token, session.PodUID)
					return ok && state.Child == nil && r.launchers.Current(session)
				})
				if err == nil {
					s = next
				}
				return err
			}
			_, err := r.kube.CoreV1().Secrets(r.namespace).Update(ctx, held.staged, metav1.UpdateOptions{})
			return err
		}
		if staging {
			starting = runtime.WithHarnessCredential(starting, func(commit context.Context) error {
				commit, cancel := r.clock.WithDeadline(commit, deadline)
				defer cancel()
				if err := commit.Err(); err != nil {
					return err
				}
				check := func() error {
					if err := runtime.CheckHarnessRetirement(commit); err != nil {
						return err
					}
					if err := r.checkLaunchDelivery(commit, s, session); err != nil {
						return err
					}
					return r.checkHandoff(session, replaceEarlier.Generation)
				}
				if err := check(); err != nil {
					return err
				}
				if publish != nil {
					if err := publish(commit); err != nil {
						return err
					}
				}
				if err := check(); err != nil {
					return err
				}
				if err := recordAddresses(commit); err != nil {
					return err
				}
				if err := check(); err != nil {
					return err
				}
				if err := writeGitHub(commit); err != nil {
					return fmt.Errorf("publish its retired slot's GitHub credential: %w", err)
				}
				if projectedGitHub != nil {
					r.rememberSlotGitHub(slotKey{sandbox: pod.Name, slot: l.slot()}, session, nil)
				}
				if guest && credential != nil && credential.AfterStop {
					if err := r.adoptCurrentSecrets(commit, s, pod, false, session, replaceEarlier.Generation); err != nil {
						return err
					}
				}
				return check()
			})
		} else {
			if held.staged != nil {
				state, connected := r.launchers.State(spec.Claim, session.PodUID)
				if !connected || state.Child != nil || !r.launchers.Current(session) {
					return fail("confirm its idle launcher before publishing its GitHub credential", runtime.ErrHarnessUnconfirmed)
				}
			}
			if err := writeGitHub(starting); err != nil {
				return fail("publish its idle slot's GitHub credential", err)
			}
			if guest {
				if err := r.adoptCurrentSecrets(starting, s, pod, false, session, 0); err != nil {
					return fail("send its warm pod the slot's github credential", err)
				}
			}
			if projected {
				if err := r.pushSlotGitHub(starting, pod, session, s); err != nil {
					return fail("send the launcher its slot's github credential", err)
				}
			}
		}
		owners = held.owners
	}
	if covered {
		if replace {
			projected, _ := ghProjectionOf(pod, launcherOf(l.slot()))
			for _, owner := range l.gitHubOwners {
				if slices.Contains(projected.dirs, owner) {
					owners = append(owners, owner)
				}
			}
		}
		specWithReach := l.spec
		reach := "Your slot has no GitHub credentials."
		if l.spec.TaskRepositoryCredential != nil {
			reach = "Your slot has GitHub credentials for " + l.spec.Repository.String() + "."
		} else if len(owners) > 0 {
			reach = "Your slot has GitHub credentials for these owners: " + strings.Join(owners, ", ") +
				". Each token reaches every repository in its GitHub App installation."
		}
		specWithReach.Prompt.Addressing += "\n\n" + reach
		l.prompt, l.promptArms, err = runtime.ComposeLaunchPrompt(&specWithReach)
		if err != nil {
			return fail("compose its prompt for the pod's GitHub credentials", err)
		}
	}
	l.ompRules, l.envoyProgram = session.NestedFiles, session.EnvoyProgram
	command := launcherCommand(l, r)
	if task := spec.TaskWorktree; task != nil && command.Agent != nil {
		dir, err := workspace.TaskDir(l.workspace, task.Name)
		if err != nil {
			return fail("locate its assigned worktree", err)
		}
		command.Agent.Directory = dir
	}
	if l.spec.AgentProgram == shimwire.AgentProgramCodex && len(command.Agent.Beside) == 0 {
		if _, otherImage := imageDrift(pod, r.image); otherImage {
			return fail("bring Codex its messages", &runtime.AwaitingPodRound{
				Pod:    r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
				Reason: fmt.Sprintf("pod %s runs an earlier worker image, which has no program of Envoy's to run beside Codex", pod.Name),
			})
		}
		return fail("bring Codex its messages", errCodexMessages)
	}
	command.PreparedHarness, command.Replace = preparation, replaceEarlier
	command.AwaitCredential = replaceEarlier != nil
	if preparation != "" {
		command.ID += "-" + preparation
	}
	if err := l.checkStartFrame(command); err != nil {
		return fail("measure its start frame", err)
	}
	if err := r.launchers.CheckAgentRun(spec.Claim, session, command); err != nil {
		if errors.Is(err, runtime.ErrProgramMissing) {
			err = errors.Join(supervise.ErrLaunchWaits, err)
		}
		return fail("check the launcher's agent program", err)
	}
	if err := r.launchers.recordKeptPod(starting, session); err != nil {
		return fail("record its pod with its kept volume", err)
	}
	if taskPod {
		if current := r.storedPod(s.Name); current == nil || string(current.UID) != spec.TaskPodUID || !r.livePod(s, current) {
			return fail("keep the selected team pod", runtime.ErrTaskPodHeld)
		}
	} else if spec.WaitForPodRound || nativeTaskStart {
		if err := r.checkSelectedIssuePod(starting, s, loc.Sandbox.PodUID); err != nil {
			return fail("keep the selected issue pod", err)
		}
	}
	prepared := loc
	if !taskPod && spec.PrepareTaskPodStart != nil {
		connection := session.ConnectionIdentity()
		connection.PreparedAt = r.now().UTC()
		prepared.PreparedOn = &connection
	}
	if err := prepareTaskPodStart(starting, spec, prepared); err != nil {
		return fail("confirm the task in its selected role slot", err)
	}
	if taskPod {
		r.forget(spec.Claim)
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
	if firstGuestStart {
		s, err = r.checkFirstStart(starting, s, spec.Issue, session, boundGuest+session.PodUID)
		if err != nil {
			return fail("check the first warm start", err)
		}
		if err := recordAddresses(starting); err != nil {
			return fail("record the addresses its generation is handed", err)
		}
	}
	confirmStart := func() error {
		if _, issue := l.kind.(issuePod); issue {
			var err error
			if s.Labels[labelPool] == poolGuest && replaceEarlier == nil {
				_, err = r.checkFirstStart(starting, s, spec.Issue, session, imageMode(session))
			} else {
				err = r.checkLaunchDelivery(starting, s, session)
			}
			if err == nil {
				err = r.checkLaunchState(session, replaceEarlier)
			}
			if err == nil {
				err = r.releaseHolds("start the assigned role")
			}
			if err != nil {
				return errors.Join(launcherconn.ErrLauncherUnsent, err)
			}
		}
		if spec.OrderProcessStart != nil && !taken.CompareAndSwap(false, true) {
			return errors.Join(launcherconn.ErrLauncherUnsent, runtime.ErrProcessStartStopped)
		}
		previousUntouched = false
		issued = true
		return nil
	}
	if recovery != nil && (session.ID() != recovery.LauncherID || !session.MatchesCredential(recovery.Credential) ||
		!r.launchers.Current(session) || recovery.Revoked != nil && recovery.Revoked.Err() != nil) {
		return fail("verify recovery before publication", runtime.ErrHarnessUnconfirmed)
	}
	if stage := runtime.HarnessHandoffFrom(starting); stage != nil {
		h, err := session.PreparedHandoff(loc, command)
		if err != nil {
			return fail("identify prepared launch", err)
		}
		if err := stage(h); err != nil {
			if recovery != nil {
				// A lost commit reply can leave a marker on a connection whose
				// first report described the incumbent. Require a new report.
				session.Close()
			}
			return fail("record prepared launch", err)
		}
	}
	if r.launchers.beforeStart != nil {
		r.launchers.beforeStart(starting, spec.Claim)
	}
	if !taskPod && spec.PrepareTaskPodStart != nil {
		if err := r.checkSelectedIssuePod(starting, s, loc.Sandbox.PodUID); err != nil {
			return fail("keep the issue pod after confirming the task", errors.Join(runtime.ErrTaskPreparation, err))
		}
	}
	if err := r.launchers.StartChecked(starting, spec.Claim, session, command, projectedGitHub, confirmStart); err != nil {
		if errors.Is(err, launcherconn.ErrLauncherUnsent) {
			issued = false
		}
		if recovery != nil {
			// Only an authenticated final result may retire a staged retry.
			// Closing also gets a first report after a local pre-write refusal.
			session.Close()
			err = errors.Join(runtime.ErrHarnessUnconfirmed, err)
		}
		var notWritten launcherconn.RequestNotWritten
		if preparation == "" && errors.As(err, &notWritten) {
			issued = false
			if !taskPod && spec.PrepareTaskPodStart != nil {
				return fail("start through its authenticated launcher", errors.Join(runtime.ErrTaskPreparation, runtime.ErrTaskPodHeld, err))
			}
		}
		if preparation != "" || errors.Is(err, launcherconn.ErrLauncherUnsent) {
			return fail("start through its authenticated launcher", err)
		}
		stopErr := r.stopIssuedChild(ctx, spec.Claim, string(pod.UID), spec.Generation, err)
		var refused launcherconn.StartRefusal
		refusedStart := errors.As(err, &refused)
		noProcess := errors.Is(err, runtime.ErrNoProcessStarted)
		if issued && prepared.PreparedOn != nil && !noProcess {
			session.Close()
		}
		if stopErr != nil && spec.OrderProcessStart != nil {
			unresolved = r.retryIssuedStop(spec.Claim, pod.Name, string(pod.UID), spec.Generation)
		}
		if spec.TaskWorktree != nil && refusedStart && refused.CheckoutUnavailable && (noProcess || prepared.PreparedOn != nil) {
			if !noProcess {
				err = errors.Join(err, runtime.ErrPreparedCheckoutNeedsScopeProof)
			}
			err = &workspace.TaskCheckoutUnavailable{Revision: spec.TaskWorktree.Revision, Err: err}
		}
		return fail("start through its authenticated launcher", errors.Join(err, stopErr))
	}
	if s.issuedGuest() {
		recording, done := call(context.WithoutCancel(ctx))
		err := r.clearIssuedGuest(recording, s)
		done()
		if err != nil {
			r.log.Warn("sandbox runtime: could not clear the assigned pod credential receipt after Start", "sandbox", s.Name, "err", err)
		}
	}
	if projectedGitHub != nil {
		r.rememberSlotGitHub(slotKey{sandbox: pod.Name, slot: l.slot()}, session, command.GitHubCredential.FileDigests)
	}
	if preflight != nil && preparation == preflight.id {
		preflight.used = true
	}
	if preparation != "" {
		r.forget(spec.Claim)
	}
	if len(l.codexArms.NotCarried) > 0 {
		r.log.Warn("sandbox runtime: Codex starts without the Oh My Pi overlays its assigned experiment arms require",
			"issue", spec.Issue, "role", spec.Role, "generation", spec.Generation, "pod", pod.UID,
			"leftOut", l.codexArms.LeftOut, "notCarried", l.codexArms.NotCarried)
	} else if l.kept != nil && len(l.kept.leftOut) > 0 {
		r.log.Warn("sandbox runtime: the pod this launch keeps cannot be shown to hold these settings overlays, so its role starts without them until the pod is replaced",
			"issue", spec.Issue, "role", spec.Role, "generation", spec.Generation, "pod", pod.UID,
			"leftOut", l.kept.leftOut, "notCarried", l.kept.notCarried, "record", l.kept.overlaysRecord)
	}
	r.nameSession(loc, l)
	r.launchedDispatchToken(loc, carried)
	r.join(loc)
	return loc, nil
}

func (r *Runtime) checkSelectedIssuePod(ctx context.Context, expected *sandbox, uid string) error {
	currentSandbox, err := r.pinnedIssueSandbox(ctx, expected)
	if err != nil {
		return err
	}
	pod, err := r.pinnedIssuePod(ctx, currentSandbox)
	if err != nil {
		return err
	}
	if pod == nil || string(pod.UID) != uid || !r.livePod(currentSandbox, pod) {
		return runtime.ErrTaskPodHeld
	}
	return nil
}

func (r *Runtime) readJudgedIssuePod(ctx context.Context, expected *sandbox, judged *corev1.Pod) (*sandbox, *corev1.Pod, error) {
	s, err := r.pinnedIssueSandbox(ctx, expected)
	if err != nil {
		return nil, nil, err
	}
	pod, err := r.pinnedIssuePod(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	if !sameJudgedSandbox(expected, s) || !sameJudgedPod(judged, pod) {
		return nil, nil, runtime.ErrTaskPodHeld
	}
	return s, pod, nil
}

func (r *Runtime) pinnedIssueSandbox(ctx context.Context, expected *sandbox) (*sandbox, error) {
	current, err := r.readSandbox(ctx, expected.Name)
	if err != nil {
		return nil, errors.Join(runtime.ErrTaskPodHeld, err)
	}
	if current == nil || current.UID != expected.UID || current.DeletionTimestamp != nil {
		return nil, runtime.ErrTaskPodHeld
	}
	return current, nil
}

func (r *Runtime) pinnedIssuePod(ctx context.Context, s *sandbox) (*corev1.Pod, error) {
	pod, err := r.apiPod(ctx, s.Name)
	if err != nil {
		return nil, errors.Join(runtime.ErrTaskPodHeld, err)
	}
	if pod != nil && (!ownedBy(pod, s.UID) || pod.DeletionTimestamp != nil) {
		return nil, runtime.ErrTaskPodHeld
	}
	return pod, nil
}

func sameJudgedPod(judged, current *corev1.Pod) bool {
	if judged == nil || current == nil {
		return judged == current
	}
	return judged.UID == current.UID && judged.ResourceVersion == current.ResourceVersion
}

func sameJudgedSandbox(judged, current *sandbox) bool {
	if judged.ResourceVersion == current.ResourceVersion {
		return true
	}
	ignoreNewToldMark := judged.Annotations[keptRefusalToldAnnotation] == "" && current.Annotations[keptRefusalToldAnnotation] != ""
	return equality.Semantic.DeepEqual(judgedSandboxState(judged, ignoreNewToldMark), judgedSandboxState(current, ignoreNewToldMark))
}

func judgedSandboxState(s *sandbox, ignoreToldMark bool) sandbox {
	state := *s
	state.ResourceVersion = ""
	state.ManagedFields = nil
	state.Status = sandboxStatus{}
	if ignoreToldMark {
		state.Annotations = maps.Clone(s.Annotations)
		delete(state.Annotations, keptRefusalToldAnnotation)
	}
	return state
}

func prepareTaskPodStart(ctx context.Context, spec runtime.SpawnSpec, loc runtime.Locator) error {
	if spec.PrepareTaskPodStart == nil {
		return nil
	}
	if err := spec.PrepareTaskPodStart(ctx, loc); err != nil {
		return errors.Join(runtime.ErrTaskPreparation, err)
	}
	return nil
}

type harnessStartKey struct{}

type harnessStart struct {
	claim      claim.Token
	generation uint64
	selection  []corev1.EnvVar
	previous   runtime.Locator
	session    *launcherconn.Session
	harness    shimwire.HarnessIdentity
	id         string
	used       bool
}

// PrepareHarnessStart holds the selected executable before supervision retires the current generation.
func (r *Runtime) PrepareHarnessStart(ctx context.Context, previous runtime.Locator, generation uint64, backend func(context.Context) (runtime.Backend, error)) (func(context.Context) context.Context, func(), error) {
	selection, err := r.harnessEnvironment()
	if err != nil {
		return nil, nil, err
	}
	held := &harnessStart{claim: previous.Claim, previous: previous, generation: generation, selection: selection}
	apply := func(ctx context.Context) context.Context { return context.WithValue(ctx, harnessStartKey{}, held) }
	if previous.Sandbox == nil {
		return apply, nil, nil
	}
	bounded, cancel := context.WithTimeout(launching(ctx), r.bootTimeout)
	defer cancel()
	pod, err := r.apiPod(bounded, previous.Sandbox.Name)
	if err != nil {
		return nil, nil, err
	}
	uid := previous.Sandbox.PodUID
	if pod == nil || string(pod.UID) != uid || terminal(pod) || beforeLaunchers(pod) {
		return apply, nil, nil
	}
	s, err := r.readSandbox(bounded, pod.Name)
	if err != nil {
		return nil, nil, err
	}
	if s == nil || !ownedBy(pod, s.UID) {
		return nil, nil, fmt.Errorf("confirm the serving pod's owner: %w", runtime.ErrHarnessUnconfirmed)
	}
	issue, _ := previous.Claim.Issue()
	if err := r.confirmGuest(bounded, s, issue); err != nil {
		return nil, nil, fmt.Errorf("confirm the serving assignment: %w: %w", err, runtime.ErrHarnessUnconfirmed)
	}
	installed := r.launchers.installedImage(s, uid)
	var tool runtime.Backend
	var selected *shimwire.HarnessIdentity
	if !installed || len(selection) > 0 {
		tool, err = backend(bounded)
		if err != nil {
			return nil, nil, err
		}
		selected, err = r.launchHarness(selection, tool, nil)
		if err != nil {
			return nil, nil, err
		}
	}
	var session *launcherconn.Session
	if !installed || selected != nil {
		if _, connected := r.launchers.State(previous.Claim, uid); !connected {
			return nil, nil, fmt.Errorf("the serving pod's role launcher has not reconnected: %w", runtime.ErrHarnessUnconfirmed)
		}
		session, err = r.launchers.Await(bounded, previous.Claim, uid)
		if err != nil {
			return nil, nil, fmt.Errorf("read the current role launcher before preparing its replacement: %w", err)
		}
		if !installed && session.DefaultOMP == nil {
			return nil, nil, fmt.Errorf("the serving launcher no longer reports its image default: %w", runtime.ErrHarnessUnconfirmed)
		}
		if selected == nil && r.usesImageOMP(tool) {
			selected = session.DefaultOMP
		}
	}
	if selected == nil {
		if !r.unpreparedLaunch(s, uid, previous.Claim, previous.Sandbox.Generation) {
			return nil, nil, fmt.Errorf("cannot confirm the serving generation started without a prepared executable: %w", runtime.ErrHarnessUnconfirmed)
		}
		slot, _ := previous.Claim.Slot()
		if _, moved := r.movedStream(pod, podContainer(launcherOf(slot))); moved {
			if r.rolesKeepLivePod(s, pod, issue, !installed) {
				return nil, nil, fmt.Errorf("cannot retire a pod that may serve a selected sibling: %w", runtime.ErrHarnessUnconfirmed)
			}
		}
		return apply, nil, nil
	}
	id, err := r.launchers.PrepareHarness(bounded, session, generation, *selected, r.harnessFetchEnvironment(selection))
	if err != nil {
		return nil, nil, fmt.Errorf("prepare the replacement's selected executable: %w", err)
	}
	held.session, held.harness, held.id = session, *selected, id
	return apply, func() {
		if !held.used {
			r.launchers.DiscardHarness(ctx, session, generation, id)
		}
	}, nil
}

func (r *Runtime) launchHarness(selection []corev1.EnvVar, backend runtime.Backend, defaultOMP *shimwire.HarnessIdentity) (*shimwire.HarnessIdentity, error) {
	selects, err := shimwire.HarnessSelections(r.harnessFetchEnvironment(selection))
	if err != nil {
		return nil, err
	}
	for _, h := range selects {
		if h.Tool == string(runtime.Of(backend)) {
			return &h, nil
		}
	}
	if r.usesImageOMP(backend) {
		return defaultOMP, nil
	}
	return nil, nil
}

func (r *Runtime) usesImageOMP(backend runtime.Backend) bool {
	return runtime.Of(backend) == runtime.BackendOmp && shimwire.IsImageOMP(r.agent[0])
}

func (r *Runtime) harnessFetchEnvironment(selection []corev1.EnvVar) []string {
	var env []string
	for _, entry := range selection {
		env = append(env, entry.Name+"="+entry.Value)
	}
	for _, name := range []string{"LEGION_HARNESS_CACHE_URL", "LEGION_HARNESS_CACHE_DIR", "LEGION_HARNESS_OMP_MIRROR", "LEGION_HARNESS_CLAUDE_MIRROR"} {
		if value, set := r.pod.Env[name]; set {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func sameHarnessLauncher(first, second *launcherconn.Session) bool {
	return first != nil && first.SameHarnessOwner(second)
}

func (r *Runtime) unpreparedLaunch(s *sandbox, uid string, token claim.Token, generation uint64) bool {
	slot, ok := token.Slot()
	if !ok {
		return false
	}
	raw := s.Annotations[addressesAnnotation(launcherOf(slot))]
	state, connected := r.launchers.State(token, uid)
	if connected && state.Child == nil {
		return true
	}
	if raw == "" {
		return !connected && generation == 0
	}
	var record addressRecord
	if json.Unmarshal([]byte(raw), &record) != nil || record.Generation == 0 || record.Prepared ||
		generation != 0 && record.Generation != generation || connected && state.Child.Generation != record.Generation {
		return false
	}
	if record.PodUID != "" {
		return record.PodUID == uid
	}
	return connected && ordinaryStartReceipt(state.LastStart, record.Generation)
}

func (r *Runtime) servingRole(ctx context.Context, s *sandbox, role claim.Role, session *launcherconn.Session) *guestChild {
	raw := s.Annotations[addressesAnnotation(role)]
	var record addressRecord
	if raw != "" && json.Unmarshal([]byte(raw), &record) == nil && record.Generation != 0 && (record.PodUID == session.PodUID || record.PodUID == "" && !record.Prepared) {
		child := &guestChild{role: role, session: session, generation: record.Generation, address: raw, legacy: record.PodUID == ""}
		if child.live() {
			return child
		}
	}
	return nil
}

func ordinaryStartReceipt(last *shimwire.LauncherStartResult, generation uint64) bool {
	return last != nil && last.OK && last.Error == "" && last.RunningGeneration == generation && last.ID == "start-"+strconv.FormatUint(generation, 10)
}

func (r *Runtime) selectedHarnessKeepsLivePod(l launch, s *sandbox, pod *corev1.Pod, preflight *harnessStart) bool {
	if pod == nil || terminal(pod) || beforeLaunchers(pod) {
		return false
	}
	needsPreparation := !r.launchers.installedImage(s, string(pod.UID)) || l.selectedHarness(strings.ToUpper(string(runtime.Of(l.spec.Backend))))
	if preflight != nil && preflight.id != "" && preflight.previous.Sandbox != nil && preflight.previous.Sandbox.PodUID == string(pod.UID) {
		needsPreparation = true
		state, connected := r.launchers.State(l.spec.Claim, string(pod.UID))
		if !connected || state.Child != nil {
			return true
		}
	}
	return r.rolesKeepLivePod(s, pod, l.spec.Issue, needsPreparation)
}

func (r *Runtime) rolesKeepLivePod(s *sandbox, pod *corev1.Pod, issue string, needsPreparation bool) bool {
	kind, err := podKindOf(s.Labels)
	roles := builtRoles(pod.Spec)
	if err != nil || len(roles) == 0 {
		return true
	}
	for _, role := range roles {
		token, err := kind.claimToken(r.project, issue, claim.Agent(role))
		if err != nil {
			return true
		}
		if !needsPreparation && r.unpreparedLaunch(s, string(pod.UID), token, 0) {
			continue
		}
		state, connected := r.launchers.State(token, string(pod.UID))
		if !connected || state.Child != nil {
			return true
		}
	}
	return false
}

func (r *Runtime) livePod(s *sandbox, pod *corev1.Pod) bool {
	l := r.podLiveness(pod, s.UID, s.mode() == modeSuspended, ownsKeptVolume(s))
	return l.live && !l.stuck
}

func launchTaken(l *launch, s *sandbox, pod *corev1.Pod, kind replacementKind, replacement sandboxReplacement, took string) *runtime.TakenPod {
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
			Act: runtime.VolumeAct(string(s.UID))}
		if ownedBy(pod, s.UID) {
			taken.PodUID = string(pod.UID)
			taken.Repository = fetchRepositoryName(pod)
		}
		return taken
	}
	if ownsKeptVolume(s) && replacement == "" {
		return nil
	}
	taken := &runtime.TakenPod{Operation: uuid.NewString(), Claim: l.spec.Claim, Issue: l.spec.Issue, PodUID: string(pod.UID), Why: took,
		Act: runtime.PodAct(string(pod.UID)), Repository: fetchRepositoryName(pod)}
	if replacement != "" && ownsVolume {
		taken.Act, taken.WithPod = runtime.VolumeAct(string(s.UID)), true
	}
	return taken
}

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
	if !l.runsCodex() {
		r.keptOverlays(&kept, s, podUID, seen, l)
	}
	return kept, true
}

type overlayEntry struct {
	source, file string
	inRecord     bool
}

const (
	operatorOverlaysSource = "pod.env " + settingsOverlays
	recordedOverlaySource  = "recorded"
	overlayNotRecorded     = "not in the pod's record"
)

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
		field, whole := rolestart.ArmOverlaysField(variant), true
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

func (r *Runtime) awaitsPodRound(trades bool) bool {
	return r.dispatchAwaitsPodRound(trades) || r.listenerAwaitsPodRound(trades)
}

func (r *Runtime) dispatchAwaitsPodRound(trades bool) bool {
	return r.dispatch.Broker && r.dispatch.Transition == "" && !trades
}

func (r *Runtime) listenerAwaitsPodRound(trades bool) bool {
	return r.listenerBroker && !trades
}

func (r *Runtime) reviewRoleAwaitsCommits(l launch, s *sandbox, pod *corev1.Pod) error {
	if !l.spec.ReviewsRecordedCommits() {
		return nil
	}
	made := templateContract(s.Spec.PodTemplate.Metadata.Annotations)
	reason, below := r.contracts.ReviewRolesGap(made, l.spec.Role)
	if !below && commitid.FormatName(l.spec.ReviewHead) == commitid.SHA256 {
		reason, below = r.contracts.SHA256ReviewHeadsGap(made)
	}
	if !below {
		return nil
	}
	return fmt.Errorf("launch %s: %w", l.spec.Claim, &runtime.AwaitingPodRound{
		Pod:    r.locatorFor(l.spec.Claim, l.spec.Role, pod.UID, l.spec.Generation),
		Reason: fmt.Sprintf("%s. Pod %s lacks this capability. Its update round replaces the pod", reason.Text, l.name),
	})
}

func (r *Runtime) resumeDirectoryUnknown(l launch, s *sandbox, pod *corev1.Pod) error {
	if !l.resumesOMP() || l.spec.AgentProgram != "" {
		return nil
	}
	mismatch := r.workerImageDrift(pod)
	if mismatch == nil {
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
	return fmt.Errorf("launch %s: %s runs image %s, not the configured %s, and %s, below %d, the first contract whose pods' Oh My Pi is known to take --resume-in-cwd, so the launch resumes no session there: %w",
		l.spec.Claim, mismatch.subject("pod "+string(pod.UID)), mismatch.image, mismatch.expected, record, r.contracts.ResumeInCWD, runtime.ErrResumeDirectoryUnknown)
}

func (r *Runtime) listenerCredential(l *launch, pod *corev1.Pod) error {
	if !r.listenerAwaitsPodRound(l.trades(r)) {
		return nil
	}
	return r.awaitingPodRound(l, pod, "envoy_token_file is not set, so its role would hold no credential for the Envoy listener")
}

func (r *Runtime) awaitingPodRound(l *launch, pod *corev1.Pod, missing string) error {
	return fmt.Errorf("launch %s: %w", l.spec.Claim, &runtime.AwaitingPodRound{
		Pod:    r.locatorFor(l.spec.Claim, l.spec.Role, pod.UID, l.spec.Generation),
		Reason: fmt.Sprintf("pod %s carries no exchange identity and %s; its update round replaces it", l.name, missing),
	})
}

func (r *Runtime) stopIssuedChild(ctx context.Context, token claim.Token, podUID string, generation uint64, startErr error) error {
	var refused launcherconn.StartRefusal
	if errors.As(startErr, &refused) {
		return nil
	}
	stopping, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.bootTimeout+r.terminationGrace)
	defer cancel()
	awaiting, endAwait := context.WithCancel(stopping)
	defer endAwait()
	if closed := r.launchersClosed; closed != nil {
		go func() {
			select {
			case <-closed:
				endAwait()
			case <-awaiting.Done():
			}
		}()
	}
	if err := r.launchers.StopAwaiting(awaiting, stopping, token, podUID, r.stopFrame(generation)); err != nil {
		return fmt.Errorf("stop generation %d, which its unanswered Start may have begun: %w", generation, err)
	}
	return nil
}

func (r *Runtime) retryIssuedStop(token claim.Token, name, uid string, generation uint64) func(context.Context) error {
	return func(ctx context.Context) error {
		stopping, cancel := context.WithTimeout(ctx, r.bootTimeout+r.terminationGrace)
		defer cancel()
		if _, connected := r.launchers.State(token, uid); !connected {
			current, err := r.kube.CoreV1().Pods(r.namespace).Get(stopping, name, metav1.GetOptions{})
			if fault.Kubernetes(fault.KubePodGet, err).Class == fault.Gone {
				return nil
			}
			if err != nil {
				return err
			}
			if string(current.UID) != uid || terminal(current) {
				return nil
			}
		}
		stop := r.stopFrame(generation)
		stop.ID += "-" + uuid.NewString()
		return r.launchers.Stop(stopping, token, uid, stop)
	}
}

func boundRanOut(parent, bounded context.Context, bound time.Duration, err error) error {
	if bounded.Err() != nil && parent.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w (the launch try's bound of %s ran out)", err, bound)
	}
	return err
}

func relaunchCalls(roles int) int { return relaunchPodCalls + relaunchRoleCalls*roles }

const (
	relaunchPodCalls     = 36 + cacheEnsureCalls
	relaunchRoleCalls    = 9
	cacheEnsureCalls     = 15
	launchWriteBackTries = 2
)

func launchBound(bootTimeout, startBound, provisionBound, terminationGrace time.Duration, roles int) time.Duration {
	waits := 3*bootTimeout + cacheWaits(bootTimeout) + launcherBackstop(startBound, bootTimeout, provisionBound) + terminationGrace
	return waits + time.Duration(relaunchCalls(roles))*apiTimeout
}

func (r *Runtime) tryBound(l launch) time.Duration {
	roles := l.kind.roles(r.issueRoles)
	extra := 0
	for _, slot := range l.roles {
		if !slices.Contains(roles, slot) {
			extra++
		}
	}
	bound := r.launchBound + time.Duration(relaunchRoleCalls*extra)*apiTimeout
	if _, issue := l.kind.(issuePod); issue && !keptVolume(l.kind, r.sandboxConfig.MicroVM, false) {
		if l.spec.KeepIssueVolume || r.storedScopedVolume(l.name) {
			return bound + r.startBoundFor(true) - r.bootTimeout
		}
	}
	if l.blockWork() != nil {
		return bound + 2*workDiskSeedDeadline
	}
	// An existing Sandbox keeps its template when the selection is turned off.
	if s, err := r.storedSandbox(l.name); err == nil && s != nil {
		bound += 2 * workDiskSeedAllowance(&s.Spec.PodTemplate.Spec)
	}
	return bound
}

func (r *Runtime) storedScopedVolume(name string) bool {
	stored, _ := r.storedObject(name)
	return storedOwnsScopedVolume(stored)
}

func cacheWaits(bootTimeout time.Duration) time.Duration {
	return 2*bootTimeout + time.Duration(cacheEnsureCalls)*apiTimeout + 2*bootTimeout + bootTimeout
}

func launcherBackstop(start, boot, bound time.Duration) time.Duration {
	return start + boot + bound + 2*recheckInterval
}

func (r *Runtime) startBound(s *sandbox) time.Duration {
	return r.startBoundFor(ownsKeptVolume(s)) + workDiskSeedAllowance(&s.Spec.PodTemplate.Spec)
}

func (r *Runtime) startBoundFor(keptVolume bool) time.Duration {
	if keptVolume {
		return max(r.bootTimeout, r.keptVolumeBound)
	}
	return r.bootTimeout
}

func (r *Runtime) awaitRoleLauncher(ctx context.Context, loc runtime.Locator, s *sandbox, role claim.Role, diagnoseInit bool) (bool, time.Time, error) {
	start := r.startBound(s)
	provisionBound := r.ProvisionBound() + workDiskSeedAllowance(&s.Spec.PodTemplate.Spec)
	keptVolume := ownsKeptVolume(s)
	what := "role launcher " + string(loc.Claim)
	began := r.clock.Now()
	deadline := began.Add(start)
	var first time.Time
	ended := false
	unserved := ""
	backstop := launcherBackstop(start, r.bootTimeout, provisionBound)
	err := r.awaitChange(ctx, backstop, what, true, func(ctx context.Context) (bool, error) {
		view, err := r.view(loc.Sandbox.Name)
		if fault.Kubernetes(fault.KubeResend, err).RecognizedTransient() && r.clock.Now().Before(deadline) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if view.pod == nil || string(view.pod.UID) != loc.Sandbox.PodUID {
			ended = true
			return true, nil
		}
		initName, initExit := failedInit(view.pod)
		if initExit != nil && diagnoseInit && view.pod.DeletionTimestamp == nil {
			detail, _ := r.ended(ctx, view, loc.Sandbox.Container, role, initName, initExit)
			return false, errors.New(detail)
		}
		if terminal(view.pod) || initExit != nil {
			ended = true
			return true, nil
		}
		if blocked := r.keptPodBlocked(view.pod); blocked != "" {
			return false, errors.New(blocked)
		}
		if r.frozen(view.pod) {
			return false, fmt.Errorf("the launcher of its pod %s on node %s no longer answers", view.pod.Name, view.pod.Spec.NodeName)
		}
		if _, ready := r.launchers.State(loc.Claim, loc.Sandbox.PodUID); ready {
			return true, nil
		}
		now := r.clock.Now()
		if !now.Before(deadline) {
			fetching := r.stillFetching(r.sinceGuestBoot(view.pod))
			if fetching != "" && unserved != "" {
				fetching += "; the wait gave the pod no more time once that cache " + unserved
			}
			return false, fmt.Errorf("timed out after %s waiting for %s%s", deadline.Sub(began), what, fetching)
		}
		if provisioning(r.sinceGuestBoot(view.pod)) {
			if first.IsZero() {
				first = now
			}
			if !keptVolume {
				unserved = r.cacheWontServe(r.fillWaitOf(view.pod), r.now(), unserved)
			}
			if unserved == "" {
				deadline = launcherDeadline(first, now, r.bootTimeout, provisionBound)
			}
		}
		return false, nil
	})
	return ended, deadline, err
}

const cacheSeenFailing = "was seen failing"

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

func launcherDeadline(first, last time.Time, boot, bound time.Duration) time.Time {
	deadline := last.Add(boot)
	if limit := first.Add(boot + bound); deadline.After(limit) {
		return limit
	}
	return deadline
}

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

func (r *Runtime) suspendFailedLaunch(ctx context.Context, token claim.Token, s *sandbox, guarded bool) {
	suspending, cancel := call(context.WithoutCancel(ctx))
	defer cancel()
	sent := *s
	sent.Spec.OperatingMode = modeRunning
	if _, err := r.suspendOver(suspending, &sent, r.storedPod(s.Name), daemonEnd{storeOnly: true}, guarded); err != nil {
		r.log.Error("sandbox runtime: could not suspend the sandbox of a failed launch", "claim", token, "err", err)
	}
}

func (r *Runtime) ensureSandbox(ctx context.Context, l launch) (*sandbox, error) {
	if err := r.refuseLeftTree(ctx, l); err != nil {
		return nil, err
	}
	deadline := r.clock.Now().Add(r.bootTimeout)
	var refused error
	var refusedAt string
	var unanswered, lost bool
	var release func()
	settle := func() {
		if release != nil {
			release()
			release = nil
		}
	}
	defer settle()
	defer func() {
		if lost {
			r.reserveKept(l)
		}
	}()
	overloaded := 0
	tree := r.labels(l)[labelTree]
	for {
		u, err := r.sandboxClient().Get(ctx, l.name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
			// An adopted warm pod that is gone is not made again under its name: the launch's
			// next try names the issue's own Sandbox (sandboxOf), which it makes.
			if strings.HasPrefix(l.name, poolNamePrefix) {
				return nil, adoptedGuestGone(l.name)
			}
			if err := l.checkIssueVolume(nil); err != nil {
				return nil, err
			}
			if release == nil {
				l.keptLimited, l.keptRefusal = false, nil
				if release, err = r.keptCreateTurn(ctx, &l, nil); err != nil {
					return nil, err
				}
			}
			created, err := r.createSandbox(ctx, l)
			if err == nil {
				lost = false
				settle()
				r.tellKeptRefusal(ctx, l.spec.Issue, created)
				return created, nil
			}
			lost = lost || createMayLand(err)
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
		lost = false
		settle()
		if unanswered {
			r.foundCreated(l.name)
			unanswered = false
		}
		s, err := decodeSandbox(u)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(l.name, poolNamePrefix) && s.Labels[labelIssue] != labelValue(l.spec.Issue) {
			return nil, adoptedGuestGone(l.name)
		}
		if s.Labels[labelProject] != r.project {
			return nil, fmt.Errorf("sandbox %s exists but is not project %s's (%s=%q)", l.name, r.project, labelProject, s.Labels[labelProject])
		}
		if err := r.confirmGuest(ctx, s, l.spec.Issue); err != nil {
			return nil, err
		}
		if (s.rebuildingGuest() || s.issuedGuest()) && s.Labels[labelTree] != tree {
			return nil, runtime.ErrSiblingInUse
		}
		if s.Labels[labelPool] == poolGuest {
			if err := r.checkIssueOwner(ctx, s, l.spec.Issue); err != nil {
				return nil, guestFailure(err)
			}
		}
		r.tellKeptRefusal(ctx, l.spec.Issue, s)
		if err := l.checkIssueVolume(s); err != nil {
			return nil, err
		}
		if err := r.checkScopedDisk(s); err != nil {
			return nil, err
		}
		if s.DeletionTimestamp == nil {
			if s.Labels[labelTree] == tree {
				return s, nil
			}
			// A warm pod its issue adopted carries no tree until its first launch writes it, in a
			// patch of the tree label alone that ends no pod: no tree's role ran there before. A
			// warm pod that refuses that label holds no data of the issue, so it is deleted rather
			// than tried again by each launch.
			if s.Labels[labelPool] == poolGuest && s.Labels[labelTree] == "" && s.Labels[labelIssue] == labelValue(l.spec.Issue) {
				labelled, err := r.patch(ctx, s, treeLabelOps(s, l.spec.Tree)...)
				if err == nil {
					return labelled, nil
				}
				if !patchRefused(err) {
					return nil, fmt.Errorf("label the warm pod %s the issue adopted for tree %s: %w", l.name, tree, err)
				}
				refusal := fmt.Errorf("the warm pod %s the issue adopted refused its label for tree %s: %w", l.name, tree, err)
				if err := r.deleteSandbox(ctx, u); err != nil {
					return nil, fmt.Errorf("%w; deleting it failed: %w", refusal, err)
				}
				r.forgetAdoption(labelValue(l.spec.Issue), s.UID)
				r.log.Info("sandbox runtime: deleted a warm pod its issue adopted that refused its tree label",
					"sandbox", l.name, "uid", s.UID, "issue", l.spec.Issue, "tree", tree, "err", err)
				return nil, fmt.Errorf("%w; it is deleted, and the next try takes another warm pod or makes the issue's own Sandbox", refusal)
			}
			if refused != nil && s.ResourceVersion == refusedAt {
				return nil, fmt.Errorf("relabel sandbox %s for tree %s: %w", l.name, tree, refused)
			}
			ops := treeLabelOps(s, l.spec.Tree)
			home, held, _, err := r.sandboxHome(ctx, l.spec.Issue, s.Labels[labelTree])
			if err != nil {
				return nil, fmt.Errorf("sandbox %s, made for tree %s: %w", l.name, s.Labels[labelTree], err)
			}
			if home != "" && home != l.spec.Tree {
				return nil, r.launchOfLeftTree(ctx, l, home)
			}
			// A role of the issue that still runs in the tree on the label holds the Sandbox: the launch waits, and
			// a later read relabels it and keeps its pod once that role has stopped. Only a Sandbox with no home
			// ends its pod here.
			if home == l.spec.Tree && held != "" && s.mode() != modeSuspended {
				return nil, fmt.Errorf("%w: sandbox %s, made for tree %s, does not fit this launch of tree %s and still runs roles (%s); it is relabelled once they stop",
					runtime.ErrPreviousTreeInUse, l.name, s.Labels[labelTree], tree, held)
			}
			endsPod := s.mode() != modeSuspended && home != l.spec.Tree
			if endsPod {
				if l.spec.WaitForPodRound {
					pod, err := r.pinnedIssuePod(ctx, s)
					if err != nil {
						return nil, err
					}
					if pod != nil && !terminal(pod) {
						return nil, r.awaitingPodRound(&l, pod, "the sandbox still holds the previous tree's pod")
					}
				}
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
						return nil, fmt.Errorf("%w: %v", runtime.ErrPreviousTreeInUse, conflict)
					}
					return nil, conflict
				}
				if pod := r.storedPod(s.Name); r.livePod(s, pod) {
					if err := r.awaitsReports(l.spec, pod); err != nil {
						return nil, err
					}
				}
				reading, cancel := call(ctx)
				pod, err := r.apiPod(reading, s.Name)
				cancel()
				if err != nil {
					return nil, err
				}
				if r.selectedHarnessKeepsLivePod(l, s, pod, nil) {
					return nil, fmt.Errorf("relabel sandbox %s: %w", l.name, runtime.ErrSiblingInUse)
				}
				if ownsScopedVolume(s) {
					if err := r.checkScopedDisplacementCache(ctx, l, s, pod); err != nil {
						return nil, err
					}
				}
				r.meanToEndPodOf(ctx, s, "the daemon suspended the pod's sandbox to relabel it for its issue's new tree")
				ops = append(ops, suspendedMode)
			}
			r.log.Info("sandbox runtime: relabelling a sandbox for its issue's new tree, keeping the Sandbox",
				"sandbox", l.name, "uid", s.UID, "tree", s.Labels[labelTree], "for", tree, "operatingMode", s.mode())
			relabelled, err := r.patch(ctx, s, ops...)
			if fault.Kubernetes(fault.KubeSandboxPatch, err).RecognizedTransient() && r.clock.Now().Before(deadline) {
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

func (r *Runtime) refuseLeftTree(ctx context.Context, l launch) error {
	if _, controller := l.kind.(controllerPod); controller {
		return nil
	}
	home, err := r.store.IssueSandboxHome(ctx, r.project, l.spec.Issue)
	if err != nil {
		return fmt.Errorf("sandbox %s for tree %s: %w", l.name, l.spec.Tree, err)
	}
	if home == "" || home == l.spec.Tree {
		return nil
	}
	return r.launchOfLeftTree(ctx, l, home)
}

func (r *Runtime) launchOfLeftTree(ctx context.Context, l launch, home string) error {
	if home == l.spec.Issue {
		live, err := r.store.TreeLive(ctx, r.project, home)
		if err != nil {
			return fmt.Errorf("sandbox %s, made for tree %s: %w", l.name, home, err)
		}
		if !live {
			return fmt.Errorf("%w: sandbox %s stays with tree %s, which its issue waits to enter; a launch of tree %s waits until that wait ends",
				runtime.ErrPreviousTreeInUse, l.name, home, l.spec.Tree)
		}
	}
	return fmt.Errorf("%w: sandbox %s stays with tree %s, which its issue is in; a launch of tree %s does not take it back",
		runtime.ErrLaunchOfLeftTree, l.name, home, l.spec.Tree)
}

func (l launch) checkIssueVolume(s *sandbox) error {
	if l.spec.KeepIssueVolume && s != nil && !ownsScopedVolume(s) {
		return errors.New("the existing Sandbox does not own a kept issue volume for scoped retention")
	}
	if l.spec.KeepIssueVolume || s != nil && ownsScopedVolume(s) {
		if l.microVM == nil || l.virtual != nil && s == nil {
			return errors.New("a kept issue volume requires a non-virtual microVM")
		}
	}
	if l.runsCodexBridge() && l.virtual != nil && (s == nil || !ownsKeptVolume(s)) {
		return errCodexVolume
	}
	return nil
}

type sandboxReplacement string

const (
	replacedFromPreviousRelease sandboxReplacement = "a Sandbox of the release before the pod-owned disk"
	replacedToKeepVolume        sandboxReplacement = "the launch now keeps a volume"
	replacedToKeepNone          sandboxReplacement = "the launch now keeps no volume"
	replacedForVolumeChange     sandboxReplacement = "the volume's class, size or access modes changed"
)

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

func (r *Runtime) checkScopedDisk(s *sandbox) error {
	if !ownsScopedVolume(s) {
		return nil
	}
	disks := IssueDisks{Sandbox: r.sandboxConfig, StorageClass: r.storageClass, Volume: r.volumeSize}
	want := disks.templatesFor(r.project, s.Labels[labelIssue], false, true)
	if change := diskShapeChange(s.Spec.VolumeClaimTemplates, want); change != "" {
		return fmt.Errorf("preserve the issue's kept volume: %w (%s)", runtime.ErrScopedVolumeIncompatible, change)
	}
	return nil
}

func (r *Runtime) supersededDisk(s *sandbox, l launch) sandboxReplacement {
	if _, issue := l.kind.(issuePod); !issue {
		return ""
	}
	want, _ := l.kind.disk(r, l)
	return diskShapeChange(s.Spec.VolumeClaimTemplates, want)
}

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

func sameClaimTemplate(a, b volumeClaimTemplate) bool {
	return a.Metadata.Name == b.Metadata.Name &&
		a.Metadata.Labels[labelVolume] == b.Metadata.Labels[labelVolume] &&
		storageClassOf(a.Spec) == storageClassOf(b.Spec) &&
		a.Spec.Resources.Requests.Storage().Cmp(*b.Spec.Resources.Requests.Storage()) == 0 &&
		sameAccessModes(a.Spec.AccessModes, b.Spec.AccessModes)
}

func sameBuiltTemplate(built, stored podTemplate) bool {
	a, aok := unmarkedTemplate(built)
	b, bok := unmarkedTemplate(stored)
	return aok && bok && equality.Semantic.DeepEqual(a, b)
}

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

func storageClassOf(spec corev1.PersistentVolumeClaimSpec) string {
	if spec.StorageClassName == nil {
		return ""
	}
	return *spec.StorageClassName
}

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

func (r *Runtime) replaceSupersededSandbox(ctx context.Context, l launch, s *sandbox, reason sandboxReplacement) (*sandbox, error) {
	release, err := r.keptCreateTurn(ctx, &l, s)
	if err != nil {
		return nil, err
	}
	defer release()
	lost := false
	defer func() {
		if lost {
			r.reserveKept(l)
		}
	}()
	r.log.Info("sandbox runtime: replacing the issue's Sandbox, with any volume claim it owns",
		"issue", l.spec.Issue, "sandbox", l.name, "uid", s.UID, "claim", IssueClaimName(l.spec.Claim), "reason", string(reason))
	if named := s.Annotations[displacedAnnotation]; named != "" {
		r.strand(l.name, named)
	}
	if _, err := r.deleteStoredSandbox(ctx, s, nil); err != nil {
		return nil, err
	}
	deadline := r.clock.Now().Add(r.bootTimeout)
	overloaded := 0
	for {
		created, err := r.createSandbox(ctx, l)
		if err == nil {
			lost = false
			r.tellKeptRefusal(ctx, l.spec.Issue, created)
			return created, nil
		}
		lost = lost || createMayLand(err)
		if err := r.followCreate(ctx, l, err, &overloaded, deadline); err != nil {
			return nil, fmt.Errorf("create sandbox %s: %w", l.name, err)
		}
		found, ok, err := r.readMarkSandbox(ctx, l.name)
		if err != nil {
			return nil, dueMark(l, "", fmt.Errorf("read sandbox %s by its name after its create: %w", l.name, err))
		}
		switch gone := r.markGone(found, ok, ""); {
		case gone == "":
			lost = false
			r.foundCreated(l.name)
			r.tellKeptRefusal(ctx, l.spec.Issue, found)
			return found, nil
		case ok:
			return nil, dueMark(l, "", fmt.Errorf("sandbox %s, read by its name after its create, is %s", l.name, gone))
		}
	}
}

func (r *Runtime) createSandbox(ctx context.Context, l launch) (*sandbox, error) {
	if err := r.releaseHolds("create sandbox " + l.name); err != nil {
		return nil, err
	}
	want, err := r.readGatewayMark(ctx, &l)
	if err != nil {
		return nil, err
	}
	if l.blockWork() != nil {
		l.workDiskNonce = uuid.NewString()
	}
	manifest := r.sandboxManifest(l)
	held, _ := r.strandedPod(l.name)
	if held != "" {
		if manifest.Annotations == nil {
			manifest.Annotations = map[string]string{}
		}
		manifest.Annotations[displacedAnnotation] = held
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

type createAnswer struct{ err error }

func (a *createAnswer) Error() string { return a.err.Error() }
func (a *createAnswer) Unwrap() error { return a.err }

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

func (r *Runtime) takeLostCreate(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	found := r.lostCreates[name]
	delete(r.lostCreates, name)
	return found
}

func (r *Runtime) readGatewayMark(ctx context.Context, l *launch) (markWant, error) {
	want, err := r.launchWant(ctx, *l)
	if err != nil {
		return markWant{}, err
	}
	l.gatewayMark = gatewayMark{high: want.high(), seq: want.counter()}
	return want, nil
}

func (r *Runtime) launchWant(ctx context.Context, l launch) (markWant, error) {
	if _, controller := l.kind.(controllerPod); controller {
		return r.controllerWant()
	}
	return r.issueWant(ctx, l.spec.Issue)
}

func launchTarget(l launch, uid types.UID) runtime.GatewayClassTarget {
	if _, controller := l.kind.(controllerPod); controller {
		return runtime.GatewayClassTarget{Controller: true, SandboxUID: string(uid)}
	}
	return runtime.GatewayClassTarget{Issue: l.spec.Issue, SandboxUID: string(uid)}
}

type markDue struct {
	target runtime.GatewayClassTarget
	err    error
	told   bool
}

func (e *markDue) Error() string { return e.err.Error() }
func (e *markDue) Unwrap() error { return e.err }

func dueMark(l launch, uid types.UID, err error) error {
	return &markDue{target: launchTarget(l, uid), err: err}
}

func dueAfter(l launch, uid types.UID, due, err error) error {
	if due != nil && !errors.Is(err, errLaunchSandboxGone) {
		return dueMark(l, uid, err)
	}
	return err
}

func (r *Runtime) holdLaunch(ctx context.Context, hook func(context.Context, runtime.GatewayClassTarget), l launch, s *sandbox) {
	if hook != nil {
		hook(ctx, launchTarget(l, s.UID))
	}
}

var errLaunchSandboxGone = errors.New("the launch's Sandbox is gone")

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

func (r *Runtime) waitOverloaded(ctx context.Context, nth int) error {
	wait := backoff.Wait(r.busyBackoff, nth)
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Add(wait).Before(deadline) {
		return fmt.Errorf("the try's bound leaves no room for the backoff of %s after an overloaded answer", wait)
	}
	return backoff.Sleep(ctx, wait)
}

func templateWrite(m templateMark, decision markWrite) markWrite {
	switch decision.op {
	case markSet:
		return decision
	case markRemove:
		return markWrite{op: markSet}
	}
	return markWrite{op: markSet, high: m.high(), seq: max(m.seq, 0)}
}

func (r *Runtime) writeLaunchTemplate(ctx context.Context, l *launch, s *sandbox) error {
	overloaded := 0
	var built *podTemplate
	var fenced *sandbox
	var due error
	if l.blockWork() != nil {
		l.workDiskNonce = uuid.NewString()
	}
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
		ops := markFence(read, m, decision.op == markRemove)
		if l.guestSecrets != nil {
			if l.guestSecrets.receipt("") == "" {
				return runtime.ErrSiblingInUse
			}
			if err := r.checkGuestProvision(ctx, s, *l); err != nil {
				return guestFailure(err)
			}
			ops = append(ops, jsonPatchOp{Op: "test", Path: guestProgressPath(), Value: s.Annotations[launcherImageAnnotation]},
				jsonPatchOp{Op: "remove", Path: guestProgressPath()}, jsonPatchOp{Op: "replace", Path: "/metadata/annotations/" + labelPatchEscape.Replace(guestRebuild), Value: l.guestSecrets.receipt("")}, jsonPatchOp{Op: "remove", Path: "/metadata/annotations/" + labelPatchEscape.Replace(guestConfirmed)})
		}
		_, err = r.sendMark(ctx, read, append(ops, jsonPatchOp{Op: "add", Path: "/spec/podTemplate", Value: template}))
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

func (r *Runtime) setLaunchRunning(ctx context.Context, l launch, last *sandbox, want markWant) (*sandbox, error) {
	settled, fence := markOf(last), last
	var due error
	backs, backFenced := 0, false
	for {
		if !backFenced {
			patched, err := resend(ctx, r, "patch sandboxes "+last.Name, func() (*sandbox, error) {
				if l.guestSecrets != nil {
					if err := r.checkGuestProvision(ctx, fence, l); err != nil {
						return nil, guestFailure(err)
					}
				}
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
				return nil, &markDue{target: launchTarget(l, last.UID), err: due, told: true}
			}
			return nil, due
		}
		now := markOf(read)
		if now.seq > settled.seq || (now.seq == settled.seq && now.labelled == settled.labelled && now.label == settled.label) {
			settled, fence, due, backFenced = now, read, nil, false
			continue
		}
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

func runningOps(s *sandbox, m templateMark) []jsonPatchOp {
	ops := markFence(s, m, false)
	if m.high() {
		ops = append(ops, jsonPatchOp{Op: "test", Path: markLabelPath, Value: gatewayClassHigh})
	}
	return append(ops, jsonPatchOp{Op: "add", Path: "/spec/operatingMode", Value: modeRunning})
}

func (r *Runtime) strand(name, uid string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stranded[name] = uid
	r.strandedGen++
}

func (r *Runtime) strandedPod(name string) (string, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stranded[name], r.strandedGen
}

func (r *Runtime) unstrand(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.stranded, name)
	r.strandedGen++
}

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
			LauncherTokenFile:                 []byte(token),
			GitHubDefaultKey:                  []byte(bundle.Default),
			GitHubPairsKey:                    []byte(ghconfig.RenderPairs(bundle.Pairs)),
			earlierPodsPrepushRepositoriesKey: {},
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
			l.gitHubOwners = bundle.InstallationOwners
		}
		meta.Annotations[launchedRoleAnnotation] = launched
		written := bundle.Dirs[bundle.Default]
		if role != claim.RoleController {
			meta.Annotations[builtAppAnnotation] = written.App
		}
		if err := r.writeLaunchSecret(ctx, l, corev1.Secret{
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
		r.log.Info("sandbox runtime: github credential written", "sandbox", s.Name, "role", role, "app", written.App,
			"expiresAt", written.ExpiresAt, "dirs", l.gitHubDirs[role])
	}
	return nil
}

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

func (r *Runtime) secretMeta(s *sandbox, l launch, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name: name, Namespace: r.namespace, Labels: r.labels(l), Annotations: l.kind.secretAnnotations(l),
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox", Name: s.Name, UID: s.UID,
		}},
	}
}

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
	if strings.HasPrefix(want.Name, poolNamePrefix) && want.Annotations[annotationIssue] != "" {
		if held := r.releaseHolds("write assigned credentials"); held != nil {
			return held
		}
	}
	switch {
	case fault.Kubernetes(fault.KubeSecretGet, err).Class == fault.Gone:
		_, err = secrets.Create(ctx, &want, metav1.CreateOptions{})
		return err
	case err != nil:
		return err
	case strings.HasPrefix(want.Name, poolNamePrefix) && want.Annotations[annotationIssue] != "" && (!ownedBySandbox(existing.OwnerReferences, want.OwnerReferences[0].UID) || existing.Annotations[annotationIssue] != want.Annotations[annotationIssue]):
		return runtime.ErrSiblingInUse
	case ownedBySandbox(existing.OwnerReferences, want.OwnerReferences[0].UID):
		if want.Name == secretName(want.OwnerReferences[0].Name) && strings.HasPrefix(want.Name, poolNamePrefix) {
			delete(existing.Annotations, adoptionRecordAnnotation)
		}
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

func (r *Runtime) lockPod(ctx context.Context, sandbox string) (func(), error) {
	return r.takeTurn(ctx, r.podTurns, sandbox)
}

func (r *Runtime) turnHeld(sandbox string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.podTurns[sandbox]) != 0
}

func (r *Runtime) tryLockPod(sandbox string) (func(), bool) {
	turn := r.turnOf(r.podTurns, sandbox)
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, true
	default:
		return nil, false
	}
}

func (r *Runtime) takeTurn(ctx context.Context, turns map[string]chan struct{}, key string) (func(), error) {
	turn := r.turnOf(turns, key)
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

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

type jsonPatchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

var labelPatchEscape = strings.NewReplacer("~", "~0", "/", "~1")

func labelPatchPath(key string) string {
	return "/metadata/labels/" + labelPatchEscape.Replace(key)
}

const (
	displacedAnnotation      = "legion.dev/displaced-pod"
	roundDisplacedAnnotation = "legion.dev/round-displaced-pod"
)

const (
	endedPodAnnotation    = "legion.dev/ended-pod"
	frozenPodAnnotation   = "legion.dev/frozen-pod"
	endedPodEndAnnotation = "legion.dev/ended-pod-end"
)

type replacementKind bool

const (
	launchReplacement replacementKind = false
	roundReplacement  replacementKind = true
)

func (r *Runtime) suspendDisplacing(ctx context.Context, s *sandbox, pod *corev1.Pod, kind replacementKind) (*sandbox, error) {
	return r.suspendOver(ctx, s, pod, displacement{uid: pod.UID, kind: kind}, false)
}

func displacing(uid types.UID, kind replacementKind) map[string]*string {
	displaced := string(uid)
	annotations := map[string]*string{displacedAnnotation: &displaced}
	if kind == roundReplacement {
		annotations[roundDisplacedAnnotation] = &displaced
	}
	return annotations
}

type suspensionNames interface {
	meanToEnd(ctx context.Context, r *Runtime, s *sandbox)
	annotations() map[string]*string
}

type displacement struct {
	uid  types.UID
	kind replacementKind
}

func (d displacement) meanToEnd(_ context.Context, r *Runtime, _ *sandbox) {
	act := "a launch replaced the pod"
	if d.kind == roundReplacement {
		act = "an update round replaced the pod"
	}
	r.meanToEndPod(string(d.uid), act)
}

func (d displacement) annotations() map[string]*string { return displacing(d.uid, d.kind) }

type ownEnd struct {
	uid types.UID
	end string
}

func (ownEnd) meanToEnd(context.Context, *Runtime, *sandbox) {}

func (e ownEnd) annotations() map[string]*string {
	ended, end := string(e.uid), e.end
	return map[string]*string{endedPodAnnotation: &ended, endedPodEndAnnotation: &end}
}

type daemonEnd struct {
	storeOnly              bool
	issueSuspensionReceipt string
}

func (e daemonEnd) meanToEnd(ctx context.Context, r *Runtime, s *sandbox) {
	if e.storeOnly {
		r.meanToEndStoredPodOf(s, daemonSuspendedAct)
		return
	}
	r.meanToEndPodOf(ctx, s, daemonSuspendedAct)
}

func (e daemonEnd) annotations() map[string]*string {
	if e.issueSuspensionReceipt != "" {
		return map[string]*string{issueSuspensionReceiptAnnotation: &e.issueSuspensionReceipt}
	}
	return map[string]*string{}
}

func suspensionEnd(s *sandbox, pod *corev1.Pod) suspensionNames {
	if ownedBy(pod, s.UID) {
		if end := runtime.PodEnd(pod.Status.Reason, pod.Status.Message); end != "" {
			return ownEnd{uid: pod.UID, end: end}
		}
	}
	return daemonEnd{}
}

func (r *Runtime) suspendOver(ctx context.Context, s *sandbox, pod *corev1.Pod, names suspensionNames, guarded bool) (*sandbox, error) {
	annotations := names.annotations()
	if ownsScopedVolume(s) {
		if _, marked := s.Annotations[volumeResetAnnotation]; marked {
			annotations[volumeResetAnnotation] = nil
		}
	} else if fault := volumeFault(s, pod); fault != "" {
		annotations[volumeResetAnnotation] = &fault
	}
	if s.mode() != modeSuspended {
		if !guarded {
			names.meanToEnd(ctx, r, s)
			if len(annotations) == 0 {
				return r.sendSuspended(ctx, s)
			}
			return r.suspendAnnotating(ctx, s, annotations)
		}
		patched, err := r.mergePatch(ctx, s, modeSuspended, annotations, true)
		if err != nil {
			return nil, err
		}
		if _, daemon := names.(daemonEnd); daemon {
			if ownedBy(pod, s.UID) {
				r.meanToEndPod(string(pod.UID), daemonSuspendedAct)
			}
		} else {
			names.meanToEnd(ctx, r, s)
		}
		return patched, nil
	}
	for key, value := range annotations {
		if held, carried := s.Annotations[key]; carried && value != nil && held == *value {
			delete(annotations, key)
		}
	}
	if len(annotations) == 0 {
		return s, nil
	}
	return r.mergePatch(ctx, s, "", annotations, guarded)
}

func (r *Runtime) suspendAnnotating(ctx context.Context, s *sandbox, annotations map[string]*string) (*sandbox, error) {
	return r.mergePatch(ctx, s, modeSuspended, annotations, false)
}

func (r *Runtime) annotate(ctx context.Context, s *sandbox, annotations map[string]*string) (*sandbox, error) {
	return r.mergePatch(ctx, s, "", annotations, false)
}

func (r *Runtime) mergePatch(ctx context.Context, s *sandbox, mode string, annotations map[string]*string, guarded bool) (*sandbox, error) {
	metadata := map[string]any{"uid": string(s.UID), "annotations": annotations}
	_, recordsSuspension := annotations[issueSuspensionReceiptAnnotation]
	if guarded || recordsSuspension {
		metadata["resourceVersion"] = s.ResourceVersion
	}
	patch := map[string]any{"metadata": metadata}
	if mode != "" {
		patch["spec"] = map[string]any{"operatingMode": mode}
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return nil, err
	}
	patched, err := r.sandboxClient().Patch(ctx, s.Name, types.MergePatchType, body, metav1.PatchOptions{})
	if guarded && apierrors.IsConflict(err) {
		err = errors.Join(runtime.ErrTaskPodHeld, err)
	}
	if err != nil {
		return nil, err
	}
	return decodeSandbox(patched)
}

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

func adoptedGuestGone(name string) error {
	return fmt.Errorf("the warm pod %s the issue adopted is gone; the next try makes the issue's own Sandbox", name)
}

func treeLabelOps(s *sandbox, tree string) []jsonPatchOp {
	return []jsonPatchOp{
		{Op: "test", Path: "/metadata/resourceVersion", Value: s.ResourceVersion},
		{Op: "add", Path: labelPatchPath(labelTree), Value: labelValue(tree)},
	}
}

func sandboxPatchBody(uid types.UID, ops []jsonPatchOp) ([]byte, error) {
	return json.Marshal(append([]jsonPatchOp{{Op: "test", Path: "/metadata/uid", Value: string(uid)}}, ops...))
}
