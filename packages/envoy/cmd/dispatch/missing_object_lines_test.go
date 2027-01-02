package main

import (
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

var olderUpkeepObjects = []string{
	"relation embedding_issue_sources",
	"relation search_coverage_counts",
	"relation search_coverage_deltas",
	"relation search_coverage_issues",
	"relation embeddings_dead_model",
	"relation embeddings_pending",
	"relation embeddings_window_embedded_since",
	"relation embeddings_window_unembedded_since",
	"column embeddings.attempt_count",
	"column embeddings.confirmed_failures",
	"column embeddings.dead",
	"column embeddings.dead_model",
	"column embeddings.next_attempt_at",
	"trigger artifact_versions.artifact_versions_issue_embeddings_enqueue",
	"trigger artifact_versions.search_coverage_artifact_versions_delete",
	"trigger artifact_versions.search_coverage_artifact_versions_insert",
	"trigger artifact_versions.search_coverage_artifact_versions_rows",
	"trigger artifact_versions.search_coverage_artifact_versions_truncate",
	"trigger artifacts.search_coverage_artifacts_rows",
	"trigger artifacts.search_coverage_artifacts_truncate",
	"trigger check_results.search_coverage_check_results_delete",
	"trigger check_results.search_coverage_check_results_insert",
	"trigger check_results.search_coverage_check_results_truncate",
	"trigger components.search_coverage_components_delete",
	"trigger components.search_coverage_components_insert",
	"trigger components.search_coverage_components_truncate",
	"trigger embeddings.search_coverage_embeddings_delete",
	"trigger embeddings.search_coverage_embeddings_insert",
	"trigger embeddings.search_coverage_embeddings_truncate",
	"trigger embeddings.search_coverage_embeddings_update",
	"trigger handoffs.search_coverage_handoffs_delete",
	"trigger handoffs.search_coverage_handoffs_insert",
	"trigger handoffs.search_coverage_handoffs_truncate",
	"trigger issues.issues_embeddings_enqueue",
	"trigger issues.search_coverage_issues_rows",
	"trigger issues.search_coverage_issues_truncate",
	"trigger search_coverage_issues.search_coverage_issue_classes",
	"trigger server_processes.server_processes_search_upkeep_off",
	"function embeddings_enqueue",
	"function embeddings_enqueue_issue",
	"function embeddings_enqueue_issue_spec",
	"function embeddings_enqueue_window",
	"function embedding_issue_sources_row_security_stamp",
	"function search_coverage_artifact_versions_refresh",
	"function search_coverage_artifacts_refresh",
	"function search_coverage_count_embeddings",
	"function search_coverage_count_rows",
	"function search_coverage_issue_classes",
	"function search_coverage_issue_inputs",
	"function search_coverage_issue_refresh",
	"function search_coverage_issues_refresh",
	"function search_coverage_issues_row_security_stamp",
	"function search_coverage_truncated",
	"function search_upkeep_off",
}

var missingObjectLine = regexp.MustCompile(`(?m)^.*SQLSTATE (?:42703|42704|42883|42P01).*$`)

func missingObjectLines(p *dispatchProcess) []string {
	lines := missingObjectLine.FindAllString(p.Output.String(), -1)
	if !p.earlierBuild {
		return lines
	}
	return slices.DeleteFunc(lines, func(line string) bool {
		return strings.Contains(line, indexBuildFailedLine) && !slices.ContainsFunc(olderUpkeepObjects, func(object string) bool {
			relation, found := strings.CutPrefix(object, "relation ")
			return found && strings.Contains(line, "public."+relation)
		})
	})
}

func TestALaterDroppedTablesIndexIsLeftOutOfTheEarlierBuildsLogAlone(t *testing.T) {
	t.Parallel()
	failed := func(index, relation string) string {
		return serverLogLine(t, slog.LevelError, indexBuildFailedLine, slog.String("index", "public."+index),
			slog.String("error", `ERROR: relation "public.`+relation+`" does not exist (SQLSTATE 42P01)`))
	}
	later, removed := failed("later_dropped_by_key", "later_dropped"), failed("search_coverage_deltas_pkey", "search_coverage_deltas")
	for _, row := range []struct {
		earlier bool
		want    []string
	}{{true, []string{removed}}, {false, []string{later, removed}}} {
		p := &dispatchProcess{Process: &cmdtest.Process{Output: &cmdtest.LockedBuffer{}}, earlierBuild: row.earlier}
		if _, err := p.Output.Write([]byte(later + "\n" + removed + "\n")); err != nil {
			t.Fatal(err)
		}
		if got := missingObjectLines(p); !slices.Equal(got, row.want) {
			t.Errorf("the log of the earlier build %t names the missing objects %q, want %q", row.earlier, got, row.want)
		}
	}
}
