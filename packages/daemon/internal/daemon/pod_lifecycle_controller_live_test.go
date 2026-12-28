//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

// freshSessionOfController asks the one start of a live controller that leaves its Sandbox
// standing. An operator stop of a controller releases the claim (table.go onStop -> Machine.end ->
// Machine.release -> Runtime.Release -> releaseControllerSandbox), which deletes the controller's
// Sandbox with its pod, so no start can follow it and the arm's state cannot be reached. A fresh
// session ends through endNow, which stops the process and makes no Release, and then revives the
// claim, so the new launch must replace the pod the arm planted against.
func (p *podLife) freshSessionOfController(s *upgradeStep) <-chan string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	body, err := json.Marshal(api.RetryRequest{FreshSession: true})
	if err != nil {
		cancel()
		s.fail("encode the fresh session of the controller: %v", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.d.base+"/legion/v1/operator/claims/"+string(p.controller)+"/retry", bytes.NewReader(body))
	if err != nil {
		cancel()
		s.fail("build the fresh session of the controller: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	answered := make(chan string, 1)
	client := p.d.client
	go func() {
		defer cancel()
		resp, err := client.Do(req)
		if err != nil {
			answered <- "no answer: " + err.Error()
			return
		}
		defer resp.Body.Close()
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		answered <- fmt.Sprintf("%d %s", resp.StatusCode, text)
	}()
	s.note("at %s the operator asks a fresh session of the controller %s, which reads %s", time.Now().UTC().Format(time.RFC3339Nano), p.controller, p.controllerLine())
	return answered
}

func (p *podLife) controllerStartOverUnboundLauncher(s *upgradeStep, recreate bool) {
	c := p.readyController(s, 10*time.Minute, "")
	s.note("the daemon's controller %s is %s in pod %s of Sandbox %s (%s), generation %d", p.controller, c.held.State, c.pod.UID, c.pod.Sandbox, c.sandbox, c.held.Generation)
	w := p.window()
	planted := p.unbindControllerLauncher(s, c)
	rule := p.gate.arm(podLifeEndingOf(c.pod), false)
	asked := p.freshSessionOfController(s)
	started := time.Now().UTC()
	var (
		caught podLifeCaught
		retry  string
	)
	deadline := time.After(5 * time.Minute)
	for caught.At.IsZero() {
		select {
		case caught = <-rule.caught:
		case retry = <-asked:
			asked = nil
		case <-deadline:
			s.fail("UNKNOWN: no start of the controller reached an ending of its pod %s within 5m0s of the fresh session asked at %s, so the run cannot judge the start: the fresh session's answer %q; the controller %s; the gate's suspensions and evictions %+v",
				c.pod.UID, started.Format(time.RFC3339Nano), retry, p.controllerLine(), p.gate.endingsSince(planted))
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
			s.fail("%s; the gate's suspensions %+v; the fresh session's answer %q; the controller %s", failure, suspensions, retry, p.controllerLine())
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
