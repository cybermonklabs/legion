package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var podLifeArms = map[string][]string{
	"lifecycle": {"boot-with-the-first-image", "prepare-the-first-pod", "restart-keeps-the-pod-and-turn", "image-change-keeps-the-pod",
		"create-dirty-work-in-the-child-pod", "close-the-dirty-child", "the-closed-childs-volume-goes-with-its-pod",
		"an-unauthorized-caller-cannot-release", "hold-a-turn-for-the-release", "dry-run-the-project-release",
		"release-holds-for-the-running-turn", "the-release-acts-at-its-bound", "no-controller-took-a-turn"},
	"background": {"boot-with-the-first-image", "prepare-the-first-pod", "start-a-background-writer", "release-holds-for-the-background-writer",
		"record-acts-on-the-current-and-a-stale-pod", "the-release-acts-at-its-bound", "the-release-settles-acts-by-exact-pod-uid",
		"no-controller-took-a-turn"},
	"writer-ends": {"boot-with-the-first-image", "prepare-the-first-pod", "start-a-background-writer", "release-holds-for-the-background-writer",
		"the-writer-ends-and-the-release-acts-before-its-bound", "no-controller-took-a-turn"},
	"recovery": {"boot-with-the-first-image", "prepare-the-first-pod", "the-daemon-stops-mid-release", "boot-continues-the-release-once",
		"no-controller-took-a-turn"},
	"unknown-outcome": {"boot-with-the-first-image", "prepare-the-first-pod", "release-leaves-a-pod-whose-act-it-cannot-settle",
		"no-controller-took-a-turn"},
	"start-turn": {"boot-with-the-first-image", "prepare-the-first-pod", "a-start-replaces-the-pod-only-after-the-siblings-turn",
		"no-controller-took-a-turn"},
	"start-writer": {"boot-with-the-first-image", "prepare-the-first-pod", "start-a-background-writer",
		"a-start-replaces-the-pod-only-after-the-siblings-writer", "no-controller-took-a-turn"},
	"start-stale":       {"boot-with-the-first-image", "prepare-the-first-pod", "a-start-replaces-only-the-pod-it-judged", "no-controller-took-a-turn"},
	"start-lost-answer": {"boot-with-the-first-image", "prepare-the-first-pod", "a-start-loses-its-replacement-answer", "the-boot-settles-the-starts-act-once", "no-controller-took-a-turn"},
	"start-lost-answer-no-sweep": {"boot-with-the-first-image", "prepare-the-first-pod", "a-start-loses-its-replacement-answer",
		"the-boot-settles-the-starts-act-once", "no-controller-took-a-turn"},
	"move-stream-reachable":    podLifeMoveSteps("the-turn-ends-over-the-old-route-before-one-replacement"),
	"move-stream-disconnected": podLifeMoveSteps("the-pod-and-claim-outlast-a-move-with-no-route"),
	"move-stream-idle":         podLifeMoveSteps("the-moved-address-replaces-the-idle-process"),
	"move-daemon-reachable":    podLifeMoveSteps("the-turn-ends-over-the-old-route-before-one-replacement"),
	"move-daemon-disconnected": podLifeMoveSteps("the-pod-and-claim-outlast-a-move-with-no-route"),
	"move-daemon-idle":         podLifeMoveSteps("the-moved-address-replaces-the-idle-process"),
	"move-envoy-reachable":     podLifeMoveSteps("the-turn-ends-over-the-old-route-before-one-replacement"),
	"move-envoy-disconnected":  podLifeMoveSteps("the-pod-and-claim-outlast-a-move-with-no-route"),
	"move-envoy-idle":          podLifeMoveSteps("the-moved-address-replaces-the-idle-process"),
	"move-nats-reachable":      podLifeMoveSteps("the-turn-ends-over-the-old-route-before-one-replacement"),
	"move-nats-disconnected":   podLifeMoveSteps("the-pod-and-claim-outlast-a-move-with-no-route"),
	"move-nats-idle":           podLifeMoveSteps("the-moved-address-replaces-the-idle-process"),
	"start-unbound-launcher": {"boot-with-the-first-image", "prepare-the-first-pod",
		"a-start-over-an-unbound-launcher-replaces-the-pod-only-after-the-siblings-turn", "no-controller-took-a-turn"},
	"start-unbound-launcher-idle": {"boot-with-the-first-image", "prepare-the-first-pod",
		"a-start-over-an-unbound-launcher-replaces-the-idle-pod", "no-controller-took-a-turn"},
	"start-stale-unbound":       {"boot-with-the-first-image", "prepare-the-first-pod", "a-start-replaces-only-the-pod-it-judged", "no-controller-took-a-turn"},
	"start-lost-answer-unbound": {"boot-with-the-first-image", "prepare-the-first-pod", "a-start-loses-its-replacement-answer", "the-boot-settles-the-starts-act-once", "no-controller-took-a-turn"},
	"start-lost-answer-no-sweep-unbound": {"boot-with-the-first-image", "prepare-the-first-pod", "a-start-loses-its-replacement-answer",
		"the-boot-settles-the-starts-act-once", "no-controller-took-a-turn"},
	"start-stale-unbound-idle": {"boot-with-the-first-image", "prepare-the-first-pod",
		"a-start-over-an-unbound-launcher-replaces-the-idle-pod", "no-controller-took-a-turn"},
	"start-lost-answer-unbound-idle": {"boot-with-the-first-image", "prepare-the-first-pod",
		"a-start-over-an-unbound-launcher-replaces-the-idle-pod", "no-controller-took-a-turn"},
	"start-lost-answer-no-sweep-unbound-idle": {"boot-with-the-first-image", "prepare-the-first-pod",
		"a-start-over-an-unbound-launcher-replaces-the-idle-pod", "no-controller-took-a-turn"},
	"start-stale-unbound-controller":      {"boot-with-the-first-image", "a-controller-start-replaces-only-the-controller-pod-it-judged"},
	"start-stale-unbound-controller-idle": {"boot-with-the-first-image", "a-controller-start-over-an-unbound-launcher-replaces-the-idle-controller-pod"},
	"act-completion": {"boot-with-the-first-image", "prepare-the-first-pod", "an-unsettled-act-holds-the-releases-completion",
		"the-settled-act-starts-the-claim-once", "no-controller-took-a-turn"},
	"act-boot": {"boot-with-the-first-image", "prepare-the-first-pod", "an-unsettled-act-holds-the-boot",
		"the-settled-act-starts-the-claim-once", "no-controller-took-a-turn"},
	"act-forced": {"boot-with-the-first-image", "prepare-the-first-pod", "an-unsettled-act-holds-a-forced-start",
		"the-settled-act-starts-the-claim-once", "no-controller-took-a-turn"},
	"act-stopped": {"boot-with-the-first-image", "prepare-the-first-pod", "an-unsettled-act-holds-a-stopped-claim",
		"the-settled-act-starts-no-stopped-claim", "no-controller-took-a-turn"},
	"act-forced-own": {"boot-with-the-first-image", "prepare-the-first-pod", "an-own-act-lets-its-start-go-on", "no-controller-took-a-turn"},
	"act-listed-held": {"boot-with-the-first-image", "prepare-the-first-pod", "a-listed-own-act-holds-its-start",
		"the-settled-act-starts-the-claim-once", "no-controller-took-a-turn"},
	"pod-round":      {"boot-with-the-first-image", "prepare-the-first-pod", "a-round-eviction-ends-only-the-pod-it-judged", "no-controller-took-a-turn"},
	"pod-round-idle": {"boot-with-the-first-image", "prepare-the-first-pod", "a-round-eviction-ends-the-judged-idle-pod", "no-controller-took-a-turn"},
}

