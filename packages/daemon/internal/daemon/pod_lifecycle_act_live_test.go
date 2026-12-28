//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	podLifeResumeStartLine = "workflow: the resume starts a queued claim that owns its issue's phase"
)

type podLifeUnsettled struct {
	w         podLifeWindow
	firstOp   int
	sandbox   string
	triggered time.Time
	began     time.Time
	own       *podLifeOwnPlant
}

// podLifeOwnPlant is the plant of act-forced-own (listed false) and act-listed-held (listed true):
// the claim row read at the plant, the generation and
// start the act's record carries (predicted from the issue record and its plan, as the release's
// start of the queued claim will write them), where each value came from, and the first claim row
// read after the plant whose start is not empty.
type podLifeOwnPlant struct {
	listed    bool
	seen      chan podLifeClaimRow
	stop      chan struct{}
	row       podLifeClaimRow
	planted   podLifeOwnStart
	sources   string
	written   *podLifeClaimRow
	writtenAt time.Time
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
	row, err := p.readClaimStartRow(p.t.Context(), token)
	if err != nil {
		s.fail("UNKNOWN: read the claim row of %s: %v", token, err)
	}
	return row
}

func (p *podLife) readClaimStartRow(parent context.Context, token claim.Token) (podLifeClaimRow, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	var row podLifeClaimRow
	err := p.st.Pool().QueryRow(ctx, `select c.generation::bigint, coalesce(c.start_phase::text, ''), coalesce(c.start_generation, 0)::bigint,
		coalesce(c.start_plan_task::text, ''), c.start_obligation::text, coalesce(c.start_obligation->>'kind', ''),
		coalesce(c.start_obligation->>'subject', ''), coalesce((c.start_obligation->>'episode')::bigint, 0),
		(select coalesce(max(l.generation), 0) from claim_launches l where l.claim = c.token)::bigint
		from claims c where c.token = $1`, string(token)).Scan(&row.Generation, &row.StartPhase, &row.StartGeneration, &row.StartPlanTask,
		&row.Obligation, &row.Kind, &row.Subject, &row.Episode, &row.Launches)
	return row, err
}

// watchOwnStart reads the claim row every 50ms until it holds a start. A launch clears
// claims.start_* as it runs (supervise/machine.go: m.claim.Locator, m.claim.Start = &loc,
// StartWork{}), and the start that act-forced-own waits for ends its pod under half a second after
// the resume, so a read on the driver's own 2s tick misses the start it must compare.
func (p *podLife) watchOwnStart() {
	o := p.unsettled.own
	if o == nil || o.seen != nil {
		return
	}
	o.seen, o.stop = make(chan podLifeClaimRow, 1), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	stop, token := o.stop, p.implementer
	var once sync.Once
	p.t.Cleanup(func() {
		once.Do(func() { close(stop) })
		cancel()
	})
	go func() {
		defer cancel()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if row, err := p.readClaimStartRow(ctx, token); err == nil && row.start() != (podLifeStartIdentity{}) {
				o.seen <- row
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
}

func (row podLifeClaimRow) start() podLifeStartIdentity {
	return podLifeStartIdentity{Phase: row.StartPhase, Generation: uint64(row.StartGeneration), PlanTask: row.StartPlanTask,
		Kind: row.Kind, Subject: row.Subject, Episode: row.Episode}
}

// predictOwnStart plants what the release's start of the queued implementer writes: the start
// request's phase is the step's work phase, its generation is claim.StartGeneration over the
// issue's generation, and its plan task is the step's task when the issue's plan is stored
// (workflow/effects_start_requests.go startRequest; workflow/scope.go pullRequestTask). The start
// carries no obligation. Each try of the launch counts the claim's generation up by one.
func (p *podLife) predictOwnStart(s *upgradeStep, row podLifeClaimRow, listed bool) *podLifeOwnPlant {
	issue, err := p.issueRecord()
	if err != nil || issue == nil {
		s.fail("UNKNOWN: read the issue record of %s to predict the start the planted act must carry: %v", p.issue, err)
	}
	var step *record.RunningStep
	for i := range issue.Running {
		if issue.Running[i].Role == claim.RoleImplementer {
			step = &issue.Running[i]
		}
	}
	if step == nil {
		s.fail("UNKNOWN: the issue record of %s holds no running step of the implementer to predict the start from: %+v", p.issue, issue.Running)
	}
	var planned bool
	if err := store.TransactWith(context.Background(), p.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, issue.Key, issue.Generation)
		planned = stored != nil
		return err
	}); err != nil {
		s.fail("UNKNOWN: read the plan of %s at generation %d to predict the start's task: %v", issue.Key, issue.Generation, err)
	}
	start := podLifeStartIdentity{Phase: string(step.Phase),
		Generation: claim.StartGeneration(claim.RoleImplementer, issue.Key, issue.Tree, issue.Generation, issue.TreeGeneration)}
	if planned {
		start.PlanTask = step.Task
	}
	plant := &podLifeOwnPlant{listed: listed, row: row, planted: podLifeOwnStart{Generation: uint64(row.Generation) + 1}}
	if start != (podLifeStartIdentity{}) {
		plant.planted.Start = &start
	}
	plant.sources = fmt.Sprintf("phase %q is the phase of the implementer's running step in record.Postgres.Issue(%s); generation %d is claim.StartGeneration over that issue's generation %d and tree generation %d; "+
		"plan_task %q is that step's task, as record.Postgres.Plan(%s, %d) found a stored plan: %t; no obligation; the record's generation %d is claims.generation %d + 1",
		step.Phase, issue.Key, start.Generation, issue.Generation, issue.TreeGeneration, start.PlanTask, issue.Key, issue.Generation, planned,
		plant.planted.Generation, row.Generation)
	return plant
}

