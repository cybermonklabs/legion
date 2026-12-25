package writerhold

import (
	"github.com/sjawhar/envoy/internal/mutant"
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"

	"github.com/sjawhar/envoy/infra/internal/heldpulumi"
)

// applyForm is who makes the envoy-cluster/ apply that a held operation owes once its hold has ended.
// It is one of two forms, and an operation refuses neither and both before its hold, so a forgotten
// flag never leaves an apply undone unsaid: with --program-dir the command previews and applies the
// program itself, and with --apply-by-caller it runs no Pulumi and prints the apply it owes
// (printOwed), as where the held job's account has no right on the program.
type applyForm struct {
	programDir, stack, applierCredentials string
	byCaller                              bool
	// commit is the commit of the program that the caller's apply must run at. With --program-dir it is
	// the checkout's.
	commit string
}

const (
	programDirFlag         = "program-dir"
	stackFlag              = "stack"
	applierCredentialsFlag = "applier-credentials"
	applyByCallerFlag      = "apply-by-caller"
	commitFlag             = "commit"
)

func (f *applyForm) register(flags *flag.FlagSet) {
	flags.StringVar(&f.programDir, programDirFlag, "", "the envoy-cluster/ directory of a clean checkout, whose apply the command makes")
	flags.StringVar(&f.stack, stackFlag, "", "the stack of the apply")
	flags.StringVar(&f.applierCredentials, applierCredentialsFlag, "", "with --"+programDirFlag+", the credentials file the program's census signs in with")
	flags.BoolVar(&f.byCaller, applyByCallerFlag, false, "leave the apply to the caller, and print it")
	flags.StringVar(&f.commit, commitFlag, "", "with --"+applyByCallerFlag+", the full id of the commit the caller applies")
}

// applyFormFlags are the flags register defines, which only the command line gives.
func applyFormFlags() []string {
	return []string{programDirFlag, stackFlag, applierCredentialsFlag, applyByCallerFlag, commitFlag}
}

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// problems are the flags' usage errors.
func (f applyForm) problems() []string {
	var problems []string
	add := func(when bool, problem string) {
		if when {
			problems = append(problems, problem)
		}
	}
	switch {
	case f.byCaller == (f.programDir != "") && !(mutant.On("either-form") && !f.byCaller):
		return []string{"exactly one of --" + programDirFlag + " and --" + applyByCallerFlag + " says who makes the envoy-cluster/ apply"}
	case f.byCaller:
		add(!fullCommit.MatchString(f.commit), "--"+commitFlag+", the full id of the commit the caller applies, is required with --"+applyByCallerFlag)
		add(f.applierCredentials != "", "--"+applierCredentialsFlag+" is not taken with --"+applyByCallerFlag+", which runs no Pulumi")
	default:
		add(f.applierCredentials == "", "--"+applierCredentialsFlag+" is required with --"+programDirFlag)
		add(f.commit != "" && !mutant.On("commit-beside-checkout"), "--"+commitFlag+" is not taken with --"+programDirFlag+", whose checkout is the commit")
	}
	add(f.stack == "", "--"+stackFlag+" is required")
	return problems
}

// open checks the Pulumi CLI and the program's checkout (heldpulumi.New), which a command does before
// its hold, and runs nothing on the stack. runInputs are the operation's own variables, set on each
// preview and apply of the Runner. The Runner is nil with --apply-by-caller.
func (f applyForm) open(ctx context.Context, runInputs map[string]string, stdout, stderr io.Writer) (*heldpulumi.Runner, error) {
	if f.byCaller {
		return nil, nil
	}
	return heldpulumi.New(ctx, heldpulumi.Program{
		Dir: f.programDir, Stack: f.stack, ApplierCredentials: f.applierCredentials,
		RunInputs: runInputs, Stdout: stdout, Stderr: stderr,
	})
}

// printOwed prints the apply the caller owes, on one line: OWED apply commit=<id> stack=<stack>, then
// each of runInputs as <name>=<value>, by name.
func (f applyForm) printOwed(stdout io.Writer, runInputs map[string]string) error {
	commit := f.commit
	if mutant.On("owed-no-commit") {
		commit = ""
	}
	line := "OWED apply commit=" + commit + " stack=" + f.stack
	for _, name := range slices.Sorted(maps.Keys(runInputs)) {
		line += " " + name + "=" + runInputs[name]
	}
	_, err := fmt.Fprintln(stdout, line)
	return err
}
