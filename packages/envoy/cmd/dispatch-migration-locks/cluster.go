package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/procgroup"
	"github.com/sjawhar/envoy/internal/testtmp"
)

const (
	applicationDatabase = "dispatch_migrations"
	applyingRole        = "migration_applier"
	administrator       = "postgres"
)

const (
	pollInterval = 10 * time.Millisecond
	stopBound    = 5 * time.Second
)

type postgres struct {
	bin     string
	env     []string
	scratch string
	sockets string
	logs    string
	seed    string
	made    int
}

func newPostgres(ctx context.Context, server, logs string) (p *postgres, err error) {
	if logs == "" {
		return nil, errors.New("name a directory that keeps the PostgreSQL logs after their clusters are deleted")
	}
	bin := filepath.Dir(server)
	locales := filepath.Join(bin, "..", "share", "locale")
	for _, needed := range []string{server, filepath.Join(bin, "initdb"), filepath.Join(locales, "en_US.utf8", "LC_COLLATE")} {
		if _, err := os.Stat(needed); err != nil {
			return nil, fmt.Errorf("the pinned PostgreSQL tree is incomplete: %w", err)
		}
	}
	p = &postgres{bin: bin}
	defer func() {
		if err != nil {
			err = errors.Join(err, p.close())
			p = nil
		}
	}()
	if p.logs, err = os.MkdirTemp(logs, "migration-locks-postgres-"); err != nil {
		return p, err
	}
	if p.scratch, err = os.MkdirTemp(cmp.Or(os.Getenv("TEST_TMPDIR"), os.TempDir()), "migration-locks-clusters-"); err != nil {
		return p, err
	}
	placed, err := testtmp.Place("c9999/.s.PGSQL.5432")
	if err != nil {
		return p, err
	}
	p.sockets = placed.Dir
	if err := p.prepareLocales(locales); err != nil {
		return p, err
	}
	p.seed = filepath.Join(p.scratch, "seed")
	if err := p.initialize(ctx); err != nil {
		return p, fmt.Errorf("make the seed cluster (its logs are in %s): %w", p.logs, err)
	}
	return p, nil
}

func (p *postgres) prepareLocales(locales string) error {
	programs := filepath.Join(p.scratch, "bin")
	if err := os.Mkdir(programs, 0o700); err != nil {
		return err
	}
	const list = "#!/bin/sh\nprintf '%s\\n' C C.utf8 en_US.utf8 POSIX\n"
	if err := os.WriteFile(filepath.Join(programs, "locale"), []byte(list), 0o500); err != nil {
		return err
	}
	p.env = append(os.Environ(), "LOCPATH="+locales, "TZ=UTC", "PATH="+programs+string(os.PathListSeparator)+os.Getenv("PATH"))
	return nil
}

func (p *postgres) initialize(ctx context.Context) error {
	initdb, err := p.launch(ctx, "initdb", "initdb", "-D", p.seed, "-U", administrator, "--auth=trust", "-E", "UTF8", "--locale=en_US.utf8",
		"-c", "dynamic_shared_memory_type=mmap", "--no-sync", "--no-instructions")
	if err != nil {
		return err
	}
	<-initdb.done
	if initdb.err != nil {
		return fmt.Errorf("initdb: %w", initdb.err)
	}
	c, err := p.start(ctx, p.seed, "postgres")
	if err != nil {
		return err
	}
	if err := c.createApplication(ctx); err != nil {
		return errors.Join(err, c.discard())
	}
	return c.stop()
}

func (c *cluster) createApplication(ctx context.Context) error {
	var major int
	if err := c.admin.QueryRow(ctx, "select current_setting('server_version_num')::int / 10000").Scan(&major); err != nil {
		return err
	}
	if major != 18 {
		return fmt.Errorf("the pinned server is PostgreSQL %d, want 18, the major version of Dispatch's database tests", major)
	}
	role, database := pgx.Identifier{applyingRole}.Sanitize(), pgx.Identifier{applicationDatabase}.Sanitize()
	for _, statement := range []string{
		"create role " + role + " login nosuperuser nocreatedb nocreaterole noreplication nobypassrls",
		"create database " + database + " owner " + role + " strategy file_copy",
	} {
		if _, err := c.admin.Exec(ctx, statement); err != nil {
			return err
		}
	}
	application, err := c.connect(ctx, administrator, applicationDatabase)
	if err != nil {
		return err
	}
	_, err = application.Exec(ctx, "create extension vector; create extension pg_textsearch")
	return errors.Join(err, application.Close(ctx))
}

