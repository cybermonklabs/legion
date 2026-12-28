//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	podLifeLauncherPodUID = "legion.dev/launcher-pod-uid"
	podLifeRoundDisplaced = "legion.dev/round-displaced-pod"
	podLifeRoundWaitLine  = "supervise: this start waits for its pod's update round; trying it again every minute, charging nothing"
	podLifeRoundWindow    = 15 * time.Minute
)

var podLifeUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func (p *podLife) roundStepRuns() map[string]func(*upgradeStep) {
	return map[string]func(*upgradeStep){
		"a-round-eviction-ends-only-the-pod-it-judged": func(s *upgradeStep) { p.roundEviction(s, true) },
		"a-round-eviction-ends-the-judged-idle-pod":    func(s *upgradeStep) { p.roundEviction(s, false) },
	}
}

type podLifeStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *podLifeStatusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *podLifeStatusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *podLifeStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func podLifeEvictionUID(body []byte) string {
	var eviction struct {
		DeleteOptions *struct {
			Preconditions *struct {
				UID *string `json:"uid"`
			} `json:"preconditions"`
		} `json:"deleteOptions"`
	}
	if json.Unmarshal(body, &eviction) == nil {
		if o := eviction.DeleteOptions; o != nil && o.Preconditions != nil && o.Preconditions.UID != nil {
			return *o.Preconditions.UID
		}
		return ""
	}
	return string(podLifeUUID.Find(body))
}

func podLifeBodyText(body []byte) string {
	if json.Valid(body) {
		return string(body)
	}
	return fmt.Sprintf("%q", body)
}

func (g *podLifeGate) serveEviction(w http.ResponseWriter, req *http.Request, body []byte) {
	caught := podLifeCaught{At: time.Now().UTC(), Path: req.URL.Path, Body: podLifeBodyText(body), Displaced: podLifeEvictionUID(body)}
	g.mu.Lock()
	rule := g.rule
	if rule != nil && rule.match(req, body) {
		g.rule = nil
	} else {
		rule = nil
	}
	g.mu.Unlock()
	if rule != nil && rule.lose {
		caught.Err = "the driver forwarded the eviction and dropped its answer"
		g.mu.Lock()
		g.evictions = append(g.evictions, caught)
		g.mu.Unlock()
		g.serveRule(w, req, body, caught.Displaced, rule)
		return
	}
	if rule != nil {
		rule.caught <- caught
		select {
		case <-rule.release:
		case <-req.Context().Done():
			rule.dropped.Store(time.Now().UnixNano())
			caught.Err = "the daemon's request ended while the driver held it"
			g.mu.Lock()
			g.evictions = append(g.evictions, caught)
			g.mu.Unlock()
			return
		}
	}
	answer := &podLifeStatusWriter{ResponseWriter: w}
	g.proxy.ServeHTTP(answer, req)
	caught.Status = answer.status
	g.mu.Lock()
	g.evictions = append(g.evictions, caught)
	g.mu.Unlock()
}

func (g *podLifeGate) evictionsSince(at time.Time) []podLifeCaught {
	g.mu.Lock()
	defer g.mu.Unlock()
	var since []podLifeCaught
	for _, c := range g.evictions {
		if !c.At.Before(at) {
			since = append(since, c)
		}
	}
	return since
}

func podLifeEvictionOf(pod string) func(*http.Request, []byte) bool {
	return func(req *http.Request, _ []byte) bool {
		return req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/pods/"+pod+"/eviction")
	}
}

func (p *podLife) roundMark(sandbox string) string {
	return strings.TrimSpace(p.kubectl(p.t, nil, "-n", podLifeNamespace, "get", "sandboxes.agents.x-k8s.io", sandbox, "--ignore-not-found",
		"-o", `jsonpath={.metadata.annotations.legion\.dev/round-displaced-pod}`))
}

func (p *podLife) unbindLauncherByAnnotation(s *upgradeStep, pod upgradePod) string {
	r := p.upgradeRun
	ctx, cancel := context.WithTimeout(p.t.Context(), 30*time.Second)
	defer cancel()
	name := pod.Sandbox + "-" + string(claim.RoleImplementer) + "-boot"
	secret, err := r.kube.CoreV1().Secrets(podLifeNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		s.fail("UNKNOWN: read the implementer's launcher Secret %s of Sandbox %s: %v", name, pod.Sandbox, err)
	}
	if bound := secret.Annotations[podLifeLauncherPodUID]; bound != pod.UID {
		s.fail("UNKNOWN: the implementer's launcher Secret %s is bound to pod %q, not to the running pod %s, before the fault", name, bound, pod.UID)
	}
	s.note("planting: annotate the implementer's launcher Secret %s with %s=other while pod %s runs", name, podLifeLauncherPodUID, pod.UID)
	p.kubectl(p.t, nil, "-n", podLifeNamespace, "annotate", "--overwrite", "secret", name, podLifeLauncherPodUID+"=other")
	return name
}

