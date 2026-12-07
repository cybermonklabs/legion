package claimwalk

import (
	"fmt"
	"slices"
	"strings"
)

var sourceTargets = []string{"linux", "darwin"}

// eachSourceTarget releases each target's program before loading the next. A
// source file of an input package that none of the targets reads is an error,
// rather than a new build constraint silently removing its sends from the walk.
func eachSourceTarget(root string, visit func(*sourceProgram) error) error {
	read := map[string]bool{}
	ignored := map[string]bool{}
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
	return nil
}
