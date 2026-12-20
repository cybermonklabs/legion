package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
)

type bashArgs struct {
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

func (a bashArgs) missing() string { return when(a.Command == "", "command") }

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

func (a readArgs) missing() string { return when(a.Path == "", "path") }

type writeArgs struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

func (a writeArgs) missing() string {
	return firstOf(when(a.Path == "", "path"), when(a.Content == nil, "content"))
}

type editArgs struct {
	Path       string  `json:"path"`
	OldString  *string `json:"old_string"`
	NewString  *string `json:"new_string"`
	ReplaceAll bool    `json:"replace_all"`
}

func (a editArgs) missing() string {
	return firstOf(when(a.Path == "", "path"), when(a.OldString == nil, "old_string"), when(a.NewString == nil, "new_string"))
}

type patchArgs struct {
	Input string `json:"input"`
}

func (a patchArgs) missing() string { return when(a.Input == "", "input") }

func firstOf(names ...string) string {
	for _, name := range names {
		if name != "" {
			return name
		}
	}
	return ""
}

func when(missing bool, name string) string {
	if missing {
		return name
	}
	return ""
}

// Resolver is how the executor starts a workspace tool's call: bash as `bash -c`, the file tools as
// legion's `harness tool <name>` with the arguments on standard input. legion is the path of the
// legion binary the tool processes run.
func (r *Registry) Resolver(legion string) executor.Resolver {
	return func(name string, args json.RawMessage) (executor.Program, error) {
		t, ok := r.Lookup(name)
		if !ok || t.Placement != event.PlacementExecutor {
			return executor.Program{}, fmt.Errorf("no workspace tool %q", name)
		}
		if _, err := check(t, args); err != nil {
			return executor.Program{}, fmt.Errorf("%s: %w", name, err)
		}
		if name == Bash {
			a, _ := decode[bashArgs](args)
			return executor.Program{Argv: []string{"bash", "-c", a.Command}}, nil
		}
		return executor.Program{Argv: []string{legion, "harness", "tool", name}, Stdin: args}, nil
	}
}

// ExecutorRun is the executor command that runs a planned workspace call under the driver's lease
// epoch, with the session's environment.
func ExecutorRun(session uuid.UUID, epoch int64, p event.ToolPlanned, env map[string]string) executor.Run {
	return executor.Run{Session: session, Call: p.CallID, Epoch: epoch, Name: p.Name, Args: p.Args,
		Deadline: time.Duration(p.DeadlineMS) * time.Millisecond, Env: env}
}

// Main runs a file tool's call inside its process: `legion harness tool <name>` calls it with the
// call's arguments on standard input and the workspace as its working directory. It writes what
// the model reads to stdout and answers the exit status: 0 for done, 1 for a refusal, whose reason
// it wrote.
func Main(ctx context.Context, name string, stdin io.Reader, stdout io.Writer) int {
	args, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintf(stdout, "%s: read the arguments: %v\n", name, err)
		return 1
	}
	out := bufio.NewWriter(stdout)
	defer out.Flush()
	if err := runFileTool(ctx, name, args, out); err != nil {
		fmt.Fprintf(out, "%s: %v\n", name, err)
		return 1
	}
	return 0
}

func runFileTool(_ context.Context, name string, args json.RawMessage, out io.Writer) error {
	switch name {
	case Read:
		a, err := decode[readArgs](args)
		if err != nil {
			return err
		}
		return read(a, out)
	case Write:
		a, err := decode[writeArgs](args)
		if err != nil {
			return err
		}
		if err := writeFile(a.Path, []byte(*a.Content)); err != nil {
			return err
		}
		fmt.Fprintf(out, "wrote %d bytes to %s\n", len(*a.Content), a.Path)
		return nil
	case Edit:
		a, err := decode[editArgs](args)
		if err != nil {
			return err
		}
		return edit(a, out)
	case ApplyPatch:
		a, err := decode[patchArgs](args)
		if err != nil {
			return err
		}
		return applyPatch(a.Input, out)
	}
	return fmt.Errorf("no file tool %q", name)
}

const (
	readLimit     = 2000
	readLineLimit = 2000
)

func read(a readArgs, out io.Writer) error {
	info, err := os.Stat(a.Path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		entries, err := os.ReadDir(a.Path)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() {
				name += "/"
			}
			fmt.Fprintln(out, name)
		}
		return nil
	}
	f, err := os.Open(a.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	first, limit := max(a.Offset, 1), a.Limit
	if limit <= 0 {
		limit = readLimit
	}
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := r.ReadString('\n')
		if line == "" && err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if n >= first+limit {
			fmt.Fprintf(out, "[more lines follow line %d; read on with offset %d]\n", n-1, n)
			return nil
		}
		if n >= first {
			line = strings.TrimSuffix(line, "\n")
			if len(line) > readLineLimit {
				line = line[:readLineLimit] + fmt.Sprintf(" [line cut at %d of %d bytes]", readLineLimit, len(line))
			}
			fmt.Fprintf(out, "%6d\t%s\n", n, line)
		}
		if err != nil {
			return nil
		}
	}
}

// writeFile replaces path's content, keeping an existing file's mode, and makes its directories.
func writeFile(path string, content []byte) error {
	mode := fs.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			return fmt.Errorf("%s is a directory", path)
		}
		mode = info.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, content, mode)
}

func edit(a editArgs, out io.Writer) error {
	data, err := os.ReadFile(a.Path)
	if err != nil {
		return err
	}
	old, repl := *a.OldString, *a.NewString
	if old == "" {
		return errors.New("old_string is empty")
	}
	if old == repl {
		return errors.New("old_string and new_string are the same")
	}
	text := string(data)
	n := strings.Count(text, old)
	switch {
	case n == 0:
		return fmt.Errorf("old_string is not in %s", a.Path)
	case n > 1 && !a.ReplaceAll:
		return fmt.Errorf("old_string occurs %d times in %s: give more of its context, or set replace_all", n, a.Path)
	}
	if err := writeFile(a.Path, []byte(strings.ReplaceAll(text, old, repl))); err != nil {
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
