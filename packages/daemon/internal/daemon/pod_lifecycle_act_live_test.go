//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	podLifeUnsettledWindow = 2 * time.Minute
	podLifeSettledStart    = 5 * time.Minute
	podLifeAfterStart      = 2 * time.Minute
	podLifeLaunchedLine    = "supervise: launched"
	podLifeOperatorLine    = "api: operator request"
	podLifeControllerUser  = "system:serviceaccount:agent-sandbox-system:agent-sandbox-controller"
)

type podLifeUnsettled struct {
	w         podLifeWindow
	firstOp   int
	sandbox   string
	triggered time.Time
	began     time.Time
	own       *podLifeClaimRow
}

type podLifeStartIdentity struct {
	Phase      string `json:"phase,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	PlanTask   string `json:"plan_task,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Episode    int64  `json:"episode,omitempty"`
}

type podLifeOwnRecord struct {
	Claim      claim.Token           `json:"claim,omitempty"`
	Generation uint64                `json:"generation,omitempty"`
	Start      *podLifeStartIdentity `json:"start,omitempty"`
	Why        string                `json:"why,omitempty"`
}

type podLifeOwnStart struct {
	Generation uint64
	Start      *podLifeStartIdentity
}

type podLifeClaimRow struct {
	Generation      int64
	StartPhase      string
	StartGeneration int64
	StartPlanTask   string
	Obligation      string
	Kind, Subject   string
	Episode         int64
	Launches        int64
}

func (p *podLife) claimStartRow(s *upgradeStep, token claim.Token) podLifeClaimRow {
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	var row podLifeClaimRow
	if err := p.st.Pool().QueryRow(ctx, `select c.generation::bigint, coalesce(c.start_phase::text, ''), coalesce(c.start_generation, 0)::bigint,
		coalesce(c.start_plan_task::text, ''), c.start_obligation::text, coalesce(c.start_obligation->>'kind', ''),
		coalesce(c.start_obligation->>'subject', ''), coalesce((c.start_obligation->>'episode')::bigint, 0),
		(select coalesce(max(l.generation), 0) from claim_launches l where l.claim = c.token)::bigint
		from claims c where c.token = $1`, string(token)).Scan(&row.Generation, &row.StartPhase, &row.StartGeneration, &row.StartPlanTask,
		&row.Obligation, &row.Kind, &row.Subject, &row.Episode, &row.Launches); err != nil {
		s.fail("UNKNOWN: read the claim row of %s: %v", token, err)
	}
	return row
}

func (row podLifeClaimRow) own(s *upgradeStep) podLifeOwnStart {
	obliged := row.Obligation != "{}"
	if obliged && (row.Kind == "" || row.Subject == "" || row.Episode == 0) {
		s.fail("UNKNOWN: the claim's start_obligation %s lacks a kind, subject or episode the planted start must carry", row.Obligation)
	}
	start := podLifeStartIdentity{Phase: row.StartPhase, Generation: uint64(row.StartGeneration), PlanTask: row.StartPlanTask,
		Kind: row.Kind, Subject: row.Subject, Episode: row.Episode}
	own := podLifeOwnStart{Generation: uint64(row.Generation)}
	if start != (podLifeStartIdentity{}) {
		own.Start = &start
	}
	return own
}

func (p *podLife) ownActReading(s *upgradeStep) string {
	planted := p.unsettled.own
	if planted == nil {
		return ""
	}
	now := p.claimStartRow(s, p.implementer)
	return fmt.Sprintf("; the planted act's generation is %d and max(claim_launches.generation) of %s was %d at the plant and is %d now, so the record's generation equals the newest launch's: %t; the claim row now %+v",
		planted.Generation, p.implementer, planted.Launches, now.Launches, planted.Generation == now.Launches, now)
}

var podLifeStartLines = []string{
	"workflow: the project release starts a queued claim that owns its issue's phase",
	podLifeOperatorLine,
	"supervise: wake ran",
	podLifeLaunchedLine,
}

