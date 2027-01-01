package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/eval"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type databases struct {
	mu       sync.Mutex
	admin    *pgx.Conn
	base     *url.URL
	template string
	prefix   string
	made     []string
}

func newDatabases(ctx context.Context, databaseURL string, seed *eval.Seed) (*databases, *eval.Store, error) {
	base, err := url.Parse(databaseURL)
	if err != nil || (base.Scheme != "postgres" && base.Scheme != "postgresql") {
		return nil, nil, errors.New("--database-url is no postgres:// URL")
	}
	admin, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the database server: %w", err)
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	d := &databases{admin: admin, base: base, prefix: "going_eval_" + hex.EncodeToString(suffix)}
	d.template = d.prefix + "_seed"
	if err := d.create(ctx, d.template, ""); err != nil {
		d.close(ctx, false)
		return nil, nil, err
	}
	database, err := store.Open(ctx, d.url(d.template))
	if err != nil {
		d.close(ctx, false)
		return nil, nil, fmt.Errorf("open the seed's database: %w", err)
	}
	err = database.Migrate(ctx)
	if err == nil {
		err = eval.RefuseOtherProjects(ctx, database, seed)
	}
	if err == nil {
		_, err = eval.WriteSeed(ctx, database, seed)
	}
	var baseline *eval.Store
	if err == nil {
		baseline, err = eval.ReadStore(ctx, database.Pool)
	}
	if err == nil {
		if err = eval.CanCheckWrites(ctx, database.Pool); err != nil {
			database.Pool.Close()
			d.close(ctx, false)
			return nil, nil, err
		}
	}
	database.Pool.Close()
	if err != nil {
		d.close(ctx, false)
		return nil, nil, fmt.Errorf("write the seed's database: %w", err)
	}
	return d, baseline, nil
}

func (d *databases) url(name string) string {
	u := *d.base
	u.Path, u.RawPath = "/"+name, ""
	return u.String()
}

func (d *databases) create(ctx context.Context, name, template string) error {
	statement := "create database " + pgx.Identifier{name}.Sanitize() + " strategy file_copy"
	if template != "" {
		statement += " template " + pgx.Identifier{template}.Sanitize()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := d.admin.Exec(ctx, statement); err != nil {
		return fmt.Errorf("create the database %s: %w", name, err)
	}
	d.made = append(d.made, name)
	if _, err := d.admin.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" set jit = off"); err != nil {
		return fmt.Errorf("turn JIT off on the database %s: %w", name, err)
	}
	return nil
}

func (d *databases) copyFor(ctx context.Context, label string) (string, error) {
	name := d.prefix + "_" + label
	return name, d.create(ctx, name, d.template)
}

func (d *databases) drop(ctx context.Context, name string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := d.admin.Exec(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)"); err != nil {
		return fmt.Errorf("drop the database %s: %w", name, err)
	}
	d.made = slices.DeleteFunc(d.made, func(made string) bool { return made == name })
	return nil
}

func (d *databases) keep(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.made = slices.DeleteFunc(d.made, func(made string) bool { return made == name })
}

func (d *databases) close(ctx context.Context, keep bool) {
	d.mu.Lock()
	left := slices.Clone(d.made)
	d.mu.Unlock()
	if !keep {
		for _, name := range left {
			_ = d.drop(ctx, name)
		}
	}
	_ = d.admin.Close(ctx)
}

type serverSettings struct {
	binary        string
	chatEndpoint  string
	chatModel     string
	chatKeyFile   string
	chatTokens    int
	decisionModel string
	decisionURL   string
	decisionKey   string
	certificates  string
	agentToken    string
	extraEnv      []string
	clockStart    time.Time
}

type dispatchServer struct {
	command *exec.Cmd
	origin  string
	log     *os.File
	exited  chan struct{}
}

const personHeader = "X-Dispatch-User"

// clockOffsetSetting moves the clock of a server built with test hooks, and its command bar
// agent's, by a duration. Each try's server gets the one that starts it at the seed's now, the
// moment the seed's records are dated from and the judge reads the answers at.
const clockOffsetSetting = "DISPATCH_TEST_CLOCK_OFFSET"

// healthTimeout bounds one health read of a starting server, so a server that stops serving
// before it answers fails its start rather than holding the try.
const healthTimeout = 10 * time.Second