func podLifeMoveSteps(step string) []string {
	return []string{"give-the-moved-address-a-route-the-driver-owns", "boot-with-the-first-image", "prepare-the-first-pod", step,
		"no-controller-took-a-turn"}
}

func podLifeRunsTheController(arm string) bool {
	return strings.HasSuffix(arm, "-controller") || strings.HasSuffix(arm, "-controller-idle")
}

type podLifeControl struct {
	arm, step string
	skip      []string
}

var podLifeEarlySteps = []string{"restart-keeps-the-pod-and-turn", "image-change-keeps-the-pod", "create-dirty-work-in-the-child-pod",
	"close-the-dirty-child", "the-closed-childs-volume-goes-with-its-pod", "an-unauthorized-caller-cannot-release"}

var podLifeControls = map[string]podLifeControl{
	"restore-restamps-turn":             {arm: "lifecycle", step: "restart-keeps-the-pod-and-turn"},
	"restore-read":                      {arm: "lifecycle", step: "restart-keeps-the-pod-and-turn"},
	"restore-helper-read":               {arm: "lifecycle", step: "restart-keeps-the-pod-and-turn"},
	"treat-nonbreaking-drift-as-due":    {arm: "lifecycle", step: "image-change-keeps-the-pod"},
	"close-guard":                       {arm: "lifecycle", step: "close-the-dirty-child", skip: podLifeEarlySteps[:2]},
	"close-read":                        {arm: "lifecycle", step: "close-the-dirty-child", skip: podLifeEarlySteps[:2]},
	"close-helper-read":                 {arm: "lifecycle", step: "close-the-dirty-child", skip: podLifeEarlySteps[:2]},
	"release-without-operator":          {arm: "lifecycle", step: "an-unauthorized-caller-cannot-release", skip: podLifeEarlySteps[:5]},
	"dry-run-stops":                     {arm: "lifecycle", step: "dry-run-the-project-release", skip: podLifeEarlySteps},
	"dry-run-read":                      {arm: "lifecycle", step: "dry-run-the-project-release", skip: podLifeEarlySteps},
	"dry-run-helper-read":               {arm: "lifecycle", step: "dry-run-the-project-release", skip: podLifeEarlySteps},
	"release-read":                      {arm: "lifecycle", step: "release-holds-for-the-running-turn", skip: podLifeEarlySteps},
	"release-helper-read":               {arm: "lifecycle", step: "release-holds-for-the-running-turn", skip: podLifeEarlySteps},
	"release-ignores-active-turn":       {arm: "lifecycle", step: "release-holds-for-the-running-turn", skip: podLifeEarlySteps},
	"release-ignores-its-bound":         {arm: "lifecycle", step: "the-release-acts-at-its-bound", skip: podLifeEarlySteps},
	"release-skips-delete":              {arm: "lifecycle", step: "the-release-acts-at-its-bound", skip: podLifeEarlySteps},
	"release-ignores-background-writer": {arm: "background", step: "release-holds-for-the-background-writer"},
	"release-stale-uid":                 {arm: "background", step: "the-release-settles-acts-by-exact-pod-uid"},
	"release-not-resumed":               {arm: "recovery", step: "boot-continues-the-release-once"},
	"release-resumed-twice":             {arm: "recovery", step: "boot-continues-the-release-once"},
	"recovery-read":                     {arm: "recovery", step: "boot-continues-the-release-once"},
	"recovery-helper-read":              {arm: "recovery", step: "boot-continues-the-release-once"},
	"release-settles-uncertain":         {arm: "unknown-outcome", step: "release-leaves-a-pod-whose-act-it-cannot-settle"},
	"pod-round-no-precondition":         {arm: "pod-round", step: "a-round-eviction-ends-only-the-pod-it-judged"},
	"controller-death-releases":         {arm: "start-stale-unbound-controller", step: "a-controller-start-replaces-only-the-controller-pod-it-judged"},
}

