//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const fullCheckoutScript = "scripts/e2e/round-read-full-checkout-kind.sh"

const (
	fullCheckoutSweep       = 10 * time.Second
	fullCheckoutGrace       = time.Minute
	fullCheckoutBootTimeout = 10 * time.Minute
	fullCheckoutLaunchWait  = 30 * time.Minute
	fullCheckoutPing        = 15 * time.Second
)

var fullCheckoutRepository = ghrepo.MustParse("legion-e2e/round-read-full-checkout")

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does
func TestAnUpdateRoundReplacesThePodWithTheNewPlanSlotLive(t *testing.T) {
	f := newFullCheckoutRun(t)
	defer f.writeReport()
	f.step("origin", f.serveOrigin)
	f.step("boot", f.boot)
	f.step("the-implementer-runs-in-the-pod", f.podHoldsTheTurn)
	f.step("restart-keeps-the-pod-and-turn", f.restart)
	f.step("the-plan-names-a-slot-the-pod-lacks", f.planNamesASlot)
	f.step("the-replacement-has-the-new-slot", f.replaced)
}

type fullCheckoutRun struct {
	t                                    *testing.T
	r                                    *rig
	host, image, kubeconfig, kubeContext string
	rc                                   *rest.Config
	kube                                 *kubernetes.Clientset
	origin                               *upgradeOrigin
	gitCA                                []byte
	model                                *fullCheckoutModel
	tokens                               *firstMessagePodTokens
	leakAPI                              string
	streamSocket                         *os.File
	streamPort                           int
	streamURL                            string

	issue               string
	implementer         claim.Token
	generation          uint64
	claimGeneration     uint64
	pod                 runtime.SandboxLocator
	turnStart           time.Time
	round               fullCheckoutRound
	agent               claim.Agent
	replacementLogStart int
	report              fullCheckoutReport
}

const fullCheckoutReplacedOverLine = "supervise: the record of this update round's replacement is finished, and the round was over already"

type fullCheckoutRound struct {
	Round    string     `json:"round"`
	Reasons  string     `json:"reasons"`
	OpenedAt *time.Time `json:"openedAt"`
}

type fullCheckoutReport struct {
	Project          string               `json:"project"`
	Issue            string               `json:"issue"`
	Implementer      string               `json:"implementer"`
	Image            string               `json:"image"`
	OriginHead       string               `json:"originHead"`
	Pod              string               `json:"pod"`
	PodName          string               `json:"podName"`
	TurnStart        time.Time            `json:"turnStart"`
	Round            fullCheckoutRound    `json:"round"`
	Replacement      *upgradePod          `json:"replacement,omitempty"`
	ReplacementRoles []claim.Role         `json:"replacementRoles,omitempty"`
	ModelTurns       int                  `json:"modelTurns"`
	Steps            []*upgradeStepResult `json:"steps"`
	Failure          string               `json:"failure,omitempty"`
}

type fullCheckoutStep struct {
	f       *fullCheckoutRun
	name    string
	started time.Time
	result  *upgradeStepResult
}

func (f *fullCheckoutRun) step(name string, body func(s *fullCheckoutStep)) {
	s := &fullCheckoutStep{f: f, name: name, started: time.Now(), result: &upgradeStepResult{Name: name, Notes: []string{}}}
	f.report.Steps = append(f.report.Steps, s.result)
	fmt.Printf("== %s\n", name)
	body(s)
	s.result.OK, s.result.Seconds = true, int(time.Since(s.started).Seconds())
	fmt.Printf("ok %s (%ds)\n", name, s.result.Seconds)
}

func (s *fullCheckoutStep) note(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	s.result.Notes = append(s.result.Notes, line)
	fmt.Printf("   %s\n", line)
}

func (s *fullCheckoutStep) fail(format string, args ...any) {
	why := fmt.Sprintf(format, args...)
	s.result.Seconds = int(time.Since(s.started).Seconds())
	s.f.report.Failure = s.name + ": " + why
	fmt.Printf("FAIL %s: %s\n", s.name, why)
	s.f.t.FailNow()
}

func (s *fullCheckoutStep) await(bound time.Duration, what string, met func() (bool, string)) string {
	var read string
	if !testwait.Holds(bound, 2*time.Second, func() bool {
		var done bool
		done, read = met()
		return done
	}) {
		s.fail("%s did not happen within %s; the last read: %s", what, bound, read)
	}
	return read
}

