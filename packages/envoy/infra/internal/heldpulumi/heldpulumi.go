// Package heldpulumi runs the Pulumi CLI for a held operation: it previews a program to a saved
// plan, answers from that plan what an apply would do to a resource, and applies that plan alone.
//
// Pulumi's update plans are experimental, and a plan's form is that of the CLI release that wrote
// it. So the package runs one release, the pulumi-cli row of .github/ci-tools.yaml at this build's
// commit, and refuses any other CLI and any other CLI's plan. The CLI writes its version with a
// leading v, in `pulumi version` and in a plan alike.
//
// Pulumi records in a stack's history whether git status showed a change in the program's checkout
// (git.dirty), and an update recorded so names no commit that holds the code it ran. So a plan is
// saved in a directory of its own, and a checkout with a change that git does not ignore is
// refused: before the first run, and after the preview, whose program can write into it.
package heldpulumi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/pulumi/pulumi/sdk/v3/go/common/apitype"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource/urn"

	"github.com/sjawhar/envoy/internal/redact"
)

// CLIVersion is the one release of the Pulumi CLI that the package runs.
const CLIVersion = "3.268.0"

// CensusCredentials is the environment variable that names the file with which a program's census
// signs in. The program that reads it is in another repository, so the two change together.
const CensusCredentials = "ENVOY_CENSUS_CREDENTIALS_FILE"

// Program is a Pulumi program and its stack, with what one held operation gives their runs.
type Program struct {
	// Dir is the program's directory, inside its git checkout.
	Dir   string
	Stack string
	// ApplierCredentials is the applier's credentials file, which only the program's census reads.
	ApplierCredentials string
	// RunInputs are the operation's own environment variables, set on its previews and applies.
	RunInputs map[string]string
	// Stdout and Stderr take what Pulumi prints, and Stderr what git prints of a failure too.
	Stdout, Stderr io.Writer
}

// Runner previews one Program.
type Runner struct {
	program Program
	cli     string
}

