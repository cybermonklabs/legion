// Before the CI serving switch, a writer's results read at an installed parent's pull request,
// whose row is keyed under the parent with the fork as head_repo and no read_via, asks the CI
// reconcile for a whole read of the parent's row where the parent's record is incomplete
// (RunsWhole false), as main asked one of the row each reader's record belongs to (review round 5,
// finding 3). PR-only: the row shape it writes, a parent's key with head_repo and head_repo_id,
// exists on this branch alone.
package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
)

// rowRepairRecords is the listener's record of each repository's pull request #70 at eachHeadH1,
// by repository, as the results read reads it.
type rowRepairRecords map[string]cistore.State

func (r rowRepairRecords) Head(_ context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	state, held := r[strings.ToLower(owner+"/"+repo)]
	return state, held && number == "70" && sha == eachHeadH1, nil
}

// TestTheResultsReadAsksAWholeReadOfAnInstalledParentsIncompleteRecord: a writer's read at the
// head of an installed parent's pull request, the fork's commit, where the parent's record is
// incomplete and the fork's is whole, asks a whole read of the parent's row, the row the CI
// reconcile reads the parent's record under. GitHub lists no check run at the head, so the read's
// own comparison of the fork's record asks nothing: the request comes of the row's record alone.
//
// Control: the parent's record whole, where the read asks nothing.
//
// Mutant: the read asks a whole read of the row's own record never
// (M-ResultsReadSchedulesNoParentRepair).
func TestTheResultsReadAsksAWholeReadOfAnInstalledParentsIncompleteRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		parentWhole bool
		want        string
	}{{"the parent's record incomplete", false, matrixParent}, {"control, the parent's record whole", true, ""}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			records := rowRepairRecords{
				strings.ToLower(matrixParent): partialParentState(matrixParent, row.parentWhole),
				strings.ToLower(matrixFork):   partialParentState(matrixFork, true),
			}
			fake := newCheckRunsFake()
			serving := resultsGitHubOptions(t, map[string]bool{matrixFork: true, matrixParent: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" }, checkRunsRoute(fake.serve))
			serving.stagedCI, serving.ciRecords = true, records
			rig := newBrokerTokenRigOn(t, serving)
			issueInRepository(t, rig.handler, "RESRR", matrixFork, "A row the reader's record belongs to")
			key := issueOfProject(t, rig.handler, "RESRR", row.name, ciCheckBlock("c1", ciCheckKept))
			writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", key)
			if _, err := rig.database.Pool.Exec(t.Context(),
				`update pull_request_heads set head_repo = $3, head_repo_id = 4242 where repo = $1 and number = $2`,
				matrixParent, 70, matrixFork); err != nil {
				t.Fatalf("key #70 under %s with its head in %s: %v", matrixParent, matrixFork, err)
			}
			fake.set(eachHeadH1)

			readResults(t, rig.handler, key)

			var asked []string
			rows, err := rig.database.Pool.Query(t.Context(),
				`select repo from pull_request_heads where number = 70 and ci_read_whole_sha is not null order by repo`)
			if err != nil {
				t.Fatalf("read the rows of #70 that ask a whole read: %v", err)
			}
			defer rows.Close()
			for rows.Next() {
				var repo string
				if err := rows.Scan(&repo); err != nil {
					t.Fatalf("read a row of #70 that asks a whole read: %v", err)
				}
				asked = append(asked, repo)
			}
			if got := strings.Join(asked, ","); got != row.want {
				t.Errorf("the read leaves %q asking a whole read of #70, want %q", got, row.want)
			}
		})
	}
}