func (f *fullCheckoutRun) writeReport() {
	if f.model != nil {
		f.report.ModelTurns = f.model.turnsTaken()
	}
	body, err := json.MarshalIndent(f.report, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(f.r.evidence, "report.json"), body, 0o644)
	}
	if err != nil {
		f.t.Errorf("write the report: %v", err)
	}
}

func (f *fullCheckoutRun) podHoldsTheTurn(s *fullCheckoutStep) {
	r := f.r
	var held supervise.Claim
	s.await(fullCheckoutLaunchWait, "the implementer's process in its issue pod", func() (bool, string) {
		c, found := firstMessageRecordedClaim(f.t, r, f.implementer)
		held = c
		return found && c.SessionFile != "" && c.Locator != nil && c.Locator.Sandbox != nil,
			fmt.Sprintf("found %t, state %s, locator %+v", found, c.State, c.Locator)
	})
	if held.Locator.Sandbox.Container != runtime.IssuePodContainer {
		s.fail("the implementer's locator is not an issue pod: %+v", held.Locator)
	}
	f.claimGeneration = held.Generation
	f.pod = *held.Locator.Sandbox
	actual, err := f.kube.CoreV1().Pods(f.pod.Namespace).Get(testwait.Context(f.t), f.pod.Name, metav1.GetOptions{})
	if err != nil {
		s.fail("read the issue pod %s/%s: %v", f.pod.Namespace, f.pod.Name, err)
	}
	if string(actual.UID) != f.pod.PodUID {
		s.fail("read issue pod %s/%s UID %s, want %s", f.pod.Namespace, f.pod.Name, actual.UID, f.pod.PodUID)
	}
	f.report.Pod, f.report.PodName = f.pod.PodUID, f.pod.Name
	s.await(fullCheckoutLaunchWait, "the implementer's first turn, held by the stand-in", func() (bool, string) {
		listed, ok := r.heldClaim(f.implementer)
		if ok && claimHeldIn(listed, supervise.StateWorking, nil) && listed.LastTurnStart != nil && f.model.holdingTurns() == 1 {
			return true, ""
		}
		return false, fmt.Sprintf("state %s, the stand-in holds %d turns of %d", listed.State, f.model.holdingTurns(), f.model.turnsTaken())
	})
}

func (f *fullCheckoutRun) restart(s *fullCheckoutStep) {
	r := f.r
	f.oneTurn(s, time.Now())
	stored, found := firstMessageRecordedClaim(f.t, r, f.implementer)
	start, open := stored.OpenTurn()
	if !found || stored.State != supervise.StateWorking || !open ||
		stored.Token != f.implementer || stored.Generation != f.claimGeneration || !f.sameTurnPod(stored.Locator) ||
		f.model.holdingTurns() != 1 {
		s.fail("before restart: stored claim %s generation %d state %s locator %+v, turn %s..%s; want the first turn open in pod %s",
			stored.Token, stored.Generation, stored.State, stored.Locator, start, stored.LastTurnEnd, f.pod.PodUID)
	}
	f.turnStart = start
	f.report.TurnStart = start.UTC()
	s.note("before restart: the store holds the open turn from %s", start.Format(time.RFC3339Nano))
	mark := r.daemon.count()
	r.d.stop()
	r.d = startDaemonLoggingFor(f.t, f.t, r.cfg, f.overrides(), slog.New(r.daemon))
	s.await(5*time.Minute, "the restarted daemon's hold of the implementer in the same turn and pod", func() (bool, string) {
		listed, ok := r.heldClaim(f.implementer)
		if !ok {
			return false, "no restored implementer claim"
		}
		if err := f.heldTurnError(listed); err != nil {
			return false, err.Error()
		}
		return true, ""
	})
	f.heldTurnStands(s)
	live := f.livePods(s)
	if len(live) != 1 || live[0].UID != f.pod.PodUID {
		s.fail("after the restart the issue runs in %+v, want only pod %s", live, f.pod.PodUID)
	}
	for _, rec := range r.daemon.matching(func(loggedRecord) bool { return true })[mark:] {
		switch {
		case rec.Message == "supervise: the working copy was adopted for the phase task" && rec.Attrs["claim"] == string(f.implementer):
			s.fail("the restarted daemon adopted the working copy again: %+v", rec.Attrs)
		case strings.Contains(rec.Message, "refused adopt-working-copy") || rec.Attrs["outcome"] == "adoption_refused":
			s.fail("the restarted daemon's adoption was refused: %s %+v", rec.Message, rec.Attrs)
		case strings.Contains(rec.Message, "holds addresses a pod launched now is not handed"):
			if rec.Attrs["pod"] == f.pod.PodUID || rec.Attrs["pod"] == f.pod.Name || strings.Contains(rec.Message, f.pod.PodUID) || strings.Contains(rec.Message, f.pod.Name) {
				s.fail("the restarted daemon refused the current pod's addresses: %s %+v", rec.Message, rec.Attrs)
			}
		}
	}
}