func (p *podLife) startsBefore(s *upgradeStep, since, write time.Time) string {
	var causes, lines []string
	for _, line := range p.logged(s, p.currentBoot(), "") {
		msg, _ := line["msg"].(string)
		stamp, _ := line["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || at.Before(since) || at.After(write) || !slices.Contains(podLifeStartLines, msg) {
			continue
		}
		text := fmt.Sprintf("%s %q claim=%v role=%v route=%v", stamp, msg, line["claim"], line["role"], line["route"])
		lines = append(lines, text)
		if msg == podLifeStartLines[0] || msg == podLifeOperatorLine && strings.HasPrefix(fmt.Sprint(line["route"]), "POST ") {
			causes = append(causes, text)
		}
	}
	if len(causes) == 0 {
		return fmt.Sprintf("; the start that fired: UNKNOWN, no release start or operator request is logged between %s and the write at %s; start lines %v",
			since.Format(time.RFC3339Nano), write.Format(time.RFC3339Nano), lines)
	}
	return fmt.Sprintf("; the start that fired: %s; the start lines before the write at %s: %v", causes[len(causes)-1], write.Format(time.RFC3339Nano), lines)
}

func (p *podLife) actStepRuns() map[string]func(*upgradeStep) {
	return map[string]func(*upgradeStep){
		"an-unsettled-act-holds-the-releases-completion": func(s *upgradeStep) { p.unsettledActHolds(s, "completion") },
		"an-unsettled-act-holds-the-boot":                func(s *upgradeStep) { p.unsettledActHolds(s, "boot") },
		"an-unsettled-act-holds-a-forced-start":          func(s *upgradeStep) { p.unsettledActHolds(s, "forced") },
		"an-unsettled-own-act-holds-a-forced-start":      func(s *upgradeStep) { p.unsettledActHolds(s, "forced-own") },
		"an-unsettled-act-holds-a-stopped-claim":         func(s *upgradeStep) { p.unsettledActHolds(s, "stopped") },
		"the-settled-act-starts-the-claim-once":          func(s *upgradeStep) { p.settledActStarts(s, 1) },
		"the-settled-act-starts-no-stopped-claim":        func(s *upgradeStep) { p.settledActStarts(s, 0) },
	}
}

func (p *podLife) removeHoldFinalizer() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "kubectl", "--kubeconfig", p.kubeconfig, "--context", p.kubeContext, "-n", podLifeNamespace,
		"patch", "pod", p.pod1.Name, "--type=json", "-p", `[{"op":"remove","path":"/metadata/finalizers"}]`).Run()
}

