package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/procgroup"
	"github.com/sjawhar/envoy/internal/testport"
)

const (
	nativePostgresVariable = "DISPATCH_MIGRATION_LOCKS_POSTGRES"
	requiredVersion        = 180007
	requiredMajor          = requiredVersion / 10000
	requiredTextSearch     = "1.5.1"
	fastStopBound          = 10 * time.Second
	immediateStopBound     = 6 * time.Second
)

var nativeSeed struct {
	once     sync.Once
	postgres *nativePostgres
	err      error
}

type clusterSnapshot struct {
	path string
}

type nativePostgres struct {
	root, output, bin, password string
	env                         []string
	seed                        *clusterSnapshot

	mu      sync.Mutex
	running map[*nativeProcess]bool
}

type nativeProcess struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
	log  string
}

type nativeCluster struct {
	postgres          *nativePostgres
	name, data, log   string
	reservation, port int
	process           *nativeProcess
	postmaster        *os.Process
}

func ownedPostgres(ctx context.Context) (*nativePostgres, error) {
	nativeSeed.once.Do(func() { nativeSeed.postgres, nativeSeed.err = newNativePostgres(ctx) })
	return nativeSeed.postgres, nativeSeed.err
}

func closeOwnedPostgres() error {
	if nativeSeed.postgres == nil {
		return nil
	}
	return nativeSeed.postgres.close()
}

func newNativePostgres(ctx context.Context) (*nativePostgres, error) {
	input, runfiles := os.Getenv(nativePostgresVariable), cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if !filepath.IsLocal(filepath.FromSlash(input)) || runfiles == "" {
		return nil, fmt.Errorf("%s=%q must name the pinned PostgreSQL server under RUNFILES_DIR or TEST_SRCDIR (%q), as the package's Bazel targets do; a shared database URL supplies no cluster of the checker's own", nativePostgresVariable, input, runfiles)
	}
	output := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if output == "" {
		return nil, errors.New("TEST_UNDECLARED_OUTPUTS_DIR must name the directory that keeps the checker's server logs after their clusters are deleted")
	}
	bin := filepath.Dir(filepath.Join(runfiles, filepath.FromSlash(input)))
	locales := filepath.Join(bin, "..", "share", "locale")
	required := []string{filepath.Join(bin, "postgres"), filepath.Join(bin, "initdb"), filepath.Join(bin, "pg_controldata")}
	for _, locale := range []string{"en_US.utf8", "C.utf8"} {
		for _, category := range []string{"LC_COLLATE", "LC_CTYPE", "LC_MESSAGES/SYS_LC_MESSAGES", "LC_MONETARY", "LC_NUMERIC", "LC_TIME"} {
			required = append(required, filepath.Join(locales, locale, filepath.FromSlash(category)))
		}
	}
	for _, path := range required {
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("the pinned PostgreSQL tree is incomplete: %w", err)
		}
	}
	root, err := os.MkdirTemp(os.Getenv("TEST_TMPDIR"), "migration-locks-clusters-")
	if err != nil {
		return nil, err
	}
	p := &nativePostgres{root: root, bin: bin, password: rand.Text(), running: map[*nativeProcess]bool{}}
	if p.output, err = os.MkdirTemp(output, "migration-locks-postgres-"); err == nil {
		err = p.initialize(ctx, locales)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("make the checker's PostgreSQL seed: %w", err), p.close())
	}
	return p, nil
}

func (p *nativePostgres) initialize(ctx context.Context, locales string) (err error) {
	localeBin := filepath.Join(p.root, "locale-bin")
	if err := os.Mkdir(localeBin, 0o700); err != nil {
		return err
	}
	syscall.ForkLock.RLock()
	err = os.WriteFile(filepath.Join(localeBin, "locale"), []byte("#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = \"-a\" ] || exit 2\nprintf '%s\\n' C C.utf8 en_US.utf8 POSIX\n"), 0o500)
	syscall.ForkLock.RUnlock()
	if err != nil {
		return err
	}
	p.env = append(os.Environ(), "LOCPATH="+locales, "TZ=UTC", "LC_ALL=C", "PATH="+localeBin+":"+os.Getenv("PATH"))
	data, passwordFile := filepath.Join(p.root, "seed"), filepath.Join(p.root, "initdb-password")
	if err := os.WriteFile(passwordFile, []byte(p.password+"\n"), 0o600); err != nil {
		return err
	}
	_, initErr := p.command(ctx, "initdb", "initdb", "-D", data, "-U", "postgres", "--pwfile="+passwordFile,
		"--auth-local=trust", "--auth-host=scram-sha-256", "-c", "scram_iterations=1", "-c", "dynamic_shared_memory_type=mmap",
		"-E", "UTF8", "--locale=en_US.utf8", "--no-sync", "--no-instructions")
	if err := errors.Join(initErr, os.Remove(passwordFile)); err != nil {
		return err
	}
	seed := &clusterSnapshot{path: data}
	s, err := p.server(seed)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.close()) }()
	var version int
	var locale, preload, textSearch string
	if err := s.admin.QueryRow(ctx, `select current_setting('server_version_num')::int,
		(select datcollate from pg_database where datname = current_database()), current_setting('shared_preload_libraries'),
		coalesce((select default_version from pg_available_extensions where name = 'pg_textsearch'), '')`).Scan(&version, &locale, &preload, &textSearch); err != nil {
		return err
	}
	if version != requiredVersion || locale != "en_US.utf8" || preload != "pg_textsearch" || textSearch != requiredTextSearch {
		return fmt.Errorf("the pinned server runs version %d with locale %q, preloads %q and offers pg_textsearch %q; want %d, en_US.utf8, pg_textsearch and %s",
			version, locale, preload, textSearch, requiredVersion, requiredTextSearch)
	}
	p.seed = seed
	return nil
}

