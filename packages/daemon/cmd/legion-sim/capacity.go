package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/collect"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func newCapacityCommand(stdout io.Writer) *cobra.Command {
	var rawDir, windowPath, out string
	var clones []string
	inputs := &cobra.Command{
		Use:   "inputs",
		Short: "write strict, versioned capacity facts from a raw directory and its window, without network reads",
		Args:  noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			for _, field := range []struct{ flag, value string }{{"--raw", rawDir}, {"--window", windowPath}, {"--out", out}} {
				if field.value == "" {
					return usageError{fmt.Errorf("%s is required", field.flag)}
				}
			}
			if len(clones) == 0 {
				return usageError{errors.New("--git-dir is required: a local clone, or <owner>/<repo>=<clone> (repeatable)")}
			}
			facts, err := raw.ReadCapacity(rawDir)
			if err != nil {
				return err
			}
			qualified := clones
			if len(clones) == 1 && !strings.Contains(clones[0], "=") {
				repository := ""
				for repo, r := range facts.Repositories {
					if r.Coverage != nil && !r.Coverage.OccupancyOnly {
						if repository != "" {
							return usageError{errors.New("--git-dir needs <owner>/<repo>=<clone> for multiple project repositories")}
						}
						repository = repo
					}
				}
				if repository == "" {
					return usageError{errors.New("--git-dir has no collected project repository to name")}
				}
				qualified = []string{repository + "=" + clones[0]}
			}
			gitDirs, err := readGitDirs(qualified)
			if err != nil {
				return err
			}
			w, windowDigest, err := window.Read(windowPath, "")
			if err != nil {
				return err
			}
			if err := collect.LocalCapacitySources(cmd.Context(), &facts, gitDirs); err != nil {
				return err
			}
			in, err := capacity.BuildInputs(facts, w, windowDigest)
			if err != nil {
				return err
			}
			digest, size, err := capacity.WriteInputs(out, in)
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "sha256: %s\nsize: %d\nmissing: %d\n", digest, size, len(in.Missing))
			return nil
		},
	}
	inputs.Flags().StringVar(&rawDir, "raw", "", "the collected raw directory, verified against raw.json")
	inputs.Flags().StringVar(&windowPath, "window", "", "the format-3 window built from this raw directory")
	inputs.Flags().StringArrayVar(&clones, "git-dir", nil, "a local clone, or <owner>/<repo>=<clone> (repeatable); no fetching is allowed")
	inputs.Flags().StringVar(&out, "out", "", "the gzip JSON capacity input file to write atomically")
	return group(&cobra.Command{Use: "capacity", Short: "prepare recorded capacity replay inputs"}, inputs)
}