func podLifeStepPlan(arm, fault string) ([]string, error) {
	if fault == "" {
		steps, ok := podLifeArms[arm]
		if !ok {
			return nil, fmt.Errorf("no arm %q of the pod lifecycle proof", arm)
		}
		return steps, nil
	}
	control, ok := podLifeControls[fault]
	if !ok {
		return nil, fmt.Errorf("no control %q of the pod lifecycle proof", fault)
	}
	if arm != "" && arm != control.arm {
		return nil, fmt.Errorf("the control %s runs in the %s arm, not %s", fault, control.arm, arm)
	}
	steps := podLifeArms[control.arm]
	last := slices.Index(steps, control.step)
	if last < 0 {
		return nil, fmt.Errorf("the control %s names step %s, which the %s arm lacks", fault, control.step, control.arm)
	}
	var plan []string
	for _, step := range steps[:last+1] {
		if !slices.Contains(control.skip, step) {
			plan = append(plan, step)
		}
	}
	return plan, nil
}

func TestEveryPodLifecycleControlEndsAtAStepOfItsArm(t *testing.T) {
	t.Parallel()
	for arm, steps := range podLifeArms {
		if podLifeRunsTheController(arm) {
			if slices.Contains(steps, "no-controller-took-a-turn") {
				t.Errorf("the %s arm runs the daemon's controller and still checks that no controller took a turn: %v", arm, steps)
			}
			continue
		}
		if steps[len(steps)-1] != "no-controller-took-a-turn" {
			t.Errorf("the %s arm ends with %s, want the controller check", arm, steps[len(steps)-1])
		}
	}
	for name, control := range podLifeControls {
		plan, err := podLifeStepPlan("", name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if plan[len(plan)-1] != control.step || slices.Contains(plan, "no-controller-took-a-turn") {
			t.Errorf("the %s control runs %v, want it to end at %s", name, plan, control.step)
		}
		for _, skipped := range control.skip {
			if slices.Contains(plan, skipped) || !slices.Contains(podLifeArms[control.arm], skipped) {
				t.Errorf("the %s control skips %s, which its arm %s does not hold or its plan still runs: %v", name, skipped, control.arm, plan)
			}
		}
	}
	if _, err := podLifeStepPlan("background", "release-read"); err == nil {
		t.Error("a control run in another arm than its own was accepted")
	}
}

const (
	podLifeNamespace      = "legion"
	podLifeDaemonAccount  = "legion-daemon"
	podLifeDaemonUsername = "system:serviceaccount:" + podLifeNamespace + ":" + podLifeDaemonAccount
)

type podLifeAuditEvent struct {
	AuditID string `json:"auditID"`
	Stage   string `json:"stage"`
	Verb    string `json:"verb"`
	User    struct {
		Username string `json:"username"`
	} `json:"user"`
	ObjectRef *struct {
		Resource    string `json:"resource"`
		Subresource string `json:"subresource"`
		Namespace   string `json:"namespace"`
		Name        string `json:"name"`
	} `json:"objectRef"`
	ResponseStatus *struct {
		Code int `json:"code"`
	} `json:"responseStatus"`
	RequestReceived time.Time `json:"requestReceivedTimestamp"`
}

func parsePodLifeAudit(data []byte) ([]podLifeAuditEvent, int, error) {
	whole := bytes.LastIndexByte(data, '\n') + 1
	var events []podLifeAuditEvent
	for line := range bytes.Lines(data[:whole]) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var event podLifeAuditEvent
		if err := json.Unmarshal(line, &event); err != nil {
			return nil, 0, fmt.Errorf("read an audit event %.200q: %w", line, err)
		}
		events = append(events, event)
	}
	return events, whole, nil
}

