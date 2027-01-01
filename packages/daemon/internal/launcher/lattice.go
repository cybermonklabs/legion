package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	latticeSaveSocketVariable = "LEGION_LATTICE_SAVE_SOCKET"
	latticeScratchPath        = "/legion/scratch"
	latticeSaveDebounce       = 500 * time.Millisecond
	latticeSaveInterval       = 5 * time.Second
	latticeToolWait           = 2 * time.Second
	latticeFetchInterval      = time.Minute
	latticeCommandTimeout     = time.Minute
)

func serveLattice(ctx context.Context, cfg Config, server string, run workspace.Runner, log func(string, ...any)) (string, <-chan struct{}) {
	done := make(chan struct{})
	off := func() (string, <-chan struct{}) {
		close(done)
		return "", done
	}
	if server == "" || !cfg.firstProcess() {
		return off()
	}
	dir := cfg.Workspace
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			log("launcher: Lattice maintenance cannot read its workspace path: %v", err)
			return off()
		}
	}
	ws, err := workspace.WorkspaceOf(dir)
	if err != nil || !ws.Lattice || ws.TaskCopy {
		log("launcher: Lattice maintenance needs the standalone issue workspace at %s: %v", dir, err)
		return off()
	}
	saves := newLatticeSaveQueue(ws.Dir)
	saves.log, saves.trace = log, cfg.latticeTrace
	saves.roles = newLatticeRoleConfigs(cfg, ws.Clone, log)
	socketDir := cfg.WatchmanDir
	if socketDir == "" {
		socketDir = WatchmanDir
	}
	watcher := startLatticeWatch(ctx, saves, ws, socketDir, log)
	socket, socketDone := serveLatticeSocket(ctx, socketDir, saves, log)
	var loops sync.WaitGroup
	loops.Go(func() {
		saves.serve(ctx, func(dir string) latticeSaveReport {
			return saveLatticeCopy(ctx, run, ws.Dir, dir, server, log)
		})
	})
	loops.Go(func() { followLattice(ctx, run, ws.Dir, log) })
	go func() {
		loops.Wait()
		<-socketDone
		<-watcher
		close(done)
	}()
	return socket, done
}

func followLattice(ctx context.Context, run workspace.Runner, dir string, log func(string, ...any)) {
	latticeEvery(ctx, latticeFetchInterval, func() {
		argv := []string{"jj", "lattice", "fetch", "-R", dir}
		if _, err := workspace.RunChecked(ctx, run, argv, nil, dir); err != nil && ctx.Err() == nil {
			log("launcher: Lattice fetch of %s failed: %v", dir, err)
		}
	})
}

func latticeEvery(ctx context.Context, interval time.Duration, pass func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pass()
		}
	}
}

type latticeSaveBatch struct {
	done      chan struct{}
	first     time.Time
	last      time.Time
	immediate bool
	report    latticeSaveReport
}

type latticeSaveQueue struct {
	issue   string
	mu      sync.Mutex
	wake    chan struct{}
	pending map[string]*latticeSaveBatch
	log     func(string, ...any)
	trace   func(latticeStep, string)
	// settle, when the watcher runs, returns once the watcher has queued every change made before
	// the call, or when ctx ends.
	settle func(ctx context.Context)
	// superseded holds each working copy whose save a newer pod superseded. The launcher runs no
	// more saves there and answers each request from it.
	superseded map[string]*latticeSuperseded
	// roles names each role whose own Jujutsu repository config a save does not carry.
	roles *latticeRoleConfigs
}

// latticeSupersededPaths caps the changed paths a superseded working copy's answer names.
const latticeSupersededPaths = 256

// latticeSuperseded is a working copy that a newer pod took over. Its answer is the superseded save's
// answer plus each path the watcher saw change there since.
type latticeSuperseded struct {
	report  latticeSaveReport
	changed []string
	seen    map[string]bool
	more    int
}

