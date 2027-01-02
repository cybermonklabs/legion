package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/terminationlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/tunnel"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

// podFlags are the flags of an executor in an issue pod, which reaches the central harness over
// its executor listener instead of writing a database.
type podFlags struct {
	harnessAddress         string
	harnessCAFile          string
	harnessServerName      string
	claim                  string
	generation             uint64
	podUID                 string
	brokerURL              string
	podTokenFile           string
	enrollmentDir          string
	savedDir               string
	launcherSocketDir      string
	readyzListen           string
	terminationMessagePath string
}

// podOnlyFlags mean nothing to an executor that writes its own database, so one given without
// --harness-address is a mistake the executor names.
var podOnlyFlags = []string{
	"harness-ca-file", "harness-server-name", "claim", "generation", "pod-uid", "broker-url",
	"pod-token-file", "enrollment-dir", "saved-dir", "launcher-socket-dir", "readyz-listen",
	"termination-message-path",
}

// hostOnlyFlags give an executor in a pod a database or a listener of its own, which it must not
// have: it reaches the harness only over its proven links.
var hostOnlyFlags = []string{"postgres-dsn-file", "executor-listen", "executor-token-file", "executor-url", "executor-id"}

func (p *podFlags) register(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&p.harnessAddress, "harness-address", "", "run as an issue pod's executor: reach the central harness's executor listener at this host:port over TLS 1.3, with no database of its own")
	f.StringVar(&p.harnessCAFile, "harness-ca-file", "", "the PEM bundle that verifies the harness's executor listener")
	f.StringVar(&p.harnessServerName, "harness-server-name", "", "the DNS name on the harness's executor listener's certificate")
	f.StringVar(&p.claim, "claim", "", "the claim this pod's executor serves")
	f.Uint64Var(&p.generation, "generation", 0, "the claim's generation this pod was started for")
	f.StringVar(&p.podUID, "pod-uid", "", "this pod's UID; $POD_UID when empty")
	f.StringVar(&p.brokerURL, "broker-url", "", "the secrets broker the pod's key is enrolled with, an HTTPS URL; $"+cipherclient.BrokerURLVar+" when empty")
	f.StringVar(&p.podTokenFile, "pod-token-file", "", "the pod's projected token, which enrols the pod's key; tools must not be able to read it")
	f.StringVar(&p.enrollmentDir, "enrollment-dir", "", "the directory, mode 0700, of the pod's key and its enrolment, on a pod volume so a container restart keeps them")
	f.StringVar(&p.savedDir, "saved-dir", "", "the directory of the role's task and of the reports and waits it saved for Dispatch")
	f.StringVar(&p.launcherSocketDir, "launcher-socket-dir", "", "the directory of each session's launcher socket")
	f.StringVar(&p.readyzListen, "readyz-listen", "", "serve /readyz on this address; none by default, since the pod's launcher owns the pod's readiness")
	f.StringVar(&p.terminationMessagePath, "termination-message-path", terminationlog.Path, "the container's termination message, which names each incarnation before it registers")
}

// checkExecutorMode refuses flags that do not belong to the executor's mode, whether they came
// from the command line or from --config.
func checkExecutorMode(cmd *cobra.Command, p podFlags, ef executorFlags, host map[string]string) error {
	if p.harnessAddress == "" {
		for _, name := range podOnlyFlags {
			if cmd.Flags().Changed(name) {
				return fmt.Errorf("--%s is for an issue pod's executor, which --harness-address starts", name)
			}
		}
		return nil
	}
	for _, name := range hostOnlyFlags {
		if host[name] != "" {
			return fmt.Errorf("--%s is refused with --harness-address: an issue pod's executor has no database or listener of its own", name)
		}
	}
	if ef.toolUser == "" {
		return errors.New("--tool-user is required with --harness-address: tools must not be able to read the pod's key")
	}
	return nil
}

var claimPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)

