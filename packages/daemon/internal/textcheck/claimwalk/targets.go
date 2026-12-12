package claimwalk

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var sourceTargets = []string{"linux", "darwin"}

// eachSourceTarget releases each target's program before loading the next. A
// source file of an input package that none of the targets reads is an error,
// rather than a new build constraint silently removing its sends from the walk.
// So is a non-test Go file of root's module whose directory holds no package
// that a target builds, whether or not a main package reaches it: a main
// package all of whose files a build constraint excludes is no main package
// to the walk, so the packages only it imports are no input either.
func eachSourceTarget(root string, visit func(*sourceProgram) error) error {
	read := map[string]bool{}
	ignored := map[string]bool{}
	built := map[string]bool{}
	for _, target := range sourceTargets {
		program, err := loadSourceProgram(root, target)
		if err != nil {
			return fmt.Errorf("%s source: %w", target, err)
		}
		for _, pkg := range program.packages {
			for _, path := range pkg.GoFiles {
				read[path] = true
			}
			for _, path := range pkg.IgnoredFiles {
				if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
					ignored[path] = true
				}
			}
		}
		maps.Copy(built, program.builtDirectories)
		root = program.root
		if err := visit(program); err != nil {
			return err
		}
	}
	var omitted []string
	for path := range ignored {
		if !read[path] {
			omitted = append(omitted, path)
		}
	}
	if len(omitted) > 0 {
		slices.Sort(omitted)
		return fmt.Errorf("the walk's targets (%s) ignore these non-test Go files of input packages: %s", strings.Join(sourceTargets, ", "), strings.Join(omitted, ", "))
	}
	unbuilt, err := unbuiltSourceFiles(root, built)
	if err != nil {
		return err
	}
	if len(unbuilt) > 0 {
		return fmt.Errorf("the walk's targets (%s) build no package of these non-test Go files of the module, so it reads none of their sends: %s", strings.Join(sourceTargets, ", "), strings.Join(unbuilt, ", "))
	}
	return nil
}

// unbuiltSourceFiles lists, sorted, each non-test Go file of root's module
// whose directory is not in built. It reads the directories the go command's
// ./... pattern reads: not testdata or vendor, no directory whose name
// begins with . or _, and no nested module; and the files that command
// reads, whose names do not begin with . or _.
func unbuiltSourceFiles(root string, built map[string]bool) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path == root {
				return nil
			}
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_") && !built[filepath.Dir(path)] {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the directories of %s: %w", root, err)
	}
	slices.Sort(files)
	return files, nil
}
