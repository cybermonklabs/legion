package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// stepsFlag is the --steps flag: each file as it is set, refused there where the base must not be built
// with it. The base's binary is its server too, so only a test's file leaves that server as it was.
type stepsFlag []string

func (s *stepsFlag) String() string { return strings.Join(*s, ", ") }

func (s *stepsFlag) Set(path string) error {
	name := filepath.Base(path)
	if !strings.HasSuffix(name, "_test.go") {
		return fmt.Errorf("the steps file %s is not named *_test.go", path)
	}
	if slices.ContainsFunc(*s, func(given string) bool { return filepath.Base(given) == name }) {
		return fmt.Errorf("the steps file %s is given twice", name)
	}
	if _, err := packageOf(path); err != nil {
		return fmt.Errorf("read the steps file: %w", err)
	}
	*s = append(*s, path)
	return nil
}

func packageOf(path string) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.PackageClauseOnly)
	if err != nil {
		return "", err
	}
	return file.Name.Name, nil
}

// stepsFile is a --steps file as the base's binary was built with it.
type stepsFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	// Replaces is whether the base holds a file of this name, which its binary was then built without.
	Replaces bool              `json:"replaces,omitempty"`
	Steps    []sidebyside.Step `json:"steps"`
}

// layStepsFiles copies each file to out/steps, so that what is built is what the report's digest names,
// and writes the overlay that lays the copies in recorder, the folder of the recorder at the checkout
// at root. A file of another package than the recorder's is refused.
func layStepsFiles(paths []string, root, recorder, out string) (files []stepsFile, overlay string, err error) {
	if len(paths) == 0 {
		return nil, "", nil
	}
	dir, err := filepath.Abs(filepath.Join(out, "steps"))
	if err != nil {
		return nil, "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", err
	}
	in, err := filepath.Abs(filepath.Join(envoyDir(root), recorder))
	if err != nil {
		return nil, "", err
	}
	want, err := packageOf(filepath.Join(in, recorderFile))
	if err != nil {
		return nil, "", fmt.Errorf("read the recorder's package: %w", err)
	}
	laid := struct{ Replace map[string]string }{map[string]string{}}
	for _, path := range paths {
		if held, err := packageOf(path); err != nil {
			return nil, "", fmt.Errorf("read the steps file: %w", err)
		} else if held != want {
			return nil, "", fmt.Errorf("the steps file %s is of package %s, not %s", path, held, want)
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return nil, "", fmt.Errorf("read the steps file: %w", err)
		}
		name := filepath.Base(path)
		if err := os.WriteFile(filepath.Join(dir, name), text, 0o644); err != nil {
			return nil, "", err
		}
		_, absent := os.Stat(filepath.Join(in, name))
		sum := sha256.Sum256(text)
		files = append(files, stepsFile{Name: name, SHA256: hex.EncodeToString(sum[:]), Replaces: absent == nil})
		laid.Replace[filepath.Join(in, name)] = filepath.Join(dir, name)
	}
	overlay = filepath.Join(dir, "overlay.json")
	return files, overlay, writeJSON(overlay, laid)
}

// takeSteps gives each file the steps that the base's binary lists as its own.
func takeSteps(files []stepsFile, listed []sidebyside.Step) error {
	for k := range files {
		for _, step := range listed {
			if step.File != files[k].Name {
				continue
			}
			if step.Name == "" {
				return fmt.Errorf("the steps file %s adds a step of %s with no name, which the report could not tell from the route's own drive", step.File, step.Mount)
			}
			files[k].Steps = append(files[k].Steps, step)
		}
		if len(files[k].Steps) == 0 {
			return fmt.Errorf("the steps file %s adds no step to the tour of the base's binary (addTourSteps)", files[k].Name)
		}
	}
	return nil
}
