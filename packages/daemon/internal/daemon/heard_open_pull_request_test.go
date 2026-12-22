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
// request stays open. A row that ended adds nothing, unless its close or merge was written while
// its issue worked elsewhere (ended_while_left), since GitHub's reopen of it is still news of the
// row; nor does an open row of another project's issue, and a repository a record names keeps the
// record's spelling. An open row's spelling, GitHub's, replaces a link's all-lowercase one: a link
// with no row keeps Dispatch's lowercase, and Envoy publishes under GitHub's spelling, which NATS
// matches case-sensitively, so a boot that heard acme/widgets for LEGION-2's link would miss every
// event of Acme/Widgets#86.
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
			// The pull request LEGION-1 left open on Acme/Widgets, in GitHub's spelling, when its
			// record moved to acme/gadgets.
			{Issue: "LEGION-1", Repo: "Acme/Widgets", Number: 86, State: record.PullRequestOpen},
			// Another it left there, whose row spells the repository in lowercase: the spelling
			// with a capital is kept, whichever the read lists last.
			{Issue: "LEGION-1", Repo: "acme/widgets", Number: 93, State: record.PullRequestOpen},
			// One it left on acme/finished that GitHub closed: nothing of it is news any more.
			{Issue: "LEGION-1", Repo: "acme/finished", Number: 87, State: record.PullRequestClosed},
			// One it left on acme/reopenable whose close was written while LEGION-1 worked on
			// acme/gadgets: GitHub's reopen of it is still news.
			{Issue: "LEGION-1", Repo: "acme/reopenable", Number: 92, State: record.PullRequestClosed},
			// LEGION-2's own pull request, on the repository its record names in GitHub's spelling.
			{Issue: "LEGION-2", Repo: "acme/tools", Number: 88, State: record.PullRequestOpen},
			// Another project's open pull request, which that project's daemon hears.
			{Issue: "OTHER-1", Repo: "acme/other", Number: 89, State: record.PullRequestOpen},
		} {
			pr.Branch, pr.HeadSHA, pr.Failing = "legion/"+pr.Issue, "head", []string{}
			if err := records.PutPullRequest(ctx, tx, pr, record.PullRequestWritePut); err != nil {
				return err
			}
		}
		if err := records.MarkPullRequestEndedWhileLeft(ctx, tx, "acme/reopenable", 92); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into pull_request_links (issue, repo, number) values ('LEGION-2', 'acme/widgets', 90)`)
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
	if got, want := repositoryNames(heard), []string{"acme/gadgets", "acme/reopenable", "Acme/Tools", "Acme/Widgets"}; !slices.Equal(got, want) {
		t.Fatalf("the boot hears %v, want %v: the repository of LEGION-1's open pull request #86 heard beside those the records name", got, want)
	}
}

// listedRepositories is a record store whose open pull requests name the repositories names, in
// that order, as record.Store.OpenPullRequestRepositories lists them; nothing else of it is read.
type listedRepositories struct {
	record.Store
	names []string
}

func (l listedRepositories) OpenPullRequestRepositories(context.Context, pgx.Tx, string) ([]string, error) {
	return l.names, nil
}

// Of two open rows that spell one repository in different case, the boot keeps the spelling with
// a capital, GitHub's, in whichever order the read lists them: the read sorts by the database's
// collation, which decides which of the two comes last.
func TestOfTwoOpenRowsSpellingOneRepositoryTheBootKeepsTheCapital(t *testing.T) {
	t.Parallel()
	for _, names := range [][]string{{"Acme/Widgets", "acme/widgets"}, {"acme/widgets", "Acme/Widgets"}} {
		w := &workflowRuntime{records: projectRecords{Store: listedRepositories{names: names}, project: "LEGION"}, dispatchProject: "LEGION", log: quietLogger()}
		named, err := w.openPullRequestRepositories(context.Background(), nil)
		if err != nil {
			t.Fatalf("openPullRequestRepositories over %v: %v", names, err)
		}
		if got := named["acme/widgets"].String(); len(named) != 1 || got != "Acme/Widgets" {
			t.Fatalf("over the rows %v the boot hears %v, want Acme/Widgets alone", names, named)
		}
	}
}