// podSetup is everything a pod executor runs with, settled from its flags. Tests build it
// directly.
type podSetup struct {
	flags        podFlags
	ef           executorFlags
	identity     *toolwrap.Identity
	tls          *tls.Config
	signer       enrolmentSigner
	agentSecrets string
	dial         func(ctx context.Context, network, address string) (net.Conn, error)
	terminate    func(incarnation uuid.UUID) error
	backoffBase  time.Duration
	backoffMax   time.Duration
	renewDelay   time.Duration
	now          func() time.Time
	// namespacesOff runs tools without their nested namespaces. Only tests set it.
	namespacesOff bool
	// listening hears the /readyz listener's address once it listens. Only tests set it.
	listening func(addr string)
}

// settlePod reads the pod's settings from its flags and its environment.
func settlePod(p podFlags, ef executorFlags, getenv func(string) string) (podSetup, error) {
	if p.podUID == "" {
		p.podUID = strings.TrimSpace(getenv("POD_UID"))
	}
	if p.brokerURL == "" {
		p.brokerURL = strings.TrimSpace(getenv(cipherclient.BrokerURLVar))
	}
	if host, port, err := net.SplitHostPort(p.harnessAddress); err != nil || host == "" || port == "" {
		return podSetup{}, fmt.Errorf("--harness-address %q is not host:port", p.harnessAddress)
	}
	switch {
	case p.harnessCAFile == "":
		return podSetup{}, errors.New("--harness-ca-file names no file: the executor verifies the harness")
	case p.harnessServerName == "":
		return podSetup{}, errors.New("--harness-server-name names no DNS name: the executor verifies the harness")
	case !claimPattern.MatchString(p.claim):
		return podSetup{}, fmt.Errorf("--claim %q is not a claim token", p.claim)
	case p.generation == 0:
		return podSetup{}, errors.New("--generation names no generation")
	case p.podUID == "":
		return podSetup{}, errors.New("--pod-uid names no pod, and $POD_UID is empty")
	case p.brokerURL == "":
		return podSetup{}, fmt.Errorf("--broker-url names no broker, and $%s is empty", cipherclient.BrokerURLVar)
	case p.podTokenFile == "":
		return podSetup{}, errors.New("--pod-token-file names no file: the pod's key enrols with the pod's projected token")
	}
	for _, dir := range []struct{ flag, path string }{
		{"enrollment-dir", p.enrollmentDir}, {"saved-dir", p.savedDir}, {"launcher-socket-dir", p.launcherSocketDir},
		{"termination-message-path", p.terminationMessagePath},
	} {
		if !filepath.IsAbs(dir.path) {
			return podSetup{}, fmt.Errorf("--%s %q is not an absolute path", dir.flag, dir.path)
		}
	}
	if _, _, err := net.SplitHostPort(p.readyzListen); p.readyzListen != "" && err != nil {
		return podSetup{}, fmt.Errorf("--readyz-listen %q is not [host]:port", p.readyzListen)
	}
	pem, err := os.ReadFile(p.harnessCAFile)
	if err != nil {
		return podSetup{}, fmt.Errorf("--harness-ca-file: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return podSetup{}, fmt.Errorf("--harness-ca-file %s holds no PEM certificate", p.harnessCAFile)
	}
	agentSecrets, err := exec.LookPath("agent-secrets")
	if err != nil {
		return podSetup{}, fmt.Errorf("the pod's key is made and renewed by agent-secrets, which is not on PATH: %w", err)
	}
	path := p.terminationMessagePath
	return podSetup{
		flags: p, ef: ef,
		tls:          &tls.Config{RootCAs: roots, ServerName: p.harnessServerName, MinVersion: tls.VersionTLS13},
		signer:       podSigner,
		agentSecrets: agentSecrets,
		terminate:    func(incarnation uuid.UUID) error { return terminationlog.Append(path, incarnation) },
		backoffBase:  time.Second,
		backoffMax:   30 * time.Second,
		renewDelay:   renewDelay,
		now:          time.Now,
	}, nil
}

// runPodExecutor runs the executor of one claim's generation in its issue pod. It enrols the pod's
// key through the harness, registers on its log link, serves the executor protocol on its serve
// link, and keeps the registration alive, until ctx ends or the registration or the executor is
// lost. It holds no database credential: the harness writes the log for it.
func runPodExecutor(ctx context.Context, s podSetup, logger *slog.Logger) error {
	p := s.flags
	id := tunnel.ExecutorID(p.claim, p.generation)
	if err := prepareEnrolmentDir(p.enrollmentDir); err != nil {
		return err
	}
	enrolment, err := openEnrolment(ctx, s.agentSecrets, p.enrollmentDir, p.podTokenFile)
	if err != nil {
		return err
	}
	key, err := loadEnrolmentKey(p.enrollmentDir)
	if err != nil {
		return err
	}
	client := &tunnel.Client{
		Address: p.harnessAddress, TLS: s.tls, Claim: p.claim, Generation: p.generation, Broker: p.brokerURL,
		Prover:    &keyProver{signer: s.signer, broker: p.brokerURL, key: key, enrolment: enrolment, now: s.now},
		Enrolment: enrolment, Dial: s.dial,
	}
	opener := tunnelOpener{client}
	link := &logLink{opener: opener}
	defer link.close()
	log := &tunnel.LogClient{HTTP: &http.Client{Transport: link}}

	ready := &readiness{}
	if p.readyzListen != "" {
		ln, err := net.Listen("tcp", p.readyzListen)
		if err != nil {
			return fmt.Errorf("--readyz-listen: %w", err)
		}
		stopReadiness := serveReadiness(ctx, ln, ready)
		defer stopReadiness()
		if s.listening != nil {
			s.listening(ln.Addr().String())
		}
	}

	lifetime, cancel := context.WithCancel(ctx)
	defer cancel()
	renewed := make(chan struct{})
	go func() {
		defer close(renewed)
		renewer{agentSecrets: s.agentSecrets, broker: p.brokerURL, dir: p.enrollmentDir, tokenFile: p.podTokenFile, delay: s.renewDelay, logger: logger}.run(lifetime, enrolment.enrolled)
	}()
	defer func() { cancel(); <-renewed }()

	if s.ef.recordDir == "" || s.ef.outputDir == "" {
		cache, err := harnessCache("executor")
		if err != nil {
			return err
		}
		s.ef.directories(cache, id)
	}
	activity, stopRelease := releaseIdleHeap(ctx, logger)
	defer stopRelease()
	cfg, err := s.ef.config(log, id, placeholderToken(), "", s.identity, logger, activity)
	if err != nil {
		return err
	}
	podExecutorConfig(&cfg, id, s.namespacesOff)
	prepared, err := executor.PrepareRegistration(ctx, cfg)
	if err != nil {
		return err
	}
	registrar := &podRegistrar{
		link: link, log: log, terminate: s.terminate, prepared: prepared, executorID: id,
		backoffBase: s.backoffBase, backoffMax: s.backoffMax, logger: logger,
	}
	credential, err := registrar.register(lifetime)
	if err != nil {
		return errors.Join(err, prepared.Close())
	}
	ex, err := prepared.New(credential)
	if err != nil {
		return errors.Join(err, prepared.Close())
	}
	defer ex.Close()
	ready.registered(ex.Lost())
	logger.Info("legion-harness executor: registered with the harness", "id", id, "incarnation", credential.Incarnation)

	handler, err := command.Handler(ex, credential.Token)
	if err != nil {
		return err
	}
	failed := make(chan error, 2)
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := serveLinks(lifetime, opener, credential.Incarnation, handler, s.backoffBase, s.backoffMax, logger); err != nil {
			failed <- err
		}
	}()
	kept := keepRegistration(lifetime, log, ex, credential, failed, logger)
	defer func() { cancel(); <-served; <-kept }()
	select {
	case <-ctx.Done():
		return nil
	case <-ex.Lost():
		return lostExecutor(s.ef.recordDir, ex.Err())
	case err := <-failed:
		return err
	}
}

// podExecutorConfig is what a pod's executor sets over the host's executor config: the URL names
// its tunnel, and each tool namespace maps the tool user, so a pod's tools get their namespaces
// although they run as a separate user. Only tests turn the namespaces off.
func podExecutorConfig(cfg *executor.Config, id string, namespacesOff bool) {
	cfg.URL = "tunnel://" + id
	cfg.ToolUserNamespaces = true
	if namespacesOff {
		cfg.EnableToolNamespaces = false
	}
}

// notDumpable keeps other processes of the pod's user from reading this process's memory or
// opening its descriptors through /proc, before it opens any credential.
func notDumpable() error {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("make the executor not dumpable: %w", err)
	}
	return nil
}
