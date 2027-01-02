package daemon

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func upgradeStepPlan(fixture, fault string) []string {
	plan := []string{"boot-with-the-first-image", "prepare-the-first-pod", "boot-with-the-new-image"}
	switch {
	case fixture == "ordinary":
		plan = append(plan, "ordinary-image-drift-keeps-the-pod")
	case fault == "replacement-dirty-old-hold" && fixture == "published",
		fault == "replacement-unpushed-old-hold" && fixture == "due-pushed":
		return append(plan, "replace-the-"+fixture+"-pod")
	case fixture == "stale":
		plan = append(plan, "replace-the-stale-pod")
	default:
		plan = append(plan, "replace-the-"+fixture+"-pod", "resume-the-task-in-the-new-pod")
	}
	if fixture == "dirty" || fixture == "dirty-reachable" {
		plan = append(plan, "create-dirty-work-in-the-child-pod", "close-the-child-pod", "prepare-the-project-release",
			"dry-run-the-project-release", "release-the-project")
	}
	return append(plan, "no-controller-took-a-turn", "no-checkout-records")
}

func TestEveryPositiveUpgradeCaseEndsWithTheControllerAndCheckoutChecks(t *testing.T) {
	t.Parallel()
	for _, fixture := range []string{"published", "dirty", "unpushed", "ordinary", "stale", "turn", "background", "due", "due-pushed"} {
		plan := upgradeStepPlan(fixture, "")
		if got := plan[max(0, len(plan)-2):]; !slices.Equal(got, []string{"no-controller-took-a-turn", "no-checkout-records"}) {
			t.Errorf("the %s case ends with %v, want the controller check and then the checkout check: %v", fixture, got, plan)
		}
	}
}

const (
	upgradeRoundOverLine     = "supervise: the pod of this update round is replaced and the round is over"
	upgradeRoundRecordedLine = "supervise: the record of this update round's replacement is finished, and the round was over already"
	upgradeRoundAtBoundLine  = "supervise pod update replaced at the bound"
)

func roundReplacedBeforeItsBound(t *testing.T, log, issue, round string, suspendedAt, deadline time.Time) (ended, early bool) {
	t.Helper()
	ofRound := func(line map[string]any) bool { return line["issue"] == issue && line["round"] == round }
	early = true
	for _, msg := range []string{upgradeRoundOverLine, upgradeRoundRecordedLine} {
		for _, line := range loggedMessages(t, log, msg) {
			if ofRound(line) {
				ended = true
				early = early && line["atTheBound"] == false
			}
		}
	}
	if slices.ContainsFunc(loggedMessages(t, log, upgradeRoundAtBoundLine), ofRound) {
		early = false
	}
	return ended, ended && early && !suspendedAt.IsZero() && suspendedAt.Before(deadline)
}

func TestTheUpgradeDriverRefusesAReplacementAtTheRoundsBound(t *testing.T) {
	t.Parallel()
	line := func(msg string, fields string) string {
		return `{"time":"2026-12-25T00:00:00Z","level":"INFO","msg":"` + msg + `","issue":"U1-1","round":"pod:a"` + fields + "}\n"
	}
	deadline := time.Date(2026, 12, 25, 0, 1, 0, 0, time.UTC)
	before := deadline.Add(-time.Second)
	for _, tc := range []struct {
		name, log           string
		suspended, deadline time.Time
		ended, early        bool
	}{
		{"no record of the round", "", before, deadline, false, false},
		{"a replacement before the bound", line(upgradeRoundOverLine, `,"atTheBound":false`), before, deadline, true, true},
		{"a replacement at the bound", line(upgradeRoundOverLine, `,"atTheBound":true`), before, deadline, true, false},
		{"a record that the round was over already, at the bound", line(upgradeRoundRecordedLine, `,"atTheBound":true`), before, deadline, true, false},
		{"the bound's own line beside a record that says before it", line(upgradeRoundAtBoundLine, "") + line(upgradeRoundOverLine, `,"atTheBound":false`), before, deadline, true, false},
		{"another round's record", strings.Replace(line(upgradeRoundOverLine, `,"atTheBound":false`), `"pod:a"`, `"pod:b"`, 1), before, deadline, false, false},
		{"a record that says before the bound, and a suspension Kubernetes accepted at the deadline", line(upgradeRoundOverLine, `,"atTheBound":false`), deadline, deadline, true, false},
		{"a record that says before the bound, and a suspension Kubernetes accepted after the deadline", line(upgradeRoundOverLine, `,"atTheBound":false`), deadline.Add(time.Second), deadline, true, false},
		{"a record that says before the bound, and no deadline read", line(upgradeRoundOverLine, `,"atTheBound":false`), before, time.Time{}, true, false},
	} {
		if ended, early := roundReplacedBeforeItsBound(t, tc.log, "U1-1", "pod:a", tc.suspended, tc.deadline); ended != tc.ended || early != tc.early {
			t.Errorf("%s: ended %t, before the bound %t; want %t, %t", tc.name, ended, early, tc.ended, tc.early)
		}
	}
}