func (s *latticeSuperseded) note(name string) {
	switch {
	case s.seen[name]:
	case len(s.changed) < latticeSupersededPaths:
		s.seen[name] = true
		s.changed = append(s.changed, name)
	default:
		s.seen[name] = true
		s.more++
	}
}

func (s *latticeSuperseded) answer() latticeSaveReport {
	report := s.report
	report.NotCovered = append(slices.Clone(report.NotCovered), s.changed...)
	if s.more > 0 {
		report.NotCovered = append(report.NotCovered, fmt.Sprintf("%d more changed paths", s.more))
	}
	return report
}

// latticeCookies lets a tool's save request wait for the watcher. Each request makes a cookie file
// in a directory the watcher watches and waits for the watcher to read its event. inotify gives a
// watcher one queue of events in the order they happened, so by then the watcher has read, and
// queued, every change the tool made before it asked. The ask then joins the save those changes
// started instead of being followed by a second save when their events arrive late.
type latticeCookies struct {
	dir     string
	log     func(string, ...any)
	mu      sync.Mutex
	next    uint64
	waiting map[string]chan struct{}
	stopped bool
}

func (c *latticeCookies) settle(ctx context.Context) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.next++
	name := strconv.FormatUint(c.next, 10)
	seen := make(chan struct{})
	c.waiting[name] = seen
	c.mu.Unlock()
	defer c.forget(name)
	path := filepath.Join(c.dir, name)
	cookie, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		c.log("launcher: Lattice save request does not wait for the watcher: %v", err)
		return
	}
	_ = cookie.Close()
	defer os.Remove(path)
	select {
	case <-seen:
	case <-ctx.Done():
	}
}

func (c *latticeCookies) forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.waiting, name)
}

// heard ends the wait of the request whose cookie the watcher read.
func (c *latticeCookies) heard(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if seen, ok := c.waiting[name]; ok {
		close(seen)
		delete(c.waiting, name)
	}
}

// release ends every wait: after a rescan has queued every working copy, or when the watcher stops.
func (c *latticeCookies) release(stop bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, seen := range c.waiting {
		close(seen)
		delete(c.waiting, name)
	}
	c.stopped = c.stopped || stop
}

// latticeStep names a point in the save queue that the launcher's tests observe.
type latticeStep int

const (
	// latticeHeard: the watcher read an event for the path and has not handled it yet.
	latticeHeard latticeStep = iota
	// latticeQueued: the path's change or ask has been added to a pending save.
	latticeQueued
	// latticeIdle: the save loop waits with no save pending.
	latticeIdle
)

func newLatticeSaveQueue(issue string) *latticeSaveQueue {
	return &latticeSaveQueue{issue: issue, wake: make(chan struct{}, 1), pending: make(map[string]*latticeSaveBatch)}
}

func (q *latticeSaveQueue) observe(step latticeStep, path string) {
	if q.trace != nil {
		q.trace(step, path)
	}
}

// enqueue adds a change or a tool's ask to dir's pending save. source says which, and path is the
// changed path or the asking tool's directory. The launcher logs each new pending save and each
// ask, so a trace of the queue names what started every save. A change in a superseded working
// copy is added to its answer. Its batch still goes through a save round, which runs no save for
// it but still saves the issue workspace the pod owns and checks the roles' config.
func (q *latticeSaveQueue) enqueue(dir string, immediate bool, source, path string) *latticeSaveBatch {
	q.mu.Lock()
	if s := q.superseded[dir]; s != nil {
		if rel, err := filepath.Rel(dir, path); !immediate && err == nil && rel != "." && filepath.IsLocal(rel) {
			s.note(strconv.Quote(filepath.Base(dir) + "/" + filepath.ToSlash(rel)))
		}
	}
	now := time.Now()
	batch := q.pending[dir]
	created := batch == nil
	if created {
		batch = &latticeSaveBatch{done: make(chan struct{}), first: now}
		q.pending[dir] = batch
	}
	batch.last = now
	batch.immediate = batch.immediate || immediate
	select {
	case q.wake <- struct{}{}:
	default:
	}
	q.mu.Unlock()
	if (created || immediate) && q.log != nil {
		q.log("launcher: Lattice save of %s queued at %s by %s %q", dir, now.UTC().Format(time.RFC3339Nano), source, path)
	}
	q.observe(latticeQueued, path)
	return batch
}