// readOwnStart keeps the first claim row after the plant whose start is not empty: the start the
// release wrote. A launch clears the start, so each check of the window reads it.
func (p *podLife) readOwnStart(s *upgradeStep) {
	o := p.unsettled.own
	if o == nil || o.written != nil {
		return
	}
	if o.seen != nil {
		select {
		case row := <-o.seen:
			o.written, o.writtenAt = &row, time.Now().UTC()
			return
		default:
		}
	}
	if row := p.claimStartRow(s, p.implementer); row.start() != (podLifeStartIdentity{}) {
		o.written, o.writtenAt = &row, time.Now().UTC()
	}
}

// ownUnknown says why the verdict of an own-act arm cannot count, or "" when it can. The planted
// start must equal, field by field as ownAct compares, the start the daemon wrote. In act-forced-own
// no project release may stand (so nothing lists the operation as left over); in act-listed-held
// the newest release must name the operation among what it leaves.
func (p *podLife) ownUnknown(s *upgradeStep) string {
	o := p.unsettled.own
	if o == nil {
		return ""
	}
	p.readOwnStart(s)
	var want podLifeStartIdentity
	if o.planted.Start != nil {
		want = *o.planted.Start
	}
	if o.written == nil {
		return fmt.Sprintf("the planted act is not shown to be this start's own: no start of %s is written in its claim row since the plant; planted start %+v; the claim row now %+v",
			p.implementer, want, p.claimStartRow(s, p.implementer))
	}
	if got := o.written.start(); got != want {
		return fmt.Sprintf("the planted act is not this start's own: planted start %+v, and the release wrote %+v (claim row %+v, read at %s)",
			want, got, *o.written, o.writtenAt.Format(time.RFC3339Nano))
	}
	if !o.listed {
		if n := p.releaseRecords(s); n != 0 {
			return fmt.Sprintf("the planted act is not shown to be this start's own: %d project release records stand, and a release's left-over list (or leftOverAll) makes no act a start's own", n)
		}
		return ""
	}
	line := p.releaseLine(p.readRelease(s))
	if line.Outcome == api.ReleaseWaiting || line.Outcome == "" {
		return fmt.Sprintf("the planted act is not shown to be listed: the release has not settled what it leaves: %+v", line)
	}
	if !strings.Contains(line.Reason, p.acts.Uncertain.Operation) {
		return fmt.Sprintf("the planted act is not shown to be listed: the newest release does not name its operation %s among what it leaves: %q", p.acts.Uncertain.Operation, line.Reason)
	}
	return ""
}

func (p *podLife) ownActReading(s *upgradeStep) string {
	o := p.unsettled.own
	if o == nil {
		return ""
	}
	p.readOwnStart(s)
	now := p.claimStartRow(s, p.implementer)
	written := "no start written since the plant"
	if o.written != nil {
		written = fmt.Sprintf("the start the release wrote %+v (claim row %+v, read at %s)", o.written.start(), *o.written, o.writtenAt.Format(time.RFC3339Nano))
	}
	return fmt.Sprintf("; the planted act carries generation %d and start %+v (%s); %s; max(claim_launches.generation) of %s was %d at the plant and is %d now; the claim row now %+v",
		o.planted.Generation, o.planted.Start, o.sources, written, p.implementer, o.row.Launches, now.Launches, now)
}