func (p *podLife) unsettledActHolds(s *upgradeStep, trigger string) {
	r := p.upgradeRun
	if ok, read := p.active(s, "running turn"); !ok {
		s.fail("UNKNOWN: the implementer's turn is not open before the release: %s", read)
	}
	u := &p.unsettled
	u.w, u.firstOp, u.began = p.window(), r.kubePosition(), time.Now().UTC()
	p.release = p.startCLI(s, false, 3*time.Minute)
	s.await(time.Minute, "the release to record itself", func() (bool, string) {
		n := r.releaseRecords(s)
		return n == 1, fmt.Sprintf("%d releases", n)
	})
	u.sandbox = p.sandboxUID(r.pod1.Sandbox)
	var own []podLifeOwnStart
	if trigger == "forced-own" {
		row := p.claimStartRow(s, r.implementer)
		u.own = &row
		own = append(own, row.own(s))
		s.note("the claim row of %s the act is planted from: %+v", r.implementer, row)
	}
	p.acts.Uncertain = p.recordAct(s, runtime.VolumeAct(u.sandbox), r.pod1.UID, "the pod-lifecycle proof's act on the volume of the issue's Sandbox", own...)
	p.kubectl(p.t, nil, "-n", podLifeNamespace, "patch", "pod", r.pod1.Name, "--type=merge",
		"-p", `{"metadata":{"finalizers":["`+podLifeHoldFinalizer+`"]}}`)
	p.t.Cleanup(func() { _ = p.removeHoldFinalizer() })
	p.kubectl(p.t, nil, "-n", podLifeNamespace, "delete", "pod", r.pod1.Name, "--wait=false")
	s.note("pod %s is held deleting by the finalizer %s, so the act %s on the volume of Sandbox %s (%s) cannot be read as made or not made",
		r.pod1.UID, podLifeHoldFinalizer, p.acts.Uncertain.Operation, r.pod1.Sandbox, u.sandbox)
	s.await(4*time.Minute, "the release to judge the pod over the act it cannot read", func() (bool, string) {
		line := p.releaseLine(p.readRelease(s))
		return line.Outcome != api.ReleaseWaiting && line.Outcome != "" || p.unsettledBreak(s) != "", fmt.Sprintf("%+v", line)
	})
	p.unsettledSetup(s)
	p.requireUnsettledHeld(s, "the release's judgment")
	result := p.release.wait(s, 4*time.Minute, p.releaseLine(p.readRelease(s)).Outcome)
	line := p.releaseLine(result)
	unsettled := "the runtime cannot say whether the recorded replacement " + p.acts.Uncertain.Operation
	if line.Outcome != api.ReleaseLeft || !strings.Contains(line.Reason, unsettled) {
		s.fail("the release deleted the pod over an act it could not settle: its line is %+v, want it left saying %q", line, unsettled)
	}
	p.requireUnsettledHeld(s, "the release's completion")
	switch trigger {
	case "boot":
		r.d.stop()
		p.requireUnsettledHeld(s, "the daemon's stop")
		r.boot(s, r.images[0])
	case "forced", "forced-own":
		answered := p.spawnSibling(s)
		go func() { <-answered }()
	case "stopped":
		status, body := p.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.implementer)+"/stop", nil, true)
		if status >= 300 {
			s.fail("UNKNOWN: the operator's stop of %s answered %d %s", r.implementer, status, body)
		}
		s.note("at %s the operator stopped %s: %d %.512s", time.Now().UTC().Format(time.RFC3339Nano), r.implementer, status, body)
	}
	u.triggered = time.Now().UTC()
	until := u.triggered.Add(podLifeUnsettledWindow)
	what := map[string]string{"completion": "the release's completion", "boot": "the boot after the release", "forced": "the operator's start of the " +
		string(podLifeSibling), "forced-own": "the operator's start of the " + string(podLifeSibling) + " over the claim's own act",
		"stopped": "the release's completion and the operator's stop"}[trigger]
	s.await(podLifeUnsettledWindow+time.Minute, "the window after "+what, func() (bool, string) {
		p.requireUnsettledHeld(s, what)
		return !time.Now().Before(until), "observing"
	})
	p.noRead(s, u.w)
	s.note("for %s after %s at %s, while act %s stood unsettled, no start suspended Sandbox %s or replaced pod %s%s",
		podLifeUnsettledWindow, what, u.triggered.Format(time.RFC3339Nano), p.acts.Uncertain.Operation, r.pod1.Sandbox, r.pod1.UID, p.ownActReading(s))
}

func (p *podLife) unsettledSetup(s *upgradeStep) {
	r := p.upgradeRun
	rows := p.issueActs(s)
	if !slices.ContainsFunc(rows, func(row store.PodReplacement) bool {
		return row.Operation == p.acts.Uncertain.Operation && row.PodUID == r.pod1.UID && row.Act.Takes == runtime.TakesVolume &&
			row.Act.Target == p.unsettled.sandbox
	}) {
		s.fail("UNKNOWN: the daemon's records hold no act %s on the volume of Sandbox %s for pod %s: %s", p.acts.Uncertain.Operation,
			p.unsettled.sandbox, r.pod1.UID, podLifeActLine(rows))
	}
	s.note("the daemon's records hold the unsettled act: %s", podLifeActLine(rows))
}

