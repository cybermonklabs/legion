package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/sim/windowfeed"
	"github.com/spf13/cobra"
)

// feedExport holds either a small chronological index or views of one moment, never a snapshot
// at every moment. Missing and Unreadable are input declarations, not evaluator verdicts.
type feedExport struct {
	Mode             string                   `json:"mode"`
	WindowFormat     int                      `json:"windowFormat"`
	WindowSHA256     string                   `json:"windowSha256"`
	Repositories     []string                 `json:"repositories"`
	From             *time.Time               `json:"from,omitempty"`
	To               *time.Time               `json:"to,omitempty"`
	At               *time.Time               `json:"at,omitempty"`
	Moments          []time.Time              `json:"moments,omitempty"`
	Views            []windowfeed.View        `json:"views,omitempty"`
	Unreadable       []window.UnreadableInput `json:"unreadable,omitempty"`
	MissingAncestors []string                 `json:"missingAncestors,omitempty"`
	Missing          []windowfeed.Missing     `json:"missing"`
}

func newFeedCommand(stdout io.Writer) *cobra.Command {
	var windowPath, expectedSHA, atText, outPath string
	var repositories []string
	var moments bool
	cmd := &cobra.Command{
		Use:   "feed",
		Short: "export recorded facts or their chronological moments without a simulation",
		Long: fmt.Sprintf("Read a format-%d window and export recorded facts at one moment, or a sorted moment index.\n", window.Format) +
			"This is not a replay, proof or completeness check. Missing observations remain named in JSON.\n" +
			"The output is a new private file; stdout contains only a count, path and digest receipt.",
		Args: noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if windowPath == "" {
				return usageError{errors.New("--window is required")}
			}
			if outPath == "" {
				return usageError{errors.New("--out is required")}
			}
			if cmd.Flags().Changed("at") == moments {
				return usageError{errors.New("select exactly one of --at and --moments")}
			}
			var at time.Time
			if !moments {
				var err error
				at, err = time.Parse(time.RFC3339, atText)
				if err != nil {
					return usageError{fmt.Errorf("--at %q: %w", atText, err)}
				}
				at = at.UTC()
			}
			w, sum, err := window.Read(windowPath, expectedSHA)
			if err != nil {
				return err
			}
			feed, err := windowfeed.New(&w, repositories)
			if err != nil {
				return usageError{err}
			}
			exported := feedExport{WindowFormat: w.Format, WindowSHA256: sum,
				Repositories: feed.Repositories(), Unreadable: w.Unreadable, MissingAncestors: w.MissingAncestors, Missing: feed.Missing()}
			count := 0
			if moments {
				exported.Mode = "moments"
				from, to := w.From.UTC(), w.End().UTC()
				exported.From, exported.To = &from, &to
				exported.Moments, err = feed.Moments(from, to)
				count = len(exported.Moments)
			} else {
				exported.Mode, exported.At = "at", &at
				exported.Views, err = feed.At(at)
				count = len(exported.Views)
			}
			if err != nil {
				return usageError{err}
			}
			digest, err := writeFeed(outPath, exported)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(stdout, "feed %s: %d; out: %s; sha256: %s\n", exported.Mode, count, outPath, digest)
			return err
		},
	}
	cmd.Flags().StringVar(&windowPath, "window", "", "path to the recorded window file")
	cmd.Flags().StringVar(&expectedSHA, "sha256", "", "the sha256 the window file must have")
	cmd.Flags().StringArrayVar(&repositories, "repository", nil, "select owner/name; repeat for each repository (default: all recorded)")
	cmd.Flags().StringVar(&atText, "at", "", "export facts at one RFC3339 moment within the input reach")
	cmd.Flags().BoolVar(&moments, "moments", false, "export only recorded moments from the window start through its input end")
	cmd.Flags().StringVar(&outPath, "out", "", "required new private JSON file; an existing path is refused")
	return cmd
}

// writeFeed must not use window.WriteFile: that helper publishes mode 0644 and replaces its
// destination. Exclusive creation refuses existing files and symlinks without opening them.
func writeFeed(path string, exported feedExport) (string, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("feed: create %s: %w", path, err)
	}
	digest := sha256.New()
	encoder := json.NewEncoder(io.MultiWriter(file, digest))
	encoder.SetIndent("", "  ")
	err = encoder.Encode(exported)
	if closed := file.Close(); err == nil {
		err = closed
	}
	if err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("feed: write %s: %w", path, err)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
