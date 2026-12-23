// Command merge-groups splits approved pull requests into rounds that merge cleanly together, for
// a merge train that tests a group together and resolves no merge conflict. It runs
// internal/dispatch/mergebot/cleangroups against a local clone and pushes nothing.
//
// Usage:
//
//	merge-groups --repo <clone> --base <commit> [--main <commit>] [--default-branch <name>]
//	             --candidates <file> --open <file> [--first <n>[,<n>...]] [--landed <file>]
//	             [--migrations <pattern>] [--workers <n>]
//
// --base is the commit the rounds land on. --main defaults to --base; give the default branch's
// tip explicitly when --base is a synthetic chain. A --base that lacks --main but holds a commit
// with its tree, as a chain does once the default branch has taken its tested group's squashes,
// is bridged: the plan's bridge is a commit of --base's tree on the parents --base and --main,
// which round 1's chain stands on. --default-branch defaults to main.
// --candidates is a JSON array of the ready pull requests, - for standard input:
//
//	[{"number": 11806, "head": "<40 hex>", "rank": 1, "required": true, "after": [11349],
//	  "hold": "<reason>", "base_branch": "main", "head_branch": "<branch>"}]
//
// A missing rank is the candidate's place in the file. Mark required candidates in JSON or
// list their numbers with --first. A candidate whose base branch is another candidate's head
// branch is a layer of a stack on it. --open takes the JSON array from
// `gh pr list --json number,headRefOid`. --landed takes a JSON array of chain links
// (number, head, head_branch, commit) for the pull requests already squashed into the base.
// Each approved head and each landed squash commit must be in the clone.
// --migrations sets the pattern for a migration path; capture the directory and then the stamp.
//
// It prints the plan as JSON on standard output, a summary on standard error, and writes round 1's
// chain of commits into the clone, whose head the plan names. Exit statuses: 0 a plan printed, 1
// git or the plan failed, 2 the arguments or the input are wrong.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/cleangroups"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// usageError is an error of the arguments or the input, exit status 2.
type usageError struct{ error }

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	err := plan(ctx, args, stdin, stdout, stderr)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return 0
	}
	fmt.Fprintln(stderr, "merge-groups:", err)
	var usage usageError
	if errors.As(err, &usage) {
		return 2
	}
	return 1
}

