//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func (p *podLife) controllerStepRuns() map[string]func(*upgradeStep) {
	return map[string]func(*upgradeStep){
		"a-controller-start-replaces-only-the-controller-pod-it-judged":                func(s *upgradeStep) { p.controllerStartOverUnboundLauncher(s, true) },
		"a-controller-start-over-an-unbound-launcher-replaces-the-idle-controller-pod": func(s *upgradeStep) { p.controllerStartOverUnboundLauncher(s, false) },
	}
}

type podLifeController struct {
	held    api.OperatorClaim
	pod     upgradePod
	sandbox string
}

func (p *podLife) podNamed(s *upgradeStep, name string) (upgradePod, bool) {
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	pod, err := p.kube.CoreV1().Pods(podLifeNamespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return upgradePod{}, false
	}
	if err != nil {
		s.fail("read pod %s: %v", name, err)
	}
	return upgradePodOf(*pod), true
}

func (p *podLife) controllerLine() string {
	listed := p.listed(p.controller)
	held := operatorClaimOf(listed)
	return fmt.Sprintf("%s, in turn %v, locator %+v, last start failure %q", upgradeClaimLine(listed), held.InTurn, held.Locator, held.LastStartFailure)
}

func (p *podLife) readyController(s *upgradeStep, within time.Duration, not string) podLifeController {
	var c podLifeController
	s.await(within, "the daemon's controller "+string(p.controller)+" to be ready in a running pod other than "+not, func() (bool, string) {
		c.held = operatorClaimOf(p.listed(p.controller))
		at := c.held.Locator
		if at == nil || at.Sandbox == nil || c.held.InTurn ||
			c.held.State != string(api.ClaimRunning) {
			return false, p.controllerLine()
		}
		pod, ok := p.podNamed(s, at.Sandbox.Name)
		if !ok || pod.UID != at.Sandbox.PodUID || pod.UID == not || pod.Phase != string(corev1.PodRunning) || pod.Deleting {
			return false, fmt.Sprintf("its locator names pod %s of Sandbox %s, which reads %+v", at.Sandbox.PodUID, at.Sandbox.Name, pod)
		}
		c.pod = pod
		return true, ""
	})
	c.sandbox = p.sandboxUID(c.pod.Sandbox)
	return c
}

func (p *podLife) controllerKeepsItsPod(s *upgradeStep, c podLifeController, since time.Time, what string) {
	if p.uidGone(s, c.pod) || p.sandboxUID(c.pod.Sandbox) != c.sandbox || len(p.gate.endingsSince(since)) != 0 {
		s.fail("UNKNOWN: the controller's pod %s was replaced or suspended %s and before any start of the controller: suspensions %+v",
			c.pod.UID, what, p.gate.endingsSince(since))
	}
}