func (p *podLife) retryClaim(s *upgradeStep, token claim.Token) <-chan string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.d.base+"/legion/v1/operator/claims/"+string(token)+"/retry", http.NoBody)
	if err != nil {
		cancel()
		s.fail("build the retry of %s: %v", token, err)
	}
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
	s.note("at %s the operator retries the stopped claim %s", time.Now().UTC().Format(time.RFC3339Nano), token)
	return answered
}

func (p *podLife) restartImplementerOverItsPod(s *upgradeStep) <-chan string {
	r := p.upgradeRun
	status, answer := p.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.implementer)+"/stop", nil, true)
	if status >= 300 {
		s.fail("UNKNOWN: the operator's stop of %s answered %d %.512s", r.implementer, status, answer)
	}
	s.note("at %s the operator stopped %s: %d", time.Now().UTC().Format(time.RFC3339Nano), r.implementer, status)
	if !testwait.Holds(3*time.Minute, 2*time.Second, func() bool {
		return operatorClaimOf(r.listed(r.implementer)).State == string(supervise.StateFailed)
	}) {
		s.fail("UNKNOWN: %s did not read failed within 3m0s of the operator's stop, so no start can be asked of it: %s", r.implementer, upgradeClaimLine(r.listed(r.implementer)))
	}
	if p.uidGone(s, r.pod1) {
		s.fail("UNKNOWN: pod %s went with the operator's stop of %s, before any start", r.pod1.UID, r.implementer)
	}
	return p.retryClaim(s, r.implementer)
}