func (q *latticeSaveQueue) ready() ([]string, time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	var ready []string
	var next time.Time
	for dir, batch := range q.pending {
		due := batch.last.Add(latticeSaveDebounce)
		if latest := batch.first.Add(latticeSaveInterval); latest.Before(due) {
			due = latest
		}
		if batch.immediate || !due.After(now) {
			ready = append(ready, dir)
		} else if next.IsZero() || due.Before(next) {
			next = due
		}
	}
	return ready, next
}

func (q *latticeSaveQueue) begin(dir string) *latticeSaveBatch {
	q.mu.Lock()
	defer q.mu.Unlock()
	batch := q.pending[dir]
	delete(q.pending, dir)
	return batch
}

func (q *latticeSaveQueue) serve(ctx context.Context, save func(string) latticeSaveReport) {
	for ctx.Err() == nil {
		ready, next := q.ready()
		if len(ready) != 0 {
			q.saveRound(ready, save)
			continue
		}
		var timer *time.Timer
		var due <-chan time.Time
		if !next.IsZero() {
			timer = time.NewTimer(time.Until(next))
			due = timer.C
		} else {
			q.observe(latticeIdle, "")
		}
		select {
		case <-ctx.Done():
		case <-q.wake:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (q *latticeSaveQueue) saveRound(ready []string, save func(string) latticeSaveReport) {
	slices.Sort(ready)
	var copies []*latticeSaveBatch
	for _, dir := range ready {
		if dir != q.issue {
			batch := q.begin(dir)
			batch.report = q.saveOrAnswer(dir, save)
			copies = append(copies, batch)
		}
	}
	root := q.begin(q.issue)
	issue := q.saveOrAnswer(q.issue, save).withUncovered(q.roles.notCovered()...)
	for _, batch := range copies {
		batch.report = batch.report.withIssue(issue)
		close(batch.done)
	}
	if root != nil {
		root.report = issue
		close(root.done)
	}
}

// saveOrAnswer saves dir, unless a newer pod superseded its saves. After a superseded save it stops
// dir's saves: the later answers come from the watcher's record of the changes.
func (q *latticeSaveQueue) saveOrAnswer(dir string, save func(string) latticeSaveReport) latticeSaveReport {
	q.mu.Lock()
	if s := q.superseded[dir]; s != nil {
		defer q.mu.Unlock()
		return s.answer()
	}
	q.mu.Unlock()
	report := save(dir)
	if !report.superseded {
		return report
	}
	q.mu.Lock()
	if q.superseded == nil {
		q.superseded = make(map[string]*latticeSuperseded)
	}
	q.superseded[dir] = &latticeSuperseded{report: report, seen: make(map[string]bool)}
	q.mu.Unlock()
	if q.log != nil {
		q.log("launcher: Lattice saves of %s stopped: a newer pod superseded them (%s). The launcher runs no more saves there; each save request answers local and names the paths changed since",
			dir, report.said)
	}
	return report
}

func latticeWorkspaceDir(issue, path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	parent := filepath.Dir(issue)
	rel, err := filepath.Rel(parent, path)
	if err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	name, _, _ := strings.Cut(rel, string(os.PathSeparator))
	base := filepath.Base(issue)
	if name != base && !strings.HasPrefix(name, base+".") {
		return ""
	}
	return filepath.Join(parent, name)
}

func latticeWorkspace(issue, dir string) (workspace.Workspace, error) {
	ws, err := workspace.WorkspaceOf(dir)
	if err != nil {
		return workspace.Workspace{}, err
	}
	if !ws.Lattice || ws.Clone != issue {
		return workspace.Workspace{}, fmt.Errorf("%s is not a Lattice working copy of %s", dir, issue)
	}
	return ws, nil
}

// startLatticeWatch watches the issue's working copies and scratch and queues a save for each
// change. It also makes queue.settle wait on cookie files in a new directory under cookieBase, which
// is outside every working copy, and removes that directory when it stops.
func startLatticeWatch(ctx context.Context, queue *latticeSaveQueue, issue workspace.Workspace, cookieBase string, log func(string, ...any)) <-chan struct{} {
	done := make(chan struct{})
	watcher, err := fsnotify.NewBufferedWatcher(1024)
	if err != nil {
		log("launcher: Lattice workspace watcher: %v", err)
		close(done)
		return done
	}
	parent := filepath.Dir(issue.Dir)
	if err := watcher.Add(parent); err != nil {
		_ = watcher.Close()
		log("launcher: Lattice workspace watcher could not watch %s: %v", parent, err)
		close(done)
		return done
	}
	scratch := issue.LatticeScratchDir()
	if err := watcher.Add(filepath.Dir(scratch)); err != nil {
		log("launcher: Lattice workspace watcher could not watch the parent of %s: %v", scratch, err)
	}
	cookies := &latticeCookies{log: log, waiting: make(map[string]chan struct{})}
	if dir, err := os.MkdirTemp(cookieBase, "lattice-watch-"); err != nil {
		log("launcher: Lattice save requests do not wait for the watcher: %v", err)
	} else if err := watcher.Add(dir); err != nil {
		_ = os.RemoveAll(dir)
		log("launcher: Lattice save requests do not wait for the watcher: %v", err)
	} else {
		cookies.dir = dir
		queue.settle = cookies.settle
	}
	watched := make(map[string]bool)
	watch := func(path string, skipJJ bool) {
		err := filepath.WalkDir(path, func(path string, entry fs.DirEntry, err error) error {
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case errors.Is(err, fs.ErrNotExist):
				return nil
			case err != nil:
				return err
			case !entry.IsDir():
				return nil
			case skipJJ && entry.Name() == ".jj":
				return filepath.SkipDir
			}
			if err := watcher.Add(path); err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					log("launcher: Lattice watcher could not watch %s: %v", path, err)
				}
				return filepath.SkipDir
			}
			watched[path] = true
			return nil
		})
		if err != nil && ctx.Err() == nil {
			log("launcher: Lattice watcher could not walk %s: %v", path, err)
		}
	}
	watchAll := func(dirty bool) {
		watch(scratch, false)
		copies, err := workspace.TaskCopies(issue)
		if err != nil {
			log("launcher: Lattice watcher could not list task copies of %s: %v", issue.Dir, err)
		}
		for _, copy := range append(copies, issue) {
			watch(copy.Dir, true)
			if dirty {
				queue.enqueue(copy.Dir, false, "a rescan after a watcher overflow of", copy.Dir)
			}
		}
	}
	watchAll(false)
	go func() {
		defer close(done)
		defer watcher.Close()
		defer func() {
			cookies.release(true)
			if cookies.dir != "" {
				_ = os.RemoveAll(cookies.dir)
			}
		}()
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				log("launcher: Lattice workspace watcher: %v", err)
				if errors.Is(err, fsnotify.ErrEventOverflow) {
					for path := range watched {
						_ = watcher.Remove(path)
					}
					clear(watched)
					watchAll(true)
					// The rescan queued every working copy, so no change before a waiting
					// request is still unqueued.
					cookies.release(false)
				}
			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				queue.observe(latticeHeard, event.Name)
				if cookies.dir != "" && filepath.Dir(event.Name) == cookies.dir {
					if event.Has(fsnotify.Create) {
						cookies.heard(filepath.Base(event.Name))
					}
					continue
				}
				scratchChanged := event.Name == scratch || strings.HasPrefix(event.Name, scratch+string(os.PathSeparator))
				dir := issue.Dir
				if !scratchChanged {
					dir = latticeWorkspaceDir(issue.Dir, event.Name)
					if dir == "" {
						continue
					}
				}
				switch {
				case event.Has(fsnotify.Create):
					watch(event.Name, !scratchChanged)
				case watched[event.Name] && (event.Has(fsnotify.Rename) || event.Has(fsnotify.Remove)):
					for path := range watched {
						if path == event.Name || strings.HasPrefix(path, event.Name+string(os.PathSeparator)) {
							_ = watcher.Remove(path)
							delete(watched, path)
						}
					}
				}
				if scratchChanged {
					queue.enqueue(issue.Dir, false, "a change to", event.Name)
				} else if _, err := os.Lstat(filepath.Join(dir, ".jj")); err == nil {
					queue.enqueue(dir, false, "a change to", event.Name)
				} else if dir != issue.Dir && (event.Has(fsnotify.Rename) || event.Has(fsnotify.Remove)) && event.Name == dir {
					queue.enqueue(issue.Dir, false, "the removal of", event.Name)
				}
			}
		}
	}()
	return done
}

