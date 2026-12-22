package daemon

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A live issue whose record keeps a shared clone's spelling of its repository (acme/widgets) is
// heard after a restart in GitHub's spelling (Acme/Widgets), which Envoy's subjects carry and NATS
// matches case-sensitively, even when nothing the restarted daemon has read names the repository:
// the record keeps GitHub's spelling beside its own, so the boot subscribes from the database, not
// from a read a restart forgets. The workspace keeps the clone's spelling.
func TestARestartStillHearsARecordsRepositoryInGitHubsSpelling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := projectRecords{Store: record.NewStore(), project: "LEGION"}
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-301', 'LEGION-301', 'LEGION', 'running', 'admitted', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: "LEGION-301", Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	clone, err := workspace.Location(state, ghrepo.MustParse("acme/widgets"), "LEGION-301")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(clone.Clone, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	github := newNamedGitHub(t, map[string]string{"acme/widgets": "Acme/Widgets@main", "zeta/tools": "zeta/tools@main"})

	// The upgrade's boot fills the record from Dispatch and GitHub.
	client := &listingDispatch{summaries: []dispatch.IssueSummary{{Key: "LEGION-301", ResolvedRepo: "acme/widgets"}}}
	if _, err := backfillRepositories(ctx, repositoryBackfill{
		pool: pool, records: records, client: client, project: "LEGION", stateDir: state, acts: ownActs{},
		named: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now), reads: productionRepositoryReads(), log: quietLogger(),
	}); err != nil {
		t.Fatal(err)
	}

	// The next boot: the repository state holds zeta/tools alone, and this daemon has read nothing
	// of GitHub for acme/widgets.
	restarted := &workflowRuntime{pool: pool, records: records, repositories: newRepositories("LEGION", ghrepo.Renames{}),
		defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now), log: quietLogger()}
	restarted.repositories.fill(ghrepo.MustParse("zeta/tools"))
	if repo, _, err := restarted.issueRepository(ctx, "LEGION-301"); err != nil || repo.String() != "acme/widgets" {
		t.Fatalf("LEGION-301 works %s, %v; want the clone's acme/widgets", repo, err)
	}
	heard, err := restarted.heardAtBoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{Project: "LEGION", Repositories: heard, Logger: quietLogger(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the restart's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the restart's consumers"),
		ReadDispatchLog:          dispatchtest.NoStoredEventLogReader(t, "the restart's consumers"),
		RepairGitHub:             githubtest.NoCoverageRepair(t, "the restart's consumers")}); err != nil {
		t.Fatal(err)
	}
	if filters := githubFilterSubjects(t, stream); !slices.Contains(filters, "notifications.github.Acme.Widgets.pr.>") {
		t.Fatalf("GitHub filters after the restart = %v, want Acme/Widgets heard in GitHub's spelling", filters)
	}
	const subject = "notifications.github.Acme.Widgets.pr.42"
	ack, err := js.Publish(ctx, subject, []byte(`{}`))
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	const durable = "legion-go-LEGION-github"
	consumer, err := stream.Consumer(ctx, durable)
	if err != nil {
		t.Fatalf("open GitHub durable %s: %v", durable, err)
	}

	// The publish acknowledgement can arrive before JetStream updates the consumer's pending count.
	batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(testwait.Remaining(t)))
	if err != nil {
		t.Fatalf("fetch %s from %s: %v", subject, durable, err)
	}
	msg, ok := <-batch.Messages()
	if !ok {
		t.Fatalf("no delivery from %s for %s at stream sequence %d: %v", durable, subject, ack.Sequence, batch.Error())
	}
	meta, err := msg.Metadata()
	if err != nil {
		t.Fatalf("read metadata of %s delivered by %s: %v", msg.Subject(), durable, err)
	}
	if got := msg.Subject(); got != subject || meta.Sequence.Stream != ack.Sequence {
		t.Fatalf("%s delivered %s at stream sequence %d, want %s at sequence %d", durable, got, meta.Sequence.Stream, subject, ack.Sequence)
	}
}

