//go:build linux

// Command agent-secrets-helper is the machine side of agent secrets: a per-user
// daemon (the systemd user unit `agent-secrets-helper install` writes) that keeps this machine's login
// (AGENT_SECRETS_MACHINE_FILE) and refreshes it at least daily, pins each registered agent session on this
// machine by pidfd, keeps the session's P-256 key in memory, enrolls it with the secrets broker as
// kind "session" under the machine's launcher credential, signs broker proofs for the session's
// descendants, and revokes the enrollment when the session's process exits.
//
//	agent-secrets-helper [serve]     run (the unit's ExecStart)
//	agent-secrets-helper sessions    list live sessions: pid, runtime_id, enrollment_id, state
//	agent-secrets-helper install [--url URL] [--restart-with-sessions]
//	                                 write and enable this binary's systemd user unit
//	agent-secrets-helper --version   the release this binary was built as
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
)

type config struct {
	URL             cipheraddr.Address
	Socket          string
	OperatorFile    string
	MachineFile     string
	StatePath       string
	KeyDir          string
	SignIns         cipherclient.SignInStore
	Identity        cipherclient.Source
	SignIn          *cipherclient.DeviceFlow
	Person          string
	Session         string
	IdentityKeyFile string
	LegacyStatePath string
}

func loadConfig(getenv func(string) string) (config, error) {
	home := getenv("HOME")
	cfg := config{
		URL:          cipheraddr.New(cipherclient.WithoutTrailingSlashes(getenv(cipherclient.BrokerURLVar))),
		Socket:       getenv("AGENT_SECRETS_HELPER_SOCK"),
		OperatorFile: getenv("AGENT_SECRETS_OPERATOR_FILE"),
		MachineFile:  getenv("AGENT_SECRETS_MACHINE_FILE"),
		KeyDir:       getenv("AGENT_SECRETS_KEY_DIR"),
		Person:       strings.TrimSpace(getenv(cipherclient.PersonVar)),
		Session:      cipherclient.TradeSession(getenv, ""),
	}
	cfg.SignIns = cipherclient.SignIns(getenv)
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return config{}, err
	}
	cfg.Identity = identity
	signIn, err := cipherclient.SignInFlow(getenv)
	if err != nil {
		return config{}, err
	}
	cfg.SignIn = signIn
	if cfg.Socket == "" {
		cfg.Socket = helper.DefaultSocket(getenv)
	}
	if cfg.OperatorFile == "" {
		cfg.OperatorFile = filepath.Join(home, ".config", "agent-secrets", "operator")
	}
	if cfg.MachineFile == "" {
		cfg.MachineFile = filepath.Join(home, ".config", "agent-secrets", "machine.json")
	}
	cfg.IdentityKeyFile = filepath.Join(home, ".config", "agent-secrets", "identity-key.pem")
	if cfg.KeyDir == "" {
		cfg.KeyDir = filepath.Dir(helper.DefaultSocket(getenv))
	}
	cfg.StatePath = getenv("AGENT_SECRETS_STATE_FILE")
	if cfg.StatePath == "" {
		cfg.StatePath = helper.StatePath(cfg.MachineFile)
		cfg.LegacyStatePath = helper.LegacyStatePath(cfg.Socket)
	}
	return cfg, nil
}

