package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The module's Go files outside tests call the CI repair step's constructor
// (cievents.NewRepairStep) and its wiring method (WithCIRepair) in startup_delivery.go alone, which
// builds the step (ciRepairStep) and gives it to the delivery reconcile. The test reads the source
// for those two calls only: a path that ran a repair by other means would pass it. The control: the
// scan finds the module's own files, startup_delivery.go among them. Mutant: a results route that
// builds a step (its file is named; fails).
func TestOnlyStartupDeliveryBuildsOrWiresTheCIRepairStep(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	var scanned int
	starters := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && path != root && (entry.Name() == "node_modules" || strings.HasPrefix(entry.Name(), ".")) {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		if strings.Contains(string(text), "cievents.NewRepairStep(") || strings.Contains(string(text), ".WithCIRepair(") {
			rel, _ := filepath.Rel(root, path)
			starters[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan the module: %v", err)
	}
	var files []string
	for file := range starters {
		files = append(files, file)
	}
	slices.Sort(files)
	if scanned < 500 || !slices.Equal(files, []string{"cmd/dispatch/startup_delivery.go"}) {
		t.Errorf("the scan read %d Go files and found the repair step built or handed on in %v, want only cmd/dispatch/startup_delivery.go",
			scanned, files)
	}
}