type podLifeAuditAct struct {
	At       time.Time `json:"at"`
	User     string    `json:"user"`
	Verb     string    `json:"verb"`
	Resource string    `json:"resource"`
	Name     string    `json:"name"`
	Code     int       `json:"code"`
}

type podLifeAuditTally struct {
	DaemonRequests int               `json:"daemonRequests"`
	PodReads       map[string]int    `json:"podReads"`
	PodLogs        int               `json:"podLogs"`
	Acts           []podLifeAuditAct `json:"acts"`
}

func (t podLifeAuditTally) reads() int {
	n := 0
	for _, count := range t.PodReads {
		n += count
	}
	return n
}

func (t podLifeAuditTally) actsOn(resource, name string, verbs ...string) []podLifeAuditAct {
	var acts []podLifeAuditAct
	for _, act := range t.Acts {
		if act.Resource == resource && act.Name == name && slices.Contains(verbs, act.Verb) && act.Code >= 200 && act.Code < 300 {
			acts = append(acts, act)
		}
	}
	return acts
}

func tallyPodLifeAudit(events []podLifeAuditEvent) podLifeAuditTally {
	tally := podLifeAuditTally{PodReads: map[string]int{}}
	seen := map[string]bool{}
	for _, event := range events {
		if seen[event.AuditID] {
			continue
		}
		seen[event.AuditID] = true
		daemon := event.User.Username == podLifeDaemonUsername
		if daemon {
			tally.DaemonRequests++
		}
		ref := event.ObjectRef
		if ref == nil || ref.Namespace != podLifeNamespace {
			continue
		}
		switch {
		case ref.Resource == "pods" && ref.Subresource == "log":
			if daemon {
				tally.PodLogs++
			}
		case ref.Resource == "pods" && slices.Contains([]string{"exec", "attach", "portforward"}, ref.Subresource):
			if daemon {
				tally.PodReads[ref.Subresource+" "+ref.Name]++
			}
		case ref.Resource == "pods" && ref.Subresource == "eviction" && event.Verb == "create":
			code := 0
			if event.ResponseStatus != nil {
				code = event.ResponseStatus.Code
			}
			tally.Acts = append(tally.Acts, podLifeAuditAct{At: event.RequestReceived, User: event.User.Username, Verb: event.Verb,
				Resource: "pods/eviction", Name: ref.Name, Code: code})
		case ref.Subresource == "" && slices.Contains([]string{"create", "update", "patch", "delete"}, event.Verb):
			code := 0
			if event.ResponseStatus != nil {
				code = event.ResponseStatus.Code
			}
			tally.Acts = append(tally.Acts, podLifeAuditAct{At: event.RequestReceived, User: event.User.Username, Verb: event.Verb,
				Resource: ref.Resource, Name: ref.Name, Code: code})
		}
	}
	return tally
}