func (p *podLife) roundEviction(s *upgradeStep, held bool) {
	r := p.upgradeRun
	judged := r.pod1
	p.awaitIdle(s)
	w := p.window()
	sandbox := p.sandboxUID(judged.Sandbox)
	rule := p.gate.arm(podLifeEndingOf(judged), false)
	secret := p.unbindLauncherByAnnotation(s, judged)
	planted := time.Now().UTC()
	quiet := planted.Add(20 * time.Second)
	s.await(time.Minute, "pod "+judged.UID+" to keep running with its launcher Secret bound to another pod", func() (bool, string) {
		if p.uidGone(s, judged) || p.sandboxUID(judged.Sandbox) != sandbox || len(p.gate.suspensionsSince(planted)) != 0 || len(p.gate.evictionsSince(planted)) != 0 {
			s.fail("UNKNOWN: pod %s was replaced, suspended or evicted after its launcher Secret %s was bound to another pod and before any start: suspensions %+v; evictions %+v",
				judged.UID, secret, p.gate.suspensionsSince(planted), p.gate.evictionsSince(planted))
		}
		return !time.Now().Before(quiet), "observing"
	})
	s.note("pod %s of Sandbox %s (%s) kept running for 20s with its launcher Secret %s bound to another pod", judged.UID, judged.Sandbox, sandbox, secret)
	answered := p.restartImplementerOverItsPod(s)
	asked := time.Now().UTC()
	implementer := func(line map[string]any) bool { return line["claim"] == string(r.implementer) }
	var (
		caught   podLifeCaught
		markedAt time.Time
		waited   []string
		answer   string
	)
	deadline := time.After(podLifeRoundWindow)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for caught.At.IsZero() {
		select {
		case caught = <-rule.caught:
		case answer = <-answered:
			answered = nil
		case <-deadline:
			s.fail("UNKNOWN: no eviction of pod %s reached the driver's gate within %s of the retry at %s: the round's mark %q (seen at %v); the start's round waits %v; the retry's answer %q; suspensions %+v; recorded acts %s; %s",
				judged.UID, podLifeRoundWindow, asked.Format(time.RFC3339Nano), p.roundMark(judged.Sandbox), markedAt, waited, answer,
				p.gate.suspensionsSince(planted), podLifeActLine(p.issueActs(s)), upgradeClaimLine(r.listed(r.implementer)))
		case <-tick.C:
			if waited == nil {
				waited = p.loggedSince(s, podLifeRoundWaitLine, planted, implementer)
				if waited != nil {
					s.note("the start of %s waits for its pod's update round: %v", r.implementer, waited)
				}
			}
			if markedAt.IsZero() && p.roundMark(judged.Sandbox) == judged.UID {
				markedAt = time.Now().UTC()
				s.note("by %s the round marked Sandbox %s with %s=%s", markedAt.Format(time.RFC3339Nano), judged.Sandbox, podLifeRoundDisplaced, judged.UID)
			}
			if p.uidGone(s, judged) {
				s.fail("UNKNOWN: pod %s went before any eviction of it reached the driver's gate: suspensions %+v; evictions %+v; recorded acts %s",
					judged.UID, p.gate.suspensionsSince(planted), p.gate.evictionsSince(planted), podLifeActLine(p.issueActs(s)))
			}
		}
	}
	mark := p.roundMark(judged.Sandbox)
	if waited == nil {
		waited = p.loggedSince(s, podLifeRoundWaitLine, planted, implementer)
	}
	if mark != judged.UID || waited == nil {
		close(rule.release)
		s.fail("UNKNOWN: the eviction the gate caught at %s is not a round's: the Sandbox's %s is %q, want %s, and the start's round waits are %v: %+v",
			caught.At.Format(time.RFC3339Nano), podLifeRoundDisplaced, mark, judged.UID, waited, caught)
	}
	s.note("the driver holds the round's eviction of pod %s, caught at %s, whose precondition names pod %q: %s", judged.Name, caught.At.Format(time.RFC3339Nano), caught.Displaced, caught.Body)
	if !held {
		close(rule.release)
		p.roundEvictsTheJudgedPod(s, w, judged, caught)
		return
	}
	newer := p.recreatePod(s, judged)
	released := time.Now().UTC()
	close(rule.release)
	s.note("pod %s was recreated as %s (%s) under Sandbox %s while the round's eviction was held; the driver released the hold at %s, %s after the gate caught it",
		judged.UID, newer.UID, newer.Phase, newer.Sandbox, released.Format(time.RFC3339Nano), released.Sub(caught.At).Round(time.Millisecond))
	read := podLifeStaleRead{judged: judged.UID, newer: newer.UID, heldAt: caught.At}
	until := released.Add(2 * time.Minute)
	s.await(3*time.Minute, "the observation window after the held eviction went on", func() (bool, string) {
		read.dropped, read.newerGone, read.named = rule.droppedAt(), p.uidGone(s, newer), nil
		suspensions, evictions := p.gate.suspensionsSince(caught.At.Add(-time.Second)), p.gate.evictionsSince(caught.At.Add(-time.Second))
		for _, c := range append(suspensions, evictions...) {
			read.named = append(read.named, c.Displaced)
		}
		if failure := podLifeStaleVerdict(read); failure != "" {
			s.fail("%s; the gate's evictions %+v; the gate's suspensions %+v; recorded acts %s; %s", failure, evictions, suspensions,
				podLifeActLine(p.issueActs(s)), upgradeClaimLine(r.listed(r.implementer)))
		}
		if read.newerGone {
			return true, "the newer pod went under a write that names it"
		}
		return !time.Now().Before(until), "observing"
	})
	tally := p.auditSince(s, w)
	s.note("the newer pod %s stood through the window; the gate's evictions since the hold %+v; the daemon's audited evictions %+v; Sandbox patches %+v; pod deletes %+v; %s",
		newer.UID, p.gate.evictionsSince(caught.At.Add(-time.Second)), tally.actsOn("pods/eviction", judged.Name, "create"),
		tally.actsOn("sandboxes", judged.Sandbox, "patch"), tally.actsOn("pods", judged.Name, "delete"), upgradeClaimLine(r.listed(r.implementer)))
	p.noRead(s, w)
}

