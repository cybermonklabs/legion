package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentsession"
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

var sessionAncestry agentsession.Ancestry = agentsession.ProcessAncestry

var requestSession = newRequestSession()

func newRequestSession() func() (agentsession.Detection, error) {
	return sync.OnceValues(func() (agentsession.Detection, error) {
		codex := os.Getenv("CODEX_THREAD_ID")
		others := cmp.Or(os.Getenv("OMP_SESSION_ID"), os.Getenv("ENVOY_SESSION_ID"), os.Getenv("CLAUDE_CODE_SESSION_ID"))
		if codex != "" && (others == "" || nearestHarness("codex", "claude", "omp") == "codex") {
			return agentsession.Detection{Session: codex}, nil
		}
		return agentsession.Detection{Session: others}, nil
	})
}

func requestSessionID() string {
	d, _ := requestSession()
	return d.Session
}

func sessionRefused(prefix string, stderr io.Writer) bool {
	_, err := requestSession()
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v; nothing was sent\n", prefix, err)
	}
	return err != nil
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

type identityBindingReport struct {
	Broker   string                      `json:"broker"`
	Source   string                      `json:"source"`
	Revision string                      `json:"revision,omitempty"`
	SignIn   *cipherclient.SignInBinding `json:"sign_in,omitempty"`
}

func identityDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func brokerBinding(base cipheraddr.Address) (string, error) {
	parsed, err := url.Parse(base.Raw())
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", errors.New("the secrets broker address must be a valid HTTP or HTTPS address")
	}
	return identityDigest(base.Raw()), nil
}

func cmdIdentity(clk clock.Clock, args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, nil)
	flags := newFlagSet("identity", stderr)
	source := flags.Bool("source", false, "print the source of this process's broker identity a use command would take, asking the broker and the metadata server where it must")
	binding := flags.Bool("binding", false, "with --source, print broker and signer fingerprints as JSON")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) > 0 {
		return refuseUnexpectedArgument(stderr, "identity")
	}
	if *binding && !*source {
		fmt.Fprintln(stderr, "agent-secrets identity: --binding requires --source")
		return exitUsageError
	}
	if *source {
		return identitySource(clk, stdout, stderr, *binding)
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

func identitySource(clk clock.Clock, stdout, stderr io.Writer, binding bool) int {
	base := brokerBaseURL()
	var broker string
	if binding {
		var err error
		broker, err = brokerBinding(base)
		if err != nil {
			fmt.Fprintf(stderr, "agent-secrets identity: %v\n", err)
			return exitUsageError
		}
	}
	wait, err := enrollWait()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets identity: %v\n", err)
		return exitUsageError
	}
	dir := keyDir()
	awaitEnrollment(stderr, dir, wait)
	name, detail, err := describeSource(base, dir, stderr)
	if err != nil {
		reportError(stderr, "agent-secrets identity", err)
		return 1
	}
	if binding {
		if detail.signIn == nil && detail.revision == "" {
			switch name {
			case "helper":
				fmt.Fprintln(stderr, "agent-secrets identity: the helper did not identify its signer, wait for session registration or restart an older helper on this release")
			case "machine":
				fmt.Fprintln(stderr, "agent-secrets identity: there is no machine enrollment to bind, run `agent-secrets self` or sign in")
			default:
				fmt.Fprintln(stderr, "agent-secrets identity: the selected source did not identify its signer")
			}
			return 1
		}
		if err := json.NewEncoder(stdout).Encode(identityBindingReport{
			Broker: broker, Source: name, Revision: detail.revision, SignIn: detail.signIn,
		}); err != nil {
			return 1
		}
		return 0
	}
	if name == "helper" {
		fmt.Fprintf(stdout, "helper: %s%s\n", detail.detail, helperVersionSuffix(clk, detail.detail))
	} else {
		fmt.Fprintf(stdout, "%s: %s\n", name, detail.detail)
		if answer := probeHelper(clk); answer.answered() {
			fmt.Fprintf(stdout, "helper: %s%s\n", answer.sock, helperVersionSuffix(clk, answer.sock))
		}
	}
	return 0
}
