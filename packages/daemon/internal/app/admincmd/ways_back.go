package admincmd

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/waysback"
)

const waysBackLong = `Take the database legion.yaml names back to an earlier release, with this release's image, before
that release's image starts (docs/kubernetes/the-ways-back-a-rollback-runs.md).

In one transaction it runs, in this order: each procedure of packages/daemon/internal/store whose
feature commit the target lacks, once for each project; the delete of the queued outbox rows of
kinds the target does not decode, by each kind's rule in waysback.OutboxRules; and the way back of
each migration that the store recorded and the target does not hold, newest first by what the store
recorded. Where only migrations that stay recorded remain, and no procedure or delete applies, it
writes nothing. A refusal of a way back, of a procedure or of the commit rolls the whole
transaction back, what its statements did to a sequence included, so this release can start again.
Where the reply to the commit is lost, it asks the server whether the transaction committed; where
the server cannot say, it prints the transaction's ID and exits 4. A plan cannot tell whether that
transaction committed: a run where only a procedure runs leaves a plan as it was. Before anything
else runs on the store, run 'legiond ways-back --outcome XID' with the same --config: it reads only
whether that transaction committed, and exits 0 where it did, 1 where it did not, and 4 while the
store still cannot say. It prints each notice the server sends.

It refuses before any write: a daemon that runs on the database (a session named as a daemon's hold,
or one that holds a project's daemon lock or leader gate, or the claim index build's lock); another
session or a prepared transaction that holds a lock on schema_version, after which it reads nothing
more; a way back that holds <PROJECT>, an optional block,
more than one transaction or a statement that runs only outside one; a migration that carries no way
back and that waysback.NoWayBack does not name Kept; a project that rolls back past
20261228153458_task_workflow_imports with work staged for Dispatch's task workflow; in a run that
writes, a sequence of the database that the run's role cannot alter, whatever its grants; a file of
packages/daemon/internal/store with no rule; and a queued
outbox row of a kind with no rule, or whose rule names a procedure that does not apply. A run holds,
until it ends, schema_version, which a daemon's boot reads before its first write, the daemon lock
and the leader gate of every project of the database, the claim index build's lock, and, where it
writes, every sequence of the database, so a daemon that starts during the run waits for its end.

Where a migration's way back runs, every project of the database rolls back: leave --project out,
or name every project of the database. Where none runs, it takes the rows of the projects --project
names alone.

Name the target by a checkout (--repository DIR --target REV, a commit or a tag) or by the manifest
'legiond ways-back manifest' printed from one (--target-manifest FILE). --plan reads and prints what
a run would do in a read-only transaction that takes no advisory lock and no lock of its own, only
the read locks of its queries, so it is safe while daemons run; it refuses a daemon it finds, as a
run does. A plan cannot predict a refusal that a way back raises from the rows it reads.

Exit codes: 0 done, or nothing to do; 1 an error after which the store holds no write of the run,
such as a database it cannot reach, a manifest it cannot read, or a transaction that rolled back or
that the server says did not commit; 2 a usage error; 3 a refusal, which changed nothing (with
--plan: a run would refuse); 4 a commit whose outcome the server could not say: the store holds all
of the run's writes or none of them, and --outcome with the transaction ID the run printed reads
which.`

func newWaysBackCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ways-back",
		Short: "take the daemon's database back to an earlier release in one transaction, with this release's image",
		Long:  waysBackLong,
		Args:  clicmd.NoArguments,
	}
	configPath := cmd.Flags().String("config", clicmd.DefaultConfigPath, "path to legion.yaml, whose postgres_dsn names the database")
	manifestPath := cmd.Flags().String("target-manifest", "", "the target's manifest, as 'legiond ways-back manifest' prints it")
	repository := cmd.Flags().String("repository", "", "a checkout with the whole history of main, to read the target from")
	target := cmd.Flags().String("target", "", "the target release's commit or tag in --repository")
	plan := cmd.Flags().Bool("plan", false, "print what a run would do, and change nothing")
	projects := cmd.Flags().StringArray("project", nil, "a project that rolls back, where no migration's way back runs (repeat for each)")
	outcome := cmd.Flags().String("outcome", "", "the transaction ID a run printed where it exited 4: read only whether that transaction committed")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		byManifest, byCheckout := *manifestPath != "", *repository != "" || *target != ""
		if *outcome != "" {
			if byManifest || byCheckout || *plan || len(*projects) > 0 {
				return clicmd.Refuse(cmd, "--outcome reads one transaction: give it with --config alone")
			}
			if !waysback.IsTransactionID(*outcome) {
				return clicmd.Refuse(cmd, "--outcome takes the transaction ID that a run printed, a number")
			}
			cfg, err := config.LoadForValidation(*configPath, nil)
			if err != nil {
				redact.PrintRefusal(stderr, "legion ways-back", err)
				return waysback.ExitOutcomeUnknown
			}
			result := waysback.Run(ctx, waysback.Options{DSN: cfg.PostgresDSN, Outcome: *outcome, Out: redact.Writer(stdout)})
			if result.Err != nil {
				redact.PrintRefusal(stderr, "legion ways-back", result.Err)
			}
			return result.Code
		}
		switch {
		case byManifest == byCheckout:
			return clicmd.Refuse(cmd, "name the target either with --target-manifest FILE or with --repository DIR --target REV")
		case byCheckout && (*repository == "" || *target == ""):
			return clicmd.Refuse(cmd, "--repository and --target name the target together")
		}
		manifest, err := targetManifest(ctx, *manifestPath, *repository, *target)
		if err != nil {
			redact.PrintRefusal(stderr, "legion ways-back", err)
			return waysback.ExitError
		}
		cfg, err := config.LoadForValidation(*configPath, nil)
		if err != nil {
			redact.PrintRefusal(stderr, "legion ways-back", err)
			return waysback.ExitError
		}
		result := waysback.Run(ctx, waysback.Options{
			DSN:      cfg.PostgresDSN,
			Manifest: manifest,
			Plan:     *plan,
			Projects: *projects,
			SQLFiles: store.SQLFiles(),
			Out:      redact.Writer(stdout),
		})
		if result.Err != nil {
			redact.PrintRefusal(stderr, "legion ways-back", result.Err)
		}
		return result.Code
	})
	cmd.AddCommand(newWaysBackManifestCommand(stdout, stderr))
	return cmd
}

func targetManifest(ctx context.Context, path, repository, target string) (waysback.Manifest, error) {
	if path == "" {
		return waysback.BuildManifest(ctx, repository, target)
	}
	file, err := os.Open(path)
	if err != nil {
		return waysback.Manifest{}, fmt.Errorf("read the target manifest: %w", err)
	}
	defer func() { _ = file.Close() }()
	manifest, err := waysback.ReadManifest(file)
	if err != nil {
		return waysback.Manifest{}, fmt.Errorf("%s: %w", path, err)
	}
	return manifest, nil
}

func newWaysBackManifestCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "manifest",
		Short: "print the target manifest of a release from a checkout, for a ways-back run that has none",
		Long: `Print, as one line of JSON, what 'legiond ways-back' needs to know of a release: its migrations, the
outbox kinds its daemon decodes, and for each procedure of packages/daemon/internal/store whether the
release lacks the feature commit it takes back. The checkout needs the whole history of main; a
shallow clone is refused.`,
		Args: clicmd.NoArguments,
	}
	repository := cmd.Flags().String("repository", ".", "a checkout with the whole history of main")
	target := cmd.Flags().String("target", "", "the target release's commit or tag")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		if *target == "" {
			return clicmd.Refuse(cmd, "name the target release with --target REV")
		}
		manifest, err := waysback.BuildManifest(ctx, *repository, *target)
		if err == nil {
			err = manifest.Encode(stdout)
		}
		if err != nil {
			redact.PrintRefusal(stderr, "legion ways-back manifest", err)
			return waysback.ExitError
		}
		return waysback.ExitDone
	})
	return cmd
}
