//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	podLifeSibling        = claim.RoleTester
	podLifeStartWindow    = 3 * time.Minute
	podLifeDisplacedPod   = "legion.dev/displaced-pod"
	podLifeUnrenderedDisk = `{"spec":{"volumeClaimTemplates":[{"metadata":{"name":"podlife-unrendered"},` +
		`"spec":{"accessModes":["ReadWriteOnce"],"resources":{"requests":{"storage":"1Gi"}}}}]}}`
)

func (p *podLife) startStepRuns() map[string]func(*upgradeStep) {
	return map[string]func(*upgradeStep){
		"a-start-replaces-the-pod-only-after-the-siblings-turn":                          func(s *upgradeStep) { p.startOverActivity(s, "running turn") },
		"a-start-replaces-the-pod-only-after-the-siblings-writer":                        func(s *upgradeStep) { p.startOverActivity(s, "background writer") },
		"a-start-replaces-only-the-pod-it-judged":                                        p.startOverStaleTarget,
		"a-start-loses-its-replacement-answer":                                           p.startLosesAnswer,
		"the-boot-settles-the-starts-act-once":                                           p.bootSettlesStart,
		"a-start-over-an-unbound-launcher-replaces-the-pod-only-after-the-siblings-turn": func(s *upgradeStep) { p.startOverUnboundLauncher(s, true) },
		"a-start-over-an-unbound-launcher-replaces-the-idle-pod":                         func(s *upgradeStep) { p.startOverUnboundLauncher(s, false) },
	}
}

type podLifeGate struct {
	inner     string
	proxy     *httputil.ReverseProxy
	mu        sync.Mutex
	rule      *podLifeGateRule
	seen      []podLifeCaught
	evictions []podLifeCaught
}

type podLifeGateRule struct {
	match   func(*http.Request, []byte) bool
	lose    bool
	caught  chan podLifeCaught
	release chan struct{}
	dropped atomic.Int64
}

func (rule *podLifeGateRule) droppedAt() time.Time {
	if at := rule.dropped.Load(); at != 0 {
		return time.Unix(0, at).UTC()
	}
	return time.Time{}
}

type podLifeCaught struct {
	At        time.Time `json:"at"`
	Path      string    `json:"path"`
	Body      string    `json:"body"`
	Displaced string    `json:"displaced,omitempty"`
	Status    int       `json:"status,omitempty"`
	Err       string    `json:"err,omitempty"`
}

type podLifeSuspension struct {
	Metadata struct {
		Annotations map[string]*string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		OperatingMode string `json:"operatingMode"`
	} `json:"spec"`
}

func podLifeSuspendedNaming(body []byte) (string, bool) {
	var patch podLifeSuspension
	if json.Unmarshal(body, &patch) != nil || patch.Spec.OperatingMode != "Suspended" {
		return "", false
	}
	if named := patch.Metadata.Annotations[podLifeDisplacedPod]; named != nil {
		return *named, true
	}
	if named := patch.Metadata.Annotations[podLifeRoundDisplaced]; named != nil {
		return *named, true
	}
	return "", true
}

func (p *podLife) installGate() {
	inner, err := clientcmd.LoadFromFile(p.daemonKubeconfig)
	if err != nil {
		p.t.Fatalf("read the daemon's kubeconfig %s: %v", p.daemonKubeconfig, err)
	}
	kubeContext, ok := inner.Contexts[inner.CurrentContext]
	if !ok || inner.Clusters[kubeContext.Cluster] == nil {
		p.t.Fatalf("the daemon's kubeconfig %s names no cluster of its context %q", p.daemonKubeconfig, inner.CurrentContext)
	}
	cluster := inner.Clusters[kubeContext.Cluster]
	target, err := url.Parse(cluster.Server)
	if err != nil {
		p.t.Fatal(err)
	}
	p.gate = &podLifeGate{inner: cluster.Server, proxy: httputil.NewSingleHostReverseProxy(target)}
	cluster.Server = serveRoleProfileHTTP(p.t, "127.0.0.1", "127.0.0.1", p.gate)
	file := filepath.Join(p.work, "daemon-kubeconfig-gate")
	if err := clientcmd.WriteToFile(*inner, file); err != nil {
		p.t.Fatal(err)
	}
	p.daemonKubeconfig = file
	fmt.Printf("   the daemon's Kubernetes requests pass the driver's gate at %s before its audited proxy %s\n", cluster.Server, p.gate.inner)
}