func startServer(ctx context.Context, settings serverSettings, dir, databaseURL, envoyURL string) (*dispatchServer, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("hold a port for the server: %w", err)
	}
	socket, err := listener.(*net.TCPListener).File()
	_ = listener.Close()
	if err != nil {
		return nil, fmt.Errorf("hold a port for the server: %w", err)
	}
	defer socket.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)
	for _, sub := range []string{"home", "web", "run"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return nil, err
		}
	}
	log, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		return nil, err
	}
	command := exec.Command(settings.binary)
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(dir, "home"),
		"XDG_RUNTIME_DIR=" + filepath.Join(dir, "run"),
		"DATABASE_URL=" + databaseURL,
		"DISPATCH_AGENT_TOKEN=" + settings.agentToken,
		"DISPATCH_IDENTITY=header:" + personHeader,
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_NATS_DISABLED=1",
		"DISPATCH_LISTEN_FD=3",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + strconv.Itoa(port),
		"DISPATCH_SERVER_URL=" + origin,
		"DISPATCH_WEB_DIST=" + filepath.Join(dir, "web"),
		"ENVOY_URL=" + envoyURL,
		"DISPATCH_COMMAND_BAR_MODEL_KIND=anthropic",
		"DISPATCH_COMMAND_BAR_MODEL_ENDPOINT=" + settings.chatEndpoint,
		"DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT=" + settings.chatModel,
		"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE=" + settings.chatKeyFile,
		"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE=" + strconv.Itoa(settings.chatTokens),
		"DISPATCH_DECISION_MODEL=" + settings.decisionModel,
		"DISPATCH_DECISION_MODEL_ENDPOINT=" + settings.decisionURL,
		"DISPATCH_DECISION_MODEL_TOKEN_FILE=" + settings.decisionKey,
	}
	if settings.certificates != "" {
		command.Env = append(command.Env, "SSL_CERT_FILE="+settings.certificates)
	}
	command.Env = append(command.Env, settings.extraEnv...)
	if !settings.clockStart.IsZero() {
		command.Env = append(command.Env, clockOffsetSetting+"="+time.Until(settings.clockStart).String())
	}
	command.ExtraFiles = []*os.File{socket}
	command.Stdout, command.Stderr = log, log
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := command.Start(); err != nil {
		_ = log.Close()
		return nil, fmt.Errorf("start the server: %w", err)
	}
	_ = socket.Close()
	s := &dispatchServer{command: command, origin: origin, log: log, exited: make(chan struct{})}
	go func() {
		_ = command.Wait()
		close(s.exited)
	}()
	probe := &http.Client{Timeout: healthTimeout}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/healthz", nil)
		if err != nil {
			s.stop()
			return nil, err
		}
		if response, err := probe.Do(request); err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return s, nil
			}
		}
		select {
		case <-s.exited:
			s.stop()
			return nil, fmt.Errorf("the server exited while it started: see %s", log.Name())
		case <-ctx.Done():
			s.stop()
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			s.stop()
			return nil, fmt.Errorf("the server did not serve within 3 minutes: see %s", log.Name())
		}
	}
}

// indexWait bounds how long a try waits for its server's keyword index to take every item the seed
// queued, before the person asks.
const indexWait = 3 * time.Minute

// waitIndexed waits until search_items_queue on the try's database holds no row. The server's search
// items worker deletes each row in the transaction that writes its item to the keyword index, so an
// empty queue means a search reads the whole seed, not the part indexed so far. It fails when the
// server exits first, or when items are still queued after within.
func waitIndexed(ctx context.Context, databaseURL string, exited <-chan struct{}, within time.Duration) error {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("read whether the keyword index took the seed: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	deadline := time.Now().Add(within)
	for {
		var queued int64
		if err := conn.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queued); err != nil {
			return fmt.Errorf("read whether the keyword index took the seed: %w", err)
		}
		if queued == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the keyword index still owed %d seeded items after %s, so a search would read part of the seed", queued, within)
		}
		select {
		case <-exited:
			return fmt.Errorf("the server exited while its keyword index owed %d seeded items", queued)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// tooManyClients is the SQLSTATE of the database server refusing a connection because every
// connection slot is taken.
const tooManyClients = "SQLSTATE 53300"

// refusedConnection answers the first line of a server log where the database server refused one of
// the server's connections for want of a slot, or "" where none did. Such a try measured the shared
// database server, not the bar, so it has no result.
func refusedConnection(logPath string) (string, error) {
	file, err := os.Open(logPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		if line := scanner.Text(); strings.Contains(line, tooManyClients) {
			return line, nil
		}
	}
	return "", scanner.Err()
}

func (s *dispatchServer) stop() {
	_ = s.command.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.exited:
	case <-time.After(time.Minute):
		_ = syscall.Kill(-s.command.Process.Pid, syscall.SIGKILL)
		<-s.exited
	}
	_ = syscall.Kill(-s.command.Process.Pid, syscall.SIGKILL)
	_ = s.log.Close()
}
