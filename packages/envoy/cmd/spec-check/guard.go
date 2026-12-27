package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const workflowsDir = ".github/workflows"

var ciDirs = []string{workflowsDir, ".github/actions", ".github/scripts", "scripts"}

func runGuard(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("guard", flag.ContinueOnError)
	rootFlag := flags.String("root", "", "the root directory of the repository")
	if code, ok := parse(flags, args, stderr, "root"); !ok {
		return code
	}
	root, ok := absolute(stderr, *rootFlag)
	if !ok || !isDirectory(stderr, root) {
		return 2
	}

	files := map[string][]byte{}
	workflows := 0
	for _, dir := range ciDirs {
		top := filepath.Join(root, filepath.FromSlash(dir))
		err := filepath.WalkDir(top, func(path string, d fs.DirEntry, err error) error {
			switch {
			case errors.Is(err, fs.ErrNotExist) && path == top:
				return nil
			case err != nil:
				return fmt.Errorf("%s: cannot be read: %w", path, err)
			case !d.Type().IsRegular():
				return nil
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return fmt.Errorf("%s: cannot be read: %w", path, err)
			}
			key, err := filepath.Rel(root, path)
			if err != nil {
				return fmt.Errorf("%s: cannot be read: %w", path, err)
			}
			files[filepath.ToSlash(key)] = content
			if dir == workflowsDir {
				workflows++
			}
			return nil
		})
		if err != nil {
			say(stderr, "%s", err)
			return 2
		}
	}

	hits := ciFilesThatCompare(files)
	for _, hit := range hits {
		say(stderr, "%s: this line names the command that compares the files with the approved spec, and no CI job runs that command (R2). If the line only mentions the command, for example in a comment, a quoted text, a pattern or a name, reword it.", filepath.Join(root, hit))
	}
	switch {
	case workflows == 0:
		say(stderr, "%s: read no workflow", root)
		return 1
	case len(hits) > 0:
		verb := "name"
		if len(hits) == 1 {
			verb = "names"
		}
		say(stdout, "%s: %s of CI files %s the command that compares the files", root, count(len(hits), "line"), verb)
		return 1
	}
	say(stdout, "%s: no line of %s names the command that compares the files", root, count(len(files), "CI file"))
	return 0
}
