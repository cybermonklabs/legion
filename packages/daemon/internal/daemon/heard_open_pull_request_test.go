package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A correction that moves an issue's record to another repository keeps the issue's open pull
// requests in the repository it left, and GitHub's close or merge of one of them is still news of
// that row. So what GitHub intake hears at a boot (heardAtBoot) names the repository of every open
// pull request row of the project, beside the repositories its records and links name: a boot after
// the move, when no record names the repository the issue left, still hears it while such a pull
// request stays open. A row that ended adds nothing, nor does an open row of another project's
// issue, and a repository a record names keeps the record's spelling. An open row's spelling,
// GitHub's, wins over a link's, which keeps Dispatch's lowercase: Envoy publishes under GitHub's
// spelling and NATS matches subjects case-sensitively, so a boot that heard acme/gizmos for a link
// with no row would miss every event of Acme/Gizmos#90.
func TestTheBootHearsTheRepositoryOfEachOpenPullRequestOfTheProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	for _, issue := range []struct{ key, project, repo string }{
		{"LEGION-1", "LEGION", "acme/gadgets"},
		{"LEGION-2", "LEGION", "Acme/Tools"},
		{"OTHER-1", "OTHER", "acme/elsewhere"},
	} {
		if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, default_branch, github_repo)
			values ($1, $1, $2, 'root', 'implementing', 1, 'in_progress', 'A', 1, $3, 'main', $3)`, issue.key, issue.project, issue.repo); err != nil {
			t.Fatal(err)
		}
	}
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, pr := range []record.PullRequest{
			// The pull request LEGION-1 left open on acme/widgets when its record moved to acme/gadgets.
			{Issue: "LEGION-1", Repo: "acme/widgets", Number: 86, State: record.PullRequestOpen},
			// One it left on acme/finished that GitHub closed: nothing of it is news any more.
			{Issue: "LEGION-1", Repo: "acme/finished", Number: 87, State: record.PullRequestClosed},
			// LEGION-2's own pull request, on the repository its record names in GitHub's spelling.
			{Issue: "LEGION-2", Repo: "acme/tools", Number: 88, State: record.PullRequestOpen},
			// The pull request LEGION-1 left open on Acme/Gizmos, in GitHub's spelling, which no
			// record names and a link of another of its pull requests there names in lowercase.
			{Issue: "LEGION-1", Repo: "Acme/Gizmos", Number: 90, State: record.PullRequestOpen},
			// Another project's open pull request, which that project's daemon hears.
			{Issue: "OTHER-1", Repo: "acme/other", Number: 89, State: record.PullRequestOpen},
		} {
			pr.Branch, pr.HeadSHA, pr.Failing = "legion/"+pr.Issue, "head", []string{}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `insert into pull_request_links (issue, repo, number) values ('LEGION-1', 'acme/gizmos', 91)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{pool: pool, records: projectRecords{Store: records, project: "LEGION"}, dispatchProject: "LEGION",
		repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger()}
	heard, err := w.heardAtBoot(ctx)
	if err != nil {
		t.Fatalf("heardAtBoot: %v", err)
	}
	if got, want := repositoryNames(heard), []string{"acme/gadgets", "Acme/Gizmos", "Acme/Tools", "acme/widgets"}; !slices.Equal(got, want) {
		t.Fatalf("the boot hears %v, want %v: the repository of LEGION-1's open pull request #86 heard beside those the records name", got, want)
	}
}
