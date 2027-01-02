//go:build e2e

package daemon

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const twoReleasesAcceptance = "s"

func twoReleasesSignOffPlan(issue string) string {
	return clientLonePlan + `
:::plan_task{#` + twoReleasesAcceptance + ` role="acceptance" agent="owner" merges="false" needs="dispatch://` + issue + `/artifact/plan-md#b-a"}
Accept a's change at its reported head.
:::
`
}

func (r *twoReleasesRun) earlierSignOffRefused(l *ownerStepsClientLive, architect *stepClaimant, worker attestationTask) {
	t := r.t
	t.Helper()
	key := l.key
	before := readTypedPlan(t, l.reads, key)
	if slot := typedPlanSlot(t, before, twoReleasesAcceptance); slot.Attempt != "" || slot.Ready {
		t.Fatalf("task %s of %s stands at attempt %q (ready %t) before a is done, want it selected and not launched: %+v", twoReleasesAcceptance, key, slot.Attempt, slot.Ready, slot)
	}
	signed := l.older(architect, "tool", map[string]any{"host": "omp", "input": map[string]any{"op": "sign_off", "issue": key, "task": twoReleasesAcceptance}}, nil)
	r.record(twoReleasesOp{ID: "legion-signoff-task-plan", Daemon: "B", Outcome: earlierOutcome(signed), Detail: signed.String()})
	after := readTypedPlan(t, l.reads, key)
	if was, is := twoReleasesSignOffView(before, worker.start.Run), twoReleasesSignOffView(after, worker.start.Run); was != is {
		t.Fatalf("the earlier client's sign_off of %s task %s %s, and Dispatch changed:\nbefore %s\nafter  %s", key, twoReleasesAcceptance, signed, was, is)
	}
	l.note("the earlier client's sign_off of %s task %s %s; Dispatch holds the same tasks and attempts before and after it: %s",
		key, twoReleasesAcceptance, signed, twoReleasesSignOffView(after, worker.start.Run))
}

func twoReleasesSignOffView(view dispatch.WorkflowSnapshot, run string) string {
	var b strings.Builder
	for _, slot := range view.Tasks {
		fmt.Fprintf(&b, "task %s attempt %q state %q ready %t launch-ready %t cancelled %t; ", slot.ID, slot.Attempt, slot.State, slot.Ready, slot.LaunchReady, slot.Cancelled)
	}
	for _, attempt := range view.Attempts {
		fmt.Fprintf(&b, "attempt %s of %s current %t launches %d report %t pass %t; ", attempt.ID, attempt.Task, attempt.Current, len(attempt.Launches), attempt.Report != nil, attempt.PassStands)
	}
	var plan string
	if view.Plan != nil && view.Plan.ArtifactID != nil && view.Plan.Version != nil {
		plan = fmt.Sprintf("%s v%d", *view.Plan.ArtifactID, *view.Plan.Version)
	}
	fmt.Fprintf(&b, "plan %s; a's attempt %s", plan, run)
	return b.String()
}