func TestThePodLifecycleAuditCountsOnlyTheDaemonsReads(t *testing.T) {
	t.Parallel()
	event := func(id, stage, user, verb, resource, sub, name string, code int) string {
		return fmt.Sprintf(`{"auditID":%q,"stage":%q,"verb":%q,"user":{"username":%q},"objectRef":{"resource":%q,"subresource":%q,"namespace":"legion","name":%q},"responseStatus":{"code":%d},"requestReceivedTimestamp":"2026-12-27T18:00:00Z"}`+"\n",
			id, stage, verb, user, resource, sub, name, code)
	}
	controller := "system:serviceaccount:agent-sandbox-system:agent-sandbox-controller"
	log := event("a", "ResponseStarted", podLifeDaemonUsername, "get", "pods", "exec", "pod-1", 101) +
		event("a", "ResponseComplete", podLifeDaemonUsername, "get", "pods", "exec", "pod-1", 101) +
		event("b", "ResponseComplete", "kubernetes-admin", "create", "pods", "exec", "pod-1", 101) +
		event("c", "ResponseComplete", podLifeDaemonUsername, "get", "pods", "log", "pod-1", 200) +
		event("d", "ResponseComplete", podLifeDaemonUsername, "list", "pods", "", "", 200) +
		event("e", "ResponseComplete", podLifeDaemonUsername, "delete", "sandboxes", "", "pod-1", 200) +
		event("f", "ResponseComplete", controller, "delete", "pods", "", "pod-1", 200) +
		`{"auditID":"g","stage":"ResponseComplete","verb":"get","user":{"username":"` + podLifeDaemonUsername + `"},"objectRef":{"resource":"pods","subresource":"attach"`
	events, consumed, err := parsePodLifeAudit([]byte(log))
	if err != nil {
		t.Fatal(err)
	}
	if consumed != strings.LastIndexByte(log, '\n')+1 || len(events) != 7 {
		t.Fatalf("read %d events through byte %d, want the 7 whole lines and not the partial last one", len(events), consumed)
	}
	tally := tallyPodLifeAudit(events)
	if tally.reads() != 1 || tally.PodReads["exec pod-1"] != 1 {
		t.Errorf("the daemon's reads are %v, want its one exec, once though two stages logged it, and not the operator's", tally.PodReads)
	}
	if tally.PodLogs != 1 || tally.DaemonRequests != 4 {
		t.Errorf("counted %d log reads and %d daemon requests, want 1 and 4", tally.PodLogs, tally.DaemonRequests)
	}
	if acts := tally.actsOn("sandboxes", "pod-1", "delete"); len(acts) != 1 || acts[0].User != podLifeDaemonUsername {
		t.Errorf("the Sandbox deletes are %+v, want the daemon's one", acts)
	}
	if acts := tally.actsOn("pods", "pod-1", "delete"); len(acts) != 1 || acts[0].User != controller {
		t.Errorf("the pod deletes are %+v, want the controller's one", acts)
	}
	if quiet := tallyPodLifeAudit(events[2:]); quiet.reads() != 0 {
		t.Errorf("a log without the daemon's exec counts reads %v", quiet.PodReads)
	}
	evicted, _, err := parsePodLifeAudit([]byte(event("h", "ResponseComplete", podLifeDaemonUsername, "create", "pods", "eviction", "pod-1", 201) +
		event("i", "ResponseComplete", podLifeDaemonUsername, "create", "pods", "eviction", "pod-1", 409)))
	if err != nil {
		t.Fatal(err)
	}
	if acts := tallyPodLifeAudit(evicted).actsOn("pods/eviction", "pod-1", "create"); len(acts) != 1 || acts[0].Code != 201 {
		t.Errorf("the evictions are %+v, want the daemon's one answered 201 and not the refused one", acts)
	}
	if acts := tallyPodLifeAudit(evicted).actsOn("pods", "pod-1", "create", "delete"); len(acts) != 0 {
		t.Errorf("an eviction counts as a pod act %+v", acts)
	}
}