func plan(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("merge-groups", flag.ContinueOnError)
	flags.SetOutput(stderr)
	repoDir := flags.String("repo", ".", "the local clone")
	base := flags.String("base", "", "the commit the rounds land on")
	mainRev := flags.String("main", "", "the default branch's tip, which --base must contain, or hold a commit with the same tree (default --base)")
	defaultBranch := flags.String("default-branch", "main", "the default branch's name")
	candidatesPath := flags.String("candidates", "", "the JSON file of the candidates, - for standard input")
	openPath := flags.String("open", "", "the JSON file of the open pull requests' heads, as gh pr list --json number,headRefOid prints it")
	landedPath := flags.String("landed", "", "the JSON file of chain links already squashed into the base (number, head, head_branch, commit)")
	migrations := flags.String("migrations", cleangroups.DefaultMigrations.String(), "the pattern of a migration file's path: directory, then stamp")
	workers := flags.Int("workers", runtime.NumCPU(), "how many probes run at once")
	var first []int
	flags.Func("first", "comma-separated pull request numbers required in round 1", func(value string) error {
		for field := range strings.SplitSeq(value, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(field))
			if err != nil || n <= 0 {
				return fmt.Errorf("%q is not a positive pull request number", field)
			}
			first = append(first, n)
		}
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{err}
	}
	switch {
	case flags.NArg() > 0:
		return usageError{fmt.Errorf("unexpected arguments %q", flags.Args())}
	case *base == "":
		return usageError{errors.New("--base is required")}
	case *candidatesPath == "" || *openPath == "":
		return usageError{errors.New("--candidates and --open are both required")}
	case *candidatesPath == "-" && *openPath == "-":
		return usageError{errors.New("--candidates and --open cannot both read standard input")}
	case *landedPath == "-":
		return usageError{errors.New("--landed needs a file, not standard input")}
	case *workers < 1:
		return usageError{fmt.Errorf("--workers is %d, not at least 1", *workers)}
	}
	if *mainRev == "" {
		mainRev = base
	}
	pattern, err := regexp.Compile(*migrations)
	if err != nil {
		return usageError{fmt.Errorf("--migrations: %w", err)}
	}
	candidatesData, err := readInput(*candidatesPath, stdin)
	if err != nil {
		return usageError{err}
	}
	candidates, err := parseCandidates(candidatesData)
	if err != nil {
		return usageError{fmt.Errorf("--candidates: %w", err)}
	}
	if len(first) > 0 {
		index := make(map[int]int, len(candidates))
		for i, c := range candidates {
			index[c.Number] = i
		}
		for _, n := range first {
			i, ok := index[n]
			if !ok {
				return usageError{fmt.Errorf("--first: #%d is not a candidate", n)}
			}
			candidates[i].Required = true
		}
	}
	openData, err := readInput(*openPath, stdin)
	if err != nil {
		return usageError{err}
	}
	open, err := parseOpen(openData)
	if err != nil {
		return usageError{fmt.Errorf("--open: %w", err)}
	}
	var landed []cleangroups.Landed
	if *landedPath != "" {
		data, err := os.ReadFile(*landedPath)
		if err != nil {
			return usageError{fmt.Errorf("--landed: %w", err)}
		}
		landed, err = parseLanded(data)
		if err != nil {
			return usageError{fmt.Errorf("--landed: %w", err)}
		}
	}

	repo, err := cleangroups.OpenRepository(ctx, *repoDir)
	if err != nil {
		return usageError{err}
	}
	defer repo.Close()
	in := cleangroups.Input{DefaultBranch: *defaultBranch, Candidates: candidates, Open: open, Landed: landed}
	if in.Base, err = repo.Resolve(ctx, *base); err != nil {
		return usageError{err}
	}
	if in.Main, err = repo.Resolve(ctx, *mainRev); err != nil {
		return usageError{err}
	}
	heads := make([]string, 0, len(candidates)+2*len(landed))
	for _, c := range candidates {
		heads = append(heads, c.Head)
	}
	for _, l := range landed {
		heads = append(heads, l.Head, l.Commit)
	}
	missing, err := repo.Missing(ctx, heads)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		var lines []string
		describe := func(number int, head string) {
			if slices.Contains(missing, head) {
				lines = append(lines, fmt.Sprintf("#%d's head %s (git fetch origin pull/%d/head)", number, head, number))
			}
		}
		for _, c := range candidates {
			describe(c.Number, c.Head)
		}
		for _, l := range landed {
			describe(l.Number, l.Head)
			if slices.Contains(missing, l.Commit) {
				lines = append(lines, fmt.Sprintf("#%d's squash commit %s from the earlier chain", l.Number, l.Commit))
			}
		}
		return usageError{fmt.Errorf("the clone holds no commit of %s", strings.Join(lines, ", "))}
	}

	grouping, err := cleangroups.Plan(ctx, repo, in, cleangroups.Options{Workers: *workers, Migrations: pattern})
	if err != nil {
		var refused *cleangroups.InputError
		if errors.As(err, &refused) {
			return usageError{err}
		}
		return err
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(grouping); err != nil {
		return err
	}
	summarize(stderr, grouping)
	return nil
}

func readInput(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(stdin)
	}
	return os.ReadFile(path)
}

// parseCandidates reads the candidates file, refusing a field it does not know, a head that is no
// whole commit id and text after the array, which would drop the candidates it lists unread. A
// candidate without a rank takes its place in the file.
func parseCandidates(data []byte) ([]cleangroups.Candidate, error) {
	var rows []struct {
		Number     int    `json:"number"`
		Head       string `json:"head"`
		Rank       *int   `json:"rank"`
		Required   bool   `json:"required"`
		After      []int  `json:"after"`
		Hold       string `json:"hold"`
		BaseBranch string `json:"base_branch"`
		HeadBranch string `json:"head_branch"`
	}
	if err := decodeRows(data, &rows); err != nil {
		return nil, err
	}
	candidates := make([]cleangroups.Candidate, len(rows))
	for k, row := range rows {
		if !commitid.Valid(row.Head) {
			return nil, fmt.Errorf("#%d's head %q is not %s", row.Number, row.Head, commitid.Words)
		}
		rank := k + 1
		if row.Rank != nil {
			rank = *row.Rank
		}
		candidates[k] = cleangroups.Candidate{Number: row.Number, Head: row.Head, Rank: rank, Required: row.Required, After: row.After,
			Hold: row.Hold, BaseBranch: row.BaseBranch, HeadBranch: row.HeadBranch}
	}
	return candidates, nil
}

