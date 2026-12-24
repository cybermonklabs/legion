// Package filetool runs the built-in file tools inside legion-toolwrap's held child,
// so files are accessed as the tool user in the workspace.
package filetool

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolargs"
)

const (
	Read       = "read"
	Write      = "write"
	Edit       = "edit"
	ApplyPatch = "apply_patch"
)

// Check validates the arguments and any patch syntax without touching the workspace.
func Check(name string, args json.RawMessage) error {
	switch name {
	case Read:
		_, err := toolargs.Decode[readArgs](args)
		return err
	case Write:
		_, err := toolargs.Decode[writeArgs](args)
		return err
	case Edit:
		_, err := toolargs.Decode[editArgs](args)
		return err
	case ApplyPatch:
		a, err := toolargs.Decode[patchArgs](args)
		if err != nil {
			return err
		}
		_, err = parsePatch(a.Input)
		return err
	}
	return fmt.Errorf("no file tool %q", name)
}

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

func (a readArgs) Missing() string {
	if a.Path == "" {
		return "path"
	}
	return ""
}

type writeArgs struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

func (a writeArgs) Missing() string {
	switch {
	case a.Path == "":
		return "path"
	case a.Content == nil:
		return "content"
	}
	return ""
}

type editArgs struct {
	Path       string  `json:"path"`
	OldString  *string `json:"old_string"`
	NewString  *string `json:"new_string"`
	ReplaceAll bool    `json:"replace_all"`
}

func (a editArgs) Missing() string {
	switch {
	case a.Path == "":
		return "path"
	case a.OldString == nil:
		return "old_string"
	case a.NewString == nil:
		return "new_string"
	}
	return ""
}

type patchArgs struct {
	Input string `json:"input"`
}

func (a patchArgs) Missing() string {
	if a.Input == "" {
		return "input"
	}
	return ""
}

// Main reads the call's arguments on stdin inside the held child. It returns 0 for a
// completed call or 1 for a refusal whose reason it wrote to stdout.
func Main(name, receipt string, reply int64, state, stages *os.Root, stdin io.Reader, stdout io.Writer) int {
	args, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintf(stdout, "%s: read the arguments: %v\n", name, err)
		return 1
	}
	rev, err := newRevisions(state, stages, receipt, reply)
	if err != nil {
		fmt.Fprintf(stdout, "%s: open session file state: %v\n", name, err)
		return 1
	}
	defer rev.cache.Close()
	if err := rev.run(name, args, stdout); err != nil {
		fmt.Fprintf(stdout, "%s: %v\n", name, err)
		return 1
	}
	return 0
}

func (rev revisions) run(name string, args json.RawMessage, out io.Writer) error {
	switch name {
	case Read:
		a, err := toolargs.Decode[readArgs](args)
		if err != nil {
			return err
		}
		return rev.read(a, out)
	case Write:
		a, err := toolargs.Decode[writeArgs](args)
		if err != nil {
			return err
		}
		if err := rev.write(a); err != nil {
			return err
		}
		fmt.Fprintf(out, "wrote %d bytes to %s\n", len(*a.Content), a.Path)
		return nil
	case Edit:
		a, err := toolargs.Decode[editArgs](args)
		if err != nil {
			return err
		}
		return rev.edit(a, out)
	case ApplyPatch:
		a, err := toolargs.Decode[patchArgs](args)
		if err != nil {
			return err
		}
		return rev.applyPatch(a.Input, out)
	}
	return fmt.Errorf("no file tool %q", name)
}

const (
	readLimit     = 2000
	readLineLimit = 2000
)

