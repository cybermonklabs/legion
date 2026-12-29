package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
)

const citationsJob = "spec-citations"

const reportPrefix = "spec-report--"

func isCloneTop(stderr io.Writer, repo string) bool {
	top, err := specgraph.GitHistory{Dir: repo}.Top()
	if err != nil {
		say(stderr, "%s: git finds no work tree there: %s", repo, err)
		return false
	}
	repoInfo, repoErr := os.Stat(repo)
	topInfo, topErr := os.Stat(top)
	if repoErr != nil || topErr != nil || !os.SameFile(repoInfo, topInfo) {
		say(stderr, "%s: is not the top of its git clone; pass the top, --repo %s", repo, top)
		return false
	}
	return true
}

type citationFault struct {
	Check  string `json:"check"`
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
}

func runCitations(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("citations", flag.ContinueOnError)
	dir := flags.String("dir", "", "the directory of spec files")
	repo := flags.String("repo", "", "the top of the git clone of the repository at the commit")
	workflow := flags.String("workflow", "", "the workflow that holds the spec-citations job")

	reportsDir := flags.String("reports", "", "the directory of the report artifacts of the run")
	needsFile := flags.String("needs", "", "toJSON(needs) of the spec-citations job")
	jsonFile := flags.String("json", "", "the file to write the faults to as JSON")
	allowEmpty := flags.Bool("allow-empty", false, "read a directory that does not exist or holds no spec file as no check to cite")
	if code, ok := parse(flags, args, stderr, "dir", "repo", "workflow", "reports", "needs"); !ok {
		return code
	}
	paths := []*string{dir, repo, workflow, reportsDir, needsFile, jsonFile}
	for _, path := range paths {
		if *path == "" {
			continue
		}
		abs, ok := absolute(stderr, *path)
		if !ok {
			return 2
		}
		*path = abs
	}
	if !isDirectory(stderr, *repo) || !isCloneTop(stderr, *repo) {
		return 2
	}

	content, err := os.ReadFile(*workflow)
	if err != nil {
		say(stderr, "%s: cannot be read: %s", *workflow, err)
		return 2
	}
	jobs, err := specgraph.ReadWorkflowJobs(content, citationsJob)
	if err != nil {
		say(stderr, "%s: %s", *workflow, err)
		return 2
	}
	ran, err := readNeeds(*needsFile, jobs.Awaited)
	if err != nil {
		say(stderr, "%s", err)
		return 2
	}
	reports, err := readReports(stderr, *reportsDir, jobs.Awaited, ran)
	if err != nil {
		say(stderr, "%s", err)
		return 2
	}

	j, err := read(stderr, *dir)
	what, empty := noSpecFile(j, err)
	switch {
	case empty && !*allowEmpty:
		say(stderr, "%s: %s, and citations reads it as no check to cite only with --allow-empty", *dir, what)
		return 2
	case empty:
		if !writeFaults(stderr, *jsonFile, nil) {
			return 2
		}
		say(stdout, "%s: %s; no check to cite", *dir, what)
		return 0
	case err != nil:
		return cannotJudge(stderr, *dir, err)
	case len(j.problems) > 0:
		j.sayProblems(stderr)
		return 2
	}

	code := specgraph.RunnerCode{
		"go":     &specgraph.GoCode{Dir: *repo},
		"models": &specgraph.ModelCode{Dir: *repo},
	}
	faults := specgraph.Citations(j.tree, specgraph.CitationInput{Code: code, Jobs: jobs, Reports: reports})
	if !writeFaults(stderr, *jsonFile, faults) {
		return 2
	}
	for _, f := range faults {
		say(stderr, "%s:%d: %s: %s", filepath.Join(*dir, f.Pos.File), f.Pos.Line, f.Check, f.Detail)
	}
	programs := 0
	for _, c := range j.tree.Checks {
		if c.Procedure == specgraph.ProcedureProgram {
			programs++
		}
	}
	if len(faults) > 0 {
		say(stdout, "%s: %s; %d refused", *dir, count(programs, "program check"), len(faults))
		return 1
	}
	say(stdout, "%s: %s; each is cited", *dir, count(programs, "program check"))
	return 0
}

func readNeeds(path string, awaited map[string]bool) (map[string]bool, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s: cannot be read: %w", path, err)
	}
	var needs map[string]struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal(content, &needs); err != nil {
		return nil, fmt.Errorf("%s: cannot be read: %w", path, err)
	}
	for _, job := range slices.Sorted(maps.Keys(awaited)) {
		if _, held := needs[job]; !held {
			return nil, fmt.Errorf("%s: holds no result of job %q, which %s waits for", path, job, citationsJob)
		}
	}
	ran := make(map[string]bool, len(needs))
	for _, job := range slices.Sorted(maps.Keys(needs)) {
		switch result := needs[job].Result; {
		case !awaited[job]:
			return nil, fmt.Errorf("%s: holds job %q, which %s does not wait for", path, job, citationsJob)
		case result == "":
			return nil, fmt.Errorf("%s: job %q has no result", path, job)
		default:
			ran[job] = result == "success" || result == "failure"
		}
	}
	return ran, nil
}

func readReports(stderr io.Writer, dir string, awaited, ran map[string]bool) ([]specgraph.JobReport, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: cannot be read: %w", dir, err)
	}
	var reports []specgraph.JobReport
	reported := map[string]bool{}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		rest, artifact := strings.CutPrefix(entry.Name(), reportPrefix)
		if !artifact || !entry.IsDir() {
			return nil, fmt.Errorf("%s: is no directory named %s<job> or %s<job>--<leg>", path, reportPrefix, reportPrefix)
		}
		job, leg, ok := reportJob(rest, awaited)
		if !ok {
			say(stderr, "warning: %s: names no job that %s waits for; passed over", path, citationsJob)
			continue
		}
		file := filepath.Join(path, "report.jsonl")
		tests, err := readReport(file)
		if err != nil {
			return nil, fmt.Errorf("%s: cannot be read: %w", file, err)
		}
		reports = append(reports, specgraph.JobReport{Job: job, Leg: leg, Ran: ran[job], HasReport: true, Tests: tests})
		reported[job] = true
	}
	for _, job := range slices.Sorted(maps.Keys(awaited)) {
		if !reported[job] {
			reports = append(reports, specgraph.JobReport{Job: job, Ran: ran[job]})
		}
	}
	return reports, nil
}

func reportJob(rest string, awaited map[string]bool) (job, leg string, ok bool) {
	for candidate := range awaited {
		if len(candidate) <= len(job) {
			continue
		}
		if rest == candidate {
			job, leg, ok = candidate, "", true
		} else if l, cut := strings.CutPrefix(rest, candidate+"--"); cut && l != "" {
			job, leg, ok = candidate, l, true
		}
	}
	return job, leg, ok
}

func readReport(path string) ([]specgraph.TestOutcome, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return specgraph.ReadGoTestJSON(f)
}

func writeFaults(stderr io.Writer, path string, faults specgraph.CitationFaults) bool {
	if path == "" {
		return true
	}
	entries := make([]citationFault, len(faults))
	for i, f := range faults {
		entries[i] = citationFault{Check: f.Check, Rule: f.Rule, Detail: f.Detail}
	}
	var content bytes.Buffer
	if printJSON(&content, stderr, path, entries) != 0 {
		return false
	}
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err == nil {
		err = os.WriteFile(path, content.Bytes(), 0o644)
	}
	if err != nil {
		say(stderr, "%s: cannot be written: %s", path, err)
		return false
	}
	return true
}
