package bus

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func takesACICopy(filters []string) bool {
	return slices.ContainsFunc(filters, func(filter string) bool {
		return SubjectsOverlap(filter, "notifications.github.*.*."+contracts.GithubCIKind+".>")
	})
}

func TestAReductionTakesNoCICopyItsPairDidNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		pair      []string
		want      []string
		takes     []string
		takesCopy bool
	}{
		{
			name:  "a repository's pull requests and a wildcard repository's pull request",
			pair:  []string{"notifications.github.acme.widgets.pr.>", "notifications.github.acme.*.pr.7"},
			want:  []string{"notifications.github.acme.*.pr.>"},
			takes: []string{"notifications.github.acme.widgets.pr.9", "notifications.github.acme.gadgets.pr.7"},
		},
		{
			name:      "a repository's pull requests and a filter that can take a CI kind",
			pair:      []string{"notifications.github.acme.widgets.pr.>", "notifications.github.acme.*.*.7"},
			want:      []string{"notifications.github.acme.>"},
			takes:     []string{"notifications.github.acme.widgets.pr.9", "notifications.github.acme.gadgets.issue.7", "notifications.github.acme.gadgets.ci.7"},
			takesCopy: true,
		},
		{
			name:      "a pair that names ci",
			pair:      []string{"notifications.github.acme.widgets.ci.>", "notifications.github.acme.*.ci.workflow_job.completed"},
			want:      []string{"notifications.github.acme.*.ci.>"},
			takes:     []string{contracts.GithubCICopySubject("acme", "gadgets", contracts.GithubWorkflowJob, "completed")},
			takesCopy: true,
		},
		{
			name:      "two workflow-job filters keep their event kind",
			pair:      []string{"notifications.github.acme.widgets.ci.workflow_job.>", "notifications.github.acme.*.ci.workflow_job.completed"},
			want:      []string{"notifications.github.acme.*.ci.workflow_job.>"},
			takes:     []string{"notifications.github.acme.widgets.ci.workflow_job.queued", "notifications.github.acme.gadgets.ci.workflow_job.completed"},
			takesCopy: true,
		},
		{
			name:      "a pair whose generalization leaves the lane's name open",
			pair:      []string{"notifications.github.acme.widgets.pr.>", "notifications.*.acme.*.pr.7"},
			want:      []string{"notifications.>"},
			takes:     []string{"notifications.github.acme.widgets.pr.9", "notifications.dispatch.acme.gadgets.pr.7"},
			takesCopy: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if !SubjectsOverlap(row.pair[0], row.pair[1]) || SubjectContains(row.pair[0], row.pair[1]) || SubjectContains(row.pair[1], row.pair[0]) {
				t.Fatalf("%v is no pair that overlaps with neither containing the other, so this proves nothing", row.pair)
			}
			if merged := commonTokenPrefix(strings.Split(row.pair[0], "."), strings.Split(row.pair[1], ".")); !takesACICopy([]string{strings.Join(append(merged, ">"), ".")}) {
				t.Fatalf("the common prefix of %v takes no CI copy, so this proves nothing", row.pair)
			}
			got := ReduceFilterSubjects(row.pair)
			if !slices.Equal(got, row.want) {
				t.Errorf("%v reduces to %v, want %v", row.pair, got, row.want)
			}
			if takesACICopy(got) != row.takesCopy {
				t.Errorf("%v reduces to %v, which takes a CI copy: %t, want %t", row.pair, got, takesACICopy(got), row.takesCopy)
			}
			for _, subject := range row.takes {
				if !slices.ContainsFunc(got, func(filter string) bool { return SubjectContains(filter, subject) }) {
					t.Errorf("%v reduces to %v, which leaves out %s", row.pair, got, subject)
				}
			}
		})
	}
}

func TestTheOverlapOfSplitPatternsIsThatOfTheirText(t *testing.T) {
	t.Parallel()
	patterns := []string{""}
	for begun := 0; begun < len(patterns); begun++ {
		if strings.Count(patterns[begun], ".") == 3 {
			continue
		}
		for _, token := range []string{"a", "ab", "*", ">"} {
			patterns = append(patterns, patterns[begun]+token+".")
		}
	}
	for i, pattern := range patterns {
		patterns[i] = strings.TrimSuffix(pattern, ".")
	}
	for _, a := range patterns {
		for _, b := range patterns {
			if split, whole := tokensOverlap(strings.Split(a, "."), strings.Split(b, ".")), subjectsOverlap(a, b); split != whole {
				t.Fatalf("%q and %q overlap as tokens: %t, as text: %t", a, b, split, whole)
			}
		}
	}
}