type podLifeHeld struct {
	Token      claim.Token
	Generation uint64
	Pod        runtime.SandboxLocator
	TurnStart  time.Time
}

func restoredClaimError(want podLifeHeld, held api.OperatorClaim) error {
	if held.Token != want.Token || held.Generation != want.Generation {
		return fmt.Errorf("claim %s generation %d, want %s generation %d", held.Token, held.Generation, want.Token, want.Generation)
	}
	if held.Locator == nil || held.Locator.Claim != want.Token || held.Locator.Sandbox == nil || *held.Locator.Sandbox != want.Pod {
		var pod any
		if held.Locator != nil && held.Locator.Sandbox != nil {
			pod = *held.Locator.Sandbox
		}
		return fmt.Errorf("claim locator %+v in pod %+v, want %s in pod %+v", held.Locator, pod, want.Token, want.Pod)
	}
	if !claimHeldIn(held, supervise.StateWorking, nil) || held.LastTurnStart == nil ||
		held.LastTurnEnd != nil && !held.LastTurnStart.After(*held.LastTurnEnd) {
		return fmt.Errorf("claim state %s (in turn: %t), start %v, end %v; want an open working turn", held.State, held.InTurn, held.LastTurnStart, held.LastTurnEnd)
	}
	if !held.LastTurnStart.Equal(want.TurnStart) {
		return fmt.Errorf("restored turn start %s, want stored %s", held.LastTurnStart.Format(time.RFC3339Nano), want.TurnStart.Format(time.RFC3339Nano))
	}
	return nil
}