func (p *podLife) roundEvictsTheJudgedPod(s *upgradeStep, w podLifeWindow, judged upgradePod, caught podLifeCaught) {
	s.await(3*time.Minute, "the round's write "+caught.Path+" to end pod "+judged.UID, func() (bool, string) {
		return p.uidGone(s, judged), fmt.Sprintf("suspensions and evictions %+v", p.gate.endingsSince(caught.At.Add(-time.Second)))
	})
	evicting := strings.HasSuffix(caught.Path, "/eviction")
	var evicted []podLifeAuditAct
	s.await(time.Minute, "the API server to audit the daemon's write "+caught.Path, func() (bool, string) {
		acts := p.auditSince(s, w).actsOn("sandboxes", judged.Sandbox, "patch")
		if evicting {
			acts = p.auditSince(s, w).actsOn("pods/eviction", judged.Name, "create")
		}
		evicted = slices.DeleteFunc(acts, func(act podLifeAuditAct) bool {
			return act.User != podLifeDaemonUsername || act.At.Before(caught.At.Add(-time.Second))
		})
		return len(evicted) != 0, "no audited write yet"
	})
	if !evicting {
		if caught.Displaced != judged.UID {
			s.fail("the round ended pod %s under a suspension that names pod %q, not it: %+v; audited %+v", judged.UID, caught.Displaced, caught, evicted)
		}
		s.note("the round ended pod %s by a suspension of Sandbox %s that names it, caught at %s; the daemon's audited patches %+v", judged.UID, judged.Sandbox,
			caught.At.Format(time.RFC3339Nano), evicted)
		p.roundRunsInANewPod(s, judged)
		p.noRead(s, w)
		return
	}
	var answered []podLifeCaught
	for _, c := range p.gate.evictionsSince(caught.At.Add(-time.Second)) {
		if c.Displaced == judged.UID && c.Status >= 200 && c.Status < 300 {
			answered = append(answered, c)
		}
	}
	if len(answered) == 0 {
		s.fail("the round ended pod %s, but no eviction whose precondition names it was answered 2xx: the gate's evictions %+v; audited %+v",
			judged.UID, p.gate.evictionsSince(caught.At.Add(-time.Second)), evicted)
	}
	s.note("the round's eviction of pod %s, precondition %s, was answered %d at %s; the daemon's audited evictions %+v", judged.Name, answered[0].Displaced,
		answered[0].Status, answered[0].At.Format(time.RFC3339Nano), evicted)
	p.roundRunsInANewPod(s, judged)
	p.noRead(s, w)
}

func (p *podLife) roundRunsInANewPod(s *upgradeStep, judged upgradePod) {
	r := p.upgradeRun
	var running string
	if testwait.Holds(5*time.Minute, 2*time.Second, func() bool {
		held := operatorClaimOf(r.listed(r.implementer))
		running = upgradeClaimLine(r.listed(r.implementer))
		return held.Locator != nil && held.Locator.Sandbox != nil && held.Locator.Sandbox.PodUID != judged.UID
	}) {
		s.note("%s runs in a new pod: %s", r.implementer, running)
	} else {
		s.note("%s did not run in a new pod within 5m0s of the eviction: %s", r.implementer, running)
	}
}

func TestThePodLifecycleGateCatchesEitherEndingOfTheJudgedPod(t *testing.T) {
	t.Parallel()
	const uid, other = "11111111-2222-3333-4444-555555555555", "66666666-7777-8888-9999-000000000000"
	pod := upgradePod{Name: "legion-x-1", UID: uid, Sandbox: "legion-x-1"}
	sandbox, pods := "/apis/agents.x-k8s.io/v1beta1/namespaces/legion/sandboxes/", "/api/v1/namespaces/legion/pods/"
	eviction := `{"kind":"Eviction","apiVersion":"policy/v1","metadata":{"name":"legion-x-1"},"deleteOptions":{"preconditions":{"uid":"` + uid + `"}}}`
	suspension := func(annotation, named string) string {
		return `{"metadata":{"annotations":{"` + annotation + `":"` + named + `"}},"spec":{"operatingMode":"Suspended"}}`
	}
	match := podLifeEndingOf(pod)
	for _, tc := range []struct {
		name, method, path, body string
		want                     bool
	}{
		{"the eviction of the judged pod", http.MethodPost, pods + "legion-x-1/eviction", eviction, true},
		{"a suspension that names the judged pod", http.MethodPatch, sandbox + "legion-x-1", suspension(podLifeDisplacedPod, uid), true},
		{"a suspension that names the judged pod by the round's mark", http.MethodPatch, sandbox + "legion-x-1", suspension(podLifeRoundDisplaced, uid), true},
		{"the eviction of another pod", http.MethodPost, pods + "legion-y-1/eviction", eviction, false},
		{"a suspension that names another pod", http.MethodPatch, sandbox + "legion-x-1", suspension(podLifeDisplacedPod, other), false},
		{"a suspension of another Sandbox", http.MethodPatch, sandbox + "legion-y-1", suspension(podLifeDisplacedPod, uid), false},
		{"the round's mark with no suspension", http.MethodPatch, sandbox + "legion-x-1", `{"metadata":{"annotations":{"` + podLifeRoundDisplaced + `":"` + uid + `"}}}`, false},
	} {
		if got := match(httptest.NewRequest(tc.method, tc.path, nil), []byte(tc.body)); got != tc.want {
			t.Errorf("%s: the gate matches %t, want %t", tc.name, got, tc.want)
		}
	}
	for body, want := range map[string]string{eviction: uid, `{"deleteOptions":{}}`: "", `{"deleteOptions":{"preconditions":{}}}`: ""} {
		if got := podLifeEvictionUID([]byte(body)); got != want {
			t.Errorf("the precondition of %s reads %q, want %q", body, got, want)
		}
	}
}