func (p *podLife) unsettledBreak(s *upgradeStep) string {
	r := p.upgradeRun
	u := p.unsettled
	var broke []string
	for _, op := range p.kubeOpsSince(u.firstOp) {
		if op.Action == "suspend" && strings.HasSuffix(op.Path, "/sandboxes/"+r.pod1.Sandbox) && op.Status >= 200 && op.Status < 300 {
			broke = append(broke, fmt.Sprintf("the daemon's suspension at %s (status %d)", op.At.Format(time.RFC3339Nano), op.Status))
		}
	}
	tally := p.auditSince(s, u.w)
	for _, act := range tally.actsOn("sandboxes", r.pod1.Sandbox, "delete") {
		if act.User == podLifeDaemonUsername {
			broke = append(broke, fmt.Sprintf("the daemon's delete of the Sandbox audited at %s", act.At.Format(time.RFC3339Nano)))
		}
	}
	for _, act := range tally.actsOn("pods/eviction", r.pod1.Name, "create") {
		if act.User == podLifeDaemonUsername && act.Code >= 200 && act.Code < 300 {
			broke = append(broke, fmt.Sprintf("the daemon's eviction of the pod audited at %s (%d)", act.At.Format(time.RFC3339Nano), act.Code))
		}
	}
	for _, act := range tally.actsOn("pods", r.pod1.Name, "create") {
		broke = append(broke, fmt.Sprintf("a new pod created by %s, audited at %s", act.User, act.At.Format(time.RFC3339Nano)))
	}
	for _, act := range tally.actsOn("pods", r.pod1.Name, "delete") {
		if act.User == podLifeDaemonUsername || act.User == podLifeControllerUser {
			broke = append(broke, fmt.Sprintf("the pod deleted by %s, audited at %s", act.User, act.At.Format(time.RFC3339Nano)))
		}
	}
	return strings.Join(broke, "; ")
}

func (p *podLife) requireUnsettledHeld(s *upgradeStep, when string) {
	r := p.upgradeRun
	if broke := p.unsettledBreak(s); broke != "" {
		var patches []string
		s.await(30*time.Second, "the API server to audit the daemon's patch of Sandbox "+r.pod1.Sandbox, func() (bool, string) {
			patches = nil
			for _, act := range p.auditSince(s, p.unsettled.w).actsOn("sandboxes", r.pod1.Sandbox, "patch") {
				if act.User == podLifeDaemonUsername {
					patches = append(patches, fmt.Sprintf("%s (%d)", act.At.Format(time.RFC3339Nano), act.Code))
				}
			}
			return len(patches) != 0 || !strings.Contains(broke, "suspension"), "none yet"
		})
		write := time.Now().UTC()
		for _, op := range p.kubeOpsSince(p.unsettled.firstOp) {
			if op.Action == "suspend" && strings.HasSuffix(op.Path, "/sandboxes/"+r.pod1.Sandbox) && op.At.Before(write) {
				write = op.At
			}
		}
		for _, act := range p.auditSince(s, p.unsettled.w).actsOn("pods/eviction", r.pod1.Name, "create") {
			if act.User == podLifeDaemonUsername && act.At.Before(write) {
				write = act.At
			}
		}
		s.fail("while act %s stood unsettled, by %s, the daemon suspended Sandbox %s or replaced pod %s: %s; the daemon's audited patches of the Sandbox %v; the act records %s%s%s",
			p.acts.Uncertain.Operation, when, r.pod1.Sandbox, r.pod1.UID, broke, patches, podLifeActLine(p.issueActs(s)),
			p.startsBefore(s, p.unsettled.began, write), p.ownActReading(s))
	}
	if r.podGone(s, r.pod1) {
		s.fail("UNKNOWN: pod %s went while the finalizer %s held it, with no act of the daemon or the controller on it", r.pod1.UID, podLifeHoldFinalizer)
	}
}