const usage = `usage:
  agent-secrets-helper [serve]     run the helper: listen on its socket, sign for the machine sessions
                                   registered with it, and enroll each with the broker
  agent-secrets-helper sessions    list live sessions: pid, runtime id, enrollment id, state
  agent-secrets-helper install [--url URL] [--restart-with-sessions]
                                   write this binary's systemd user unit, daemon-reload and
                                   enable it; restart a running helper only if it has no
                                   sessions, or --restart-with-sessions is given
  agent-secrets-helper --version   print the release this binary was built as

environment:
  AGENT_SECRETS_URL            the broker's base URL; serve needs it, install writes it into the unit
  AGENT_SECRETS_HELPER_SOCK    the helper's socket; install writes it into the unit when set
                               (default $XDG_RUNTIME_DIR/agent-secrets/helper.sock)
  AGENT_SECRETS_OPERATOR_FILE  a file holding the operator's Dispatch login, which a machine login
                               names as its approver; install writes it into the unit when set
                               (default ~/.config/agent-secrets/operator)
  AGENT_SECRETS_MACHINE_FILE   where the helper keeps this machine's login (its key and refresh
                               token, mode 0600), so a restart resumes it; install writes it into
                               the unit when set (default ~/.config/agent-secrets/machine.json).
                               A machine that proves an identity of its own keeps no such file;
                               it keeps the key it trades with in
                               ~/.config/agent-secrets/identity-key.pem, mode 0600
  AGENT_SECRETS_STATE_FILE     where the helper keeps its session records (mode 0600: a named
                               session's signing key is in them, so they must outlive a reboot
                               and sit beside this helper's own machine login, not in the
                               runtime directory and not at a path a second helper shares);
                               records found beside this helper's socket, where they used to
                               live, are moved here once (default: sessions.json beside
                               AGENT_SECRETS_MACHINE_FILE, so ~/.config/agent-secrets/sessions.json).
                               Beside them, the same name with .signin-boxes after it names the
                               boxes the helper enrolled under a person's sign-in, whose sign-in
                               it keeps traded until each is unenrolled; a helper that finds no
                               such record keeps the sign-in on the box traded until it leaves
  AGENT_SECRETS_MACHINE_IDENTITY
                               the identity this machine proves at the broker's token exchange:
                               kubernetes (AGENT_SECRETS_MACHINE_TOKEN_FILE), metadata
                               (AGENT_SECRETS_MACHINE_AUDIENCE), pool (both, with
                               AGENT_SECRETS_POOL_AUDIENCE and AGENT_SECRETS_POOL_ACCOUNT) or
                               github-actions (ACTIONS_ID_TOKEN_REQUEST_URL,
                               ACTIONS_ID_TOKEN_REQUEST_TOKEN and AGENT_SECRETS_MACHINE_AUDIENCE).
                               With metadata or pool the helper's launcher credential is the one
                               that exchange mints, traded again before it lapses with the key it
                               kept, and no person approves this machine; the broker mints none
                               for kubernetes or github-actions, so with either the helper has no
                               launcher credential. Unset, a person logs it in as before
  AGENT_SECRETS_KEY_DIR        where this user's session identity lives; install writes it into
                               the unit when set (default $XDG_RUNTIME_DIR/agent-secrets)
  AGENT_SECRETS_SIGNIN_DIR     where agent-secrets login keeps this user's sign-ins, which the
                               helper reads to decide whose authority each session enrols under,
                               and reads no other user's; install writes it into the unit when
                               set (default $XDG_STATE_HOME/agent-secrets/signins, which a
                               reboot keeps, where the key dir above does not)
  AGENT_SECRETS_SIGNIN_CLIENT_ID, AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE, AGENT_SECRETS_SIGNIN_ISSUER
                               the device-flow client a person signed in with, which mints their
                               next identity token; without it a sign-in on this box cannot be
                               traded and every session enrols under this machine's credential
  AGENT_SECRETS_PERSON         which of this user's sign-ins a session enrols under, where more
                               than one person has signed in here
  AGENT_SECRETS_SESSION        the session name a trade writes under, where the deployment's
                               entry fixes none

install refuses a relative path in any of these variables: the unit's helper runs elsewhere.
`

