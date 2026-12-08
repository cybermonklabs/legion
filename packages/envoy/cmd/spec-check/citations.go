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

// citationsJob is the job of the workflow that runs citations: the jobs it needs are the jobs whose
// reports it can read, since only they have ended when it starts.
const citationsJob = "spec-citations"

// reportPrefix starts the name of each report artifact, spec-report--<job> or
// spec-report--<job>--<leg>, a directory that holds the job's report.jsonl.
const reportPrefix = "spec-report--"

// isCloneTop is whether repo is the top of its git clone, the one directory from which citations
// reads the code: the GoCode of the repository runs go list there, where the root go.work takes
// the import paths of its modules. When it is not, it has written the one line that names the top
// that git rev-parse --show-toplevel gives (specgraph.GitHistory.Top), to pass instead, or why git
// gives none. The top named through a link is the top, since the two are one directory.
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

// citationFault is one entry of the --json file, [{"check","rule","detail"}]: a check that CI
// refuses at the commit, the rule it breaks, and a detail that begins with the rule
// (specgraph.CitationFault).
type citationFault struct {
	Check  string `json:"check"`
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
}

// runCitations is "spec-check citations --dir <dir> --repo <root> --workflow <file> --reports
// <dir> --needs <file> [--json <file>] [--allow-empty]": it
// names each program check of the spec files that CI refuses at the commit (specgraph.Citations,
// R48), and answers 1 when it names one, 0 when none, and 2 for an input it cannot read, a root
// that is not the top of its git clone (isCloneTop) or arguments it does not take. It reads no
// list of changed files and derives no tie: R48 refuses a check whose test did not run at the
// commit whatever the change holds (R8). Each answer 2
// but a --json file it cannot write comes before it writes that
// file, so a spec file that does not parse, an input it cannot read and a --needs that does not
// name exactly the jobs spec-citations needs write no --json file.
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
		// Git keeps no empty directory, so a repository with no spec file yet has no directory.
		if !writeFaults(stderr, *jsonFile, nil) {
			return 2
		}
		say(stdout, "%s: %s; no check to cite", *dir, what)
		return 0
	case err != nil:
		return cannotJudge(stderr, *dir, err)
	case len(j.problems) > 0:
		// A document that does not read into its node is missing from the tree, so a check in it would go uncited.
		j.sayProblems(stderr)
		return 2
	}

	faults := specgraph.Citations(j.tree, specgraph.CitationInput{Code: &specgraph.GoCode{Dir: *repo}, Jobs: jobs, Reports: reports})
	if !writeFaults(stderr, *jsonFile, faults) {
		return 2
	}
	for _, f := range faults {
		say(stderr, "%s:%d: %s: %s", filepath.Join(*dir, f.Pos.File), f.Pos.Line, f.Check, f.Detail)
	}
	// A check of runner models is no check Citations judges (specgraph.Citations), so the line
	// counts those apart, and says nothing of them where there are none.
	programs, models := 0, 0
	for _, c := range j.tree.Checks {
		if c.Procedure == specgraph.ProcedureProgram {
			programs++
			if c.Test != nil && c.Test.Runner == "models" {
				models++
			}
		}
	}
	counted, cited := count(programs, "program check"), "each is cited"
	if models > 0 {
		counted += fmt.Sprintf("; %d of runner models, which their job's outcomes step judges", models)
		cited = "each of the others is cited"
	}
	if len(faults) > 0 {
		say(stdout, "%s: %s; %d refused", *dir, counted, len(faults))
		return 1
	}
	say(stdout, "%s: %s; %s", *dir, counted, cited)
	return 0
}

// readNeeds reads toJSON(needs) of the citations job, {"<job>":{"result":…,"outputs":…}}, and
// answers whether each awaited job ran: its result is success or failure. The file must name
// exactly the awaited jobs, each with a result, or the workflow read is not the one that ran.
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

// readReports reads the report artifacts under dir, one directory spec-report--<job> or
// spec-report--<job>--<leg> each, with the go test -json report report.jsonl, and answers one
// JobReport for each leg of an awaited job that left one, and one with no report for each awaited
// job that left none. A directory that does not exist holds no report: download-artifact makes none
// when no artifact matches. A report of a job that the citations job does not wait for is passed
// over with a warning, since that job may still be running.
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

// reportJob is the awaited job and the leg that the rest of an artifact's name, after
// spec-report--, names: "<job>" or "<job>--<leg>", the longest job that fits; ok is false when it
// names none.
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

// readReport reads one go test -json report.
func readReport(path string) ([]specgraph.TestOutcome, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return specgraph.ReadGoTestJSON(f)
}

// writeFaults writes the faults to path as one line of JSON with printJSON, [] for none, making its
// directory, and answers whether it could; with no path it writes nothing.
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
