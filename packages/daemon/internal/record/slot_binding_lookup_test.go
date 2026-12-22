package record

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Slot bindings can outlive a pull request's membership in the current set. Their lookup must
// read open, closed and merged rows without including another issue or another number.
func TestTheSlotBindingLookupReadsOnlyItsIssuesNumberInEveryState(t *testing.T) {
	ctx, records, st := t.Context(), NewStore(), migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issueFixture("LEGION-208")))
		must(t, writeIssue(ctx, tx, records, issueFixture("LEGION-209")))
		for _, pr := range []PullRequest{
			{Issue: "LEGION-208", Repo: "acme/open", Number: 42, State: PullRequestOpen},
			{Issue: "LEGION-208", Repo: "acme/closed", Number: 42, State: PullRequestClosed},
			{Issue: "LEGION-208", Repo: "acme/merged", Number: 42, State: PullRequestMerged},
			{Issue: "LEGION-208", Repo: "acme/another-number", Number: 43, State: PullRequestOpen},
			{Issue: "LEGION-209", Repo: "acme/another-issue", Number: 42, State: PullRequestOpen},
		} {
			pr.Branch, pr.Base = "outside-current-plan", "main"
			must(t, records.PutPullRequest(ctx, tx, pr, PullRequestWritePut))
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		sets, err := records.PullRequestSetsOf(ctx, tx, []string{"LEGION-208"})
		must(t, err)
		if len(sets["LEGION-208"]) != 0 {
			t.Fatalf("fixture's pull request set = %+v, want no rows", sets["LEGION-208"])
		}
		repositories, err := records.PullRequestRepositoriesOfNumber(ctx, tx, "LEGION-208", 42)
		must(t, err)
		slices.Sort(repositories)
		want := []string{"acme/closed", "acme/merged", "acme/open"}
		if !slices.Equal(repositories, want) {
			t.Errorf("repositories of LEGION-208's #42 rows = %v, want %v", repositories, want)
		}
		repositories, err = records.PullRequestRepositoriesOfNumber(ctx, tx, "LEGION-208", 99)
		must(t, err)
		if len(repositories) != 0 {
			t.Errorf("repositories of unrecorded #99 = %v, want none", repositories)
		}
	})
}