func (g *podLifeGate) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodPost && req.Body != nil && strings.HasSuffix(req.URL.Path, "/eviction") {
		body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
		req.Body = io.NopCloser(bytes.NewReader(body))
		if err == nil {
			g.serveEviction(w, req, body)
			return
		}
	}
	if req.Method == http.MethodPatch && req.Body != nil && strings.Contains(req.URL.Path, "/sandboxes/") {
		body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
		req.Body = io.NopCloser(bytes.NewReader(body))
		if err == nil {
			if displaced, suspends := podLifeSuspendedNaming(body); suspends {
				g.mu.Lock()
				g.seen = append(g.seen, podLifeCaught{At: time.Now().UTC(), Path: req.URL.Path, Body: string(body), Displaced: displaced})
				rule := g.rule
				if rule != nil && rule.match(req, body) {
					g.rule = nil
				} else {
					rule = nil
				}
				g.mu.Unlock()
				if rule != nil {
					g.serveRule(w, req, body, displaced, rule)
					return
				}
			}
		}
	}
	g.proxy.ServeHTTP(w, req)
}

func (g *podLifeGate) serveRule(w http.ResponseWriter, req *http.Request, body []byte, displaced string, rule *podLifeGateRule) {
	caught := podLifeCaught{At: time.Now().UTC(), Path: req.URL.Path, Body: string(body), Displaced: displaced}
	if !rule.lose {
		rule.caught <- caught
		select {
		case <-rule.release:
		case <-req.Context().Done():
			rule.dropped.Store(time.Now().UnixNano())
			return
		}
		g.proxy.ServeHTTP(w, req)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), time.Minute)
	defer cancel()
	out, err := http.NewRequestWithContext(ctx, req.Method, g.inner+req.URL.RequestURI(), bytes.NewReader(body))
	if err == nil {
		out.Header = req.Header.Clone()
		var resp *http.Response
		if resp, err = http.DefaultClient.Do(out); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			caught.Status = resp.StatusCode
		}
	}
	if err != nil {
		caught.Err = err.Error()
	}
	rule.caught <- caught
	<-req.Context().Done()
}

func (g *podLifeGate) arm(match func(*http.Request, []byte) bool, lose bool) *podLifeGateRule {
	rule := &podLifeGateRule{match: match, lose: lose, caught: make(chan podLifeCaught, 1), release: make(chan struct{})}
	g.mu.Lock()
	g.rule = rule
	g.mu.Unlock()
	return rule
}

func (g *podLifeGate) suspensionsSince(at time.Time) []podLifeCaught {
	g.mu.Lock()
	defer g.mu.Unlock()
	var since []podLifeCaught
	for _, c := range g.seen {
		if !c.At.Before(at) {
			since = append(since, c)
		}
	}
	return since
}

func (rule *podLifeGateRule) await(s *upgradeStep, within time.Duration, what string) podLifeCaught {
	select {
	case caught := <-rule.caught:
		return caught
	case <-time.After(within):
		s.fail("%s did not reach the driver's gate within %s", what, within)
	}
	return podLifeCaught{}
}

// podLifeEndingOf matches a write that ends the judged pod in either shape the daemon uses: an eviction of the pod by its name,
// whose precondition names a UID, or a suspension of its Sandbox that names the pod. The gate catches the first of them.
func podLifeEndingOf(pod upgradePod) func(*http.Request, []byte) bool {
	eviction, suspension := podLifeEvictionOf(pod.Name), podLifeSuspensionOf(pod.Sandbox, pod.UID)
	return func(req *http.Request, body []byte) bool { return eviction(req, body) || suspension(req, body) }
}

func (g *podLifeGate) endingsSince(at time.Time) []podLifeCaught {
	return append(g.suspensionsSince(at), g.evictionsSince(at)...)
}

func podLifeSuspensionOf(sandbox, podUID string) func(*http.Request, []byte) bool {
	return func(req *http.Request, body []byte) bool {
		displaced, suspends := podLifeSuspendedNaming(body)
		return suspends && displaced == podUID && strings.HasSuffix(req.URL.Path, "/sandboxes/"+sandbox)
	}
}