func (rev revisions) read(a readArgs, out io.Writer) error {
	path, err := filepath.EvalSymlinks(a.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Record the observation without authorizing a sibling call in
			// this same reply to recreate the missing file.
			if targets, unlock, lockErr := lockTargets(map[string]bool{a.Path: false}); lockErr == nil {
				defer unlock()
				t := targets[a.Path]
				if _, statErr := os.Lstat(t.path()); errors.Is(statErr, os.ErrNotExist) {
					if err := rev.observe(t.name, [sha256.Size]byte{}, observedMissing); err != nil {
						return err
					}
					_, err := fmt.Fprintf(out, "%q does not exist\n", t.name)
					return err
				}
			}
		}
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(out)
	if info.IsDir() {
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				name += "/"
			}
			fmt.Fprintln(w, name)
		}
		return w.Flush()
	}
	targets, unlock, err := lockTargets(map[string]bool{path: false})
	if err != nil {
		return err
	}
	defer unlock()
	t := targets[path]
	f, _, err := openRegular(t, os.O_RDONLY, false)
	if err != nil {
		return err
	}
	defer f.Close()
	hash := sha256.New()
	stream := io.TeeReader(f, hash)
	r := bufio.NewReader(stream)
	first, limit := max(a.Offset, 1), a.Limit
	if limit <= 0 {
		limit = readLimit
	}
	for n := 1; ; n++ {
		line, err := r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if line == "" && err == io.EOF {
			break
		}
		if n-first >= limit {
			fmt.Fprintf(w, "[more lines follow line %d; read on with offset %d]\n", n-1, n)
			if _, err := io.Copy(io.Discard, stream); err != nil {
				return err
			}
			break
		}
		if n >= first {
			line = strings.TrimSuffix(line, "\n")
			if len(line) > readLineLimit {
				line = line[:readLineLimit] + fmt.Sprintf(" [line cut at %d of %d bytes]", readLineLimit, len(line))
			}
			fmt.Fprintf(w, "%6d\t%s\n", n, line)
		}
		if err == io.EOF {
			break
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	var sum [sha256.Size]byte
	hash.Sum(sum[:0])
	return rev.observe(t.name, sum, observedFile)
}

func (rev revisions) write(a writeArgs) error {
	targets, unlock, err := rev.lockChanges(map[string]bool{a.Path: true})
	if err != nil {
		return err
	}
	defer unlock()
	t := targets[a.Path]
	state, _, err := snapshot(t, false)
	if err != nil {
		return err
	}
	if err := rev.check(t, state, true); err != nil {
		return err
	}
	return rev.publishChanges([]fileChange{{target: t, before: state, mode: state, text: *a.Content, whole: true}})
}

func (rev revisions) edit(a editArgs, out io.Writer) error {
	old, repl := *a.OldString, *a.NewString
	if old == "" {
		return errors.New("old_string is empty")
	}
	if old == repl {
		return errors.New("old_string and new_string are the same")
	}
	targets, unlock, err := rev.lockChanges(map[string]bool{a.Path: false})
	if err != nil {
		return err
	}
	defer unlock()
	t := targets[a.Path]
	state, text, err := snapshot(t, true)
	if err != nil {
		return err
	}
	if err := rev.check(t, state, false); err != nil {
		return err
	}
	if state.info == nil {
		return fmt.Errorf("%q does not exist", t.name)
	}
	n := strings.Count(text, old)
	if n == 0 && strings.Contains(old, "\n") && !strings.Contains(old, "\r") && !strings.Contains(repl, "\r") {
		old = strings.ReplaceAll(old, "\n", "\r\n")
		repl = strings.ReplaceAll(repl, "\n", "\r\n")
		n = strings.Count(text, old)
	}
	switch {
	case n == 0:
		return fmt.Errorf("old_string is not in %s", a.Path)
	case n > 1 && !a.ReplaceAll:
		return fmt.Errorf("old_string occurs %d times in %s: give more of its context, or set replace_all", n, a.Path)
	}
	change := fileChange{target: t, before: state, mode: state, text: strings.ReplaceAll(text, old, repl)}
	if err := rev.publishChanges([]fileChange{change}); err != nil {
		return err
	}
	fmt.Fprintf(out, "replaced %d occurrence%s in %s\n", n, plural(n), a.Path)
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// sortedKeys is m's keys in order, so a patch reports its files the same way each time.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