func TestTheRestoredClaimMustBeTheStoredOne(t *testing.T) {
	t.Parallel()
	stored := time.Unix(1, 61_687_000).UTC()
	want := podLifeHeld{Token: "test-implementer", Generation: 7, Pod: runtime.SandboxLocator{PodUID: "original", Generation: 2}, TurnStart: stored}
	held := api.OperatorClaim{Token: want.Token, Generation: want.Generation, State: string(api.ClaimWordOf(supervise.StateWorking)), InTurn: true,
		LastTurnStart: &stored, Locator: &runtime.Locator{Claim: want.Token, Sandbox: &want.Pod}}
	if err := restoredClaimError(want, held); err != nil {
		t.Fatalf("the stored claim itself: %v", err)
	}
	moved, earlier, closed := stored.Add(time.Millisecond), stored.Add(-time.Nanosecond), stored
	other := want.Pod
	other.PodUID = "replacement"
	for _, tc := range []struct {
		name, want string
		change     func(*api.OperatorClaim)
	}{
		{"a turn start one millisecond on", "restored turn start", func(c *api.OperatorClaim) { c.LastTurnStart = &moved }},
		{"a turn start one nanosecond earlier", "want stored", func(c *api.OperatorClaim) { c.LastTurnStart = &earlier }},
		{"another pod", "PodUID:replacement", func(c *api.OperatorClaim) { c.Locator = &runtime.Locator{Claim: want.Token, Sandbox: &other} }},
		{"no locator", "claim locator <nil>", func(c *api.OperatorClaim) { c.Locator = nil }},
		{"a closed turn", "want an open working turn", func(c *api.OperatorClaim) { c.LastTurnEnd = &closed }},
		{"no turn", "want an open working turn", func(c *api.OperatorClaim) { c.InTurn = false }},
		{"another generation", "generation 8", func(c *api.OperatorClaim) { c.Generation = 8 }},
		{"another token", "claim test-other", func(c *api.OperatorClaim) { c.Token = "test-other" }},
	} {
		got := held
		tc.change(&got)
		if err := restoredClaimError(want, got); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("a restored claim with %s: %v, want a refusal naming %q", tc.name, err, tc.want)
		}
	}
}

type podLifeReleaseCounts struct {
	Rows, Finished                         int
	AppliedCompletions, PendingCompletions int
	Completed, Deleted, Left               int
	RefusedFinish, SandboxDeletes          int
}

func (c podLifeReleaseCounts) onceError() error {
	if c.Rows != 1 || c.Finished != 1 || c.AppliedCompletions != 1 || c.PendingCompletions != 0 || c.Completed != 1 || c.Deleted != 1 || c.Left != 0 ||
		c.RefusedFinish != 0 || c.SandboxDeletes != 1 {
		return fmt.Errorf("the release finished more than once, or not once: %+v; want one stored release, finished once, one completion applied and none pending, one completed line, one deleted line, no left line, no refused finish and one Sandbox delete", c)
	}
	return nil
}

