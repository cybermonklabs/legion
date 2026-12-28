package sandbox

import (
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
	return r.relaunch(ctx, prev, spec)
}

func (r *Runtime) relaunch(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (locator runtime.Locator, failed error) {
	ctx = launching(ctx)
	l, err := r.prepare(spec)
	if err != nil {
		return runtime.Locator{}, err
	}
	if !spec.KeepIssueVolume {
		r.forget(spec.Claim)
	}
	release, holds, err := r.holdPod(ctx, l.name)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("launch %s: take its pod's launch turn: %w", spec.Claim, err)
	}
	defer func() { release() }()
	// A launch that waited for its issue's own Sandbox's turn while another launch of the issue
	// adopted a warm pod launches into that warm pod, under the warm pod's turn, which the adopting
	// launch held until its end.
	if adopted := r.sandboxOf(spec.Claim); adopted != l.name {
		release()
		l.name = adopted
		if release, holds, err = r.holdPod(ctx, l.name); err != nil {
			release = func() {}
			return runtime.Locator{}, fmt.Errorf("launch %s: take its warm pod's launch turn: %w", spec.Claim, err)
		}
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
		failed = appauth.LaunchFailure(tellDue(failed))
	}()
	fail := func(step string, err error) (runtime.Locator, error) {
		return runtime.Locator{}, fmt.Errorf("launch %s: %s: %w", spec.Claim, step, boundRanOut(ctx, bounded, tryBound, tellDue(err)))
	}
	// A new issue of a repository the virtual block keeps warm pods of takes a ready one, which
	// this launch then holds the turn of, rather than making its own (adoptGuest).
	guestRelease, err := r.adoptGuest(bounded, &l)
	if err != nil {
		return fail("adopt a warm pod", err)
	}
	if guestRelease != nil {
		defer guestRelease()
	}
	if err := r.roundFenceHolds(bounded, spec, l); err != nil {
		return runtime.Locator{}, err
	}
	s, err := r.ensureSandbox(bounded, l)
	if err != nil {
		return fail("ensure its sandbox", err)
	}
	if spec.KeepIssueVolume {
		r.forget(spec.Claim)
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
	if r.takeLostCreate(l.name) {
		lostCreate = s.UID
	}
	pod := r.storedPod(s.Name)
	liveness := r.podLiveness(pod, s.UID, s.mode() == modeSuspended, ownsKeptVolume(s))
	live := liveness.live
	if live && liveness.stuck {
		r.log.Warn("sandbox runtime: replacing a pod older than its start bound that its node has not made ready to start its containers",
			"pod", pod.Name, "uid", pod.UID, "node", pod.Spec.NodeName, "notStartedFor", liveness.unstarted.Round(time.Second),
			"scheduledFor", liveness.scheduledFor.Round(time.Second), "startBound", liveness.bound, "claim", spec.Claim)
		live = false
	}
	// The live pod of a warm pod its issue adopted is kept and given the issue's secrets over its
	// pool launcher's connection on every launch into it (completeAdoption). One whose adoption
	// cannot be completed — its pool launcher gone, its provision refused — is replaced, as a pod
	// whose init failed is, by an issue pod of the launch's own shape in the same Sandbox, which the
	// issue keeps; a launch whose own bound or caller ended is failed instead.
	guest := live && poolGuestSpec(pod.Spec)
	if guest {
		if err := r.checkCodexPodIdentity(l, pod); err != nil {
			return runtime.Locator{}, err
		}
		if err := r.completeAdoption(bounded, &l, s, pod); err != nil {
			if bounded.Err() != nil {
				return fail("complete its warm pod's adoption", err)
			}
			r.log.Warn("sandbox runtime: replacing an adopted warm pod whose adoption could not be completed",
				"pod", pod.Name, "uid", pod.UID, "claim", spec.Claim, "err", err)
			live, guest = false, false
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
	if replacement != "" && l.runsCodex() && (spec.ResumeSessionFile != "" ||
		(spec.CodexHomeGeneration != 0 && spec.CodexHomeGeneration < spec.Generation)) {
		return fail("keep the Codex session home", fmt.Errorf("its issue volume cannot be reused: %s", replacement))
	}
	covered := roundCovers(l.kind)
	liveVirtual := live && pod.Labels[labelWorkspace] == workspaceVirtual
	shape := l.shapeKey()
	if live && shape.sandbox == SandboxMicroVM {
		shape.virtual = liveVirtual
	}
	drifted := len(r.shapeDrift(s, shape)) > 0
	moved := live && slices.ContainsFunc(l.roles, func(role claim.Role) bool { return len(r.movedInPod(pod, role)) > 0 })
	var forced string
	kind := launchReplacement
	switch {
	case !live:
		forced = notLive
	case replacement != "" && !drifted && !(liveVirtual && replacement == replacedToKeepVolume):
		forced = "the issue's Sandbox has a disk shape that this launch does not render (" + string(replacement) + ")"
	case moved:
		forced = "a facet of the pod that is fixed for its life moved, so the launching role cannot start in that pod"
	case covered && s.Annotations[roundDisplacedAnnotation] == string(pod.UID):
		forced, kind = "an update round decided to replace the pod, and its replacement waits for a launch", roundReplacement
	case covered && s.Annotations[displacedAnnotation] == string(pod.UID):
		forced = "the daemon decided to replace the pod, and its eviction has not landed"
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
	if !replace && l.runsCodex() {
		_, otherImage := imageDrift(pod, r.image)
		if !ownsKeptVolume(s) || otherImage {
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
				Pod:    r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
				Reason: fmt.Sprintf("pod %s needs the configured worker image and a kept issue volume before Codex can start", pod.Name),
			})
		}
	}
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
		if covered && unbound == unboundLaunchers {
			adopted, reasons, err := r.adoptSuccessor(bounded, s, pod, &l)
			switch {
			case err != nil:
				return fail("judge the pod in place of the one the daemon ended", err)
			case reasons.Breaks():
				return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
					Pod: r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
					Reason: fmt.Sprintf("pod %s stands in place of pod %s, which the daemon ended, and its own drift replaces it (%s); "+
						"no role starts in it, and its update round decides it", pod.UID, s.Annotations[displacedAnnotation], reasons),
				})
			case adopted:
				unbound = ""
			}
		}
		if covered && unbound != "" {
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
				Pod: r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
				Reason: fmt.Sprintf("pod %s is live and %s; no launch evicts it with no round's decision of its own, "+
					"so no role starts in it, nothing is written to it, and its update round decides it", pod.UID, unbound),
			})
		}
		replace = unbound != ""
	}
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
	if !replace && covered && r.roundPodEnds != nil {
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
	if !replace {
		if lacks.Any() {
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
			if l.spec.KeepIssueVolume && !kept.virtual {
				if from, named := fetchRepository(pod); named && from != physicalRepo {
					if !r.renames.Same(from.String(), physicalRepo.String()) {
						return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
							Pod:    r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
							Reason: fmt.Sprintf("pod %s holds the retained checkout of %s and the role needs a checkout of %s", pod.Name, from, l.spec.Repository),
						})
					}
					physicalRepo = from
				}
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
	if r.captureSessionEvidence && !trades && l.runsOMP() {
		return runtime.Locator{}, r.awaitingPodRound(&l, pod, "capture_session_evidence needs a named Oh My Pi session; release or replace the old staging pod")
	}
	if !trades {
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
	if replace {
		if err := r.releaseHolds("launch " + string(spec.Claim)); err != nil {
			return runtime.Locator{}, err
		}
		if live && kind == launchReplacement {
			if err := r.checkScopedDisplacementCache(bounded, l, s, pod); err != nil {
				return fail("check the repository cache for its replacement", err)
			}
		}
		if covered && replacement != "" {
			if err := r.guardSessionVolumeReap(bounded, s); err != nil {
				return fail("replace its sandbox ("+string(replacement)+")", err)
			}
		}
		taken := launchTaken(&l, s, pod, kind, replacement, took)
		if taken != nil && r.launchTakes != nil {
			if err := r.launchTakes(bounded, *taken); err != nil {
				return fail("record what its replacement takes", err)
			}
		}
		if err := r.askDisplacement(bounded, l, s, pod, live, kind, taken); err != nil {
			return runtime.Locator{}, fmt.Errorf("launch %s: displace its issue's Sandbox: %w", spec.Claim, err)
		}
		tellTook := func() {
			if taken != nil && r.launchTook != nil {
				r.launchTook(ctx, *taken)
			}
			taken = nil
		}
		resumed := s.mode() == modeSuspended
		var ending types.UID
		old := map[types.UID]bool{}
		if covered {
			if !resumed && ownedBy(pod, s.UID) {
				ending = pod.UID
			}
			if ending != "" && live && kind == roundReplacement {
				if err := r.stopPodRoles(bounded, s, pod); err != nil {
					return fail("stop the roles of the pod its update round decided to replace", err)
				}
			}
			// A launch that carries out a round's own decision keeps the round's operation: if this try
			// fails before the replacement lands, the caller's retry, fenced on that operation, must
			// still find its round. The operation goes with the mark once another pod stands, where the
			// launch clears a round mark that names another pod.
			carried := runtime.RoundOperation("")
			if live && kind == roundReplacement && s.Annotations[roundDisplacedAnnotation] == string(pod.UID) {
				carried = runtime.RoundOperation(s.Annotations[roundOperationAnnotation])
			}
			if s, err = r.recordEnding(bounded, s, pod, live, kind, carried); err != nil {
				return fail("record the end of its previous pod on its sandbox", err)
			}
			if resumed {
				if old, err = r.awaitPodGone(bounded, s, replacement == ""); err != nil {
					return fail("wait out its previous pod", err)
				}
			}
			if replacement != "" {
				if !resumed {
					var judgedPod *corev1.Pod
					var standing error
					if ending != "" {
						judgedPod, standing = pod, r.recordedPodStands(bounded, pod)
					} else {
						standing = r.noPodStands(bounded, s)
					}
					if standing != nil {
						return fail("end the pod it judged", standing)
					}
					names := recordedEnd(s, judgedPod)
					if live {
						names = displacement{uid: pod.UID, kind: kind, op: carried}
					}
					if s, err = r.suspendFenced(bounded, s, judgedPod, holds, names); err != nil {
						return fail("suspend its sandbox", err)
					}
					if old, err = r.awaitPodGone(bounded, s, true); err != nil {
						return fail("wait out its previous pod", err)
					}
				}
				if s, err = r.replaceSupersededSandbox(bounded, l, s, replacement, true); err != nil {
					return fail("replace its sandbox ("+string(replacement)+")", err)
				}
				if r.takeLostCreate(l.name) {
					lostCreate = s.UID
				}
				tellTook()
				resumed, ending = true, ""
			}
		} else {
			switch {
			case live:
				suspended, err := r.suspendFenced(bounded, s, pod, holds, displacement{uid: pod.UID, kind: kind})
				if err != nil {
					return fail("suspend its sandbox", err)
				}
				s = suspended
			case s.mode() != modeSuspended:
				if s, err = r.suspendFenced(bounded, s, pod, holds, recordedEnd(s, pod)); err != nil {
					return fail("suspend its sandbox", err)
				}
			default:
				if s, err = r.suspendOver(bounded, s, pod, daemonEnd{}); err != nil {
					return fail("reconcile its suspended Sandbox", err)
				}
			}
			if old, err = r.awaitPodGone(bounded, s, replacement == ""); err != nil {
				return fail("wait out its previous pod", err)
			}
			if replacement != "" {
				if s, err = r.replaceSupersededSandbox(bounded, l, s, replacement, true); err != nil {
					return fail("replace its sandbox ("+string(replacement)+")", err)
				}
				if r.takeLostCreate(l.name) {
					lostCreate = s.UID
				}
			}
			tellTook()
			resumed = true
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
		resumeFailed := func(step string, err error) (runtime.Locator, error) {
			if resumed {
				r.suspendFailedLaunch(ctx, spec.Claim, s, holds)
			}
			return fail(step, err)
		}
		was := s.Spec.PodTemplate
		if ending != "" {
			if err := r.recordedPodStands(bounded, pod); err != nil {
				return fail("write its pod template", err)
			}
		}
		if err := r.writeLaunchTemplate(bounded, &l, s); err != nil {
			return resumeFailed("write its pod template", err)
		}
		lostCreate = ""
		r.holdLaunch(bounded, r.launchAfterTemplate, l, s)
		last, want, err := r.settleLaunchMark(bounded, l, s)
		if err != nil {
			return resumeFailed("settle its gateway-class mark", err)
		}
		r.holdLaunch(bounded, r.launchBeforeRunning, l, s)
		if err := r.releaseHolds("launch " + string(spec.Claim) + ": set its sandbox running"); err != nil {
			return runtime.Locator{}, err
		}
		running, err := r.setLaunchRunning(bounded, l, last, want)
		if err != nil {
			return resumeFailed("set its sandbox running", err)
		}
		current := resumed
		if ending != "" {
			old[ending] = true
			outcome, err := r.evictWithin(bounded, s.Name, ending)
			if err != nil {
				return fail("evict its previous pod "+string(ending), err)
			}
			r.log.Info("sandbox runtime: the launch asked the API server to evict the pod it replaces, by the UID it read",
				"pod", s.Name, "uid", ending, "outcome", outcome.String(), "claim", spec.Claim)
			current = outcome == runtime.Evicted
			tellTook()
		}
		pod, err = r.awaitNewPod(bounded, running, old)
		if err != nil {
			return resumeFailed("wait for its new pod", err)
		}
		if !current {
			inPlaceOf := "no pod"
			if ending != "" {
				inPlaceOf = "pod " + string(ending)
			}
			if !builtFromTemplate(pod, running.Spec.PodTemplate) {
				if err := r.restoreTemplate(bounded, running, was); err != nil {
					return fail("restore the template its pod in place was built from", err)
				}
				return fail("start its role", fmt.Errorf("pod %s of sandbox %s stands in place of %s and is not built from the template this launch wrote, "+
					"so the template it read is restored as the record of that pod; no role starts, and the next try decides about the pod", pod.UID, s.Name, inPlaceOf))
			}
			reasons, err := r.podDrift(bounded, running, pod, l.roles, string(spec.Claim))
			if err != nil {
				return fail("read the drift of the pod in place of the one it recorded", err)
			}
			if reasons.Breaks() {
				return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
					Pod: r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation),
					Reason: fmt.Sprintf("pod %s stands in place of %s, which the daemon ended, and its own drift replaces it (%s); "+
						"no role starts in it, and its update round decides it", pod.UID, inPlaceOf, reasons),
				})
			}
		}
		s = running
		if err := r.bindLauncherSecrets(bounded, s, l.roles, string(pod.UID)); err != nil {
			return fail("bind its role launchers to the new pod", err)
		}
	}
	if decided, marked := s.Annotations[roundDisplacedAnnotation]; marked && decided != string(pod.UID) {
		if s, err = r.annotate(bounded, s, map[string]*string{roundDisplacedAnnotation: nil, roundOperationAnnotation: nil}); err != nil {
			return fail("clear the update round's decision over the pod it replaced", err)
		}
	}
	loc := r.locatorFor(spec.Claim, spec.Role, pod.UID, spec.Generation)
	ended, deadline, err := r.awaitRoleLauncher(bounded, loc, s)
	if err != nil {
		return fail("wait for its role launcher", err)
	}
	starting, cancel := r.clock.WithDeadline(bounded, deadline.Add(r.terminationGrace))
	defer cancel()
	if ended {
		r.join(loc)
		return loc, nil
	}
	if spec.ResumeSession != "" && !spec.ResumeByAgent && !r.launchers.resumesBySession(spec.Claim, loc.Sandbox.PodUID) {
		return fail("resume session "+spec.ResumeSession+" by its id", fmt.Errorf(
			"sandbox %s's pod %s: its launcher has not said in its hello that it can look a session up by its id, so it was sent nothing: %w",
			loc.Sandbox.Name, loc.Sandbox.PodUID, runtime.ErrSessionLookupUnavailable))
	}
	if state, connected := r.launchers.state(spec.Claim, string(pod.UID)); connected && state.Child != nil && state.Child.Generation < spec.Generation {
		stale := state.Child.Generation
		if err := r.launchers.stop(starting, spec.Claim, string(pod.UID), r.stopFrame(stale)); err != nil {
			return fail(fmt.Sprintf("stop its earlier generation %d", stale), err)
		}
	}
	carried := l.secrets[dispatchTokenKey] != ""
	if err := r.recordAddresses(starting, s, launcherOf(l.slot()), spec.Generation, l.enrolls(r), carried, spec.RoleProfile()); err != nil {
		return fail("record the addresses its generation is handed", err)
	}
	if err := r.releaseHolds("launch " + string(spec.Claim) + ": start its role"); err != nil {
		return runtime.Locator{}, err
	}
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
	var owners []string
	if !replace {
		credential, held, release, err := r.writeLaunchCredential(starting, pod, l, session.credentialWait, deadline)
		defer release()
		if err != nil {
			return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, boundRanOut(ctx, bounded, tryBound, err))
		}
		l.gitHubCredential = credential
		// An adopted warm pod projects no role Secret: its launcher writes the slot's gh files
		// the credential names once it is sent the adoption again, as the Secret now holds it.
		if guest && !replace {
			if err := r.pushAdoption(starting, s, pod); err != nil {
				return fail("send its warm pod the slot's github credential", err)
			}
		}
		if slotSecretProjection(pod, launcherOf(l.slot())) != nil {
			if err := r.pushSlotGitHub(starting, pod, session); err != nil {
				return fail("send the launcher its slot's github credential", err)
			}
		}
		owners = held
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
		if len(owners) > 0 {
			reach = "Your slot has GitHub credentials for these owners: " + strings.Join(owners, ", ") +
				". Each token reaches every repository in its GitHub App installation."
		}
		specWithReach.Prompt.Addressing += "\n\n" + reach
		l.prompt, l.promptArms, err = runtime.ComposeLaunchPrompt(&specWithReach)
		if err != nil {
			return fail("compose its prompt for the pod's GitHub credentials", err)
		}
	}
	command := launcherCommand(l, r)
	if err := l.checkStartFrame(command); err != nil {
		return fail("measure its start frame", err)
	}
	if err := r.launchers.start(starting, spec.Claim, session, command); err != nil {
		return fail("start through its authenticated launcher", errors.Join(err, r.stopIssuedChild(ctx, spec.Claim, string(pod.UID), spec.Generation, err)))
	}
	if len(l.codexArms.notCarried) > 0 {
		r.log.Warn("sandbox runtime: Codex starts without the Oh My Pi overlays its assigned experiment arms require",
			"issue", spec.Issue, "role", spec.Role, "generation", spec.Generation, "pod", pod.UID,
			"leftOut", l.codexArms.leftOut, "notCarried", l.codexArms.notCarried)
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
		taken := &runtime.TakenPod{Operation: uuid.NewString(), Claim: l.spec.Claim, Generation: l.spec.Generation, Start: l.spec.Start, Issue: l.spec.Issue,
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
	taken := &runtime.TakenPod{Operation: uuid.NewString(), Claim: l.spec.Claim, Generation: l.spec.Generation, Start: l.spec.Start, Issue: l.spec.Issue, PodUID: string(pod.UID), Why: took,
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

func armOverlaysField(variant runtime.Variant) string {
	if variant.MemoryBlock {
		return memoryOverlayField
	}
	return variant.ConfigFilesField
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
	if !l.reviewRole() {
		return nil
	}
	made := templateContract(s.Spec.PodTemplate.Metadata.Annotations)
	reason, below := r.contracts.ReviewRolesGap(made, l.spec.Role)
	if !below && len(l.spec.ReviewHead) == 64 {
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
	if !l.resumesOMP() {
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

func boundRanOut(parent, bounded context.Context, bound time.Duration, err error) error {
	if bounded.Err() != nil && parent.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w (the launch try's bound of %s ran out)", err, bound)
	}
	return err
}

func relaunchCalls(roles int) int { return relaunchPodCalls + relaunchRoleCalls*roles }

const (
	relaunchPodCalls     = 48 + cacheEnsureCalls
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

func (r *Runtime) awaitRoleLauncher(ctx context.Context, loc runtime.Locator, s *sandbox) (bool, time.Time, error) {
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
	err := r.await(ctx, backstop, what, func(context.Context) (bool, error) {
		view, err := r.view(loc.Sandbox.Name)
		if fault.Kubernetes(fault.KubeResend, err).RecognizedTransient() && r.clock.Now().Before(deadline) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		_, initExit := failedInit(view.pod)
		if view.pod == nil || string(view.pod.UID) != loc.Sandbox.PodUID || terminal(view.pod) || initExit != nil {
			ended = true
			return true, nil
		}
		if blocked := r.keptPodBlocked(view.pod); blocked != "" {
			return false, errors.New(blocked)
		}
		if _, ready := r.launchers.state(loc.Claim, loc.Sandbox.PodUID); ready {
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

func (r *Runtime) suspendFailedLaunch(ctx context.Context, token claim.Token, s *sandbox, holds func() bool) {
	suspending := context.WithoutCancel(ctx)
	if _, err := r.suspendFenced(suspending, s, r.storedPod(s.Name), holds, daemonEnd{storeOnly: true}); err != nil {
		r.log.Error("sandbox runtime: could not suspend the sandbox of a failed launch", "claim", token, "err", err)
	}
}

func (r *Runtime) ensureSandbox(ctx context.Context, l launch) (*sandbox, error) {
	deadline := r.clock.Now().Add(r.bootTimeout)
	var refused error
	var refusedAt string
	var unanswered bool
	overloaded := 0
	tree := r.labels(l)[labelTree]
	for {
		u, err := r.sandboxClient().Get(ctx, l.name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
			// An adopted warm pod that is gone is not made again under its name: the launch's
			// next try names the issue's own Sandbox (sandboxOf), which it makes.
			if strings.HasPrefix(l.name, poolNamePrefix) {
				return nil, fmt.Errorf("the warm pod %s the issue adopted is gone; the next try makes the issue's own Sandbox", l.name)
			}
			if err := l.checkIssueVolume(nil); err != nil {
				return nil, err
			}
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
			// patch of the tree label alone that ends no pod: no tree's role ran there before.
			if s.Labels[labelPool] == poolGuest && s.Labels[labelTree] == "" && s.Labels[labelIssue] == labelValue(l.spec.Issue) {
				return r.patch(ctx, s, jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: s.ResourceVersion},
					jsonPatchOp{Op: "add", Path: labelPatchPath(labelTree), Value: tree})
			}
			if refused != nil && s.ResourceVersion == refusedAt {
				return nil, fmt.Errorf("relabel sandbox %s for tree %s: %w", l.name, tree, refused)
			}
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
				if ownsScopedVolume(s) {
					reading, cancel := call(ctx)
					pod, err := r.apiPod(reading, s.Name)
					cancel()
					if err != nil {
						return nil, fmt.Errorf("read the pod of sandbox %s before relabelling it: %w", s.Name, err)
					}
					if err := r.checkScopedDisplacementCache(ctx, l, s, pod); err != nil {
						return nil, err
					}
				}
				pod := r.storedPod(s.Name)
				if err := r.askDisplacement(ctx, l, s, pod, r.livePod(s, pod), launchReplacement, nil); err != nil {
					return nil, fmt.Errorf("relabel sandbox %s for tree %s: %w", l.name, tree, err)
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

func (l launch) checkIssueVolume(s *sandbox) error {
	if l.spec.KeepIssueVolume && s != nil && !ownsScopedVolume(s) {
		return errors.New("the existing Sandbox does not own a kept issue volume for scoped retention")
	}
	if l.spec.KeepIssueVolume || s != nil && ownsScopedVolume(s) {
		if l.microVM == nil || l.virtual != nil && s == nil {
			return errors.New("a kept issue volume requires a non-virtual microVM")
		}
	}
	if l.runsCodex() && l.virtual != nil && (s == nil || !ownsKeptVolume(s)) {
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

func (r *Runtime) replaceSupersededSandbox(ctx context.Context, l launch, s *sandbox, reason sandboxReplacement, whileSuspended bool) (*sandbox, error) {
	r.log.Info("sandbox runtime: replacing the issue's Sandbox, with any volume claim it owns",
		"issue", l.spec.Issue, "sandbox", l.name, "uid", s.UID, "claim", IssueClaimName(l.spec.Claim), "reason", string(reason))
	if named := s.Annotations[displacedAnnotation]; named != "" {
		r.strand(l.name, named)
	}
	if err := r.deleteStoredSandbox(ctx, l.name, s.UID, whileSuspended); err != nil {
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
			l.gitHubOwners = bundle.InstallationOwners
		}
		meta.Annotations[launchedRoleAnnotation] = launched
		written := bundle.Dirs[bundle.Default]
		if role != claim.RoleController {
			meta.Annotations[builtAppAnnotation] = written.App
		}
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

func (r *Runtime) lockPod(ctx context.Context, sandbox string) (func(), error) {
	return r.takeTurn(ctx, r.podTurns, sandbox)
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
	roundOperationAnnotation = "legion.dev/round-operation"
)

const (
	endedPodAnnotation    = "legion.dev/ended-pod"
	endedPodEndAnnotation = "legion.dev/ended-pod-end"
)

type replacementKind bool

const (
	launchReplacement replacementKind = false
	roundReplacement  replacementKind = true
)

func displacing(uid types.UID, kind replacementKind, op runtime.RoundOperation) map[string]*string {
	displaced := string(uid)
	annotations := map[string]*string{displacedAnnotation: &displaced}
	if kind != roundReplacement {
		return annotations
	}
	annotations[roundDisplacedAnnotation] = &displaced
	annotations[roundOperationAnnotation] = nil
	if op != "" {
		operation := string(op)
		annotations[roundOperationAnnotation] = &operation
	}
	return annotations
}

func replacedAct(kind replacementKind) string {
	if kind == roundReplacement {
		return "an update round replaced the pod"
	}
	return "a launch replaced the pod"
}

const daemonEvictedAct = "the daemon evicted the pod"

func (r *Runtime) roundFenceHolds(ctx context.Context, spec runtime.SpawnSpec, l launch) error {
	fence := spec.RoundFence
	if fence == nil {
		return nil
	}
	if (fence.PodUID == "") != (fence.Operation == "") {
		return fmt.Errorf("launch %s: its round fence names pod %q and operation %q; a fence names both or neither",
			spec.Claim, fence.PodUID, fence.Operation)
	}
	s, err := r.readSandbox(ctx, l.name)
	if err != nil {
		return fmt.Errorf("launch %s: read its sandbox for its round fence: %w", spec.Claim, err)
	}
	var marks map[string]string
	var owner types.UID
	if s != nil {
		marks, owner = s.Annotations, s.UID
	}
	standing := ""
	if pod := r.storedPod(l.name); ownedBy(pod, owner) {
		standing = string(pod.UID)
	}
	round, operation, displaced := marks[roundDisplacedAnnotation], marks[roundOperationAnnotation], marks[displacedAnnotation]
	switch {
	case fence.PodUID == "":
		if standing == "" || round != standing && displaced != standing {
			return nil
		}
	default:
		if round == fence.PodUID && operation == string(fence.Operation) && (standing == "" || standing == fence.PodUID) {
			return nil
		}
	}
	pod := types.UID(fence.PodUID)
	if pod == "" {
		pod = types.UID(standing)
	}
	return fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
		Pod: r.locatorFor(spec.Claim, spec.Role, pod, spec.Generation),
		Reason: fmt.Sprintf("its round fence names pod %q and operation %q, and its sandbox records pod %q for its round under operation %q, "+
			"with pod %q displaced, while pod %q stands; this launch writes nothing until the decision it carries out is the one its caller read",
			fence.PodUID, fence.Operation, round, operation, displaced, standing),
	})
}

func (r *Runtime) recordEnding(ctx context.Context, s *sandbox, pod *corev1.Pod, live bool, kind replacementKind,
	op runtime.RoundOperation) (*sandbox, error) {
	var names suspensionNames = daemonEnd{}
	switch {
	case live:
		ending := displacement{uid: pod.UID, kind: kind, op: op}
		ending.meanToEnd(ctx, r, s)
		names = ending
	case s.mode() != modeSuspended && ownedBy(pod, s.UID):
		if end := runtime.PodEnd(pod.Status.Reason, pod.Status.Message); end != "" {
			names = ownEnd{uid: pod.UID, end: end}
		} else {
			r.meanToEndPod(string(pod.UID), daemonEvictedAct)
		}
	}
	return r.annotateChanged(ctx, s, suspensionAnnotations(s, pod, names))
}

func recordedEnd(s *sandbox, pod *corev1.Pod) suspensionNames {
	if ownedBy(pod, s.UID) {
		if end := runtime.PodEnd(pod.Status.Reason, pod.Status.Message); end != "" {
			return ownEnd{uid: pod.UID, end: end}
		}
	}
	return daemonEnd{}
}

type suspensionNames interface {
	meanToEnd(ctx context.Context, r *Runtime, s *sandbox)
	annotations() map[string]*string
}

type displacement struct {
	uid  types.UID
	kind replacementKind
	op   runtime.RoundOperation
}

func (d displacement) meanToEnd(_ context.Context, r *Runtime, _ *sandbox) {
	r.meanToEndPod(string(d.uid), replacedAct(d.kind))
}

func (d displacement) annotations() map[string]*string { return displacing(d.uid, d.kind, d.op) }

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

func suspensionAnnotations(s *sandbox, pod *corev1.Pod, names suspensionNames) map[string]*string {
	annotations := names.annotations()
	if ownsScopedVolume(s) {
		if _, marked := s.Annotations[volumeResetAnnotation]; marked {
			annotations[volumeResetAnnotation] = nil
		}
	} else if fault := volumeFault(s, pod); fault != "" {
		annotations[volumeResetAnnotation] = &fault
	}
	return annotations
}

func (r *Runtime) suspendOver(ctx context.Context, s *sandbox, pod *corev1.Pod, names suspensionNames) (*sandbox, error) {
	annotations := suspensionAnnotations(s, pod, names)
	if s.mode() != modeSuspended {
		names.meanToEnd(ctx, r, s)
		if len(annotations) == 0 {
			return r.sendSuspended(ctx, s)
		}
		return r.suspendAnnotating(ctx, s, annotations)
	}
	return r.annotateChanged(ctx, s, annotations)
}

func (r *Runtime) annotateChanged(ctx context.Context, s *sandbox, annotations map[string]*string) (*sandbox, error) {
	for key, value := range annotations {
		held, carried := s.Annotations[key]
		if !carried && value == nil || carried && value != nil && held == *value {
			delete(annotations, key)
		}
	}
	if len(annotations) == 0 {
		return s, nil
	}
	return r.annotate(ctx, s, annotations)
}

func (r *Runtime) recordedPodStands(ctx context.Context, read *corev1.Pod) error {
	now, err := r.kube.CoreV1().Pods(r.namespace).Get(ctx, read.Name, metav1.GetOptions{})
	stands := ""
	switch {
	case fault.Kubernetes(fault.KubePodGet, err).Class == fault.Gone:
		stands = "is gone"
	case err != nil:
		return fmt.Errorf("read the pod it replaces: %w", err)
	case now.UID != read.UID:
		stands = "is pod " + string(now.UID)
	case now.DeletionTimestamp != nil && read.DeletionTimestamp == nil:
		stands = "began to end"
	}
	if stands == "" {
		return nil
	}
	return fmt.Errorf("the pod it recorded, %s, %s, so this launch writes nothing; the next try decides about the pod in its place", read.UID, stands)
}

func (r *Runtime) restoreTemplate(ctx context.Context, s *sandbox, was podTemplate) error {
	for fenced := 0; ; fenced++ {
		read, err := r.launchRead(ctx, s)
		if err != nil {
			return err
		}
		held := read.Spec.PodTemplate.Metadata
		restored := was
		restored.Metadata = podMetadata{
			Labels:      carryKey(was.Metadata.Labels, held.Labels, labelGatewayClass),
			Annotations: carryKey(was.Metadata.Annotations, held.Annotations, gatewayClassSeqAnnotation),
		}
		_, err = r.sendMark(ctx, read, append(markFence(read, markOf(read), false),
			jsonPatchOp{Op: "add", Path: "/spec/podTemplate", Value: restored}))
		if err == nil || fenced > 2 || r.markAnswer(read, err, []any{"sandbox", read.Name, "uid", string(read.UID)}) != markFenced {
			return err
		}
	}
}

func carryKey(into, from map[string]string, key string) map[string]string {
	carried := maps.Clone(into)
	value, held := from[key]
	switch {
	case held && carried == nil:
		carried = map[string]string{key: value}
	case held:
		carried[key] = value
	default:
		delete(carried, key)
	}
	return carried
}

func (r *Runtime) adoptSuccessor(ctx context.Context, s *sandbox, pod *corev1.Pod, l *launch) (bool, runtime.DriftReasons, error) {
	ended := s.Annotations[displacedAnnotation]
	if ended == "" || ended == string(pod.UID) {
		return false, nil, nil
	}
	roles := templateRoles(s)
	for _, role := range roles {
		name := roleSecretName(s.Name, role)
		secret, err := r.kube.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case fault.Kubernetes(fault.KubeSecretGet, err).Class == fault.Gone:
			return false, nil, nil
		case err != nil:
			return false, nil, fmt.Errorf("read launcher secret %s: %w", name, err)
		case !ownedBySandbox(secret.OwnerReferences, s.UID) || secret.Annotations[launcherPodUIDAnnotation] != ended:
			return false, nil, nil
		}
	}
	reasons, err := r.podDrift(ctx, s, pod, l.roles, string(l.spec.Claim))
	if err != nil || reasons.Breaks() {
		return false, reasons, err
	}
	r.log.Info("sandbox runtime: adopting the pod that stands in place of the pod the daemon ended; no drift of it replaces it, and its launchers are bound to it",
		"sandbox", s.Name, "pod", pod.UID, "ended", ended, "drift", reasons.String(), "claim", l.spec.Claim)
	if err := r.bindLauncherSecrets(ctx, s, roles, string(pod.UID)); err != nil {
		return false, nil, err
	}
	unbound, err := r.launcherBound(ctx, s, pod, l)
	return unbound == "", nil, err
}

func (r *Runtime) suspendAnnotating(ctx context.Context, s *sandbox, annotations map[string]*string) (*sandbox, error) {
	return r.mergePatch(ctx, s, modeSuspended, annotations)
}

func (r *Runtime) annotate(ctx context.Context, s *sandbox, annotations map[string]*string) (*sandbox, error) {
	return r.mergePatch(ctx, s, "", annotations)
}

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
