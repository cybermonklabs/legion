package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipherclient"
)

const (
	keyFile              = "key.pem"
	enrollmentFile       = "enrollment"
	enrollmentErrorFile  = "enrollment.error"
	machineSessionMarker = "machine-session"
	pendingMarker        = "enrollment.pending"
	lostKeyMarker        = "enrollment.wait"
	pendingMarkerLife    = 160 * time.Second
	defaultEnrollWait    = 20 * time.Second
	enrollPollInterval   = 100 * time.Millisecond
	identityProbeURL     = "agent-secrets:identity"
	brokerURLVar         = "AGENT_SECRETS_URL"
)

var identityDeadline = 2 * time.Second

func keyDir() string {
	if dir := os.Getenv("AGENT_SECRETS_KEY_DIR"); dir != "" {
		return dir
	}
	return filepath.Dir(helper.DefaultSocket(os.Getenv))
}

func keyDirName() string {
	switch {
	case os.Getenv("AGENT_SECRETS_KEY_DIR") != "":
		return "AGENT_SECRETS_KEY_DIR"
	case os.Getenv("XDG_RUNTIME_DIR") != "":
		return "$XDG_RUNTIME_DIR/agent-secrets (AGENT_SECRETS_KEY_DIR is unset)"
	default:
		return "/run/user/$UID/agent-secrets (AGENT_SECRETS_KEY_DIR and XDG_RUNTIME_DIR are unset)"
	}
}

func keyDirFile(name string) string { return name + " in " + keyDirName() }

func brokerBaseURL() cipheraddr.Address {
	return cipheraddr.New(cipherclient.WithoutTrailingSlashes(strings.TrimSpace(clientGetenv(brokerURLVar))))
}

func helperSocket() (sock string, named bool) {
	if sock := os.Getenv("AGENT_SECRETS_HELPER_SOCK"); sock != "" {
		return sock, true
	}
	return helper.DefaultSocket(os.Getenv), false
}

func approveURL() string {
	return cipherclient.WithoutTrailingSlashes(os.Getenv("AGENT_SECRETS_APPROVE_URL"))
}

// requestSessionVars are the variables requestSessionID reads.
var requestSessionVars = []string{"CODEX_THREAD_ID", "OMP_SESSION_ID", "ENVOY_SESSION_ID", "CLAUDE_CODE_SESSION_ID"}

func requestSessionID() string {
	codex := os.Getenv("CODEX_THREAD_ID")
	others := cmp.Or(os.Getenv("OMP_SESSION_ID"), os.Getenv("ENVOY_SESSION_ID"), os.Getenv("CLAUDE_CODE_SESSION_ID"))
	if codex != "" && (others == "" || nearestHarness("codex", "claude", "omp") == "codex") {
		return codex
	}
	return others
}

func harnessName(comm string) string {
	return strings.TrimSuffix(strings.TrimSpace(comm), ".exe")
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func freshMarker(clk clock.Clock, dir string) bool {
	info, err := os.Stat(filepath.Join(dir, pendingMarker))
	return err == nil && clk.Now().Sub(info.ModTime()) < pendingMarkerLife
}

func launcherKeyDir(clk clock.Clock, dir string) bool {
	return (exists(filepath.Join(dir, keyFile)) && !exists(filepath.Join(dir, machineSessionMarker))) || freshMarker(clk, dir)
}

func enrollWait() (time.Duration, error) {
	v := os.Getenv("AGENT_SECRETS_ENROLL_WAIT")
	if v == "" {
		return defaultEnrollWait, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, errors.New("AGENT_SECRETS_ENROLL_WAIT is not a Go duration of zero or more, such as 20s")
	}
	return d, nil
}

func awaitEnrollment(stderr io.Writer, dir string, wait time.Duration) (waited time.Duration, gaveUp bool) {
	begin := time.Now()
	deadline := begin.Add(wait)
	said := ""
	for freshMarker(clock.Real(), dir) {
		missing := missingSessionFiles(dir)
		if missing == "" {
			return 0, false
		}
		if wait > 0 {
			switch {
			case said == "":
				fmt.Fprintf(stderr, "agent-secrets: the launcher is still enrolling this process (%s holds %s); waiting up to %s for its %s\n",
					keyDirName(), pendingMarker, wait, missing)
			case missing != said:
				fmt.Fprintf(stderr, "agent-secrets: still waiting for the launcher's %s\n", missing)
			}
			said = missing
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return time.Since(begin), true
		}
		time.Sleep(min(enrollPollInterval, remaining))
	}
	return 0, false
}

func missingSessionFiles(dir string) string {
	var missing []string
	for _, name := range []string{keyFile, enrollmentFile} {
		if !exists(filepath.Join(dir, name)) {
			missing = append(missing, name)
		}
	}
	return strings.Join(missing, " and ")
}

func helperInstalled() bool {
	return exists(helper.UnitPath(homeGetenv))
}

func cmdIdentity(clk clock.Clock, args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, nil)
	flags := newFlagSet("identity", stderr)
	source := flags.Bool("source", false, "print the source of this process's broker identity a use command would take, asking the broker and the metadata server where it must")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) > 0 {
		return refuseUnexpectedArgument(stderr, "identity")
	}
	if *source {
		return identitySource(clk, stdout, stderr)
	}
	if launcherKeyDir(clk, keyDir()) {
		return 0
	}
	answer := probeHelper(clk)
	if !answer.there {
		if _, named := helperSocket(); named || helperInstalled() {
			fmt.Fprintf(stderr, "agent-secrets: helper unreachable at %s; not an agent session (the socket is absent)\n", answer.sock)
		}
		return 1
	}
	if answer.err != nil {
		fmt.Fprintf(stderr, "agent-secrets: helper unreachable at %s; not an agent session (%v)\n", answer.sock, answer.err)
		return 1
	}
	switch resp := answer.resp; {
	case resp.OK, resp.Code == helper.CodeNotEnrolled:
		return 0
	case resp.Code == helper.CodeNotASession:
		return 1
	case resp.Code == helper.CodeNoCredential:
		fmt.Fprintf(stderr, "agent-secrets: %s\n", noCredential(resp).sessionLine())
		return 1
	default:
		fmt.Fprintf(stderr, "agent-secrets: helper at %s answered %s: %s; not an agent session\n", answer.sock, resp.Code, resp.Error)
		return 1
	}
}

func identitySource(clk clock.Clock, stdout, stderr io.Writer) int {
	wait, err := enrollWait()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets identity: %v\n", err)
		return exitUsageError
	}
	dir := keyDir()
	awaitEnrollment(stderr, dir, wait)
	name, detail, err := describeSource(dir, stderr)
	if err != nil {
		reportError(stderr, "agent-secrets identity", err)
		return 1
	}
	if name == "helper" {
		fmt.Fprintf(stdout, "helper: %s%s\n", detail, helperVersionSuffix(clk, detail))
	} else {
		fmt.Fprintf(stdout, "%s: %s\n", name, detail)
		if answer := probeHelper(clk); answer.answered() {
			fmt.Fprintf(stdout, "helper: %s%s\n", answer.sock, helperVersionSuffix(clk, answer.sock))
		}
	}
	return 0
}
