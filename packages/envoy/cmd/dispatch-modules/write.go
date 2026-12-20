package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

// lintPackagesFile is lint-packages.txt, under packages/envoy.
var lintPackagesFile, _ = tables.EnvoyRel(path.Join(tables.PackageDir, tables.LintPackagesFile))

// output is one file that write writes: its name under packages/envoy and its bytes.
type output struct {
	name string
	data []byte
}

// runWrite is write, and write --carry <move map>: it makes every output before it writes any, so a
// refusal writes nothing, and then writes each output whose bytes differ, naming it.
func runWrite(dir string, args []string, stdout io.Writer) error {
	carry := ""
	switch {
	case len(args) == 0:
	case len(args) == 2 && args[0] == "--carry" && args[1] != "":
		carry = args[1]
	case len(args) == 1 && strings.HasPrefix(args[0], "--carry=") && args[0] != "--carry=":
		carry = strings.TrimPrefix(args[0], "--carry=")
	default:
		return fmt.Errorf("%w: write takes no argument but --carry <move map>, and got %q", errUsage, args)
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	var outputs []output
	if carry == "" {
		outputs, err = writeOutputs(repo)
	} else {
		outputs, err = carryOutputs(repo, carry)
	}
	if err != nil {
		return err
	}
	for _, out := range outputs {
		file := filepath.Join(repo.envoy, filepath.FromSlash(out.name))
		if before, err := os.ReadFile(file); err == nil && bytes.Equal(before, out.data) {
			continue
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.WriteFile(file, out.data, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "wrote %s\n", out.name)
	}
	return nil
}

// writeOutputs makes write's outputs, writing nothing: the two lint files with their generated
// sections, lint-packages.txt, and the baseline, the crossing list and the kit list sorted.
func writeOutputs(repo repository) ([]output, error) {
	m, err := buildModel(repo)
	if err != nil {
		return nil, err
	}
	return outputsOf(repo, m)
}

// outputsOf prints the model into write's outputs, writing nothing.
func outputsOf(repo repository, m *model) ([]output, error) {
	var outs []output
	for _, l := range lists {
		data, err := os.ReadFile(filepath.Join(repo.envoy, l.lint))
		if err != nil {
			return nil, err
		}
		rules, exclusions := m.sections(l)
		lint, err := fillSections(l.lint, data, rules, exclusions)
		if err != nil {
			return nil, err
		}
		if err := readBack(l.lint, lint, rules, exclusions); err != nil {
			return nil, err
		}
		outs = append(outs, output{l.lint, lint})
	}
	return append(outs,
		output{lintPackagesFile, []byte(strings.Join(m.Patterns, "\n") + "\n")},
		output{baselineFile, formatBaseline(m.Baseline)},
		output{crossingListFile, formatBaseline(m.Crossing)},
		output{kitsFile, formatKits(m.Kits)},
	), nil
}
