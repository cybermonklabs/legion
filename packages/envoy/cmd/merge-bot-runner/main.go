// Command merge-bot-runner is one architecture's runner of the merge bot: it tests a staging push
// with Bazel on the executor service an operator's file names, from a warm checkout with the
// whole history, and answers the bot over its API (packages/envoy/README.md, "Merge bot runner").
//
//	MERGE_BOT_RUNNER_REPO          the repository it tests, owner/name (required)
//	MERGE_BOT_RUNNER_ORIGIN        the server it fetches the repository from (https://github.com)
//	MERGE_BOT_RUNNER_WORKDIR       its volume: the checkout, Bazel's output base, the runs (required)
//	MERGE_BOT_RUNNER_BAZELRC       the operator's file, which names the executor service (required)
//	MERGE_BOT_RUNNER_ARCH          x86_64 or arm64, the host's architecture (required)
//	MERGE_BOT_RUNNER_EXCLUDE_TAGS  the tags of the tests it leaves out, comma-separated
//	MERGE_BOT_RUNNER_RUN_BOUND     the time a run may take (60m)
//	MERGE_BOT_RUNNER_DETECT_BOUND  the time from a run's request in which its executor must start
//	                               its work (120s)
//	MERGE_BOT_RUNNER_LISTEN        the address of its API (:8790)
//
// It refuses to start without a readable operator's file, with an architecture that is not the
// host's, and with a checkout whose .bazelrc names a remote executor.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runnerserver"
	"github.com/sjawhar/envoy/internal/logging"
)

func main() {
	slog.SetDefault(slog.New(logging.NewCloudHandler(os.Stderr)))
	if err := run(); err != nil {
		slog.Error("merge bot runner: the runner stopped", "error", err)
		os.Exit(1)
	}
}

// settings reads the runner's settings from getenv, and the host's architecture from uname.
func settings(getenv func(string) string) (runnerserver.Settings, string, error) {
	s := runnerserver.Settings{
		Repo:    getenv("MERGE_BOT_RUNNER_REPO"),
		Origin:  cmp.Or(getenv("MERGE_BOT_RUNNER_ORIGIN"), "https://github.com"),
		Workdir: getenv("MERGE_BOT_RUNNER_WORKDIR"),
		Bazelrc: getenv("MERGE_BOT_RUNNER_BAZELRC"),
		Arch:    getenv("MERGE_BOT_RUNNER_ARCH"),
		Path:    getenv("PATH"),
	}
	for _, required := range []struct{ name, value string }{
		{"MERGE_BOT_RUNNER_REPO", s.Repo}, {"MERGE_BOT_RUNNER_WORKDIR", s.Workdir},
		{"MERGE_BOT_RUNNER_BAZELRC", s.Bazelrc}, {"MERGE_BOT_RUNNER_ARCH", s.Arch},
	} {
		if required.value == "" {
			return s, "", fmt.Errorf("%s is required", required.name)
		}
	}
	host, err := hostArch()
	if err != nil {
		return s, "", err
	}
	if s.Arch != host {
		return s, "", fmt.Errorf("MERGE_BOT_RUNNER_ARCH is %q, and this host is %s (uname -m): a runner runs its architecture's tests on a host of that architecture", s.Arch, host)
	}
	for tag := range strings.SplitSeq(getenv("MERGE_BOT_RUNNER_EXCLUDE_TAGS"), ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			s.ExcludeTags = append(s.ExcludeTags, tag)
		}
	}
	for _, bound := range []struct {
		name  string
		value *time.Duration
		fall  time.Duration
	}{{"MERGE_BOT_RUNNER_RUN_BOUND", &s.RunBound, time.Hour}, {"MERGE_BOT_RUNNER_DETECT_BOUND", &s.DetectBound, 2 * time.Minute}} {
		*bound.value = bound.fall
		if value := getenv(bound.name); value != "" {
			if *bound.value, err = time.ParseDuration(value); err != nil || *bound.value <= 0 {
				return s, "", fmt.Errorf("%s must be a positive duration, got %q", bound.name, value)
			}
		}
	}
	bazel, err := exec.LookPath("bazel")
	if err != nil {
		return s, "", fmt.Errorf("no bazel on PATH: %w", err)
	}
	s.Bazel = bazel
	return s, cmp.Or(getenv("MERGE_BOT_RUNNER_LISTEN"), ":8790"), nil
}

// hostArch is the host's architecture as uname -m names it, in the runner's words.
func hostArch() (string, error) {
	out, err := exec.Command("uname", "-m").Output()
	if err != nil {
		return "", fmt.Errorf("uname -m: %w", err)
	}
	switch machine := strings.TrimSpace(string(out)); machine {
	case "x86_64", "amd64":
		return "x86_64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	default:
		return machine, nil
	}
}

func run() error {
	s, addr, err := settings(os.Getenv)
	if err != nil {
		return err
	}
	r, err := runnerserver.Open(s)
	if err != nil {
		return err
	}
	server := &http.Server{Addr: addr, Handler: r.API(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			slog.Warn("merge bot runner: requests were still in flight when the drain's time was up", "error", err)
		}
	}()
	slog.Info("merge bot runner: the runner serves", "address", listener.Addr().String(), "arch", s.Arch, "repo", s.Repo, "workdir", s.Workdir, "exclude_tags", s.ExcludeTags)
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-drained
	// A run in flight ends now as runner_lost, its Bazel interrupted, rather than at the next start.
	r.Close()
	return nil
}