type process struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func (p *postgres) launch(ctx context.Context, logName, program string, args ...string) (*process, error) {
	log, err := os.OpenFile(filepath.Join(p.logs, logName+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd := exec.CommandContext(ctx, filepath.Join(p.bin, program), args...)
	cmd.Env, cmd.Stdout, cmd.Stderr = p.env, log, log
	procgroup.Prepare(cmd)
	launched := &process{cmd: cmd, done: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := cmd.Start()
		started <- err
		if err != nil {
			return
		}
		launched.err = cmd.Wait()
		close(launched.done)
	}()
	if err := <-started; err != nil {
		return nil, fmt.Errorf("start %s: %w", program, err)
	}
	return launched, nil
}

type cluster struct {
	name    string
	data    string
	socket  string
	process *process
	admin   *pgx.Conn
}

func (p *postgres) start(ctx context.Context, data, database string) (*cluster, error) {
	p.made++
	c := &cluster{name: "c" + strconv.Itoa(p.made), data: data}
	c.socket = filepath.Join(p.sockets, c.name)
	if err := os.Mkdir(c.socket, 0o700); err != nil {
		return nil, err
	}
	server, err := p.launch(ctx, c.name, "postgres", "-D", data, "-p", "5432",
		"-c", "listen_addresses=", "-c", "unix_socket_directories="+c.socket,
		"-c", "fsync=off", "-c", "full_page_writes=off", "-c", "synchronous_commit=off",
		"-c", "shared_preload_libraries=pg_textsearch", "-c", "autovacuum=off",
		"-c", "min_wal_size=32MB", "-c", "log_error_verbosity=verbose")
	if err != nil {
		return nil, err
	}
	c.process = server
	for {
		admin, err := c.connect(ctx, administrator, database)
		if err == nil {
			c.admin = admin
			return c, nil
		}
		select {
		case <-server.done:
			return nil, fmt.Errorf("server %s ended before it answered (its log is in %s): %w", c.name, p.logs, errors.Join(server.err, err))
		case <-ctx.Done():
			return nil, errors.Join(fmt.Errorf("server %s did not answer (its log is in %s): %w", c.name, p.logs, err), c.discard())
		case <-time.After(pollInterval):
		}
	}
}

func (p *postgres) copyOf(ctx context.Context, snapshot string) (*cluster, error) {
	data, err := p.copyData(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	return p.start(ctx, data, applicationDatabase)
}

func (p *postgres) copyData(ctx context.Context, snapshot string) (string, error) {
	data, err := os.MkdirTemp(p.scratch, "data-")
	if err != nil {
		return "", err
	}
	if err := copyTree(ctx, snapshot, data); err != nil {
		return "", fmt.Errorf("copy a stopped cluster: %w", err)
	}
	return data, nil
}

func (p *postgres) close() error {
	var errs []error
	for _, dir := range []string{p.scratch, p.sockets} {
		if dir != "" {
			errs = append(errs, os.RemoveAll(dir))
		}
	}
	return errors.Join(errs...)
}

func (c *cluster) url(role, database string) string {
	settings := url.Values{"host": {c.socket}, "port": {"5432"}, "user": {role}, "sslmode": {"disable"}}
	return (&url.URL{Scheme: "postgres", Path: "/" + database, RawQuery: settings.Encode()}).String()
}

func (c *cluster) connect(ctx context.Context, role, database string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, c.url(role, database))
}

func (c *cluster) stop() error {
	if err := c.end(syscall.SIGINT); err != nil {
		return err
	}
	if c.process.err != nil {
		return fmt.Errorf("server %s did not shut down cleanly: %w", c.name, c.process.err)
	}
	return nil
}

func (c *cluster) discard() error {
	return errors.Join(c.end(syscall.SIGQUIT), os.RemoveAll(c.data))
}

func (c *cluster) end(sig syscall.Signal) error {
	ctx, cancel := context.WithTimeout(context.Background(), stopBound)
	defer cancel()
	if c.admin != nil {
		_ = c.admin.Close(ctx)
		c.admin = nil
	}
	select {
	case <-c.process.done:
		return nil
	default:
	}
	if err := c.signal(sig); err == nil {
		select {
		case <-c.process.done:
			return nil
		case <-ctx.Done():
		}
	}
	procgroup.Kill(c.process.cmd.Process.Pid)
	<-c.process.done
	return fmt.Errorf("server %s did not end within %s of its shutdown signal and was killed", c.name, stopBound)
}

func (c *cluster) signal(sig syscall.Signal) error {
	text, err := os.ReadFile(filepath.Join(c.data, "postmaster.pid"))
	if err != nil {
		return err
	}
	first, _, _ := strings.Cut(string(text), "\n")
	pid, err := strconv.Atoi(first)
	if err != nil {
		return err
	}
	return syscall.Kill(pid, sig)
}

func copyTree(ctx context.Context, source, destination string) error {
	type pair struct{ src, dst string }
	var files []pair
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err := cmp.Or(err, ctx.Err()); err != nil {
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
		case entry.Type().IsRegular():
			files = append(files, pair{src: path, dst: target})
			return nil
		}
		return fmt.Errorf("%s is neither a file nor a directory", relative)
	})
	if err != nil || len(files) == 0 {
		return err
	}
	workers := min(max(runtime.GOMAXPROCS(0), 1), 4, len(files))
	jobs := make(chan pair, len(files))
	for _, f := range files {
		jobs <- f
	}
	close(jobs)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			for f := range jobs {
				if err := ctx.Err(); err != nil {
					errs[slot] = err
					return
				}
				if err := copyFile(f.src, f.dst); err != nil {
					errs[slot] = err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	return errors.Join(errs...)
}

func copyFile(source, destination string) error {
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