func main() {
	sub := "serve"
	if len(os.Args) > 1 {
		sub = os.Args[1]
	}
	switch sub {
	case "--version":
		fmt.Printf("agent-secrets-helper %s\n", buildversion.String())
		return
	case "-h", "-help", "--help", "help":
		fmt.Print(usage)
		return
	}
	cfg, err := loadConfig(os.Getenv)
	fatal(err)
	switch sub {
	case "serve":
		fatal(serve(cfg))
	case "sessions":
		fatal(printSessions(cfg.Socket))
	case "install":
		exe, err := os.Executable()
		fatal(err)
		fatal(install(os.Args[2:], os.Getenv, exe, os.Stdout))
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func serve(cfg config) error {
	if strings.TrimSpace(cfg.URL.Raw()) == "" {
		return errors.New("AGENT_SECRETS_URL is required (the secrets broker, e.g. https://secrets.internal.example)")
	}
	hostname, err := os.Hostname()
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	identity, identityKeyMade, err := identityClient(cfg, log)
	if err != nil {
		return err
	}
	registry := helper.NewRegistry(cfg.StatePath)
	registry.Log = log
	srv := &helper.Server{
		Registry: registry,
		Broker: &helper.Broker{URL: cfg.URL, OperatorFile: cfg.OperatorFile, MachineFile: cfg.MachineFile,
			Identity: identity, SignIns: signInAuthority(cfg, log), SignInBoxesFile: helper.SignInBoxesPath(cfg.StatePath),
			FirstOnMachine: identityKeyMade,
			HTTP:           &http.Client{Timeout: leasetime.RenewClientTimeout}, Log: log},
		Hostname: hostname,
		PeerOf:   helper.PeerOf,
		Log:      log,
		MinRenew: leasetime.HelperMinRenew,
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := os.MkdirAll(filepath.Dir(cfg.Socket), 0o700); err != nil {
		return err
	}
	lock, err := claimSocket(cfg.Socket)
	if err != nil {
		return err
	}
	defer lock.Close()
	machineLock, err := claimMachineFile(cfg.MachineFile)
	if err != nil {
		return err
	}
	defer machineLock.Close()
	if err := srv.Broker.Start(ctx); err != nil {
		return err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: cfg.Socket, Net: "unix"})
	if err != nil {
		return err
	}
	if err := os.Chmod(cfg.Socket, 0o600); err != nil {
		return err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case sig := <-signals:
			log.Warn("agent-secrets-helper stopping on a signal", "signal", sig.String(),
				"sessions", len(srv.Registry.List()), "launcher_credential", srv.Broker.HasCredential())
			stop()
		case <-ctx.Done():
		}
	}()
	migrateRecords(cfg, log)
	srv.Recover(ctx)
	go srv.SweepLoop(ctx, time.Minute)
	log.Info("agent-secrets-helper listening", "socket", cfg.Socket, "broker", cfg.URL, "version", buildversion.String())
	return srv.Serve(ctx, ln)
}

const legacyRecordsNamed = "the session records beside the socket AGENT_SECRETS_HELPER_SOCK names, where they used to live"

func migrateRecords(cfg config, log *slog.Logger) {
	if err := helper.MigrateStateFile(cfg.LegacyStatePath, cfg.StatePath); err != nil {
		log.Warn("could not move the session records to their durable path; the sessions they name enrol afresh",
			"from", legacyRecordsNamed, "to", helper.RecordsNamed, "error", redact.File(err))
	}
}

func identityClient(cfg config, log *slog.Logger) (client *cipherclient.Client, made bool, err error) {
	if cfg.Identity == nil {
		return nil, false, nil
	}
	key, made, err := helper.LoadOrMakeIdentityKey(cfg.IdentityKeyFile)
	if err != nil {
		return nil, false, err
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return nil, false, err
	}
	log.Info("this machine's identity key", "file", helper.IdentityKeyNamed, "thumbprint", thumbprint, "made", made)
	client, err = cipherclient.New(cipherclient.Config{
		BrokerURL: cfg.URL, Key: key, Subject: cfg.Identity, Session: cfg.Session,
		HTTP: cipherclient.HTTPClient(), Log: log,
	})
	return client, made, err
}

func signInAuthority(cfg config, log *slog.Logger) helper.SignIns {
	if cfg.Identity == nil || cfg.SignIn == nil {
		return nil
	}
	return &cipherclient.SignInAuthority{
		Store: cfg.SignIns, Person: cfg.Person,
		Machine: cfg.Identity, Flow: cfg.SignIn,
		BrokerURL: cfg.URL, HTTP: cipherclient.HTTPClient(), Log: log,
	}
}

func claimSocket(sock string) (*os.File, error) {
	lock, err := os.OpenFile(sock+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another agent-secrets-helper already holds %s; stop it first", sock)
		}
		return nil, fmt.Errorf("claiming %s: %w", sock, err)
	}
	if err := clearStaleSocket(sock); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func claimMachineFile(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("make the directory of %s: %w", helper.MachineFileNamed, redact.File(err))
	}
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the lock beside %s: %w", helper.MachineFileNamed, redact.File(err))
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another agent-secrets-helper already holds the machine login, %s; stop it first", helper.MachineFileNamed)
		}
		return nil, fmt.Errorf("claiming %s: %w", helper.MachineFileNamed, err)
	}
	return lock, nil
}

func clearStaleSocket(sock string) error {
	info, err := os.Lstat(sock)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case info.Mode().Type() != os.ModeSocket:
		return fmt.Errorf("%s is there and is not a unix socket (%s); move it, or set AGENT_SECRETS_HELPER_SOCK elsewhere", sock, info.Mode().Type())
	}
	conn, err := net.DialTimeout("unix", sock, time.Second)
	switch {
	case err == nil:
		_ = conn.Close()
		return fmt.Errorf("another agent-secrets-helper already answers at %s; stop it first", sock)
	case !errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("cannot tell whether a helper still listens at %s: %w", sock, err)
	}
	return os.Remove(sock)
}

func printSessions(sock string) error {
	resp, err := helper.Call(sock, helper.Request{Op: "sessions"}, 5*time.Second)
	if err != nil {
		return fmt.Errorf("agent-secrets-helper is not answering at %s: %w", sock, err)
	}
	if !resp.OK {
		return fmt.Errorf("%s: %s", resp.Code, resp.Error)
	}
	for _, s := range resp.Sessions {
		fmt.Printf("%d\t%s\t%s\t%s\n", s.PID, s.RuntimeID, s.EnrollmentID, s.State)
	}
	return nil
}

func fatal(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "agent-secrets-helper:", err)
		os.Exit(2)
	}
}