func (f *fullCheckoutRun) heldTurnStands(s *fullCheckoutStep) {
	f.oneTurn(s, time.Now())
	if holding := f.model.holdingTurns(); holding != 1 {
		s.fail("the stand-in holds %d turns, want the implementer's first turn only", holding)
	}
	held, ok := f.r.heldClaim(f.implementer)
	if !ok {
		s.fail("no restored implementer claim")
	}
	if err := f.heldTurnError(held); err != nil {
		s.fail("%v", err)
	}
}

func (f *fullCheckoutRun) sameTurnPod(locator *runtime.Locator) bool {
	return locator != nil && locator.Claim == f.implementer && locator.Sandbox != nil && *locator.Sandbox == f.pod
}

func (f *fullCheckoutRun) heldTurnError(held api.OperatorClaim) error {
	if held.Token != f.implementer || held.Generation != f.claimGeneration {
		return fmt.Errorf("claim %s generation %d, want %s generation %d", held.Token, held.Generation, f.implementer, f.claimGeneration)
	}
	if !f.sameTurnPod(held.Locator) {
		if held.Locator == nil || held.Locator.Sandbox == nil {
			return fmt.Errorf("claim has no pod locator; want pod %s", f.pod.PodUID)
		}
		return fmt.Errorf("claim locator names %s in pod %+v, want %s in pod %+v", held.Locator.Claim, *held.Locator.Sandbox, f.implementer, f.pod)
	}
	if !claimHeldIn(held, supervise.StateWorking, nil) || held.LastTurnStart == nil ||
		held.LastTurnEnd != nil && !held.LastTurnStart.After(*held.LastTurnEnd) {
		return fmt.Errorf("claim state %s (in turn: %t), start %v, end %v; want an open working turn", held.State, held.InTurn, held.LastTurnStart, held.LastTurnEnd)
	}
	if !held.LastTurnStart.Equal(f.turnStart) {
		return fmt.Errorf("restored turn start %s, want stored %s", held.LastTurnStart.Format(time.RFC3339Nano), f.turnStart.Format(time.RFC3339Nano))
	}
	return nil
}

func TestFullCheckoutRestoredTurnAssertion(t *testing.T) {
	t.Parallel()
	stored := time.Unix(1, 61_687_000).UTC()
	f := fullCheckoutRun{
		implementer:     "test-implementer",
		claimGeneration: 7,
		pod:             runtime.SandboxLocator{PodUID: "original", Generation: 2},
		turnStart:       stored,
	}
	held := api.OperatorClaim{
		Token:         f.implementer,
		Generation:    f.claimGeneration,
		State:         string(api.ClaimWordOf(supervise.StateWorking)),
		InTurn:        true,
		LastTurnStart: &stored,
		Locator:       &runtime.Locator{Claim: f.implementer, Sandbox: &f.pod},
	}
	if err := f.heldTurnError(held); err != nil {
		t.Fatalf("same stored timestamp and pod: %v", err)
	}

	changed := stored.Add(time.Microsecond)
	changedStart := held
	changedStart.LastTurnStart = &changed
	changedPod := f.pod
	changedPod.PodUID = "replacement"
	changedLocator := held
	changedLocator.Locator = &runtime.Locator{Claim: f.implementer, Sandbox: &changedPod}
	closed := held
	closed.LastTurnEnd = &stored
	for _, tc := range []struct {
		name string
		got  api.OperatorClaim
		want string
	}{
		{"changed stored timestamp", changedStart, "restored turn start"},
		{"changed pod", changedLocator, "PodUID:replacement"},
		{"closed turn with matching timestamp", closed, "want an open working turn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := f.heldTurnError(tc.got)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want refusal containing %q, got %v", tc.want, err)
			}
			t.Log(err)
		})
	}
}

