package main

import (
	"flag"
	"io"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
)

type programCheck struct {
	ID              string `json:"id"`
	Runner          string `json:"runner"`
	Selector        string `json:"selector"`
	Job             string `json:"job"`
	ProcedureSHA256 string `json:"procedure_sha256"`
}

func runChecks(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("checks", flag.ContinueOnError)
	dirFlag := flags.String("dir", "", "the directory of spec files")
	job := flags.String("job", "", "the job whose program checks to print")
	if code, ok := parse(flags, args, stderr, "dir", "job"); !ok {
		return code
	}
	dir, ok := absolute(stderr, *dirFlag)
	if !ok {
		return 2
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
	for _, c := range j.tree.Checks {
		if c.Procedure == specgraph.ProcedureProgram && c.Test != nil && c.Test.Job == *job {
			checks = append(checks, programCheck{ID: c.ID, Runner: c.Test.Runner, Selector: c.Test.Selector, Job: c.Test.Job, ProcedureSHA256: c.Digest()})
		}
	}
	return printJSON(stdout, stderr, dir, checks)
}