var podLifeStartLines = []string{
	"workflow: the project release starts a queued claim that owns its issue's phase",
	podLifeResumeStartLine,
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
		if msg == podLifeStartLines[0] || msg == podLifeResumeStartLine || msg == podLifeOperatorLine && strings.HasPrefix(fmt.Sprint(line["route"]), "POST ") {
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
		"an-own-act-lets-its-start-go-on":                func(s *upgradeStep) { p.ownActLetsItsStartGoOn(s) },
		"a-listed-own-act-holds-its-start":               func(s *upgradeStep) { p.unsettledActHolds(s, "listed") },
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
	if trigger == "listed" {
		row := p.claimStartRow(s, r.implementer)
		u.own = p.predictOwnStart(s, row, true)
		p.watchOwnStart()
		own = append(own, u.own.planted)
		s.note("the claim row of %s at the plant: %+v; the planted start: %+v; its sources: %s", r.implementer, row, u.own.planted.Start, u.own.sources)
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
	case "forced":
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
		string(podLifeSibling), "listed": "the release's start of the queued implementer over its own act, which the release lists",
		"stopped": "the release's completion and the operator's stop"}[trigger]
	s.await(podLifeUnsettledWindow+time.Minute, "the window after "+what, func() (bool, string) {
		p.requireUnsettledHeld(s, what)
		return !time.Now().Before(until), "observing"
	})
	p.noRead(s, u.w)
	if unknown := p.ownUnknown(s); unknown != "" {
		s.fail("UNKNOWN: %s; so the window in which no start suspended Sandbox %s or replaced pod %s does not count%s", unknown, r.pod1.Sandbox, r.pod1.UID, p.ownActReading(s))
	}
	s.note("for %s after %s at %s, while act %s stood unsettled, no start suspended Sandbox %s or replaced pod %s%s",
		podLifeUnsettledWindow, what, u.triggered.Format(time.RFC3339Nano), p.acts.Uncertain.Operation, r.pod1.Sandbox, r.pod1.UID, p.ownActReading(s))
}

// ownActLetsItsStartGoOn is act-forced-own: with no project release, the implementer's turn ends,
// the operator pauses the project, the implementer's own act is planted with the start the resume will write, its pod is
// held deleting so the act cannot be read, and the operator resumes. The resume's start of the
// queued implementer must go on over its own act: the daemon ends the pod, and the implementer
// runs in a new pod.
func (p *podLife) ownActLetsItsStartGoOn(s *upgradeStep) {
	r := p.upgradeRun
	// A pause's end cuts off no turn (supervise/end.go: ErrInTurn), so the turn ends first.
	r.model.let()
	s.await(time.Minute, "the implementer to be between turns before the pause", func() (bool, string) {
		role := r.listed(r.implementer)
		return role["inTurn"] == false && role["locator"] != nil, upgradeClaimLine(role)
	})
	if n := r.releaseRecords(s); n != 0 {
		s.fail("UNKNOWN: %d project release records stand before the own act is planted", n)
	}
	u := &p.unsettled
	u.w, u.firstOp, u.began = p.window(), r.kubePosition(), time.Now().UTC()
	status, body := p.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "pod-lifecycle proof: act-forced-own"}, true)
	if status != http.StatusOK {
		s.fail("UNKNOWN: the operator's pause answered %d %.512s", status, body)
	}
	s.note("at %s the operator paused the project: %d", time.Now().UTC().Format(time.RFC3339Nano), status)
	if !testwait.Holds(3*time.Minute, 2*time.Second, func() bool {
		return operatorClaimOf(r.listed(r.implementer)).State == string(api.ClaimQueued)
	}) {
		s.fail("UNKNOWN: %s did not read queued within 3m0s of the pause: %s", r.implementer, upgradeClaimLine(r.listed(r.implementer)))
	}
	if r.podGone(s, r.pod1) {
		s.fail("UNKNOWN: pod %s went with the pause, before the own act was planted", r.pod1.UID)
	}
	u.sandbox = p.sandboxUID(r.pod1.Sandbox)
	row := p.claimStartRow(s, r.implementer)
	u.own = p.predictOwnStart(s, row, false)
	s.note("the claim row of %s at the plant: %+v; the planted start: %+v; its sources: %s", r.implementer, row, u.own.planted.Start, u.own.sources)
	p.acts.Uncertain = p.recordAct(s, runtime.VolumeAct(u.sandbox), r.pod1.UID, "the pod-lifecycle proof's own act on the volume of the issue's Sandbox", u.own.planted)
	p.kubectl(p.t, nil, "-n", podLifeNamespace, "patch", "pod", r.pod1.Name, "--type=merge",
		"-p", `{"metadata":{"finalizers":["`+podLifeHoldFinalizer+`"]}}`)
	p.t.Cleanup(func() { _ = p.removeHoldFinalizer() })
	p.kubectl(p.t, nil, "-n", podLifeNamespace, "delete", "pod", r.pod1.Name, "--wait=false")
	s.note("pod %s is held deleting by the finalizer %s, so the own act %s on the volume of Sandbox %s (%s) cannot be read as made or not made",
		r.pod1.UID, podLifeHoldFinalizer, p.acts.Uncertain.Operation, r.pod1.Sandbox, u.sandbox)
	p.unsettledSetup(s)
	if broke := p.unsettledBreak(s); broke != "" {
		s.fail("UNKNOWN: the pod ended while the project was paused, before any start: %s", broke)
	}
	p.watchOwnStart()
	status, body = p.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	if status != http.StatusOK {
		s.fail("UNKNOWN: the operator's resume answered %d %.512s", status, body)
	}
	u.triggered = time.Now().UTC()
	s.note("at %s the operator resumed the project: %d %.512s", u.triggered.Format(time.RFC3339Nano), status, body)
	var broke string
	if !testwait.Holds(podLifeSettledStart, 2*time.Second, func() bool {
		p.readOwnStart(s)
		broke = p.unsettledBreak(s)
		return broke != ""
	}) {
		verdict := ""
		if unknown := p.ownUnknown(s); unknown != "" {
			verdict = "UNKNOWN: " + unknown + "; so this hold does not count: "
		}
		s.fail("%sfor %s after the resume at %s, the start of %s stayed held by its own act %s: no write of the daemon ended pod %s or its Sandbox %s; the act records %s; %s%s%s",
			verdict, podLifeSettledStart, u.triggered.Format(time.RFC3339Nano), r.implementer, p.acts.Uncertain.Operation, r.pod1.UID, r.pod1.Sandbox,
			podLifeActLine(p.issueActs(s)), upgradeClaimLine(r.listed(r.implementer)), p.startsBefore(s, u.began, time.Now().UTC()), p.ownActReading(s))
	}
	if unknown := p.ownUnknown(s); unknown != "" {
		s.fail("UNKNOWN: %s; so the start that went on does not count: %s%s", unknown, broke, p.ownActReading(s))
	}
	s.note("the start of %s went on over its own act %s: %s%s%s", r.implementer, p.acts.Uncertain.Operation, broke, p.startsBefore(s, u.began, time.Now().UTC()), p.ownActReading(s))
	if err := p.removeHoldFinalizer(); err != nil {
		s.fail("UNKNOWN: remove the finalizer %s from pod %s: %v", podLifeHoldFinalizer, r.pod1.UID, err)
	}
	var running api.OperatorClaim
	s.await(podLifeSettledStart, "the implementer to run in a pod other than "+r.pod1.UID, func() (bool, string) {
		running = operatorClaimOf(r.listed(r.implementer))
		return running.State == string(api.ClaimRunning) && running.Locator != nil && running.Locator.Sandbox != nil &&
			running.Locator.Sandbox.PodUID != "" && running.Locator.Sandbox.PodUID != r.pod1.UID, upgradeClaimLine(r.listed(r.implementer))
	})
	s.note("the implementer %s runs in pod %s; the act records %s", r.implementer, running.Locator.Sandbox.PodUID, podLifeActLine(p.issueActs(s)))
	p.noRead(s, u.w)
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
	p.readOwnStart(s)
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
		verdict := ""
		if p.unsettled.own != nil {
			s.await(time.Minute, "the release to settle what it leaves", func() (bool, string) {
				line := p.releaseLine(p.readRelease(s))
				return line.Outcome != api.ReleaseWaiting && line.Outcome != "", fmt.Sprintf("%+v", line)
			})
			if unknown := p.ownUnknown(s); unknown != "" {
				verdict = "UNKNOWN: " + unknown + "; so this break does not count: "
			}
		}
		s.fail("%swhile act %s stood unsettled, by %s, the daemon suspended Sandbox %s or replaced pod %s: %s; the daemon's audited patches of the Sandbox %v; the act records %s%s%s",
			verdict, p.acts.Uncertain.Operation, when, r.pod1.Sandbox, r.pod1.UID, broke, patches, podLifeActLine(p.issueActs(s)),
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
