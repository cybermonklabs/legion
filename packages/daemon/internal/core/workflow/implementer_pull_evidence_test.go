package workflow

import (
	"slices"
	"strings"
	"testing"
)

func noPullImplementer(start string) State {
	s := msImplementer(PullRequest{}, "")
	s.Runs[0].StartCommit = start
	return s
}

func TestAnImplementersReportWithNoPullRequestAtItsCommitIsKeptAndRefusedByName(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, start string
	}{
		{name: "the start is unknown", start: ""},
		{name: "the work started at another commit", start: "m0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(noPullImplementer(c.start), NewReport(200, msImplementerReport()))
			if dump := mergedStandsDump(got, effects); !slices.Equal(dump, []string{
				"task m: at=1 state=running wait= pass=0 pull= joinAttempt=0", "effect refuse 409 HANDOFF_NO_PULL_REQUEST"}) {
				t.Fatalf("the report with no pull request answered\n  %s\nwant task m kept at its implementation and one refusal", strings.Join(dump, "\n  "))
			}
			last := effects[len(effects)-1]
			for _, want := range []string{"task m", "m1", "kept", "Dispatch"} {
				if !strings.Contains(last.Refuse.Words, want) {
					t.Errorf("the refusal says %q, want it to name %q", last.Refuse.Words, want)
				}
			}
			if row := rowAt(got.Rows, "m", 1, Implementer); row.Commit != "m1" || row.Record != "rec-impl" {
				t.Errorf("the implementer's row = %+v, want the report's commit m1 and record rec-impl kept", row)
			}
			if !slices.ContainsFunc(got.Applied, func(a Applied) bool { return a.Key == "impl-1" }) {
				t.Errorf("the report is not spent: applied %+v", got.Applied)
			}
		})
	}
}

func TestAVerifiedNoChangeImplementationEndsItsStepWithNoPullRequest(t *testing.T) {
	t.Parallel()
	got, effects := Step(noPullImplementer("m1"), NewReport(200, msImplementerReport()))
	want := []string{"task m: at=2 state=running wait= pass=0 pull= joinAttempt=0",
		"effect owe_task task=m place=2", "effect open", "effect notice", "effect end_step task=m result=passed returnedTo=0"}
	if dump := mergedStandsDump(got, effects); !slices.Equal(dump, want) {
		t.Fatalf("the report at the run's observed start answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestAKeptImplementersReportEndsItsStepOnceWhenItsPullRequestOpensAtItsCommit(t *testing.T) {
	t.Parallel()
	held, _ := Step(noPullImplementer(""), NewReport(200, msImplementerReport()))
	for _, c := range []struct {
		name string
		pull PullRequest
		want []string
	}{
		{name: "open at another head", pull: msOwnPull(PullRequestOpen, "m", "m9"),
			want: []string{"task m: at=1 state=running wait= pass=0 pull= joinAttempt=0"}},
		{name: "open at the report's commit", pull: msOwnPull(PullRequestOpen, "m", "m1"),
			want: []string{"task m: at=2 state=running wait= pass=0 pull= joinAttempt=0",
				"effect owe_task task=m place=2", "effect open", "effect notice", "effect end_step task=m result=passed returnedTo=0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := held
			s.PullRequest = c.pull
			got, effects := Step(s, NewPullRequest(300, PullRequestEvent{Task: "m", PullRequest: c.pull}))
			if dump := mergedStandsDump(got, effects); !slices.Equal(dump, c.want) {
				t.Fatalf("the pull request's arrival answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(c.want, "\n  "))
			}
			again, more := Step(got, NewPullRequest(400, PullRequestEvent{Task: "m", PullRequest: c.pull}))
			if len(more) != 0 || again.Tasks[0].At != got.Tasks[0].At {
				t.Fatalf("the same pull request again moved task m to %d with effects %+v, want nothing", again.Tasks[0].At, more)
			}
		})
	}
}