func (f *fullCheckoutRun) oneTurn(s *fullCheckoutStep, before time.Time) {
	if turns := f.model.turnsTaken(); turns != 1 {
		s.fail("the stand-in was asked for %d turns, want only the implementer's first turn", turns)
	}
	if errored := f.r.daemon.firstAfter(0, func(rec loggedRecord) bool {
		return rec.Message == providerErroredMessage && rec.Attrs["claim"] == string(f.implementer) && rec.at.Before(before)
	}); errored != nil {
		s.fail("a turn of the implementer ended in a provider error: %+v", errored.Attrs)
	}
}

func (f *fullCheckoutRun) planNamesASlot(s *fullCheckoutStep) {
	mark := f.r.daemon.count()
	f.heldTurnStands(s)
	f.agent = f.nameSecondImplementer(s)
	round := supervise.PodRound(f.pod.PodUID)
	read := s.await(5*time.Minute, "the update round that opens while the second implementer's start waits for the pod", func() (bool, string) {
		c, found := firstMessageRecordedClaim(f.t, f.r, f.implementer)
		if !found {
			return false, "no stored implementer claim"
		}
		f.round = fullCheckoutRound{Round: c.UpdateRound, Reasons: c.UpdateReasons, OpenedAt: c.UpdateOpenedAt}
		return f.round.Round == round && f.round.OpenedAt != nil, fmt.Sprintf("%+v", f.round)
	})
	f.report.Round = f.round
	var built []claim.Role
	for _, p := range f.livePods(s) {
		if p.UID == f.pod.PodUID {
			built = fullCheckoutBuiltRoles(p.spec)
		}
	}
	if len(built) == 0 || slices.Contains(built, claim.Role(f.agent)) {
		s.fail("pod %s built with %s, want a running pod without %s", f.pod.PodUID, runtime.JoinRoles(built), f.agent)
	}
	if !fullCheckoutSlotReasonsAlone(f.round.Reasons, f.pod.PodUID, built, f.agent) {
		s.fail("round %s reasons %q, want only missing slot %s of a pod built with %s, and at most that agent's start, which waits for the pod",
			round, f.round.Reasons, f.agent, runtime.JoinRoles(built))
	}
	s.note("plan names %s; daemon opened round %s over %q: %s", f.agent, round, f.round.Reasons, read)
	f.replacementLogStart = mark
}

func (f *fullCheckoutRun) nameSecondImplementer(s *fullCheckoutStep) claim.Agent {
	r := f.r
	agent := claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)
	given := f.plan(2)
	if refused := planmodel.Refusals(given, r.cfg.Deployment()); len(refused) > 0 {
		s.fail("register_plan's checks refuse version %d of the plan: %+v", given.Version, refused)
	}
	owner, err := claim.NewToken(r.project, f.issue, claim.RoleArchitect)
	if err != nil {
		s.fail("the token of the architect of %s: %v", f.issue, err)
	}
	fact := intake.PlanGiven{Issue: f.issue, Generation: f.generation, Plan: given, GivenBy: owner, Held: intake.HeldPlanOf(f.plan(1))}
	id := fmt.Sprintf("plan:%s:%d:%s:%d", f.issue, f.generation, given.ArtifactID, given.Version)
	engine := workflow.New(record.NewStore(), engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	result, err := intake.ApplyFact(context.Background(), r.st.Pool(), "api", id, fact, engine)
	if err != nil || result.Refusal != nil {
		s.fail("give version %d of the plan, which names %s: %+v (%v)", given.Version, agent, result.Refusal, err)
	}
	return agent
}

func fullCheckoutBuiltRoles(spec corev1.PodSpec) []claim.Role {
	var roles []claim.Role
	for _, container := range spec.Containers {
		for i := 0; i+1 < len(container.Command); i++ {
			if container.Command[i] == "--role" {
				roles = append(roles, claim.Role(container.Command[i+1]))
				i++
			}
		}
	}
	return roles
}

