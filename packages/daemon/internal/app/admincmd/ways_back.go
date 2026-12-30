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

In one transaction it runs the way back of each migration that the store recorded and the target
does not hold, newest first by what the store recorded; each procedure of
packages/daemon/internal/store whose feature commit the target lacks, once for each project, first;
and between the two it deletes the queued outbox rows of kinds the target does not know. A
refusal, of a way back or of anything the runner cannot run, rolls the whole transaction back, so
this release can start again.

It refuses before any write while a daemon holds the lock of a project of the database, and where
a way back holds <PROJECT>, an optional block, more than one transaction or a statement that runs
only outside one, where a migration that carries no way back asks for a restore, and where a file
of packages/daemon/internal/store has no rule. Where no migration's way back runs, it takes the
rows of the projects --project names alone.

Name the target by a checkout (--repository DIR --target REV, a commit or a tag) or by the manifest
'legiond ways-back manifest' printed from one (--target-manifest FILE). --plan reads and prints what
a run would do in a read-only transaction that takes no lock, so it is safe while daemons run.

Exit codes: 0 done, or nothing to do; 1 an error, such as a database it cannot reach or a manifest
it cannot read; 2 a usage error; 3 a refusal, which changed nothing (with --plan: a run would refuse).`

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
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		byManifest, byCheckout := *manifestPath != "", *repository != "" || *target != ""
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
