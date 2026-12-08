package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkrunjob"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
)

// programCheck is one entry of the JSON that checks prints, in the field order Results from CI
// reads: the check's id, its test part, and its digest, which each result of the check carries.
type programCheck struct {
	ID              string `json:"id"`
	Runner          string `json:"runner"`
	Selector        string `json:"selector"`
	Job             string `json:"job"`
	ProcedureSHA256 string `json:"procedure_sha256"`
}

// runChecks is "spec-check checks --dir <dir> --job <job>", or "spec-check checks --dir <dir>
// --check-run-name <name> --workflow <file> [--caller-workflow <file>]": it prints the program
// checks whose test part names the job as one line of JSON, [] when none, and answers 0. With
// --check-run-name the job is the one checkrunjob.JobOf maps the check run's name to by the jobs of
// the workflow file the check run's job ran, which --workflow names (R5); with --caller-workflow,
// the workflow file the run entered through, a caller of ci.yaml (large-pr-lanes.yaml on a
// pull_request_review run), it is the one checkrunjob.JobOfCalled maps it to, after the name of
// that file's job that calls ci.yaml. A name that maps to no job prints [] and a line on stderr
// that says why, and answers 0 too. It answers 2 when the tree has a problem, with the problems
// on stderr, or for a directory or a workflow file it cannot read or arguments it does not take.
// A directory that does not exist is the empty tree (judgeOrEmpty), so it prints []. It writes
// the line with printJSON.
func runChecks(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("checks", flag.ContinueOnError)
	dirFlag := flags.String("dir", "", "the directory of spec files")
	job := flags.String("job", "", "the job whose program checks to print")
	checkRun := flags.String("check-run-name", "", "the name of the check run whose job's program checks to print, in place of --job")
	workflowFlag := flags.String("workflow", "", "the workflow file that the check run's job ran, with --check-run-name")
	callerFlag := flags.String("caller-workflow", "", "the workflow file the run entered through, whose job that calls ci.yaml starts the check run's name, with --check-run-name")
	if code, ok := parse(flags, args, stderr, "dir"); !ok {
		return code
	}
	if !oneJob(stderr, *job, *checkRun, *workflowFlag, *callerFlag) {
		return 2
	}
	dir, ok := absolute(stderr, *dirFlag)
	if !ok {
		return 2
	}
	var workflow string
	var jobs checkrunjob.Jobs
	var caller checkrunjob.Caller
	if *checkRun != "" {
		content, path, ok := readWorkflow(stderr, *workflowFlag)
		if !ok {
			return 2
		}
		workflow, jobs = path, checkrunjob.ReadJobs(content)
	}
	if *callerFlag != "" {
		content, _, ok := readWorkflow(stderr, *callerFlag)
		if !ok {
			return 2
		}
		caller = checkrunjob.ReadCaller(content)
	}
	j, err := judgeOrEmpty(stderr, dir)
	if err != nil {
		return cannotJudge(stderr, dir, err)
	}
	if len(j.problems) > 0 {
		j.sayProblems(stderr)
		return 2
	}
	checks := []programCheck{}
	if *checkRun != "" {
		if *callerFlag != "" {
			*job, err = checkrunjob.JobOfCalled(*checkRun, caller, jobs)
		} else {
			*job, err = checkrunjob.JobOf(*checkRun, jobs)
		}
		if err != nil {
			say(stderr, "%s: the check run %q is a run of no job of this file: %s; so no check is its job's", workflow, *checkRun, err)
			return printJSON(stdout, stderr, dir, checks)
		}
	}
	for _, c := range j.tree.Checks {
		if c.Procedure == specgraph.ProcedureProgram && c.Test != nil && c.Test.Job == *job {
			checks = append(checks, programCheck{ID: c.ID, Runner: c.Test.Runner, Selector: c.Test.Selector, Job: c.Test.Job, ProcedureSHA256: c.Digest()})
		}
	}
	return printJSON(stdout, stderr, dir, checks)
}

// readWorkflow is the content of the workflow file at path, and its absolute path, or false after
// the line that says it cannot be read (absolute), as ci-report reads one.
func readWorkflow(stderr io.Writer, path string) ([]byte, string, bool) {
	abs, ok := absolute(stderr, path)
	if !ok {
		return nil, "", false
	}
	content, err := os.ReadFile(abs)
	if err != nil {
		say(stderr, "%s: cannot be read: %s", abs, err)
		return nil, "", false
	}
	return content, abs, true
}

// oneJob reports whether the flags of checks name the job one way: --job, or --check-run-name
// with --workflow, and --caller-workflow only beside them. Where they do not, it writes the line
// that says why and the usage, as parse does for a flag left out; a run that names neither way
// reads as one with no --job.
func oneJob(stderr io.Writer, job, checkRun, workflow, caller string) bool {
	switch {
	case job != "" && (checkRun != "" || workflow != "" || caller != ""):
		say(stderr, "checks: takes --job, or --check-run-name with --workflow, and not both")
	case job == "" && checkRun == "" && workflow == "" && caller == "":
		say(stderr, "checks: --job is required")
	case checkRun == "" && workflow != "":
		say(stderr, "checks: --check-run-name is required with --workflow")
	case checkRun == "" && caller != "":
		say(stderr, "checks: --check-run-name is required with --caller-workflow")
	case checkRun != "" && workflow == "":
		say(stderr, "checks: --workflow is required with --check-run-name")
	default:
		return true
	}
	fmt.Fprintln(stderr, usage)
	return false
}