// A record written before the record carried GitHub's spelling of its repository is named at boot
// from one read of GitHub, before GitHub intake subscribes, so it is heard in GitHub's spelling; a
// repository GitHub cannot read leaves the record as it is, the log naming the issue, and the
// boot goes on hearing nothing for it, rather than subscribing in a spelling its events are not
// published under (INFRA-4401 D11).
func TestTheBootNamesARecordWithNoGitHubSpellingBeforeSubscribing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := func(t *testing.T) (*workflowRuntime, projectRecords) {
		t.Helper()
		pool := isolatedOutboxPool(t)
		records := projectRecords{Store: record.NewStore(), project: "LEGION"}
		if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, default_branch)
			values ('LEGION-301', 'LEGION-301', 'LEGION', 'running', 'admitted', 1, 'in_progress', 'A', 1, 'acme/widgets', 'main')`); err != nil {
			t.Fatal(err)
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutSlot(ctx, tx, record.Slot{Issue: "LEGION-301", Index: 0, AdmittedAt: time.Now()})
		}); err != nil {
			t.Fatal(err)
		}
		return &workflowRuntime{pool: pool, records: records, repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger()}, records
	}

	t.Run("GitHub names it", func(t *testing.T) {
		w, records := seed(t)
		github := newNamedGitHub(t, map[string]string{"acme/widgets": "Acme/Widgets@main"})
		w.defaultBranches = newDefaultBranches(roleTokens{}, w.repositories, github.url, defaultBranchTTL, time.Now)
		if _, err := backfillRepositories(ctx, repositoryBackfill{
			pool: w.pool, records: records, client: &listingDispatch{}, project: "LEGION", stateDir: t.TempDir(), acts: ownActs{}, named: w.defaultBranches, reads: productionRepositoryReads(), log: quietLogger(),
		}); err != nil {
			t.Fatal(err)
		}
		got := recordedIssue(t, w, "LEGION-301")
		if got == nil || got.Repo != "acme/widgets" || got.GitHubRepo != "Acme/Widgets" {
			t.Fatalf("LEGION-301 = %+v, want its own acme/widgets and GitHub's Acme/Widgets", got)
		}
		heard, err := w.heardAtBoot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if names := repositoryNames(heard); !slices.Equal(names, []string{"Acme/Widgets"}) {
			t.Fatalf("heard %v, want Acme/Widgets", names)
		}
	})

	t.Run("GitHub cannot read it", func(t *testing.T) {
		w, records := seed(t)
		github := newNamedGitHub(t, map[string]string{})
		w.defaultBranches = newDefaultBranches(roleTokens{}, w.repositories, github.url, defaultBranchTTL, time.Now)
		var logs strings.Builder
		left, err := backfillRepositories(ctx, repositoryBackfill{
			pool: w.pool, records: records, client: &listingDispatch{}, project: "LEGION", stateDir: t.TempDir(), acts: ownActs{}, named: w.defaultBranches, reads: productionRepositoryReads(),
			log: slog.New(slog.NewTextHandler(&logs, nil)),
		})
		if err != nil || !left || !strings.Contains(logs.String(), "issue=LEGION-301 repo=acme/widgets cause=\"the read of acme/widgets from GitHub failed: ") {
			t.Fatalf("backfill = left %t, %v, logging:\n%s\nwant LEGION-301 left, logged with the failed read, and no error", left, err, logs.String())
		}
		if got := recordedIssue(t, w, "LEGION-301"); got.GitHubRepo != "" {
			t.Fatalf("LEGION-301 named %q after a failed read", got.GitHubRepo)
		}
		heard, err := w.heardAtBoot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(heard) != 0 {
			t.Fatalf("heard %v, want nothing: a record with no GitHub spelling is passed by", repositoryNames(heard))
		}
	})
}
