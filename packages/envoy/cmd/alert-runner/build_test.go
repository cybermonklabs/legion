package main

import (
	"bytes"
	"debug/elf"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return testnats.Main(m) })) }

// controlSymbol is the variable a control's build takes its break in (control.go).
const controlSymbol = "main.breakForControl"

// A release build holds no control break: the runner built as the Envoy image's Dockerfile and
// Bazel's :alert-runner build it, with no tag, holds neither the control's announcement, which the
// compiler drops with the branch breakForControl guards, nor, where the binary keeps its symbol
// table, the variable main.breakForControl. Control: the same reading of the build with the
// alertcontrol tag, the one the k-alerts controls run, finds the announcement, and the variable
// wherever the table is kept; so a release build that held a break would fail here.
func TestAReleaseBuildHoldsNoControlBreak(t *testing.T) {
	t.Parallel()
	release := readBuild(t, cmdtest.BuildCommand(t, cmdtest.Command{Name: "alert-runner"}))
	control := readBuild(t, cmdtest.BuildCommand(t, cmdtest.Command{Name: "alert-runner", Flags: []string{"-tags", "alertcontrol"}}))
	if !control.announces {
		t.Fatalf("control: the alertcontrol build holds no %q, so the reading cannot find a control's build", controlAnnouncement)
	}
	if control.symbols != nil && !slices.Contains(control.symbols, controlSymbol) {
		t.Fatalf("control: the alertcontrol build's symbol table holds no %s, so the symbol reading cannot find it", controlSymbol)
	}
	if release.announces {
		t.Errorf("the release build holds the control's announcement %q: its branch was not compiled away", controlAnnouncement)
	}
	if slices.Contains(release.symbols, controlSymbol) {
		t.Errorf("the release build's symbol table holds %s", controlSymbol)
	}
	t.Logf("release build: announcement %v, %d symbols read; alertcontrol build: announcement %v, %d symbols read",
		release.announces, len(release.symbols), control.announces, len(control.symbols))
}

// build is what readBuild found in a binary: whether it holds the control's announcement, and the
// names of its symbols, nil where the binary keeps no symbol table (a stripped build).
type build struct {
	announces bool
	symbols   []string
}

func readBuild(t *testing.T, path string) build {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	read := build{announces: bytes.Contains(contents, []byte(controlAnnouncement))}
	file, err := elf.Open(path)
	if err != nil {
		t.Fatalf("read %s as ELF: %v", path, err)
	}
	defer file.Close()
	symbols, err := file.Symbols()
	switch {
	case errors.Is(err, elf.ErrNoSymbols):
		t.Logf("%s keeps no symbol table; the announcement alone is read", path)
	case err != nil:
		t.Fatalf("read the symbols of %s: %v", path, err)
	default:
		read.symbols = []string{}
		for _, symbol := range symbols {
			read.symbols = append(read.symbols, symbol.Name)
		}
	}
	return read
}