func serveLatticeSocket(ctx context.Context, base string, queue *latticeSaveQueue, log func(string, ...any)) (string, <-chan struct{}) {
	done := make(chan struct{})
	off := func(err error) (string, <-chan struct{}) {
		log("launcher: Lattice save socket: %v", err)
		close(done)
		return "", done
	}
	dir, err := os.MkdirTemp(base, "lattice-save-")
	if err != nil {
		return off(err)
	}
	path := filepath.Join(dir, "sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		_ = os.Remove(dir)
		return off(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /save", queue.serveRequest)
	server := http.Server{
		Handler:      mux,
		BaseContext:  func(net.Listener) context.Context { return ctx },
		ReadTimeout:  latticeToolWait,
		WriteTimeout: latticeToolWait + time.Second,
	}
	go func() {
		defer close(done)
		defer os.Remove(dir)
		stop := context.AfterFunc(ctx, func() { _ = server.Close() })
		defer stop()
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log("launcher: Lattice save socket: %v", err)
		}
	}()
	return path, done
}

// serveRequest answers a tool's save request with the receipt of one working copy, which the
// receipt names: the working copy that holds the path the tool wrote, when the request names one of
// this issue's working copies, and otherwise the one that holds the tool's working directory.
func (q *latticeSaveQueue) serveRequest(w http.ResponseWriter, r *http.Request) {
	var request struct{ Cwd, Path string }
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil || json.Unmarshal(body, &request) != nil {
		http.Error(w, "expected a working directory", http.StatusBadRequest)
		return
	}
	dir := ""
	for _, asked := range []string{request.Path, request.Cwd} {
		if candidate := latticeWorkspaceDir(q.issue, asked); candidate != "" {
			if _, err := latticeWorkspace(q.issue, candidate); err == nil {
				dir = candidate
				break
			}
		}
	}
	if dir == "" {
		http.Error(w, "working directory is outside this issue's Lattice working copies", http.StatusBadRequest)
		return
	}
	// The ask waits for the watcher first, so it joins the save the tool's own changes queued. The
	// wait shares the 2 s limit; when the limit ends first, the save is still queued.
	wait, cancel := context.WithTimeout(r.Context(), latticeToolWait)
	defer cancel()
	if q.settle != nil {
		q.settle(wait)
	}
	batch := q.enqueue(dir, true, "a tool's ask from", request.Cwd)
	var report latticeSaveReport
	select {
	case <-batch.done:
		report = batch.report
	case <-wait.Done():
		if r.Context().Err() != nil {
			return
		}
		report = localLatticeSave("2 s wait expired", "workspace changes since the last confirmed save", latticeScratchPath).withUncovered(q.roles.notCovered()...)
	}
	report.WorkingCopy = dir
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(report)
}

type latticeSaveReport struct {
	// WorkingCopy is the working copy whose save the receipt reports, with the issue's working copy.
	WorkingCopy string   `json:"workingCopy"`
	State       string   `json:"state"`
	Reason      string   `json:"reason,omitempty"`
	NotCovered  []string `json:"notCovered"`
	// superseded: a newer pod took over the working copy, and said is the save command's answer.
	superseded bool
	said       string
}

func localLatticeSave(reason string, uncovered ...string) latticeSaveReport {
	return latticeSaveReport{State: "local", Reason: reason, NotCovered: uncovered}
}

func (r latticeSaveReport) withIssue(issue latticeSaveReport) latticeSaveReport {
	if issue.State == "local" || r.State == "recorded" && issue.State == "stored" {
		r.State = issue.State
	}
	if issue.Reason != "" {
		if r.Reason != "" {
			r.Reason += ", "
		}
		r.Reason += "issue workspace: " + issue.Reason
	}
	for _, uncovered := range issue.NotCovered {
		if !slices.Contains(r.NotCovered, uncovered) {
			r.NotCovered = append(r.NotCovered, uncovered)
		}
	}
	return r
}

// withUncovered adds each of paths that the report does not name yet.
func (r latticeSaveReport) withUncovered(paths ...string) latticeSaveReport {
	if len(paths) == 0 {
		return r
	}
	r.NotCovered = slices.Clone(r.NotCovered)
	for _, path := range paths {
		if !slices.Contains(r.NotCovered, path) {
			r.NotCovered = append(r.NotCovered, path)
		}
	}
	return r
}

// latticeRoleConfigs compares each role's own copy of the Lattice repository's Jujutsu config with
// the provisioned config. The contained save loads the provisioned config, so a save does not carry
// a role's change to its own copy: the answer names that role's config as not covered. The launcher
// does not carry the change into the save, because the restored config would then give one role's
// config to every role.
type latticeRoleConfigs struct {
	clone       string
	provisioned string
	homes       string
	roles       []string
	log         func(string, ...any)
	mu          sync.Mutex
	logged      map[string]string
}

func newLatticeRoleConfigs(cfg Config, clone string, log func(string, ...any)) *latticeRoleConfigs {
	if cfg.RolesDir == "" {
		return nil
	}
	return &latticeRoleConfigs{
		clone: clone, provisioned: filepath.Join(cfg.cover().HomeMounts, ConfigHomeDir), homes: filepath.Join(cfg.RolesDir, RoleHomesDir),
		roles: slices.Clone(cfg.Roles), log: log, logged: make(map[string]string),
	}
}

// notCovered names the config of each role whose copy differs from the provisioned config or cannot
// be read. A role with no config home of its own yet has no copy to differ.
func (c *latticeRoleConfigs) notCovered() []string {
	if c == nil {
		return nil
	}
	id, err := latticeRepoConfigID(c.clone)
	var provisioned []byte
	if err == nil {
		provisioned, err = readRepoConfig(c.provisioned, id)
	}
	var uncovered []string
	for _, role := range c.roles {
		home := filepath.Join(c.homes, role, RoleConfigHomeDir)
		if _, statErr := os.Lstat(home); errors.Is(statErr, fs.ErrNotExist) {
			continue
		}
		problem := err
		if problem == nil {
			own, readErr := readRepoConfig(home, id)
			switch {
			case readErr != nil:
				problem = readErr
			case string(own) == string(provisioned):
				c.note(role, nil)
				continue
			}
		}
		c.note(role, problem)
		uncovered = append(uncovered, role+" role's jj repository config")
	}
	return uncovered
}

// note logs a role's read failure once for each new message.
func (c *latticeRoleConfigs) note(role string, problem error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	message := ""
	if problem != nil {
		message = problem.Error()
	}
	if c.logged[role] == message {
		return
	}
	c.logged[role] = message
	if message != "" && c.log != nil {
		c.log("launcher: Lattice saves name role %s's jj repository config as not covered: %s", role, message)
	}
}

// readRepoConfig reads the Jujutsu repository config for id under a config home. A missing file is
// an empty config, as Jujutsu reads it.
func readRepoConfig(configHome, id string) ([]byte, error) {
	body, err := rolefile.Read(filepath.Join(configHome, "jj", "repos", id, "config.toml"), workspaceReadAnswerBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return body, err
}

// latticeRepoConfigID reads the id that names the Lattice repository's directory under a Jujutsu
// config home's jj/repos.
func latticeRepoConfigID(clone string) (string, error) {
	id, err := rolefile.Read(filepath.Join(clone, ".jj", "repo", "config-id"), 256)
	if err != nil {
		return "", fmt.Errorf("read the Lattice repository configuration id: %w", err)
	}
	configID := strings.TrimSpace(string(id))
	if !filepath.IsLocal(configID) || configID == "." || filepath.Base(configID) != configID {
		return "", fmt.Errorf("invalid Lattice repository configuration id %q", configID)
	}
	return configID, nil
}

func saveLatticeCopy(ctx context.Context, run workspace.Runner, issue, dir, server string, log func(string, ...any)) latticeSaveReport {
	uncovered := []string{filepath.Base(dir) + " workspace changes since the last confirmed save"}
	if dir == issue {
		uncovered = append(uncovered, latticeScratchPath)
	}
	copy, err := latticeWorkspace(issue, dir)
	if err != nil {
		log("launcher: Lattice save of %s: %v", dir, err)
		return localLatticeSave("workspace unavailable", uncovered...)
	}
	result, err := run.Run(ctx, workspace.Command{Argv: workspace.LatticeSaveArgs(copy, server), Dir: copy.Dir, Timeout: run.Timeout()})
	var saved struct {
		State, PendingReason   string
		ScratchNotSaved        bool
		NotCaptured, Uncovered [][]byte
	}
	report := latticeSaveReport{NotCovered: []string{}}
	switch {
	case result.TimedOut:
		report = localLatticeSave("save command timed out", uncovered...)
	case err != nil || json.Unmarshal([]byte(result.Stdout), &saved) != nil:
		report = localLatticeSave("save command failed", uncovered...)
	case saved.State == "RECORDED" && result.ExitCode == 0:
		report.State = "recorded"
	case saved.State == "STORED":
		report.State = "stored"
	case saved.State == "SUPERSEDED":
		report = localLatticeSave("save superseded by a newer pod", uncovered...)
		report.superseded, report.said = true, strings.TrimSpace(result.Stdout)
	case saved.State == "LOCAL":
		reason := strings.Join(strings.Fields(saved.PendingReason), " ")
		if reason == "" {
			reason = "save still local"
		}
		report = localLatticeSave(reason, uncovered...)
	default:
		report = localLatticeSave("unrecognized or unsuccessful save result", uncovered...)
	}
	if dir == issue && report.State != "local" && saved.ScratchNotSaved {
		report.NotCovered = append(report.NotCovered, latticeScratchPath)
	}
	for _, paths := range [][][]byte{saved.NotCaptured, saved.Uncovered} {
		for _, path := range paths {
			named := strconv.Quote(filepath.Base(dir) + "/" + string(path))
			if !slices.Contains(report.NotCovered, named) {
				report.NotCovered = append(report.NotCovered, named)
			}
		}
	}
	if report.State != "recorded" && ctx.Err() == nil {
		log("launcher: Lattice save of %s returned %s (exit %d): %s %s %v",
			dir, report.State, result.ExitCode, strings.TrimSpace(result.Stdout), strings.TrimSpace(result.Stderr), err)
	}
	return report
}

// LatticeMaintenanceSubcommand is the contained command used to run each save or fetch.
const LatticeMaintenanceSubcommand = "lattice-maintenance"

type latticeProcess struct {
	cfg   Config
	guard *pidGuard
}

func (l latticeProcess) Timeout() time.Duration { return latticeCommandTimeout }

type latticeAnswer struct {
	Result workspace.Result
	Error  string `json:",omitempty"`
}

func (l latticeProcess) Run(ctx context.Context, command workspace.Command) (workspace.Result, error) {
	self, err := os.Executable()
	if err != nil {
		return workspace.Result{}, err
	}
	verb := "fetch"
	if command.Argv[0] == workspace.LatticeVwsd {
		verb = "save"
	}
	argv := append([]string{self, "launcher", LatticeMaintenanceSubcommand}, l.cfg.cover().flags()...)
	argv = append(argv, "--workspace", command.Dir, "--operation", verb)
	if l.cfg.MicroVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	output, stderr, err := containedWorkspaceCommand(ctx, l.guard, l.cfg.MicroVM, "the Lattice "+verb, argv, nil, command.Timeout)
	if err != nil {
		return workspace.Result{}, err
	}
	var answer latticeAnswer
	if err := json.Unmarshal(output, &answer); err != nil {
		return workspace.Result{}, fmt.Errorf("read the Lattice %s result: %w: %s", verb, err, stderr)
	}
	if answer.Error != "" {
		return answer.Result, errors.New(answer.Error)
	}
	return answer.Result, nil
}

// LatticeMaintenance runs a Lattice command with the launcher's per-role covers in place.
func LatticeMaintenance(ctx context.Context, cover RoleCover, microVM bool, dir, operation string, out io.Writer) error {
	if err := cover.validate(LatticeMaintenanceSubcommand); err != nil {
		return err
	}
	if err := requireLaunched(LatticeMaintenanceSubcommand, microVM); err != nil {
		return err
	}
	server := os.Getenv(workspace.LatticeServerEnv)
	if server == "" || os.Getenv(workspace.LatticeWorkspaceEnv) == "" {
		return errors.New("the launcher's workspace does not use Lattice")
	}
	ws, err := workspace.WorkspaceOf(dir)
	if err != nil {
		return err
	}
	var argv []string
	switch {
	case ws.Lattice && operation == "save":
		argv = workspace.LatticeSaveArgs(ws, server)
	case ws.Lattice && !ws.TaskCopy && operation == "fetch":
		argv = []string{"jj", "lattice", "fetch", "-R", dir}
	default:
		return fmt.Errorf("the Lattice workspace %q does not support %q", dir, operation)
	}
	home, release, err := containWorkspaceRead(cover, dir, microVM)
	if err != nil {
		return err
	}
	defer release()
	if err := workspace.GuardJJ(dir); err != nil {
		return err
	}
	jj, err := exec.LookPath("jj")
	if err != nil {
		return err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(home, readUserConfig), nil, 0o600); err != nil {
		return err
	}
	temp := home
	if operation == "save" {
		reviews, err := workspace.ReviewRootOf(dir)
		if err != nil {
			return err
		}
		temp, err = os.MkdirTemp(filepath.Dir(reviews), ".lattice-save-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(temp)
	}
	env := append(launcherReadEnv(home), "TMPDIR="+temp, WatchmanSockVariable+"="+watchmanSocket(WatchmanDir))
	run := workspace.NewRunnerIn(nestedReadStarter, env, latticeCommandTimeout, map[string]string{
		"jj": jj, "git": git, workspace.LatticeVwsd: workspace.LatticeVwsd,
	})
	result, err := run.Run(ctx, workspace.Command{Argv: argv, Dir: dir, Timeout: run.Timeout()})
	result.Stdout = redact.Read(result.Stdout, true)
	result.Stderr = redact.Read(result.Stderr, true)
	answer := latticeAnswer{Result: result}
	if err != nil {
		answer.Error = redact.Read(err.Error(), true)
	}
	return json.NewEncoder(out).Encode(answer)
}