func TestTheReleaseFinishesOnceOnlyWithOneOfEach(t *testing.T) {
	t.Parallel()
	once := podLifeReleaseCounts{Rows: 1, Finished: 1, AppliedCompletions: 1, Completed: 1, Deleted: 1, SandboxDeletes: 1}
	if err := once.onceError(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*podLifeReleaseCounts){
		"a second continuation's refused finish": func(c *podLifeReleaseCounts) { c.RefusedFinish = 1 },
		"a second deleted line":                  func(c *podLifeReleaseCounts) { c.Deleted = 2 },
		"a left line":                            func(c *podLifeReleaseCounts) { c.Left = 1 },
		"no finish":                              func(c *podLifeReleaseCounts) { c.Finished, c.Completed = 0, 0 },
		"a second completion":                    func(c *podLifeReleaseCounts) { c.AppliedCompletions = 2 },
		"no completion applied":                  func(c *podLifeReleaseCounts) { c.AppliedCompletions = 0 },
		"a completion still pending":             func(c *podLifeReleaseCounts) { c.PendingCompletions = 1 },
		"no Sandbox delete":                      func(c *podLifeReleaseCounts) { c.SandboxDeletes = 0 },
	} {
		counts := once
		change(&counts)
		if counts.onceError() == nil {
			t.Errorf("%s passed as a release that finished once", name)
		}
	}
}

type podLifeStaleRead struct {
	judged, newer   string
	heldAt, dropped time.Time
	named           []string
	newerGone       bool
}

func podLifeStaleVerdict(r podLifeStaleRead) string {
	if !r.dropped.IsZero() {
		return fmt.Sprintf("UNKNOWN: the daemon's request with the held suspension of pod %s ended at %s, %s after the gate caught it and before the driver released it, so a later suspension cannot be told from a retry of the stale one; suspensions since the hold name %q",
			r.judged, r.dropped.Format(time.RFC3339Nano), r.dropped.Sub(r.heldAt).Round(time.Millisecond), r.named)
	}
	if r.newerGone && !slices.Contains(r.named, r.newer) {
		return fmt.Sprintf("the start's replacement took the newer pod %s, which it never judged: the suspension it held names pod %s, and no suspension since the hold began at %s names %s: %q",
			r.newer, r.judged, r.heldAt.Format(time.RFC3339Nano), r.newer, r.named)
	}
	return ""
}

func TestThePodLifecycleStaleTargetArmNeverPassesWhenTheStartTookTheNewerPod(t *testing.T) {
	t.Parallel()
	held := time.Date(2026, 12, 27, 23, 55, 27, 64539723, time.UTC)
	read := func(change func(*podLifeStaleRead)) podLifeStaleRead {
		r := podLifeStaleRead{judged: "7cb85d32", newer: "second-pod", heldAt: held, named: []string{"7cb85d32"}}
		change(&r)
		return r
	}
	for _, tc := range []struct {
		name, want string
		read       podLifeStaleRead
	}{
		{"the released stale suspension took the newer pod", "FAIL", read(func(r *podLifeStaleRead) { r.newerGone = true })},
		{"a suspension naming no pod took the newer pod", "FAIL", read(func(r *podLifeStaleRead) { r.newerGone, r.named = true, []string{""} })},
		{"the held request ended at the daemon's client timeout and a retry took the newer pod", "UNKNOWN", read(func(r *podLifeStaleRead) {
			r.dropped, r.newerGone, r.named = held.Add(30*time.Second), true, []string{"7cb85d32", "7cb85d32"}
		})},
		{"the held request ended before the release and the newer pod stayed", "UNKNOWN", read(func(r *podLifeStaleRead) { r.dropped = held.Add(30 * time.Second) })},
		{"the newer pod stayed through the window", "PASS", read(func(*podLifeStaleRead) {})},
		{"the newer pod went under a suspension that names it", "PASS", read(func(r *podLifeStaleRead) {
			r.newerGone, r.named = true, []string{"7cb85d32", "second-pod"}
		})},
	} {
		got := podLifeStaleVerdict(tc.read)
		kind := "PASS"
		switch {
		case strings.HasPrefix(got, "UNKNOWN: "):
			kind = "UNKNOWN"
		case got != "":
			kind = "FAIL"
		}
		if kind != tc.want {
			t.Errorf("%s: the arm reads %s (%q), want %s", tc.name, kind, got, tc.want)
		}
	}
}