func parseLanded(data []byte) ([]cleangroups.Landed, error) {
	var rows []cleangroups.Landed
	if err := decodeRows(data, &rows); err != nil {
		return nil, err
	}
	for _, row := range rows {
		if !commitid.Valid(row.Head) {
			return nil, fmt.Errorf("#%d's head %q is not %s", row.Number, row.Head, commitid.Words)
		}
		if !commitid.Valid(row.Commit) {
			return nil, fmt.Errorf("#%d's squash commit %q is not %s", row.Number, row.Commit, commitid.Words)
		}
	}
	return rows, nil
}

func decodeRows[T any](data []byte, rows *[]T) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(rows); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("text follows the JSON array")
	}
	if *rows == nil {
		return errors.New("expected a JSON array")
	}
	return nil
}

// parseOpen reads gh pr list's JSON of numbers and heads, refusing a number listed twice.
func parseOpen(data []byte) (map[int]string, error) {
	var rows []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, errors.New("expected a JSON array")
	}
	open := make(map[int]string, len(rows))
	for _, row := range rows {
		if !commitid.Valid(row.HeadRefOid) {
			return nil, fmt.Errorf("#%d's headRefOid %q is not %s", row.Number, row.HeadRefOid, commitid.Words)
		}
		if _, ok := open[row.Number]; ok {
			return nil, fmt.Errorf("#%d is listed twice", row.Number)
		}
		open[row.Number] = row.HeadRefOid
	}
	return open, nil
}

// summarize writes the plan in short for a person.
func summarize(w io.Writer, g cleangroups.Grouping) {
	riding := 0
	for _, round := range g.Rounds {
		riding += len(round.Members)
	}
	fmt.Fprintf(w, "base %s, main %s: %d candidates, %d in a round\n", short(g.Base), short(g.Main), len(g.Candidates), riding)
	if b := g.Bridge; b != nil {
		fmt.Fprintf(w, "bridge %s: main merged into %s, whose commit %s has main's tree\n", b.Commit, short(b.From), short(b.Match))
	}
	fmt.Fprintf(w, "%d of %d pairs merged, %d conflict\n", g.Pairs.Probed, g.Pairs.Total, len(g.Edges))
	for _, round := range g.Rounds {
		line := fmt.Sprintf("round %d: %s", round.Round, numbers(round.Members))
		if round.Round == 1 {
			line += fmt.Sprintf(" (chain head %s, tree %s)", g.Chain.Head, g.Chain.Tree)
		}
		fmt.Fprintln(w, line)
		if round.Approximate != "" {
			fmt.Fprintf(w, "  approximate: %s\n", round.Approximate)
		}
		if len(round.UnmetRequired) > 0 {
			fmt.Fprintf(w, "  required but unavailable: %s\n", numbers(round.UnmetRequired))
		}
		for _, r := range round.Renumbers {
			from := "the base"
			if r.NewestFrom != 0 {
				from = fmt.Sprintf("#%d", r.NewestFrom)
			}
			fmt.Fprintf(w, "  #%d: renumber %s in %s: not above %s, from %s\n", r.Number, strings.Join(r.Stamps, ", "), r.Directory, r.Newest, from)
		}
	}
	if len(g.Repaired) > 0 {
		fmt.Fprintf(w, "added to round 1 after the choice: %s\n", numbers(g.Repaired))
	}
	for _, m := range g.Moved {
		fmt.Fprintf(w, "moved out of round 1: #%d: %s\n", m.Number, m.Reason)
	}
	for _, s := range g.Candidates {
		if s.Class != cleangroups.ClassRound1 {
			fmt.Fprintf(w, "#%d %s (%s): %s\n", s.Number, s.Class, s.Do, s.Reason)
		}
	}
}

func numbers(list []int) string {
	words := make([]string, len(list))
	for k, n := range list {
		words[k] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(words, " ")
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
