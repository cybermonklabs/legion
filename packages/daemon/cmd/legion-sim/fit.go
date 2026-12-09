package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime/debug"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/fit"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// newFitCommand is `legion-sim fit --window <file>... [--commit <sha>] --out <models>`: it fits
// the models of the spec's R5 on the windows given, reading only the events inside each
// window's own span, and writes them with a manifest that names each window with its sha256,
// the simulator's commit and each model's parameters.
func newFitCommand(stdout io.Writer) *cobra.Command {
	var windows []string
	var outPath, commit string
	cmd := &cobra.Command{
		Use:   "fit",
		Short: "fit the models of a forecast on recorded windows",
		Long: "Fit the models a forecast reads on the windows given: the length of each work segment\n" +
			"by phase and outcome, the chance of each send-back and its cause, each check's length\n" +
			"and result, the conflicts, the merge queues' outcomes, the time a person takes to\n" +
			"answer and the load of the signals. It reads only the events inside each window's own\n" +
			"span, and writes the models with the manifest a forecast checks.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			if len(windows) == 0 {
				return usageError{errors.New("--window is required, once for each window to fit on")}
			}
			if outPath == "" {
				return usageError{errors.New("--out is required")}
			}
			read, err := readWindows(windows)
			if err != nil {
				return err
			}
			models := fit.Fit(read, commitOf(commit))
			sum, size, err := fit.WriteModels(outPath, models)
			if err != nil {
				return err
			}
			for _, each := range models.Manifest.Windows {
				fmt.Fprintf(stdout, "window: %s sha256 %s from %s to %s\n",
					each.Name, each.SHA256, sim.Moment(each.From), sim.Moment(each.To))
			}
			fmt.Fprintf(stdout, "commit: %s\n", models.Manifest.Commit)
			for _, each := range models.Manifest.Parameters {
				fmt.Fprintf(stdout, "%s, %s: %s\n", each.Model, each.Name, sim.Number(each.Value))
			}
			fmt.Fprintf(stdout, "sha256: %s\nsize: %d\n", sum, size)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&windows, "window", nil, "path to a window file to fit on; give it once for each window")
	cmd.Flags().StringVar(&outPath, "out", "", "path to write the models file")
	cmd.Flags().StringVar(&commit, "commit", "", "the commit of the simulator, read from the build where it is not given")
	return cmd
}

// newForecastCommand is `legion-sim forecast --window <held-out> --models <fit> [--seeds
// 1-100] [--doc <path>] [--commit <sha>]`: it runs the held-out window under the rule its
// parts name and the settings of its queues in force, taking every length and outcome from the
// models and the provider's tokens and the memory guard's kills from the fitted load rates on
// its own work in flight, with the window's recorded coverage, provider limits and state before
// its start, runs it once more with its recorded lengths and outcomes, and writes the document
// of R5.
func newForecastCommand(stdout io.Writer, rules *sim.Registry) *cobra.Command {
	var windowPath, sha256, modelsPath, seeds, docPath, commit string
	cmd := &cobra.Command{
		Use:   "forecast",
		Short: "forecast a held-out window from models fitted on other windows",
		Long: "Run one held-out window under the rule its parts name and the settings of its queues\n" +
			"in force, taking from it only its arrivals with their priorities and ranks, its\n" +
			"dependencies, its queues' entries of other projects and the forward phases of each\n" +
			"issue's work, and every length and outcome, each send-back and its rework among them,\n" +
			"from the models. Provider tokens and memory-guard kills come from the fitted load\n" +
			"rates on the forecast's own work in flight. The window gives only the signals'\n" +
			"recorded coverage, the provider limits, and the tokens and kills before its start.\n" +
			"It refuses models fitted on the held-out window itself, and runs the window once\n" +
			"more with its recorded lengths and outcomes.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			if windowPath == "" {
				return usageError{errors.New("--window is required")}
			}
			if modelsPath == "" {
				return usageError{errors.New("--models is required")}
			}
			named, err := seedsNamed(seeds, 1)
			if err != nil {
				return usageError{err}
			}
			w, sum, err := window.Read(windowPath, sha256)
			if err != nil {
				return err
			}
			models, err := fit.ReadModels(modelsPath)
			if err != nil {
				return err
			}
			result, err := fit.Forecast(fit.Options{
				Window: fit.Window{Name: filepath.Base(windowPath), SHA256: sum, W: w},
				Models: models, Seeds: named, Commit: commitOf(commit), Rules: rules,
			})
			if err != nil {
				return err
			}
			if err := result.Write(stdout); err != nil {
				return err
			}
			if docPath == "" {
				return nil
			}
			return writeDocument(docPath, result)
		},
	}
	cmd.Flags().StringVar(&windowPath, "window", "", "path to the held-out window file to forecast")
	cmd.Flags().StringVar(&sha256, "sha256", "", "the sha256 the window file must have, checked before it is read")
	cmd.Flags().StringVar(&modelsPath, "models", "", "path to the models file a fit wrote")
	cmd.Flags().StringVar(&seeds, "seeds", "1-100", seedsHelp)
	cmd.Flags().StringVar(&docPath, "doc", "", "path to write the forecast document to, beside printing it")
	cmd.Flags().StringVar(&commit, "commit", "", "the commit of the simulator, read from the build where it is not given")
	return cmd
}

// readWindows reads each window file, keeping the name and the sha256 the manifest records.
func readWindows(paths []string) ([]fit.Window, error) {
	read := make([]fit.Window, 0, len(paths))
	for _, path := range paths {
		w, sum, err := window.Read(path, "")
		if err != nil {
			return nil, err
		}
		read = append(read, fit.Window{Name: filepath.Base(path), SHA256: sum, W: w})
	}
	return read, nil
}

// writeDocument writes the forecast document to path, through a temporary file in path's
// directory that is renamed into place.
func writeDocument(path string, result fit.Result) error {
	return window.WriteFile("forecast", path, func(file io.Writer) error {
		if err := result.Write(file); err != nil {
			return fmt.Errorf("forecast: write %s: %w", path, err)
		}
		return nil
	})
}

// linkedSimulatorCommit is set only by test builds (`-ldflags "-X main.linkedSimulatorCommit=..."`)
// so tests running in a dirty working copy can exercise capacity run with a clean commit. No
// command-line flag or environment variable sets it; standard builds leave it empty and read
// debug.ReadBuildInfo().
var linkedSimulatorCommit string

// commitOf is the commit of the simulator a fit or a forecast records: the one the caller
// named, and otherwise the revision the build's own version control information gives, with
// "-dirty" where the tree it was built from held changes. A build that carries none gives
// "unknown", which names the gap rather than hiding it.
func commitOf(given string) string {
	if given != "" {
		return given
	}
	if linkedSimulatorCommit != "" {
		return linkedSimulatorCommit
	}
	info, read := debug.ReadBuildInfo()
	if !read {
		return "unknown"
	}
	revision, modified := "", false
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = setting.Value == "true"
		}
	}
	switch {
	case revision == "":
		return "unknown"
	case modified:
		return revision + "-dirty"
	}
	return revision
}
