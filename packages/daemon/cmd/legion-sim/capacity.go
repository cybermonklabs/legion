package main

import (
	"errors"
	"fmt"
	"io"
	"strconv"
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
	return group(&cobra.Command{Use: "capacity", Short: "prepare recorded capacity replay inputs"}, inputs, newManifestCommand(stdout))
}

// newManifestCommand is `legion-sim capacity manifest --census <file> --seed <n> --target <n>
// --out <file>`: it reads a census reading strictly (capacity.ReadCensus), draws its arrival
// manifest (capacity.BuildManifest), records the build's commit as the manifest's producer, and
// writes the manifest atomically. It reads no network: a person or role uploads the file.
func newManifestCommand(stdout io.Writer) *cobra.Command {
	var censusPath, seed, target, out string
	cmd := &cobra.Command{
		Use:   "manifest",
		Short: "draw the arrival manifest of a census reading, without network reads",
		Long: "Draw the arrival manifest of a census reading: each ready row's head arrives at its\n" +
			"ready second as ⌊target/N⌋ copies, and the target − N·⌊target/N⌋ sources a seeded draw\n" +
			"takes arrive once more. It refuses a census whose discovery is not complete or that holds\n" +
			"an incomplete row, naming them, a census with no ready row, and a target below N.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			for _, field := range []struct{ flag, value string }{{"--census", censusPath}, {"--seed", seed}, {"--target", target}, {"--out", out}} {
				if field.value == "" {
					return usageError{fmt.Errorf("%s is required", field.flag)}
				}
			}
			drawSeed, err := strconv.ParseUint(seed, 10, 64)
			if err != nil {
				return usageError{fmt.Errorf("--seed %q is no decimal from 0 to 18446744073709551615", seed)}
			}
			copies, err := strconv.Atoi(target)
			if err != nil || copies < 1 {
				return usageError{fmt.Errorf("--target %q is no positive decimal", target)}
			}
			census, censusDigest, err := capacity.ReadCensus(censusPath)
			if err != nil {
				return err
			}
			m, err := capacity.BuildManifest(census, censusDigest, drawSeed, copies, commitOf(""))
			if err != nil {
				return err
			}
			digest, size, err := capacity.WriteManifest(out, m)
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "census: %s\nn: %d\ncopies: %d each, %d drawn with one more\nsha256: %s\nsize: %d\n",
				censusDigest, m.N, m.Target/m.N, len(m.Remainder), digest, size)
			return nil
		},
	}
	cmd.Flags().StringVar(&censusPath, "census", "", "the census reading to draw from, read strictly")
	cmd.Flags().StringVar(&seed, "seed", "", "the remainder draw's seed, a decimal from 0 to 18446744073709551615; required, 0 included")
	cmd.Flags().StringVar(&target, "target", "", "the copies the manifest makes in all, such as 9440 for a recorded week")
	cmd.Flags().StringVar(&out, "out", "", "the JSON arrival manifest to write atomically")
	return cmd
}
