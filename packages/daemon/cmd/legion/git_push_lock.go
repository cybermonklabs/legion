package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const (
	pushLockReadBudget = 10 * time.Second
	pushLockFirstWait  = 500 * time.Millisecond
	pushLockUnread     = "legion git: refused: Dispatch did not answer the push-lock read; push again later\n"
)

var (
	pushOwnerName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	pushRepoName  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

type pushLock struct {
	Repository    string `json:"repository"`
	Ref           string `json:"ref"`
	Issue         string `json:"issue"`
	Task          string `json:"task"`
	Attempt       string `json:"attempt"`
	Check         string `json:"check"`
	SourceAttempt string `json:"source_attempt"`
	CallerHolds   bool   `json:"caller_holds"`
}

type pushDestination struct {
	repository string
	refs       []string
}

func judgePush(git string, gitArgs []string, sub int, env []string, stderr io.Writer) (status int, runs bool) {
	if slices.ContainsFunc(gitArgs[sub+1:], func(arg string) bool { return arg == "--help" || arg == "-h" }) {
		return 0, true
	}
	destinations, status, err := pushDestinations(git, gitArgs, sub, env)
	if err != nil {
		fmt.Fprintf(stderr, "legion git: %v\n", err)
		return status, false
	}
	var refused []pushLock
	for _, destination := range destinations {
		locks, err := readPushLocks(destination)
		if err != nil {
			fmt.Fprint(stderr, pushLockUnread)
			fmt.Fprintf(stderr, "legion git: the last read of the push locks of %s: %v\n", destination.repository, err)
			return 1, false
		}
		for _, lock := range locks {
			if !lock.CallerHolds && strings.EqualFold(lock.Repository, destination.repository) && slices.Contains(destination.refs, lock.Ref) {
				refused = append(refused, lock)
			}
		}
	}
	for _, lock := range refused {
		fmt.Fprintf(stderr, "legion git: refused: the CI fix %s (task %s of %s, failed check %s) holds %s of %s; until the fix reports, only that fix's agent pushes to it\n",
			lock.Attempt, lock.Task, lock.Issue, lock.Check, lock.Ref, lock.Repository)
	}
	if len(refused) > 0 {
		return 1, false
	}
	return 0, true
}

func pushDestinations(git string, gitArgs []string, sub int, env []string) ([]pushDestination, int, error) {
	dry, parse := []string{"--dry-run", "--porcelain"}, parsePushDestinations
	if gitArgs[sub] == "send-pack" {
		remote := pushRepository(sendPackRemote(gitArgs[sub+1:]))
		dry, parse = []string{"--dry-run", "--helper-status"}, func(status string) []pushDestination { return parseSendPackStatus(status, remote) }
	}
	args := slices.Concat(gitArgs[:sub+1], dry, gitArgs[sub+1:])
	cmd := exec.Command(git, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return nil, 1, fmt.Errorf("run %s to read where the push goes: %w", git, err)
	}
	destinations := parse(stdout.String())
	if err != nil && len(destinations) == 0 {
		return nil, exit.ExitCode(), fmt.Errorf("git could not say where the push goes, so it does not run:\n%s", strings.TrimSuffix(stderr.String(), "\n"))
	}
	return destinations, 0, nil
}

func sendPackRemote(args []string) string {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--":
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		case arg == "--receive-pack" || arg == "--exec" || arg == "--push-option" || arg == "-o":
			i++
		case strings.HasPrefix(arg, "-"):
		default:
			return arg
		}
	}
	return ""
}

func parseSendPackStatus(status, remote string) []pushDestination {
	destination := pushDestination{repository: remote}
	for line := range strings.SplitSeq(status, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "ok" {
			destination.refs = append(destination.refs, fields[1])
		}
	}
	if destination.repository == "" || len(destination.refs) == 0 {
		return nil
	}
	return []pushDestination{destination}
}

func parsePushDestinations(porcelain string) []pushDestination {
	var destinations []pushDestination
	for line := range strings.SplitSeq(porcelain, "\n") {
		if target, ok := strings.CutPrefix(line, "To "); ok {
			destinations = append(destinations, pushDestination{repository: pushRepository(target)})
			continue
		}
		fields := strings.Split(line, "\t")
		if len(destinations) == 0 || len(fields) < 3 || len(fields[0]) != 1 || fields[0] == "=" || fields[0] == "!" {
			continue
		}
		_, ref, ok := strings.Cut(fields[1], ":")
		if ok && ref != "" {
			last := &destinations[len(destinations)-1]
			last.refs = append(last.refs, ref)
		}
	}
	return slices.DeleteFunc(destinations, func(destination pushDestination) bool {
		return destination.repository == "" || len(destination.refs) == 0
	})
}

func pushRepository(target string) string {
	parts := strings.FieldsFunc(target, func(r rune) bool { return r == '/' || r == ':' })
	if len(parts) < 2 {
		return ""
	}
	owner, name := parts[len(parts)-2], strings.TrimSuffix(parts[len(parts)-1], ".git")
	if !pushOwnerName.MatchString(owner) || !pushRepoName.MatchString(name) || name == "." || name == ".." {
		return ""
	}
	return strings.ToLower(owner + "/" + name)
}

func readPushLocks(destination pushDestination) ([]pushLock, error) {
	ctx, cancel := context.WithTimeout(context.Background(), pushLockReadBudget)
	defer cancel()
	path := "/api/v2/push-locks?" + url.Values{"repository": {destination.repository}, "ref": destination.refs}.Encode()
	wait := pushLockFirstWait
	for {
		locks, err := readPushLocksOnce(ctx, path)
		if err == nil {
			return locks, nil
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(wait):
		}
		wait *= 2
	}
}

func readPushLocksOnce(ctx context.Context, path string) ([]pushLock, error) {
	cmd := exec.CommandContext(ctx, "dispatch", "api", "--path", path)
	cmd.Env = os.Environ()
	procgroup.Configure(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := procgroup.Run(cmd, procgroup.NoReaper); err != nil {
		return nil, procgroup.Said(err, strings.TrimSpace(stderr.String()))
	}
	var answer struct {
		Locks *[]pushLock `json:"locks"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil || answer.Locks == nil {
		return nil, fmt.Errorf("dispatch api answered no list of locks: %q", strings.TrimSpace(stdout.String()))
	}
	return *answer.Locks, nil
}
