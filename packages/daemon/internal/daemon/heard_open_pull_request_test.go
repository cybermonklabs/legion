package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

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
			{Issue: "LEGION-1", Repo: "Acme/Widgets", Number: 86, State: record.PullRequestOpen},
			{Issue: "LEGION-1", Repo: "acme/widgets", Number: 93, State: record.PullRequestOpen},
			{Issue: "LEGION-1", Repo: "acme/finished", Number: 87, State: record.PullRequestClosed},
			{Issue: "LEGION-1", Repo: "acme/reopenable", Number: 92, State: record.PullRequestClosed},
			{Issue: "LEGION-2", Repo: "acme/tools", Number: 88, State: record.PullRequestOpen},
			{Issue: "OTHER-1", Repo: "acme/other", Number: 89, State: record.PullRequestOpen},
		} {
			pr.Branch, pr.HeadSHA, pr.Failing = "legion/"+pr.Issue, "head", []string{}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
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

type listedRepositories struct {
	record.Store
	names []string
}

func (l listedRepositories) OpenPullRequestRepositories(context.Context, pgx.Tx, string) ([]string, error) {
	return l.names, nil
}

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