// New refuses a program with a missing input, a pulumi on PATH of another version than this
// build's, and a checkout that is not clean. It runs nothing on the stack. No refusal of this
// package prints a credential or a run input.
func New(ctx context.Context, program Program) (*Runner, error) {
	for _, input := range []struct{ flag, value string }{
		{"--program-dir", program.Dir},
		{"--stack", program.Stack},
		{"--applier-credentials", program.ApplierCredentials},
	} {
		if input.value == "" {
			return nil, fmt.Errorf("%s is required", input.flag)
		}
	}
	credentials, err := filepath.Abs(program.ApplierCredentials)
	if err == nil {
		_, err = os.Stat(credentials)
	}
	if err != nil {
		return nil, fmt.Errorf("--applier-credentials: %w", redact.File(err))
	}
	program.ApplierCredentials = credentials
	cli, err := exec.LookPath("pulumi")
	if err != nil {
		return nil, fmt.Errorf("find the Pulumi CLI: %w", err)
	}
	version := exec.CommandContext(ctx, cli, "version")
	version.Stderr = program.Stderr
	printed, err := version.Output()
	if err != nil {
		return nil, fmt.Errorf("pulumi version: %w", err)
	}
	if err := pinned(strings.TrimSpace(string(printed))); err != nil {
		return nil, fmt.Errorf("the pulumi on PATH: %w", err)
	}
	r := &Runner{program: program, cli: cli}
	if err := r.clean(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

func pinned(version string) error {
	if strings.TrimPrefix(version, "v") != CLIVersion {
		return fmt.Errorf("version %q, and this envoy-infra runs Pulumi %s alone", version, CLIVersion)
	}
	return nil
}

func (r *Runner) clean(ctx context.Context) error {
	status := exec.CommandContext(ctx, "git", "status", "--porcelain")
	status.Dir, status.Stderr = r.program.Dir, r.program.Stderr
	changes, err := status.Output()
	if err != nil {
		return fmt.Errorf("git status in the checkout of --program-dir: %w", err)
	}
	if len(changes) > 0 {
		return fmt.Errorf("the checkout of --program-dir has changes that git does not ignore, which Pulumi would record as git.dirty:\n%s", changes)
	}
	return nil
}

func (r *Runner) run(ctx context.Context, command string, flags ...string) error {
	args := append([]string{command, "--stack", r.program.Stack, "--non-interactive"}, flags...)
	cmd := exec.CommandContext(ctx, r.cli, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = r.program.Dir, r.program.Stdout, r.program.Stderr
	cmd.Env = cmd.Environ()
	for name, value := range r.program.RunInputs {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Env = append(cmd.Env, CensusCredentials+"="+r.program.ApplierCredentials)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pulumi %s: %w", command, err)
	}
	return nil
}

// Plan is a saved plan of a Program, which Close removes.
type Plan struct {
	runner    *Runner
	dir, file string
	saved     savedPlan
}

type savedPlan struct {
	Manifest struct {
		Version string `json:"version"`
	} `json:"manifest"`
	ResourcePlans map[urn.URN]struct {
		Steps []apitype.OpType `json:"steps"`
	} `json:"resourcePlans"`
}

// Preview previews the program, changing nothing, and saves the plan that Apply applies. When ctx
// ends it stops as Apply does.
func (r *Runner) Preview(ctx context.Context) (*Plan, error) {
	dir, err := os.MkdirTemp("", "envoy-held-plan-")
	if err != nil {
		return nil, fmt.Errorf("make the plan's directory: %w", err)
	}
	p := &Plan{runner: r, dir: dir, file: filepath.Join(dir, "plan.json")}
	if err := p.save(ctx); err != nil {
		return nil, errors.Join(err, p.Close())
	}
	return p, nil
}

func (p *Plan) save(ctx context.Context) error {
	if err := p.runner.run(ctx, "preview", "--save-plan", p.file); err != nil {
		return err
	}
	if err := p.runner.clean(ctx); err != nil {
		return err
	}
	text, err := os.ReadFile(p.file)
	if err != nil {
		return fmt.Errorf("read the saved plan: %w", err)
	}
	if err := json.Unmarshal(text, &p.saved); err != nil {
		return fmt.Errorf("read the saved plan: %w", err)
	}
	if err := pinned(p.saved.Manifest.Version); err != nil {
		return fmt.Errorf("the saved plan's manifest: %w", err)
	}
	return nil
}

// Change is what a plan does to a resource.
type Change string

const (
	// Absent is a resource that the stack does not hold once the plan is applied.
	Absent Change = "absent"
	// Kept is a resource that stays, updated in place or not at all.
	Kept Change = "kept"
	// Created is a resource that the stack does not hold yet.
	Created Change = "created"
	// Replaced is a resource whose place a new one takes.
	Replaced Change = "replaced"
)

// Change answers what the plan does to the resource of a type and a name, whichever component holds
// it. It refuses two such resources, and steps that say none of the four.
func (p *Plan) Change(typ, name string) (Change, error) {
	var steps []apitype.OpType
	found := 0
	for resource, planned := range p.saved.ResourcePlans {
		if string(resource.Type()) == typ && resource.Name() == name {
			steps, found = planned.Steps, found+1
		}
	}
	switch {
	case found == 0:
		return Absent, nil
	case found > 1:
		return "", fmt.Errorf("the plan holds %d resources of type %s named %s", found, typ, name)
	}
	change, known := changeOf(steps)
	if !known {
		return "", fmt.Errorf("the plan's steps for the %s named %s are %q, which say neither what stays nor what goes", typ, name, steps)
	}
	return change, nil
}

// changeOf is what steps, all of one resource's, come to, and false where they say none of the four.
func changeOf(steps []apitype.OpType) (Change, bool) {
	switch {
	case slices.Contains(steps, apitype.OpCreateReplacement):
		return Replaced, true
	case slices.Contains(steps, apitype.OpCreate):
		return Created, true
	case slices.Contains(steps, apitype.OpSame), slices.Contains(steps, apitype.OpUpdate):
		return Kept, true
	case slices.Contains(steps, apitype.OpDelete):
		return Absent, true
	}
	return "", false
}

// Apply applies the plan. Pulumi previews again first, and changes nothing where a step now exceeds
// the plan. It allows a step that does less, so a resource that the plan replaces can still be kept,
// and only a read of the result says that it was replaced.
//
// When ctx ends, Pulumi is interrupted and Apply waits for it: a killed update leaves its stack
// locked and what it was changing unrecorded, where an interrupted one ends its running steps and
// records them. It runs in a process group of its own, since a terminal's ^C beside that interrupt
// would be its second, which ends it at once.
func (p *Plan) Apply(ctx context.Context) error {
	return p.runner.run(ctx, "up", "--yes", "--plan", p.file)
}

// Close removes the saved plan.
func (p *Plan) Close() error { return os.RemoveAll(p.dir) }