func (p *nativePostgres) launch(ctx context.Context, logPath, program string, args ...string) (*nativeProcess, error) {
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd := exec.CommandContext(ctx, filepath.Join(p.bin, program), args...)
	cmd.Env, cmd.Stdout, cmd.Stderr = p.env, log, log
	procgroup.Prepare(cmd)
	process := &nativeProcess{cmd: cmd, done: make(chan struct{}), log: logPath}
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			started <- err
			return
		}
		p.mu.Lock()
		p.running[process] = true
		p.mu.Unlock()
		started <- nil
		if procgroup.HoldExit(cmd.Process.Pid) {
			procgroup.KillLeft(cmd.Process.Pid)
		}
		process.err = cmd.Wait()
		p.mu.Lock()
		delete(p.running, process)
		p.mu.Unlock()
		close(process.done)
	}()
	if err := <-started; err != nil {
		return nil, fmt.Errorf("start %s (its log is %s): %w", program, logPath, err)
	}
	return process, nil
}

func (p *nativePostgres) command(ctx context.Context, name, program string, args ...string) (string, error) {
	path := filepath.Join(p.output, name+".log")
	process, err := p.launch(ctx, path, program, args...)
	if err != nil {
		return "", err
	}
	<-process.done
	output, readErr := os.ReadFile(path)
	if err := errors.Join(process.err, readErr); err != nil {
		return "", fmt.Errorf("%s (its log is %s): %w\n%s", program, path, err, output)
	}
	return string(output), nil
}

func (p *nativePostgres) allocate(name string) (*nativeCluster, error) {
	reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	if err != nil {
		return nil, fmt.Errorf("reserve the port of the cluster %s: %w", name, err)
	}
	return &nativeCluster{postgres: p, name: name, reservation: reservation, port: port, log: filepath.Join(p.output, name+".log")}, nil
}

func (p *nativePostgres) close() error {
	p.mu.Lock()
	var left []*nativeProcess
	for process := range p.running {
		left = append(left, process)
	}
	p.mu.Unlock()
	var errs []error
	for _, process := range left {
		procgroup.Kill(process.cmd.Process.Pid)
		<-process.done
		errs = append(errs, fmt.Errorf("process %d was still running when its owner ended (its log is %s)", process.cmd.Process.Pid, process.log))
	}
	return errors.Join(append(errs, os.RemoveAll(p.root))...)
}

func (c *nativeCluster) address() string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(c.port))
}

func (c *nativeCluster) adminURL() *url.URL {
	return &url.URL{Scheme: "postgres", User: url.UserPassword("postgres", c.postgres.password),
		Host: c.address(), Path: "/postgres", RawQuery: "sslmode=disable"}
}

func (c *nativeCluster) fill(ctx context.Context, from *clusterSnapshot) error {
	if c.data != "" {
		return fmt.Errorf("the cluster %s already holds data", c.name)
	}
	data, err := os.MkdirTemp(c.postgres.root, c.name+"-")
	if err != nil {
		return err
	}
	c.data = data
	if err := copyCluster(ctx, from.path, data); err != nil {
		return fmt.Errorf("copy a stopped cluster into %s: %w", c.name, err)
	}
	return nil
}