func (p *podLife) unbindControllerLauncher(s *upgradeStep, c podLifeController) time.Time {
	ctx, cancel := context.WithTimeout(p.t.Context(), 30*time.Second)
	defer cancel()
	name := c.pod.Sandbox + "-" + string(claim.RoleController) + "-boot"
	if _, err := p.kube.CoreV1().Secrets(podLifeNamespace).Get(ctx, name, metav1.GetOptions{}); err != nil {
		s.fail("UNKNOWN: read the controller's launcher Secret %s of Sandbox %s: %v", name, c.pod.Sandbox, err)
	}
	s.note("planting: delete the controller's launcher Secret %s of Sandbox %s while pod %s runs", name, c.pod.Sandbox, c.pod.UID)
	planted := time.Now().UTC()
	if err := p.kube.CoreV1().Secrets(podLifeNamespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil {
		s.fail("UNKNOWN: delete the launcher Secret %s: %v", name, err)
	}
	quiet := planted.Add(20 * time.Second)
	s.await(time.Minute, "the controller's pod "+c.pod.UID+" to keep running without the launcher Secret "+name, func() (bool, string) {
		p.controllerKeepsItsPod(s, c, planted, "after the launcher Secret "+name+" went")
		return !time.Now().Before(quiet), "observing"
	})
	s.note("the controller's pod %s of Sandbox %s (%s) kept running for 20s without the launcher Secret %s", c.pod.UID, c.pod.Sandbox, c.sandbox, name)
	return planted
}

// killControllerAgent ends the controller's agent process with SIGKILL inside its pod, so no
// exit is reported and the daemon finds the generation gone. That is the one start of a live
// controller the daemon makes over its standing pod:
//   - the pod's launcher reports the generation exited, observed as Gone (runtime/sandbox/observe.go
//     verdict), and the machine judges it a death (supervise/machine.go judge -> died);
//   - died relaunches it (supervise/budgets.go relaunchAfterFailure -> machine.go launchAfter ->
//     launchGated -> launchNow), and nothing on that path releases the claim, so the Sandbox and
//     its pod stand;
//   - the launch reads the pod's launchers unbound (runtime/sandbox/launcher.go launcherBinding),
//     and a controller pod is not covered by the update round (runtime/sandbox/drift.go
//     roundCovers), so it replaces the live pod by a suspension that names it
//     (runtime/sandbox/relaunch.go: replace = unbound != "", then suspendDisplacing).
//
// The operator cannot start a live controller: a stop releases the claim, which deletes the
// controller's Sandbox (supervise/table.go Machine.end -> Machine.release ->
// runtime/sandbox/sandbox.go releaseControllerSandbox), a fresh session is refused with
// NOT_THE_CONTROLLER (api/freshsession.go), and the controller keeper starts only a queued or
// failed controller (daemon/controller.go keep).
func (p *podLife) killControllerAgent(s *upgradeStep, c podLifeController) string {
	if len(c.pod.spec.Containers) != 1 {
		s.fail("UNKNOWN: the controller's pod %s has %d containers, and the driver ends its agent only in a single-container pod", c.pod.UID, len(c.pod.spec.Containers))
	}
	out := strings.TrimSpace(p.podExec(s, c.pod, `pids=$(ps -eo pid=,comm= | awk '$2 ~ /^omp($|-)/ {print $1}')
if [ -z "$pids" ]; then echo none; exit 0; fi
kill -KILL $pids
echo $pids`))
	if out == "" || out == "none" {
		s.fail("UNKNOWN: no agent process ran in the controller's pod %s, so its death cannot start the controller: ps found %q", c.pod.UID, out)
	}
	s.note("at %s the driver ended the controller's agent processes %s in pod %s with SIGKILL, so no exit is reported; the controller %s",
		time.Now().UTC().Format(time.RFC3339Nano), out, c.pod.UID, p.controllerLine())
	return out
}

func (p *podLife) controllerStartOverUnboundLauncher(s *upgradeStep, recreate bool) {
	c := p.readyController(s, 10*time.Minute, "")
	s.note("the daemon's controller %s is %s in pod %s of Sandbox %s (%s), generation %d", p.controller, c.held.State, c.pod.UID, c.pod.Sandbox, c.sandbox, c.held.Generation)
	w := p.window()
	planted := p.unbindControllerLauncher(s, c)
	rule := p.gate.arm(podLifeEndingOf(c.pod), false)
	killed := p.killControllerAgent(s, c)
	started := time.Now().UTC()
	var caught podLifeCaught
	deadline := time.After(5 * time.Minute)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for caught.At.IsZero() {
		select {
		case caught = <-rule.caught:
		case <-deadline:
			s.fail("UNKNOWN: no start of the controller reached an ending of its pod %s within 5m0s of the death of its agent processes %s at %s, so the run cannot judge the start: the controller %s; the gate's suspensions and evictions %+v",
				c.pod.UID, killed, started.Format(time.RFC3339Nano), p.controllerLine(), p.gate.endingsSince(planted))
		case <-tick.C:
			if p.uidGone(s, c.pod) || p.sandboxUID(c.pod.Sandbox) != c.sandbox {
				s.fail("UNKNOWN: the death of the controller's process took its pod %s before any start: the Sandbox %s reads %q, was %s; the controller %s; the gate's suspensions and evictions %+v",
					c.pod.UID, c.pod.Sandbox, p.sandboxUID(c.pod.Sandbox), c.sandbox, p.controllerLine(), p.gate.endingsSince(planted))
			}
		}
	}
	if p.uidGone(s, c.pod) {
		close(rule.release)
		s.fail("UNKNOWN: the controller's pod %s was gone when the gate caught the suspension that names it at %s", c.pod.UID, caught.At.Format(time.RFC3339Nano))
	}
	s.note("the driver holds the controller start's suspension of Sandbox %s (%s), caught at %s, which names pod %s: %s; the controller's pod records no act, so the deleted launcher Secret is the start's only planted reason",
		c.pod.Sandbox, c.sandbox, caught.At.Format(time.RFC3339Nano), caught.Displaced, caught.Body)
	if !recreate {
		close(rule.release)
		p.controllerReplacesItsPod(s, w, c)
		return
	}
	newer := p.recreateControllerPod(s, c.pod)
	released := time.Now().UTC()
	close(rule.release)
	s.note("the controller's pod %s was recreated as %s (%s) under Sandbox %s while the start's suspension was held; the driver released the hold at %s, %s after the gate caught it",
		c.pod.UID, newer.UID, newer.Phase, newer.Sandbox, released.Format(time.RFC3339Nano), released.Sub(caught.At).Round(time.Millisecond))
	read := podLifeStaleRead{judged: c.pod.UID, newer: newer.UID, heldAt: caught.At}
	until := released.Add(2 * time.Minute)
	s.await(3*time.Minute, "the observation window after the held suspension of the controller's pod went on", func() (bool, string) {
		read.dropped, read.newerGone, read.named = rule.droppedAt(), p.uidGone(s, newer), nil
		suspensions := p.gate.endingsSince(caught.At.Add(-time.Second))
		for _, held := range suspensions {
			read.named = append(read.named, held.Displaced)
		}
		if failure := podLifeStaleVerdict(read); failure != "" {
			s.fail("%s; the gate's suspensions %+v; the agent processes the driver ended %s; the controller %s", failure, suspensions, killed, p.controllerLine())
		}
		if read.newerGone {
			return true, "the newer pod went under a suspension that names it"
		}
		return !time.Now().Before(until), "observing"
	})
	s.note("the newer pod %s of the controller stood through the window; the controller %s", newer.UID, p.controllerLine())
	p.noRead(s, w)
}

func (p *podLife) recreateControllerPod(s *upgradeStep, old upgradePod) upgradePod {
	ctx, cancel := context.WithTimeout(p.t.Context(), time.Minute)
	defer cancel()
	zero := int64(0)
	if err := p.kube.CoreV1().Pods(podLifeNamespace).Delete(ctx, old.Name,
		metav1.DeleteOptions{GracePeriodSeconds: &zero, Preconditions: metav1.NewUIDPreconditions(old.UID)}); err != nil {
		s.fail("delete the controller's pod %s to recreate it: %v", old.UID, err)
	}
	var newer upgradePod
	s.await(3*time.Minute, "the Sandbox "+old.Sandbox+" to make a new pod in place of "+old.UID, func() (bool, string) {
		pod, ok := p.podNamed(s, old.Name)
		if !ok || pod.UID == old.UID || pod.Sandbox != old.Sandbox || pod.Deleting {
			return false, fmt.Sprintf("%+v", pod)
		}
		newer = pod
		return true, newer.UID
	})
	return newer
}

func (p *podLife) controllerReplacesItsPod(s *upgradeStep, w podLifeWindow, c podLifeController) {
	s.await(5*time.Minute, "the controller's start to replace its pod "+c.pod.UID, func() (bool, string) {
		return p.uidGone(s, c.pod), p.controllerLine()
	})
	p.requireAuditedDelete(s, w, c.pod)
	after := p.readyController(s, 10*time.Minute, c.pod.UID)
	s.note("the controller %s is %s in the new pod %s of Sandbox %s", p.controller, after.held.State, after.pod.UID, after.pod.Sandbox)
	p.noRead(s, w)
}