func (p *podLife) volumeActReading(s *upgradeStep) (string, bool) {
	r := p.upgradeRun
	got := strings.Fields(p.kubectl(p.t, nil, "-n", podLifeNamespace, "get", "sandboxes.agents.x-k8s.io", r.pod1.Sandbox, "--ignore-not-found",
		"-o", `jsonpath={.metadata.uid} {.spec.operatingMode} deleting={.metadata.deletionTimestamp}`))
	if len(got) == 0 || got[0] != p.unsettled.sandbox {
		return fmt.Sprintf("made: Sandbox %s is now %v", r.pod1.Sandbox, got), true
	}
	if slices.Contains(got, "Suspended") || !slices.Contains(got, "deleting=") {
		return fmt.Sprintf("uncertain: Sandbox %v", got), false
	}
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	pod, err := r.kube.CoreV1().Pods(podLifeNamespace).Get(ctx, r.pod1.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Sprintf("uncertain: pod %s: %v", r.pod1.Name, err), false
	}
	owned := slices.ContainsFunc(pod.OwnerReferences, func(ref metav1.OwnerReference) bool { return string(ref.UID) == p.unsettled.sandbox })
	if owned && pod.DeletionTimestamp == nil {
		return fmt.Sprintf("not made: Sandbox %s runs pod %s", p.unsettled.sandbox, pod.UID), true
	}
	return fmt.Sprintf("uncertain: pod %s owned %t deleting %t", pod.UID, owned, pod.DeletionTimestamp != nil), false
}

func (p *podLife) loggedSince(s *upgradeStep, msg string, since time.Time, keep func(map[string]any) bool) []string {
	var got []string
	for _, line := range p.logged(s, p.currentBoot(), msg) {
		text, _ := line["msg"].(string)
		stamp, _ := line["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if text != msg || err != nil || at.Before(since) || !keep(line) {
			continue
		}
		got = append(got, fmt.Sprintf("%s %v", stamp, line))
	}
	return got
}

func (p *podLife) settledActStarts(s *upgradeStep, want int) {
	r := p.upgradeRun
	p.requireUnsettledHeld(s, "the settlement")
	w := p.window()
	settled := time.Now().UTC()
	s.note("settling: at %s the driver removes the finalizer of pod %s", settled.Format(time.RFC3339Nano), r.pod1.UID)
	if err := p.removeHoldFinalizer(); err != nil {
		s.fail("remove the finalizer of pod %s: %v", r.pod1.UID, err)
	}
	var reading string
	if !testwait.Holds(3*time.Minute, 2*time.Second, func() bool {
		var readable bool
		reading, readable = p.volumeActReading(s)
		return readable
	}) {
		s.fail("UNKNOWN: within 3m0s of the settlement the act %s on the volume of Sandbox %s did not read as made or not made: %s",
			p.acts.Uncertain.Operation, p.unsettled.sandbox, reading)
	}
	s.note("at %s the act %s reads %s", time.Now().UTC().Format(time.RFC3339Nano), p.acts.Uncertain.Operation, reading)
	implementer := func(line map[string]any) bool { return line["claim"] == string(r.implementer) }
	anyone := func(map[string]any) bool { return true }
	if want > 0 {
		s.await(podLifeSettledStart, "the automatic start of "+string(r.implementer)+" after the act settled", func() (bool, string) {
			n := len(p.loggedSince(s, podLifeLaunchedLine, settled, implementer))
			return n >= want, fmt.Sprintf("%d launches; the implementer %s", n, upgradeClaimLine(r.listed(r.implementer)))
		})
	}
	watch := podLifeAfterStart
	if want == 0 {
		watch = podLifeSettledStart
	}
	until := time.Now().Add(watch)
	s.await(watch+time.Minute, "the window after the settlement", func() (bool, string) { return !time.Now().Before(until), "observing" })
	launches := p.loggedSince(s, podLifeLaunchedLine, settled, implementer)
	operator := p.loggedSince(s, podLifeOperatorLine, settled, anyone)
	if len(launches) != want || len(operator) != 0 {
		s.fail("after the act settled at %s, %s started %d times, want %d, and the operator sent %d requests, want 0: launches %v; operator requests %v; the act records %s",
			settled.Format(time.RFC3339Nano), r.implementer, len(launches), want, len(operator), launches, operator, podLifeActLine(p.issueActs(s)))
	}
	p.noRead(s, w)
	s.note("after the act settled, %s started %d times with no operator step: %v", r.implementer, len(launches), launches)
}