func (c *nativeCluster) start(ctx context.Context, settings ...string) (version string, err error) {
	args := append([]string{"-D", c.data, "-p", strconv.Itoa(c.port),
		"-c", "listen_addresses=127.0.0.1", "-c", "unix_socket_directories=",
		"-c", "fsync=off", "-c", "full_page_writes=off", "-c", "synchronous_commit=off",
		"-c", "max_connections=1255", "-c", "max_prepared_transactions=10",
		"-c", "shared_preload_libraries=pg_textsearch", "-c", "pg_textsearch.compress_segments=off",
		"-c", "backtrace_functions=ResourceOwnerEnlarge", "-c", "log_error_verbosity=verbose"}, settings...)
	process, err := c.postgres.launch(context.WithoutCancel(ctx), c.log, "postgres", args...)
	if err != nil {
		return "", err
	}
	c.process = process
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, err := pgx.Connect(ctx, c.adminURL().String())
		if err == nil {
			err = conn.QueryRow(ctx, "select pg_catalog.current_setting('server_version')").Scan(&version)
			err = errors.Join(err, conn.Close(context.WithoutCancel(ctx)), c.findPostmaster())
			return version, err
		}
		select {
		case <-process.done:
			return "", fmt.Errorf("the server of %s ended before it answered (its log is %s): %w", c.name, c.log, errors.Join(process.err, err))
		case <-ctx.Done():
			return "", fmt.Errorf("the server of %s did not answer (its log is %s): %w", c.name, c.log, errors.Join(ctx.Err(), err))
		case <-ticker.C:
		}
	}
}

func (p *nativeProcess) endedWithin(bound time.Duration) bool {
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-p.done:
		return true
	case <-timer.C:
		return false
	}
}

func (c *nativeCluster) findPostmaster() error {
	text, err := os.ReadFile(filepath.Join(c.data, "postmaster.pid"))
	if err != nil {
		return fmt.Errorf("read the postmaster of %s: %w", c.name, err)
	}
	first, _, _ := strings.Cut(string(text), "\n")
	pid, err := strconv.Atoi(first)
	if err != nil || pid <= 1 {
		return fmt.Errorf("the postmaster file of %s names no process: %q", c.name, first)
	}
	c.postmaster, err = os.FindProcess(pid)
	return err
}

func (c *nativeCluster) stop() error {
	process := c.process
	if process == nil {
		return nil
	}
	defer func() { c.process, c.postmaster = nil, nil }()
	select {
	case <-process.done:
		return fmt.Errorf("the server of %s ended before its owner stopped it (its log is %s): %v", c.name, c.log, process.err)
	default:
	}
	if c.postmaster == nil {
		if err := c.findPostmaster(); err != nil {
			procgroup.Kill(process.cmd.Process.Pid)
			<-process.done
			return fmt.Errorf("the server of %s was killed before it named its postmaster (its log is %s): %w", c.name, c.log, err)
		}
	}
	postmaster := c.postmaster
	defer postmaster.Release()
	_ = postmaster.Signal(syscall.SIGINT)
	if process.endedWithin(fastStopBound) {
		if process.err != nil {
			return fmt.Errorf("the server of %s did not end in a clean fast shutdown (its log is %s): %w", c.name, c.log, process.err)
		}
		return nil
	}
	_ = postmaster.Signal(syscall.SIGQUIT)
	if !process.endedWithin(immediateStopBound) {
		procgroup.Kill(process.cmd.Process.Pid)
		<-process.done
	}
	return fmt.Errorf("the server of %s was still up %s after its fast shutdown began, so it was ended without one (its log is %s)", c.name, fastStopBound, c.log)
}

func (c *nativeCluster) freeze() (*clusterSnapshot, error) {
	if err := c.stop(); err != nil {
		return nil, err
	}
	control, err := c.postgres.command(context.Background(), filepath.Base(c.data)+"-control", "pg_controldata", c.data)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(strings.Split(control, "\n"), func(line string) bool {
		state, ok := strings.CutPrefix(line, "Database cluster state:")
		return ok && strings.TrimSpace(state) == "shut down"
	}) {
		return nil, fmt.Errorf("the control file of %s does not say it was shut down:\n%s", c.name, control)
	}
	snapshot := &clusterSnapshot{path: c.data}
	c.data = ""
	return snapshot, nil
}

func (c *nativeCluster) discard() error {
	err := errors.Join(c.stop(), os.RemoveAll(c.data))
	c.data = ""
	return err
}

func (c *nativeCluster) close() error {
	return errors.Join(c.discard(), syscall.Close(c.reservation))
}

func copyCluster(ctx context.Context, source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, 0o700)
		case !entry.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file", relative)
		}
		return copyClusterFile(path, target)
	})
}

func copyClusterFile(source, destination string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(output, input)
	return errors.Join(err, output.Close())
}
