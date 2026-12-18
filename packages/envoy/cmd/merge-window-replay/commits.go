package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
)

// runCommits writes each commit a question set names (each base, and each question's below, head
// and protected) of both families, the entry-base questions (Bases) and the merge lister's
// (Listing), once and sorted, one id to a line, so that a caller can fetch by id the ones its
// clone lacks. It logs counts only, and -h exits 0, since a caller probes the mode with it.
func runCommits(_ context.Context, args []string, log *slog.Logger, stdout io.Writer) error {
	fs := flag.NewFlagSet("commits", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	questionsPath := fs.String("questions", "", "path to questions JSON or JSON.gz file")
	outPath := fs.String("out", "", "path to output file (one 40-hex commit SHA per line)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "usage: merge-window-replay commits --questions <file> --out <file>")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return nil
		}
		return fmt.Errorf("parse commits flags: %w", err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("commits takes no positional arguments (got %d)", fs.NArg())
	}
	if *questionsPath == "" {
		return errors.New("commits: --questions is required")
	}
	if *outPath == "" {
		return errors.New("commits: --out is required")
	}

	needed, inputBytes, err := loadQuestions(*questionsPath, "")
	if err != nil {
		return fmt.Errorf("commits: %w", err)
	}

	seen := make(map[string]struct{})
	questionCount, listingCount := 0, 0
	for _, family := range [][]neededBase{needed.Bases, needed.Listing} {
		for _, b := range family {
			seen[b.Base] = struct{}{}
			for _, q := range b.Questions {
				if q.Below != "" {
					seen[q.Below] = struct{}{}
				}
				seen[q.Head] = struct{}{}
				seen[q.Protected] = struct{}{}
			}
		}
	}
	for _, b := range needed.Bases {
		questionCount += len(b.Questions)
	}
	for _, b := range needed.Listing {
		listingCount += len(b.Questions)
	}

	commits := make([]string, 0, len(seen))
	for sha := range seen {
		commits = append(commits, sha)
	}
	slices.Sort(commits)

	var buf bytes.Buffer
	buf.Grow(len(commits) * 41)
	for _, sha := range commits {
		buf.WriteString(sha)
		buf.WriteByte('\n')
	}

	if dir := filepath.Dir(*outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("commits: create output directory: %w", err)
		}
	}
	if err := os.WriteFile(*outPath, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("commits: write output file: %w", err)
	}

	log.Info("commits complete",
		"bases", len(needed.Bases),
		"questions", questionCount,
		"listing_bases", len(needed.Listing),
		"listing_questions", listingCount,
		"commits", len(commits),
		"input_bytes", inputBytes,
		"output_bytes", buf.Len(),
	)

	return nil
}
