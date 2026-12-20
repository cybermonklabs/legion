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
//	MERGE_BOT_RUNNER_LISTEN        the address of its API, which only the bot reaches (:8790)
//	MERGE_BOT_RUNNER_PUBLIC_LISTEN the address of its public archive listener (:8791)
//	MERGE_BOT_RUNNER_PUBLIC_URL    the base URL the deployment routes to that listener (required)
//	MERGE_BOT_RUNNER_URL_KEY_FILE  the key that signs its archive URLs, 32 bytes or more (required)
//	MERGE_BOT_RUNNER_SPOOL_LIMIT_GIB  the spool's size above which it refuses runs (100)
//	BAZELISK_HOME                     the bazelisk home the image seeded (the image sets it)
//
//	NATS_URLS                         the bus's servers, comma-separated (required)
//	MERGE_BOT_RUNNER_NATS_TOKEN_FILE  the runner's projected service token (required)
//	MERGE_BOT_RUNNER_PROJECT_TOKEN    the Legion project token of its event subjects (required)
//
// It refuses to start without a readable operator's file or URL key, with an architecture that is
// not the host's, and with a checkout whose .bazelrc names a remote executor.
package main

import (
	"bytes"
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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/logging"
)

func main() {
	slog.SetDefault(slog.New(logging.NewCloudHandler(os.Stderr)))
	if err := run(); err != nil {
		slog.Error("merge bot runner: the runner stopped", "error", err)
		os.Exit(1)
	}
}

// addresses are the runner's two listeners: the private API and the public archive listener.
type addresses struct{ api, public string }

// settings reads the runner's settings from getenv, and the host's architecture from uname.
func settings(getenv func(string) string) (runner.Settings, addresses, error) {
	var none addresses
	s := runner.Settings{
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
		{"MERGE_BOT_RUNNER_PUBLIC_URL", getenv("MERGE_BOT_RUNNER_PUBLIC_URL")}, {"MERGE_BOT_RUNNER_URL_KEY_FILE", getenv("MERGE_BOT_RUNNER_URL_KEY_FILE")},
		{"BAZELISK_HOME", getenv("BAZELISK_HOME")},
	} {
		if required.value == "" {
			return s, none, fmt.Errorf("%s is required", required.name)
		}
	}
	s.PublicURL = getenv("MERGE_BOT_RUNNER_PUBLIC_URL")
	// The image seeds one Bazel in its bazelisk home and names it by its digest and version, so
	// the deployment sets only the home; BAZELISK_VERIFY_SHA256, which every command of a run
	// reads, is that digest, and a tree whose .bazelversion names another version is not run.
	s.BazeliskHome = getenv("BAZELISK_HOME")
	version, digest, err := runner.PinnedBazel(s.BazeliskHome)
	if err != nil {
		return s, none, err
	}
	s.BazelVersion, s.BazelDigest = version, digest
	key, err := os.ReadFile(getenv("MERGE_BOT_RUNNER_URL_KEY_FILE"))
	if err != nil {
		return s, none, fmt.Errorf("MERGE_BOT_RUNNER_URL_KEY_FILE cannot be read: %w", err)
	}
	if s.URLKey = bytes.TrimSpace(key); len(s.URLKey) < 32 {
		return s, none, fmt.Errorf("MERGE_BOT_RUNNER_URL_KEY_FILE holds %d bytes, fewer than 32", len(s.URLKey))
	}
	gib := int64(100)
	if value := getenv("MERGE_BOT_RUNNER_SPOOL_LIMIT_GIB"); value != "" {
		if gib, err = strconv.ParseInt(value, 10, 64); err != nil || gib <= 0 || gib > 1<<20 {
			return s, none, fmt.Errorf("MERGE_BOT_RUNNER_SPOOL_LIMIT_GIB must be a positive whole number of GiB, got %q", value)
		}
	}
	s.SpoolLimit = gib << 30
	host, err := hostArch()
	if err != nil {
		return s, none, err
	}
	if s.Arch != host {
		return s, none, fmt.Errorf("MERGE_BOT_RUNNER_ARCH is %q, and this host is %s (uname -m): a runner runs its architecture's tests on a host of that architecture", s.Arch, host)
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
				return s, none, fmt.Errorf("%s must be a positive duration, got %q", bound.name, value)
			}
		}
	}
	bazel, err := exec.LookPath("bazel")
	if err != nil {
		return s, none, fmt.Errorf("no bazel on PATH: %w", err)
	}
	s.Bazel = bazel
	return s, addresses{api: cmp.Or(getenv("MERGE_BOT_RUNNER_LISTEN"), ":8790"), public: cmp.Or(getenv("MERGE_BOT_RUNNER_PUBLIC_LISTEN"), ":8791")}, nil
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
	s, addrs, err := settings(os.Getenv)
	if err != nil {
		return err
	}
	events, err := eventSettings(os.Getenv)
	if err != nil {
		return err
	}
	publisher, bus, err := runner.OpenPublisher(events)
	if err != nil {
		return err
	}
	defer bus.Close()
	s.Events = publisher
	r, err := runner.Open(s)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Two listeners, each with its own handler: the public one serves the archive route alone and
	// reaches no route of the private API.
	servers := []struct {
		name, addr string
		handler    http.Handler
	}{{"api", addrs.api, r.API()}, {"public", addrs.public, r.Public()}}
	errs := make(chan error, len(servers))
	var running []*http.Server
	for _, srv := range servers {
		var listener net.Listener
		if listener, err = net.Listen("tcp", srv.addr); err != nil {
			stop()
			break
		}
		server := &http.Server{Handler: srv.handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
		running = append(running, server)
		slog.Info("merge bot runner: the runner serves", "listener", srv.name, "address", listener.Addr().String(), "arch", s.Arch, "repo", s.Repo, "workdir", s.Workdir, "exclude_tags", s.ExcludeTags)
		go func() {
			if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
				errs <- fmt.Errorf("the %s listener: %w", srv.name, err)
			}
		}()
	}
	if len(running) < len(servers) {
		err = fmt.Errorf("listen on %s: %w", servers[len(running)].addr, err)
	} else {
		select {
		case <-ctx.Done():
		case err = <-errs:
		}
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, server := range running {
		if err := server.Shutdown(shutdown); err != nil {
			slog.Warn("merge bot runner: requests were still in flight when the drain's time was up", "error", err)
		}
	}
	// A run in flight ends now as runner_lost, its Bazel interrupted, rather than at the next start.
	r.Close()
	return err
}
