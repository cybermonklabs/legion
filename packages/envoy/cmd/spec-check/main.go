package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/runnerlog"
)

const usage = `usage: spec-check tree --dir <dir> [--allow-empty] [--retired <file>]
       spec-check changes --base <dir> --dir <dir>
       spec-check checks --dir <dir> --job <job>
       spec-check compare --dir <dir> --approved <approved.json> [--allow-empty]
       spec-check print --approved <approved.json> --id <id> [--id <id>...] --dir <dir>
       spec-check guard --root <dir>
       spec-check state --scenario <dir> [--json]
         (each subject of <dir>/subjects.json: commit, branch or deploy, and graph_tx with a deploy;
         a check of production or of the graph is judged only at a deploy, and one of the graph reads
         unknown there when no result read the subject's graph_tx; a run of a check of the code counts
         only at the commit that it read, and a failing example at the commit that it counts from, its
         planted_on for a program check of the code; nothing counts at another commit, and
         <dir>/ties.json holds each check's tie by commit, which says which paths a planted fault
         may change)
       spec-check citations --dir <dir> --repo <root> --workflow <file>
           --reports <dir> --needs <file> [--json <file>] [--allow-empty]`

const prefix = "spec-check: "

var subcommands = map[string]func(args []string, stdout, stderr io.Writer) int{
	"tree":      runTree,
	"changes":   runChanges,
	"checks":    runChecks,
	"compare":   runCompare,
	"print":     runPrint,
	"guard":     runGuard,
	"state":     runState,
	"citations": runCitations,
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	subcommand, ok := subcommands[args[0]]
	if !ok {
		say(stderr, "unknown subcommand %q", args[0])
		fmt.Fprintln(stderr, usage)
		return 2
	}
	out := &output{w: stdout}
	code := subcommand(args[1:], out, stderr)
	if out.err != nil {
		say(stderr, "%s: cannot write standard output: %s", args[0], out.err)
		return 2
	}
	return code
}

func say(w io.Writer, format string, args ...any) {
	runnerlog.Say(w, prefix, format, args...)
}

func counts(statements, checks, components, interfaces, terms int) string {
	return fmt.Sprintf("%s, %s, %s, %s, %s", count(statements, "statement"), count(checks, "check"),
		count(components, "component"), count(interfaces, "interface"), count(terms, "term"))
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func parse(flags *flag.FlagSet, args []string, stderr io.Writer, required ...string) (int, bool) {
	flags.SetOutput(io.Discard)
	err := flags.Parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprintln(stderr, usage)
		return 0, false
	case err != nil:
		say(stderr, "%s: %s", flags.Name(), err)
	case flags.NArg() > 0:
		say(stderr, "%s: takes no argument but its flags, got %q", flags.Name(), flags.Arg(0))
	default:
		missing := slices.IndexFunc(required, func(name string) bool { return flags.Lookup(name).Value.String() == "" })
		if missing < 0 {
			return 0, true
		}
		say(stderr, "%s: --%s is required", flags.Name(), required[missing])
	}
	fmt.Fprintln(stderr, usage)
	return 2, false
}

func absolute(stderr io.Writer, path string) (string, bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		say(stderr, "%s: cannot be read: %s", path, err)
		return "", false
	}
	return abs, true
}

func isDirectory(stderr io.Writer, path string) bool {
	switch info, err := os.Stat(path); {
	case errors.Is(err, fs.ErrNotExist):
		say(stderr, "%s: does not exist", path)
	case err != nil:
		say(stderr, "%s: cannot be read: %s", path, err)
	case !info.IsDir():
		say(stderr, "%s: is not a directory", path)
	default:
		return true
	}
	return false
}

type judged struct {
	dir      string
	tree     specgraph.Tree
	problems []specgraph.Problem
	files    int
	oversize []error
}

func judge(stderr io.Writer, dir string, o specgraph.Options) (judged, error) {
	files, err := readFiles(stderr, dir)
	if err != nil {
		return judged{dir: dir}, err
	}
	return judgeFiles(dir, files, o), nil
}

func judgeFiles(dir string, files map[string][]byte, o specgraph.Options) judged {
	j := judged{dir: dir, files: len(files)}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := notes.CheckSize(filepath.Join(dir, name), int64(len(files[name]))); err != nil {
			j.oversize = append(j.oversize, err)
		}
	}
	if len(j.oversize) > 0 {
		return j
	}
	j.tree, j.problems = specgraph.Judge(files, o)
	return j
}

func read(stderr io.Writer, dir string) (judged, error) {
	files, err := readFiles(stderr, dir)
	if err != nil {
		return judged{dir: dir}, err
	}
	tree, problems := specgraph.Parse(files)
	return judged{dir: dir, tree: tree, problems: problems, files: len(files)}, nil
}

func readFiles(stderr io.Writer, dir string) (map[string][]byte, error) {
	set, err := readSet(stderr, dir)
	return set.Files, err
}

func readSet(stderr io.Writer, dir string) (notes.Set, error) {
	root, err := os.OpenRoot(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return notes.Set{}, notes.ErrNoDirectory
	case err != nil:
		return notes.Set{}, fmt.Errorf("cannot be read: %w", err)
	}
	defer root.Close()
	set, err := notes.ReadSet(root.FS(), dir, specgraph.IsFile)
	for _, entry := range set.Rejected {
		if entry.Kind == notes.KindFile {
			say(stderr, "warning: %s: not a spec file (file): a spec file is a *.yaml file, which spec-check print writes; the importer passes over it", entry.Path)
			continue
		}
		say(stderr, "warning: %s: not a spec file (%s); the importer passes over it", entry.Path, entry.Kind)
	}
	return set, err
}

func (j judged) sayProblems(stderr io.Writer) {
	for _, p := range j.problems {
		say(stderr, "%s:%d: %s", filepath.Join(j.dir, p.Pos.File), p.Pos.Line, p.Text())
	}
}

func (j judged) counts() string {
	interfaces := 0
	for _, c := range j.tree.Components {
		if c.Interface {
			interfaces++
		}
	}
	return counts(len(j.tree.Statements), len(j.tree.Checks), len(j.tree.Components)-interfaces, interfaces, len(j.tree.Terms))
}

func cannotJudge(stderr io.Writer, dir string, err error) int {
	var refused *notes.SizeRefusal
	if errors.As(err, &refused) {
		for _, problem := range refused.Problems {
			say(stderr, "%s", problem)
		}
		return 2
	}
	say(stderr, "%s: %s", dir, err)
	return 2
}

func noSpecFile(j judged, err error) (string, bool) {
	switch {
	case errors.Is(err, notes.ErrNoDirectory):
		return "does not exist", true
	case err == nil && j.files == 0:
		return "holds no spec file", true
	}
	return "", false
}
