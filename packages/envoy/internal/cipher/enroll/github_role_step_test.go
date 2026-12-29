package enroll

import (
	"errors"
	"testing"
)

func TestAnExactGitHubRoleEndFencesADelayedStart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newPodRig(t)
	launcher := r.login(t, launcherAccount, "pod-uid-daemon")
	id := claimPod(t, r, launcher, plannerClaim, "planner-session", "pod-uid-role-step").ID.String()
	set := func(step GitHubRoleStep) error {
		return r.svc.SetGitHubRoleStep(ctx, launcher, id, step)
	}
	current := GitHubRoleStep{Step: "current", Role: "planner", Active: true}
	if err := set(current); err != nil {
		t.Fatal(err)
	}
	if err := set(GitHubRoleStep{Step: "delayed"}); err != nil {
		t.Fatal(err)
	}
	delayed := GitHubRoleStep{Step: "delayed", PreviousStep: "current", Role: "implementer", Active: true}
	if err := set(delayed); !errors.Is(err, ErrGitHubRoleStepChanged) {
		t.Fatalf("late authorization after its exact end = %v, want a changed-step refusal", err)
	}
	if got, err := r.svc.GitHubRoleStepState(ctx, launcher, id); err != nil || got != current {
		t.Fatalf("late authorization changed the current role to %+v, %v", got, err)
	}
	fresh := GitHubRoleStep{Step: "fresh", PreviousStep: "current", Role: "reviewer", Active: true}
	if err := set(fresh); err != nil {
		t.Fatalf("a new role could not replace the current role: %v", err)
	}
	current.PreviousStep = fresh.Step
	if err := set(current); !errors.Is(err, ErrGitHubRoleStepChanged) {
		t.Fatalf("a formerly live step reopened after replacement: %v", err)
	}
	for _, step := range []string{"current", "delayed"} {
		if err := set(GitHubRoleStep{Step: step}); err != nil {
			t.Fatal(err)
		}
	}
	fresh.PreviousStep = ""
	if got, err := r.svc.GitHubRoleStepState(ctx, launcher, id); err != nil || got != fresh {
		t.Fatalf("a late role operation changed the current role to %+v, %v", got, err)
	}
}
