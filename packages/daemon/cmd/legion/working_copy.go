package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workingCopyEnv = "LEGION_WORKSPACE"

var startObservationName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func newWorkingCopyCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	var start workspace.WorkingCopyStart
	command := &cobra.Command{
		Use:   "working-copy --branch <branch> [--from <revision> | --base <branch> --merged-head <commit>]",
		Short: "Prepare a branch on origin and print the directory of its working copy",
		Args:  clicmd.NoArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if start.Branch == "" {
				return clicmd.UsageError{Err: fmt.Errorf("--branch names the branch of the working copy to make or start")}
			}
			if (start.Base == "") != (start.MergedHead == "") {
				return clicmd.UsageError{Err: fmt.Errorf("--base and --merged-head name the merge a next change starts from, and go together")}
			}
			if cmd.Flags().Changed("from") && start.Base != "" {
				return clicmd.UsageError{Err: fmt.Errorf("--from names the start of a new branch and cannot be used with --base and --merged-head")}
			}
			dir := ws.getenv(workingCopyEnv)
			if dir == "" {
				return fmt.Errorf("%s is not set, so there is no working copy to make or start; run this command in the role's own session", workingCopyEnv)
			}
			copyDir, err := workspace.TaskDir(dir, start.Branch)
			if err != nil {
				return fmt.Errorf("the working copy of %s: %w", start.Branch, err)
			}
			if copyDir != dir && start.Base != "" {
				return fmt.Errorf("--base starts the working copy of the issue's own branch for a next change, and %s is a task's branch: run this command with --branch %s alone", start.Branch, start.Branch)
			}
			path := ws.getenv("PATH")
			jj, ok := lookpath.On(path, "jj")
			if !ok {
				return fmt.Errorf("jj is not on PATH (%s), and this command runs jj", path)
			}
			git, ok := lookpath.On(path, "git")
			if !ok {
				return fmt.Errorf("git is not on PATH (%s), and the working copy of %s is made with git", path, start.Branch)
			}
			tools := map[string]string{"git": git, "jj": jj}
			budget := programbound.Of(&commandBudget)
			bounded, cancel := context.WithTimeout(cmd.Context(), budget)
			defer cancel()
			started := time.Now()
			run := func(args ...string) (string, error) {
				return workspace.RunCommand(bounded, procgroup.NoReaper, budget, started, ws.environ, dir, nil, args)
			}
			create := func(repo, ref, commit string) (bool, error) {
				gh, ok := lookpath.On(ws.getenv("PATH"), "gh")
				if !ok {
					return false, fmt.Errorf("the role's gh is not on PATH")
				}
				_, err := run(gh, "api", "-X", "POST", "repos/"+repo+"/git/refs", "-f", "ref="+ref, "-f", "sha="+commit)
				if err != nil {
					for line := range strings.SplitSeq(err.Error(), "\n") {
						if line == "gh: Reference already exists (HTTP 422)" {
							return true, err
						}
					}
				}
				return false, err
			}
			at, err := start.Prepare(run, create, tools["git"], tools["jj"], dir)
			if err != nil {
				return err
			}
			if copyDir != dir {
				if copyDir, err = makeTaskCopy(bounded, cmd, ws, budget, tools, dir, start.Branch); err != nil {
					return err
				}
				if ws.getenv(shimwire.WarmCodegraphEnv) == "1" {
					warmTaskCopy(cmd, ws, copyDir)
				}
				if file := startObservationFile(ws.getenv); file != "" {
					head, err := run(git, "-C", copyDir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
					if err == nil {
						err = keepStartObservation(file, startObservation{Branch: start.Branch, Head: strings.TrimSpace(head), ObservedAt: time.Now().UTC()})
					}
					if err != nil {
						fmt.Fprintf(cmd.ErrOrStderr(), "%s: the start of the working copy of %s is not kept: %v\n", cmd.CommandPath(), start.Branch, err)
					}
				}
			} else if start.Base != "" {
				reportWorkingCopyStart(cmd.ErrOrStderr(), dir, start.Branch, at)
			}
			fmt.Fprintln(stdout, copyDir)
			return nil
		},
	}
	command.Flags().StringVar(&start.Branch, "branch", "", "the branch of the working copy: the issue's own, or a task's")
	command.Flags().StringVar(&start.From, "from", "", "the revision for a branch missing on origin (default: origin's default branch head)")
	command.Flags().StringVar(&start.Base, "base", "", "the branch the merge this next change starts from went into")
	command.Flags().StringVar(&start.MergedHead, "merged-head", "", "the final head of that merge's pull request")
	return command
}

func makeTaskCopy(bounded context.Context, cmd *cobra.Command, ws workspaceProcess, budget time.Duration, tools map[string]string, dir, branch string) (string, error) {
	run := ws.runner(budget, tools)
	log := func(line string) { fmt.Fprintln(cmd.ErrOrStderr(), line) }
	task, err := workspace.ProvisionTask(bounded, cmd.Context(), run, dir, branch, log)
	if err != nil {
		return "", fmt.Errorf("make the working copy of %s: %w", branch, err)
	}
	return task.Dir, nil
}

func warmTaskCopy(cmd *cobra.Command, ws workspaceProcess, dir string) {
	if err := detachCodegraphBuild(dir, ws.tempDir(), []string{"worker-shim", "host", shimwire.OpWarmCodegraphPodRun, dir}); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: the CodeGraph index of %s is not built: %v\n", cmd.CommandPath(), dir, err)
	}
}

type startObservation struct {
	Branch     string    `json:"branch"`
	Head       string    `json:"head"`
	ObservedAt time.Time `json:"observedAt"`
}

func startObservationFile(getenv func(string) string) string {
	state, issue, role := getenv("LEGION_STATE_DIR"), getenv("LEGION_ISSUE"), getenv("LEGION_ROLE")
	if state == "" || !startObservationName.MatchString(issue) || !startObservationName.MatchString(role) {
		return ""
	}
	return filepath.Join(state, "start-observations", issue+"."+role+".jsonl")
}

func keepStartObservation(file string, observed startObservation) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(json.NewEncoder(out).Encode(observed), out.Close())
}

func reportWorkingCopyStart(stderr io.Writer, dir, branch string, at workspace.StartedAt) {
	if at.Moved {
		fmt.Fprintf(stderr, "The working copy %s moved from commit %s to %s, the head of %s after the merge.\n", dir, at.From, at.At, branch)
	} else {
		fmt.Fprintf(stderr, "The working copy %s is already on %s, at commit %s.\n", dir, branch, at.At)
	}
	if at.BehindBase {
		fmt.Fprintf(stderr, "Branch %s on origin holds commits that %s does not hold.\n",
			at.Base, branch)
	}
}
