// Command models checks the repository's formal models with pinned tools.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/modeltools"
	"github.com/sjawhar/legion/tools/models/internal/runner"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := executeContext(ctx, "", os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

type usageError struct{ error }

func usageArgs(check cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := check(cmd, args); err != nil {
			return usageError{err}
		}
		return nil
	}
}

func execute(dir string, args []string, stdout, stderr io.Writer) int {
	return executeContext(context.Background(), dir, args, stdout, stderr)
}

func executeContext(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) int {
	root := newRoot(dir, stdout, stderr)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	ctxErr := ctx.Err()
	var manifestErr *manifest.Error
	var usage usageError
	var selectionErr *selection.Error
	var runStatus runExit
	switch {
	case ctxErr != nil:
		if err != nil && !errors.Is(err, ctxErr) && !errors.As(err, &usage) && !errors.As(err, &runStatus) {
			fmt.Fprintf(stderr, "models: %v\n", err)
		}
		fmt.Fprintln(stderr, "models: interrupted")
		return 1
	case err == nil:
		return 0
	case errors.As(err, &manifestErr), errors.As(err, &selectionErr):
		fmt.Fprintln(stderr, err)
		return 2
	case errors.As(err, &usage):
		fmt.Fprintf(stderr, "models: %v\n", err)
		return 2
	case errors.As(err, &runStatus):
		return int(runStatus)
	default:
		fmt.Fprintf(stderr, "models: %v\n", err)
		return 1
	}
}

func repoRoot(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	return manifest.Root(".")
}

func loadCatalog(ctx context.Context, dir string) (string, manifest.Manifest, error) {
	root, err := repoRoot(dir)
	if err != nil {
		return "", manifest.Manifest{}, err
	}
	catalog, err := manifest.Load(ctx, root)
	if ctx.Err() != nil {
		return "", manifest.Manifest{}, ctx.Err()
	}
	return root, catalog, err
}

func newRoot(dir string, stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{Use: "models", Short: "Check the repository's formal models with pinned tools", SilenceUsage: true, SilenceErrors: true,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			return usageError{errors.New("the following arguments are required: command")}
		},
	}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	root.CompletionOptions.DisableDefaultCmd = true
	var asJSON, java bool
	command := func(name, description string, run func(*cobra.Command, string) error) *cobra.Command {
		return &cobra.Command{Use: name, Short: description, Args: usageArgs(cobra.NoArgs), RunE: func(cmd *cobra.Command, _ []string) error {
			if err := cmd.Context().Err(); err != nil {
				return err
			}
			repo, err := repoRoot(dir)
			if err != nil {
				return err
			}
			return run(cmd, repo)
		}}
	}
	validate := command("validate", "Validate the model manifest", func(cmd *cobra.Command, repo string) error {
		ctx := cmd.Context()
		m, err := manifest.Load(ctx, repo)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "manifest: valid (%d models)\n", m.Len())
		return err
	})
	list := command("list", "List models and their settings", func(cmd *cobra.Command, repo string) error {
		ctx := cmd.Context()
		m, err := manifest.Load(ctx, repo)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		return m.List(stdout, asJSON)
	})
	list.Flags().BoolVar(&asJSON, "json", false, "print the manifest data as JSON")
	reads := command("reads", "Print the paths each model makes the command read, with their roles, as JSON", func(cmd *cobra.Command, repo string) error {
		ctx := cmd.Context()
		_, err := manifest.Load(ctx, repo)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		byModel, err := manifest.ValidationInputsByModel(ctx, repo)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		paths := make(map[string][]manifest.ReadPath, len(byModel))
		for _, model := range byModel {
			slices.SortFunc(model.Paths, func(a, b manifest.ReadPath) int {
				return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Role, b.Role))
			})
			paths[model.Model] = slices.Compact(model.Paths)
		}
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(paths)
	})
	tools := command("tools", "Install the pinned Quint tools", func(cmd *cobra.Command, repo string) error {
		return modeltools.Install(cmd.Context(), repo, java, stdout, stderr)
	})
	tools.Flags().BoolVar(&java, "java", false, "also install the pinned Java runtime and Apalache")
	cpus := &cobra.Command{Use: "cpus", Short: "Print the CPUs this process may use, run's fuzz workers and GOMAXPROCS", Args: usageArgs(cobra.NoArgs), RunE: func(*cobra.Command, []string) error {
		_, err := fmt.Fprintln(stdout, runner.CPUs)
		return err
	}}
	root.AddCommand(validate, list, reads, tools, cpus, newRun(dir, stdout, stderr), newSelect(dir, stdout, stderr), newJob(dir, stdout), newBuildGo(dir, stdout, stderr))
	return root
}