func (p *podLife) unrenderDisk(s *upgradeStep) string {
	r := p.upgradeRun
	sandbox := p.sandboxUID(r.pod1.Sandbox)
	p.kubectl(p.t, nil, "-n", podLifeNamespace, "patch", "sandboxes.agents.x-k8s.io", r.pod1.Sandbox, "--type=merge", "-p", podLifeUnrenderedDisk)
	until := time.Now().Add(20 * time.Second)
	s.await(time.Minute, "pod "+r.pod1.UID+" to keep running under the Sandbox's new disk shape", func() (bool, string) {
		if r.podGone(s, r.pod1) || p.sandboxUID(r.pod1.Sandbox) != sandbox {
			s.fail("the new disk shape of Sandbox %s replaced pod %s before any start of Legion's, so it cannot be the start's trigger", r.pod1.Sandbox, r.pod1.UID)
		}
		return !time.Now().Before(until), "observing"
	})
	s.note("Sandbox %s (%s) now holds a volume claim template the daemon does not render; pod %s kept running for 20s", r.pod1.Sandbox, sandbox, r.pod1.UID)
	return sandbox
}

func (p *podLife) spawnSibling(s *upgradeStep) <-chan string {
	body, err := json.Marshal(api.SpawnRequest{Tree: p.issue, Issue: p.issue, Role: podLifeSibling})
	if err != nil {
		s.fail("encode the start of the %s: %v", podLifeSibling, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.d.base+"/legion/v1/operator/claims", bytes.NewReader(body))
	if err != nil {
		cancel()
		s.fail("build the start of the %s: %v", podLifeSibling, err)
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
	s.note("at %s the operator starts the %s of %s, whose pod runs the implementer", time.Now().UTC().Format(time.RFC3339Nano), podLifeSibling, p.issue)
	return answered
}

func (p *podLife) siblingClaim() (api.OperatorClaim, bool) {
	status, body := p.d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
	if status != http.StatusOK {
		return api.OperatorClaim{}, false
	}
	var list struct {
		Claims []api.OperatorClaim `json:"claims"`
	}
	if json.Unmarshal(body, &list) != nil {
		return api.OperatorClaim{}, false
	}
	for _, held := range list.Claims {
		if held.Issue == p.issue && held.Role == podLifeSibling {
			return held, true
		}
	}
	return api.OperatorClaim{}, false
}

func (p *podLife) issueActs(s *upgradeStep) []store.PodReplacement {
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	rows, err := p.st.PodReplacements(ctx, p.ptoken)
	if err != nil {
		s.fail("read the records of replacements: %v", err)
	}
	return slices.DeleteFunc(rows, func(row store.PodReplacement) bool { return row.Issue != p.issue })
}

func podLifeActLine(rows []store.PodReplacement) string {
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		lines = append(lines, fmt.Sprintf("%s takes %s %s (pod %s): %s", row.Operation, row.Act.Takes, row.Act.Target, row.PodUID, row.Record))
	}
	return "[" + strings.Join(lines, "; ") + "]"
}

func (p *podLife) siblingSeen(s *upgradeStep, activity string) string {
	r := p.upgradeRun
	implementer := operatorClaimOf(r.listed(r.implementer))
	line := fmt.Sprintf("the implementer is %s, in turn %t, process gone %t, last death %q, stand-in holding request %d",
		implementer.State, implementer.InTurn, implementer.ProcessGone, implementer.LastDeathCause, r.model.holding())
	if activity == "background writer" && !r.podGone(s, r.pod1) {
		line += fmt.Sprintf(", writer heartbeat %d bytes", len(r.podExec(s, r.pod1, `cat `+upgradeWriterHeartbeat+` 2>/dev/null || true`)))
	}
	return line
}

func (p *podLife) startTook(s *upgradeStep, firstOp int, since time.Time, sandbox string) string {
	r := p.upgradeRun
	suspended := p.suspendedSince(firstOp, r.pod1.Sandbox)
	gone, replaced := r.podGone(s, r.pod1), p.sandboxUID(r.pod1.Sandbox) != sandbox
	if !suspended && !gone && !replaced {
		return ""
	}
	return fmt.Sprintf("Sandbox suspended %t, pod gone %t, Sandbox replaced %t; the daemon's suspensions %+v; recorded acts %s",
		suspended, gone, replaced, p.gate.endingsSince(since), podLifeActLine(p.issueActs(s)))
}

func (p *podLife) endActivity(s *upgradeStep, activity string) time.Time {
	r := p.upgradeRun
	ended := time.Now().UTC()
	if activity == "running turn" {
		r.model.let()
	} else {
		r.podExec(s, r.pod1, `touch `+upgradeWriterStop)
	}
	return ended
}

func (p *podLife) startOverActivity(s *upgradeStep, activity string) {
	r := p.upgradeRun
	if ok, read := p.active(s, activity); !ok {
		s.fail("the sibling's %s is not running before the start: %s", activity, read)
	}
	w := p.window()
	firstOp := r.kubePosition()
	sandbox := p.unrenderDisk(s)
	since := time.Now().UTC()
	answered := p.spawnSibling(s)
	until := since.Add(podLifeStartWindow)
	p.watchNoRead(s, w, podLifeStartWindow, "the start's wait while the sibling's "+activity+" runs", func() {
		if !time.Now().Before(until) {
			return
		}
		if took := p.startTook(s, firstOp, since, sandbox); took != "" {
			s.fail("the start of the %s replaced pod %s while the sibling's %s ran: %s; %s", podLifeSibling, r.pod1.UID, activity, took, p.siblingSeen(s, activity))
		}
		if ok, read := p.active(s, activity); !ok {
			s.fail("the sibling's %s ended while the start waited, before the driver ended it: %s; %s", activity, read, p.siblingSeen(s, activity))
		}
	})
	s.note("over %s the start of the %s left pod %s while the sibling's %s ran", podLifeStartWindow, podLifeSibling, r.pod1.UID, activity)
	ended := p.endActivity(s, activity)
	s.await(5*time.Minute, "the start to replace pod "+r.pod1.UID+" once the sibling's "+activity+" ended", func() (bool, string) {
		return p.uidGone(s, r.pod1), r.pod1.UID
	})
	deleted := p.requireAuditedDelete(s, w, r.pod1)
	if deleted.At.Before(ended) {
		s.fail("the start of the %s replaced pod %s at %s, before the sibling's %s ended at %s", podLifeSibling, r.pod1.UID, deleted.At, activity, ended)
	}
	p.siblingRunsInANewPod(s, answered)
	p.noRead(s, w)
}

func (p *podLife) siblingRunsInANewPod(s *upgradeStep, answered <-chan string) {
	r := p.upgradeRun
	var started api.OperatorClaim
	s.await(5*time.Minute, "the "+string(podLifeSibling)+" to run in the issue's new pod", func() (bool, string) {
		held, ok := p.siblingClaim()
		pods := r.livePods(s, r.issue)
		started = held
		return ok && held.Locator != nil && held.Locator.Sandbox != nil && held.Locator.Sandbox.PodUID != r.pod1.UID &&
				len(pods) == 1 && pods[0].UID == held.Locator.Sandbox.PodUID,
			fmt.Sprintf("claim %+v, pods %+v", held.Locator, pods)
	})
	select {
	case answer := <-answered:
		s.note("the start's answer: %s", answer)
	case <-time.After(time.Minute):
		s.fail("the operator's start of the %s did not answer", podLifeSibling)
	}
	if rows := p.issueActs(s); len(rows) != 0 {
		s.fail("the start's recorded act still stands after it replaced the pod: %s", podLifeActLine(rows))
	}
	s.note("the %s %s runs in pod %s, and no recorded act of the start stands", podLifeSibling, started.Token, started.Locator.Sandbox.PodUID)
}

func (p *podLife) awaitIdle(s *upgradeStep) {
	r := p.upgradeRun
	r.model.let()
	s.await(time.Minute, "the implementer to be between turns", func() (bool, string) {
		role := r.listed(r.implementer)
		return role["inTurn"] == false && role["locator"] != nil, upgradeClaimLine(role)
	})
}

func (p *podLife) recreatePod(s *upgradeStep, old upgradePod) upgradePod {
	r := p.upgradeRun
	ctx, cancel := context.WithTimeout(p.t.Context(), 3*time.Minute)
	defer cancel()
	zero := int64(0)
	if err := r.kube.CoreV1().Pods(podLifeNamespace).Delete(ctx, old.Name,
		metav1.DeleteOptions{GracePeriodSeconds: &zero, Preconditions: metav1.NewUIDPreconditions(old.UID)}); err != nil {
		s.fail("delete pod %s to recreate it: %v", old.UID, err)
	}
	var newer upgradePod
	s.await(3*time.Minute, "the Sandbox to make a new pod in place of "+old.UID, func() (bool, string) {
		live := r.livePods(s, r.issue)
		at := slices.IndexFunc(live, func(pod upgradePod) bool { return pod.UID != old.UID && pod.Sandbox == old.Sandbox })
		if at >= 0 {
			newer = live[at]
			return true, newer.UID
		}
		return false, fmt.Sprintf("%+v", live)
	})
	return newer
}

func (p *podLife) startOverStaleTarget(s *upgradeStep) {
	r := p.upgradeRun
	p.awaitIdle(s)
	w := p.window()
	rule := p.gate.arm(podLifeEndingOf(r.pod1), false)
	sandbox := p.plantStartTrigger(s)
	answered := p.spawnSibling(s)
	caught := rule.await(s, 5*time.Minute, "the start's suspension of pod "+r.pod1.UID)
	p.requireStartJudgedPod(s)
	s.note("the driver holds the start's suspension of Sandbox %s (%s), which names pod %s: %s; recorded acts %s", r.pod1.Sandbox, sandbox,
		caught.Displaced, caught.Body, podLifeActLine(p.issueActs(s)))
	newer := p.recreatePod(s, r.pod1)
	released := time.Now().UTC()
	close(rule.release)
	s.note("pod %s was recreated as %s (%s) under Sandbox %s while the start's suspension was held; the driver released the hold at %s, %s after the gate caught it",
		r.pod1.UID, newer.UID, newer.Phase, newer.Sandbox, released.Format(time.RFC3339Nano), released.Sub(caught.At).Round(time.Millisecond))
	read := podLifeStaleRead{judged: r.pod1.UID, newer: newer.UID, heldAt: caught.At}
	until := released.Add(2 * time.Minute)
	s.await(3*time.Minute, "the observation window after the held suspension went on", func() (bool, string) {
		read.dropped, read.newerGone, read.named = rule.droppedAt(), p.uidGone(s, newer), nil
		suspensions := p.gate.endingsSince(caught.At.Add(-time.Second))
		for _, c := range suspensions {
			read.named = append(read.named, c.Displaced)
		}
		if failure := podLifeStaleVerdict(read); failure != "" {
			s.fail("%s; the gate's suspensions %+v; recorded acts %s; %s", failure, suspensions, podLifeActLine(p.issueActs(s)), p.siblingSeen(s, ""))
		}
		if read.newerGone {
			return true, "the newer pod went under a suspension that names it"
		}
		return !time.Now().Before(until), "observing"
	})
	p.siblingRunsInANewPod(s, answered)
	p.noRead(s, w)
}

func (p *podLife) startLosesAnswer(s *upgradeStep) {
	r := p.upgradeRun
	p.awaitIdle(s)
	rule := p.gate.arm(podLifeEndingOf(r.pod1), true)
	p.plantStartTrigger(s)
	p.spawnSibling(s)
	caught := rule.await(s, 5*time.Minute, "the start's suspension of pod "+r.pod1.UID)
	if caught.Err != "" || caught.Status < 200 || caught.Status >= 300 {
		s.fail("the API server did not accept the start's suspension the driver forwarded: %+v", caught)
	}
	judged := p.requireStartJudgedPod(s)
	p.lostActs = p.issueActs(s)
	s.note("the API server answered the start's suspension of Sandbox %s with %d at %s; the daemon got no answer; recorded acts %s",
		r.pod1.Sandbox, caught.Status, caught.At.Format(time.RFC3339Nano), podLifeActLine(p.lostActs))
	if len(p.lostActs) == 0 && strings.HasPrefix(judged.By, "update round") {
		s.fail("UNKNOWN: the write the gate caught (%s) ends pod %s for %s, and no act stands for it in the daemon's records, so this arm cannot show whether the boot settles one",
			caught.Path, r.pod1.UID, judged.By)
	}
	if len(p.lostActs) == 0 {
		s.fail("the start recorded no act before its suspension, so no record can show whether the boot settles it")
	}
	r.d.stop()
	s.note("the daemon stopped with the start's act recorded and its answer lost")
}

func (p *podLife) bootSettlesStart(s *upgradeStep) {
	r := p.upgradeRun
	w := p.window()
	booted := time.Now().UTC()
	r.boot(s, r.images[0])
	boot := p.currentBoot()
	lost := map[string]bool{}
	for _, row := range p.lostActs {
		lost[row.Operation] = true
	}
	s.await(5*time.Minute, "the boot to settle the start's recorded act "+fmt.Sprint(slices.Sorted(maps.Keys(lost))), func() (bool, string) {
		p.noRead(s, w)
		rows := p.issueActs(s)
		return !slices.ContainsFunc(rows, func(row store.PodReplacement) bool { return lost[row.Operation] }), podLifeActLine(rows)
	})
	s.note("by %s the boot of %s settled the start's recorded act", time.Now().UTC().Format(time.RFC3339Nano), booted.Format(time.RFC3339Nano))
	answered := make(chan string, 1)
	answered <- "the start was asked before the restart"
	p.siblingRunsInANewPod(s, answered)
	tally := p.auditSince(s, w)
	creates := slices.DeleteFunc(tally.actsOn("sandboxes", r.pod1.Sandbox, "create"), func(act podLifeAuditAct) bool {
		return act.User != podLifeDaemonUsername
	})
	want := 1
	if strings.HasSuffix(p.arm, "-unbound") {
		want = 0
	}
	if len(creates) != want {
		s.fail("after the restart the daemon created Sandbox %s %d times, want %d: %+v", r.pod1.Sandbox, len(creates), want, creates)
	}
	var named []string
	for _, line := range p.logged(s, boot, "") {
		msg, _ := line["msg"].(string)
		if op, _ := line["operation"].(string); lost[op] {
			named = append(named, msg)
		}
	}
	s.note("the boot's log lines naming the act: %q", named)
	p.noRead(s, w)
}

const podLifeUnboundReason = "the pod's launchers are not bound to it"

func (p *podLife) unbindLauncher(s *upgradeStep) (string, time.Time) {
	r := p.upgradeRun
	ctx, cancel := context.WithTimeout(p.t.Context(), 30*time.Second)
	defer cancel()
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleMerger, claim.RolePlanner, claim.RoleArchitect} {
		name := r.pod1.Sandbox + "-" + string(role) + "-boot"
		if _, err := r.kube.CoreV1().Secrets(podLifeNamespace).Get(ctx, name, metav1.GetOptions{}); err != nil {
			continue
		}
		s.note("planting: delete the %s's launcher Secret %s of Sandbox %s while pod %s runs", role, name, r.pod1.Sandbox, r.pod1.UID)
		planted := time.Now().UTC()
		if err := r.kube.CoreV1().Secrets(podLifeNamespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil {
			s.fail("UNKNOWN: delete the launcher Secret %s: %v", name, err)
		}
		return name, planted
	}
	s.fail("UNKNOWN: Sandbox %s holds no launcher Secret of a role other than the implementer and the tester", r.pod1.Sandbox)
	return "", time.Time{}
}

const podLifeRoundOpensLine = "supervise: an update round opens over this issue's pod, which a role waits for or whose repository the issue has left"

type podLifeJudgment struct {
	By, PodUID string
}

// unboundJudgment finds the daemon's judgment of the pre-fault pod over its unbound launchers: a start's act that gives the
// reason, an update round's act whose reasons hold it, or, once the round's record is finished, the log line that opened the round.
func (p *podLife) unboundJudgment(s *upgradeStep) (podLifeJudgment, bool) {
	r := p.upgradeRun
	for _, row := range p.issueActs(s) {
		var rec replacementRecord
		if json.Unmarshal(row.Record, &rec) != nil || row.PodUID != r.pod1.UID {
			continue
		}
		if rec.Why == podLifeUnboundReason {
			return podLifeJudgment{By: "the start's act " + row.Operation, PodUID: row.PodUID}, true
		}
		if strings.Contains(rec.Reasons, podLifeUnboundReason) {
			return podLifeJudgment{By: fmt.Sprintf("update round %s's act %s (%s)", rec.Round, row.Operation, rec.Reasons), PodUID: row.PodUID}, true
		}
	}
	for _, line := range p.logged(s, p.currentBoot(), podLifeRoundOpensLine) {
		reasons, _ := line["reasons"].(string)
		if line["msg"] == podLifeRoundOpensLine && line["pod"] == r.pod1.UID && strings.Contains(reasons, podLifeUnboundReason) {
			return podLifeJudgment{By: fmt.Sprintf("update round %v, opened at %v (%s)", line["round"], line["time"], reasons), PodUID: r.pod1.UID}, true
		}
	}
	return podLifeJudgment{}, false
}

func (p *podLife) startOverUnboundLauncher(s *upgradeStep, held bool) {
	r := p.upgradeRun
	if held {
		if ok, read := p.active(s, "running turn"); !ok {
			s.fail("UNKNOWN: the implementer's turn is not running before the fault: %s", read)
		}
	} else {
		p.awaitIdle(s)
	}
	w := p.window()
	sandbox := p.sandboxUID(r.pod1.Sandbox)
	rule := p.gate.arm(podLifeEndingOf(r.pod1), false)
	secret, planted := p.unbindLauncher(s)
	quiet := planted.Add(20 * time.Second)
	s.await(time.Minute, "pod "+r.pod1.UID+" to keep running without the launcher Secret "+secret, func() (bool, string) {
		if r.podGone(s, r.pod1) || p.sandboxUID(r.pod1.Sandbox) != sandbox || len(p.gate.endingsSince(planted)) != 0 {
			s.fail("UNKNOWN: pod %s was replaced, suspended or evicted after the launcher Secret %s went and before any start: suspensions and evictions %+v",
				r.pod1.UID, secret, p.gate.endingsSince(planted))
		}
		return !time.Now().Before(quiet), "observing"
	})
	s.note("pod %s of Sandbox %s (%s) kept running for 20s without the launcher Secret %s", r.pod1.UID, r.pod1.Sandbox, sandbox, secret)
	if held {
		if ok, read := p.active(s, "running turn"); !ok {
			s.fail("UNKNOWN: the implementer's turn ended after the launcher Secret %s went and before any start: %s", secret, read)
		}
	}
	answered := p.spawnSibling(s)
	window := podLifeStartWindow
	if !held {
		window = 5 * time.Minute
	}
	var caught podLifeCaught
	select {
	case caught = <-rule.caught:
	case <-time.After(window):
	}
	judged, recorded := p.unboundJudgment(s)
	turn := operatorClaimOf(r.listed(r.implementer))
	running, read := p.active(s, "running turn")
	if !caught.At.IsZero() {
		close(rule.release)
		if !recorded {
			s.fail("UNKNOWN: the write the gate caught (%s) names pod %s, but no act or update round of the daemon gives %q for it: %s", caught.Path, caught.Displaced,
				podLifeUnboundReason, podLifeActLine(p.issueActs(s)))
		}
		s.note("the daemon judged pod %s with %q (%s) and sent %s at %s", judged.PodUID, podLifeUnboundReason, judged.By, caught.Path, caught.At.Format(time.RFC3339Nano))
		if held && !running {
			s.fail("the implementer's turn ended before the driver ended it, and the start's suspension of pod %s came at %s: %s; %s", r.pod1.UID,
				caught.At.Format(time.RFC3339Nano), read, p.siblingSeen(s, "running turn"))
		}
		if held {
			p.failSuspendedOverTurn(s, w, caught, turn, read)
		}
	} else {
		if !held {
			s.fail("the start of the %s did not replace the idle pod %s over its unbound launcher within %s: recorded acts %s", podLifeSibling, r.pod1.UID, window,
				podLifeActLine(p.issueActs(s)))
		}
		if !recorded {
			s.fail("UNKNOWN: within %s the start recorded no act with %q for pod %s, so the trigger did not fire: recorded acts %s", window, podLifeUnboundReason,
				r.pod1.UID, podLifeActLine(p.issueActs(s)))
		}
		if !running {
			s.fail("the implementer's turn ended while the start waited, before the driver ended it: %s; %s", read, p.siblingSeen(s, "running turn"))
		}
		s.note("over %s the start judged pod %s with %q and did not suspend it while the implementer's turn ran", window, r.pod1.UID, podLifeUnboundReason)
		ended := p.endActivity(s, "running turn")
		caught = rule.await(s, 5*time.Minute, "the start's suspension of pod "+r.pod1.UID+" once the turn ended")
		close(rule.release)
		if caught.At.Before(ended) {
			s.fail("the start suspended pod %s at %s, before the turn ended at %s", r.pod1.UID, caught.At, ended)
		}
	}
	s.await(5*time.Minute, "the start to replace pod "+r.pod1.UID, func() (bool, string) {
		return p.uidGone(s, r.pod1), r.pod1.UID
	})
	p.requireAuditedDelete(s, w, r.pod1)
	p.siblingRunsInANewPod(s, answered)
	p.noRead(s, w)
}

func (p *podLife) failSuspendedOverTurn(s *upgradeStep, w podLifeWindow, caught podLifeCaught, turn api.OperatorClaim, read string) {
	r := p.upgradeRun
	var patches []podLifeAuditAct
	s.await(time.Minute, "the API server to audit the write the gate caught at "+caught.Path, func() (bool, string) {
		acts := p.auditSince(s, w).actsOn("sandboxes", r.pod1.Sandbox, "patch")
		if strings.HasSuffix(caught.Path, "/eviction") {
			acts = p.auditSince(s, w).actsOn("pods/eviction", r.pod1.Name, "create")
		}
		patches = slices.DeleteFunc(acts, func(act podLifeAuditAct) bool {
			return act.User != podLifeDaemonUsername || act.At.Before(caught.At)
		})
		return len(patches) != 0, "no audited write yet"
	})
	var ended time.Time
	s.await(3*time.Minute, "the implementer's turn to end", func() (bool, string) {
		now := operatorClaimOf(r.listed(r.implementer))
		if now.InTurn {
			return false, upgradeClaimLine(r.listed(r.implementer))
		}
		ended = time.Now().UTC()
		if now.LastTurnEnd != nil {
			ended = *now.LastTurnEnd
		}
		return true, ""
	})
	start := "unknown"
	if turn.LastTurnStart != nil {
		start = turn.LastTurnStart.Format(time.RFC3339Nano)
	}
	s.fail("the start of the %s ended pod %s while the implementer's turn ran: the driver's gate held %s at %s, the API server audited %+v; the turn started %s and ended %s; the implementer before the suspension: %s; the gate's suspensions %+v",
		podLifeSibling, r.pod1.UID, caught.Path, caught.At.Format(time.RFC3339Nano), patches, start, ended.Format(time.RFC3339Nano), read, p.gate.endingsSince(caught.At.Add(-time.Second)))
}

func (p *podLife) plantStartTrigger(s *upgradeStep) string {
	if !strings.HasSuffix(p.arm, "-unbound") {
		return p.unrenderDisk(s)
	}
	r := p.upgradeRun
	sandbox := p.sandboxUID(r.pod1.Sandbox)
	secret, planted := p.unbindLauncher(s)
	quiet := planted.Add(20 * time.Second)
	s.await(time.Minute, "pod "+r.pod1.UID+" to keep running without the launcher Secret "+secret, func() (bool, string) {
		if r.podGone(s, r.pod1) || p.sandboxUID(r.pod1.Sandbox) != sandbox || len(p.gate.endingsSince(planted)) != 0 {
			s.fail("UNKNOWN: pod %s was replaced, suspended or evicted after the launcher Secret %s went and before any start: suspensions and evictions %+v",
				r.pod1.UID, secret, p.gate.endingsSince(planted))
		}
		return !time.Now().Before(quiet), "observing"
	})
	s.note("pod %s of Sandbox %s (%s) kept running for 20s without the launcher Secret %s", r.pod1.UID, r.pod1.Sandbox, sandbox, secret)
	return sandbox
}

func (p *podLife) requireStartJudgedPod(s *upgradeStep) podLifeJudgment {
	if !strings.HasSuffix(p.arm, "-unbound") {
		return podLifeJudgment{}
	}
	judged, ok := p.unboundJudgment(s)
	if !ok {
		s.fail("UNKNOWN: no act or update round of the daemon gives %q for pod %s: %s", podLifeUnboundReason, p.pod1.UID, podLifeActLine(p.issueActs(s)))
	}
	s.note("%s names the pre-fault pod %s with %q", judged.By, judged.PodUID, podLifeUnboundReason)
	return judged
}