func fullCheckoutSlotReasonsAlone(reasons, pod string, built []claim.Role, agent claim.Agent) bool {
	slots := strings.TrimSuffix(reasons, ", "+waitingStartReason(agent, claim.RoleImplementer, claim.RoleImplementer, runtime.PodLack{Slot: true}, pod))
	rest, lacks := strings.CutPrefix(slots, "slots "+runtime.JoinRoles(built)+", now ")
	if !lacks {
		return false
	}
	now := strings.Split(rest, ", ")
	want := []string{string(agent)}
	for _, role := range built {
		want = append(want, string(role))
	}
	slices.Sort(now)
	slices.Sort(want)
	return slices.Equal(now, want)
}

func (f *fullCheckoutRun) replaced(s *fullCheckoutStep) {
	bound := f.round.OpenedAt.Add(f.r.cfg.PodUpdateGrace)
	var outcome *loggedRecord
	s.await(time.Until(bound.Add(15*time.Minute)), "the replacement outcome of the slot round", func() (bool, string) {
		outcome = f.r.daemon.firstAfter(f.replacementLogStart, func(rec loggedRecord) bool {
			return (rec.Message == podUpdateReplacedLine || rec.Message == fullCheckoutReplacedOverLine) && rec.Attrs["round"] == f.round.Round
		})
		return outcome != nil, fmt.Sprintf("round %s, stand-in holds %d turns", f.round.Round, f.model.holdingTurns())
	})
	f.oneTurn(s, outcome.at)
	if outcome.at.Before(bound) || outcome.Attrs["atTheBound"] != true {
		s.fail("round %s was not replaced at its bound %s: %s %+v", f.round.Round, bound, outcome.at, outcome.Attrs)
	}
	var replacement upgradePod
	s.await(15*time.Minute, "the new pod replacing the round's pod", func() (bool, string) {
		live := f.livePods(s)
		if len(live) != 1 || live[0].UID == f.pod.PodUID {
			return false, fmt.Sprintf("pods %+v", live)
		}
		replacement = live[0]
		return true, ""
	})
	f.report.Replacement = &replacement
	f.report.ReplacementRoles = fullCheckoutBuiltRoles(replacement.spec)
	err := replacementSlotError(replacement, f.agent)
	if err != nil {
		s.fail("%v", err)
	}
	s.note("pod %s replaced %s and has slot %s", replacement.UID, f.pod.PodUID, f.agent)
}

func replacementSlotError(pod upgradePod, agent claim.Agent) error {
	built := fullCheckoutBuiltRoles(pod.spec)
	if !slices.Contains(built, claim.Role(agent)) {
		return fmt.Errorf("replacement pod %s was built with %s, without slot %s", pod.UID, runtime.JoinRoles(built), agent)
	}
	return nil
}

func TestReplacementPodSlotAssertion(t *testing.T) {
	t.Parallel()
	pod := upgradePod{UID: "replacement", spec: corev1.PodSpec{Containers: []corev1.Container{{Command: []string{"launcher", "--role", "implementer"}}}}}
	const slot = claim.Agent("implementer-2")
	missing := replacementSlotError(pod, slot)
	if missing == nil || !strings.Contains(missing.Error(), "without slot implementer-2") {
		t.Fatalf("withheld slot: want the replacement assertion to fail, got %v", missing)
	}
	t.Logf("withheld slot: %v", missing)
	pod.spec.Containers[0].Command = append(pod.spec.Containers[0].Command, "--role", string(slot))
	if err := replacementSlotError(pod, slot); err != nil {
		t.Fatalf("restored slot: %v", err)
	}
	t.Log("restored slot: replacement assertion passed")
}

func (f *fullCheckoutRun) livePods(s *fullCheckoutStep) []upgradePod {
	list, err := f.kube.CoreV1().Pods(f.r.cfg.Runtime.Kubernetes.Namespace).List(context.Background(),
		metav1.ListOptions{LabelSelector: "legion.dev/issue=" + f.issue})
	if err != nil {
		s.fail("list the pods of %s: %v", f.issue, err)
	}
	var live []upgradePod
	for _, pod := range list.Items {
		if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		live = append(live, upgradePodOf(pod))
	}
	return live
}
