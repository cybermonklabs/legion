package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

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
