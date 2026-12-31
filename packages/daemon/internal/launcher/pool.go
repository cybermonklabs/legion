package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/redial"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// PoolFlag is the flag of `legion launcher` that makes it a warm pod's launcher (Config.Pool).
const PoolFlag = "pool"

// The directories a warm pod's roles container mounts under its roles directory beside the roles'
// own. Each name starts with `.`, which no role's does (shimwire.LauncherAdopt.Validate), and
// role-init covers the whole roles directory in every role's namespace, so no role reads any of
// them: PoolTokenDirName holds the pod's pool token (LauncherTokenFile), which the pool launcher
// says hello with; StoreTokenDirName is the store-token volume, which the vws sidecar mounts too
// and where the launcher writes the git cache's token and CA at adoption; and
// WorkspaceInitTempDirName is the memory volume the workspace provision the launcher runs at
// adoption takes as its temporary directory.
const (
	PoolTokenDirName         = ".pool"
	StoreTokenDirName        = ".store-token"
	WorkspaceInitTempDirName = ".workspace-init-tmp"
)

// adoptedFileMode is the mode of every file an adoption writes: its owner's, the launcher's user,
// which every role and workspace-init run as, and root, which the vws sidecar runs as, reads it.
// What keeps one role from another's files is the cover over the roles directory, as in a pod
// whose files a Secret projects.
const adoptedFileMode = 0o400

// poolLink is a warm pod's pool launcher: its one connection to the daemon, which says hello with
// the pod's pool token and naming no role, and the adoption the daemon sends on it. The first
// adoption binds the pod to its issue for the pod's life: the launcher writes the issue's secrets
// where the pod's containers read them, runs the workspace provision as its child, and only then
// does Run start any role (ready, markReady). Each later adoption of the same issue writes the
// secrets anew, as the kubelet rewrites a Secret's projection; one of another issue is refused,
// writing nothing.
type poolLink struct {
	cfg        Config
	token      string
	launcherID string
	guard      *pidGuard
	stderr     io.Writer
	clock      redialClock
	// provisionBound is how long the adoption's workspace provision may run before the launcher
	// stops it (provision): workspace.ProvisionBound, the bound the daemon gives an issue pod's
	// workspace-init within a launch. Only a test sets another.
	provisionBound time.Duration

	// mu serializes adoptions, which the connection's loop handles one at a time, with Run's read
	// of the workspace the first one named.
	mu          sync.Mutex
	issue       string
	workspace   string
	provisioned bool
	// ready is closed once an adoption's provision has succeeded and its answer was written
	// (markReady), after which issue and workspace never change.
	ready chan struct{}

	// actor makes this the actor link of an Agent Substrate actor's launcher (Config.Actor): it says
	// hello with the actor token from tokens, which it keeps in token, takes only an actor's
	// adoption, and runs the roles the first one names (roles). connects counts the hellos it got a
	// token for, so that each reconnect asks for a fresh one.
	actor    bool
	tokens   func(ctx context.Context, fresh bool) (string, error)
	connects int
	roles    []string

	// linkMu guards the actor link's open connection: its writer, whether its daemon takes the
	// actor's frames (LauncherHelloAck.ActorFrames), and the drain kept until one that does opens.
	linkMu      sync.Mutex
	writer      *shimwire.Writer
	actorFrames bool
	drain       *shimwire.LauncherDrain
}

// newPoolLink reads the pod's pool token, which the pod projects from its own pool Secret: a warm
// pod's one credential before its adoption, which names the pod and no issue.
func newPoolLink(cfg Config, guard *pidGuard) (*poolLink, error) {
	file := filepath.Join(cfg.RolesDir, PoolTokenDirName, LauncherTokenFile)
	token, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("launcher: the pod's pool token: %v", err)
	}
	if strings.TrimSpace(string(token)) == "" {
		return nil, fmt.Errorf("launcher: the pod's pool token %s is empty", file)
	}
	return &poolLink{
		cfg: cfg, token: strings.TrimSpace(string(token)), launcherID: randomID(), guard: guard,
		stderr: redact.Writer(cfg.Stderr), ready: make(chan struct{}), provisionBound: workspace.ProvisionBound,
	}, nil
}

// newActorLink is the actor link of an actor's launcher, which holds no token of its own: it says
// hello with the actor token that cfg's token source answers (Config.readActor).
func newActorLink(cfg Config, guard *pidGuard) *poolLink {
	return &poolLink{
		cfg: cfg, actor: true, tokens: cfg.actorTokens.get, launcherID: randomID(), guard: guard,
		stderr: redact.Writer(cfg.Stderr), ready: make(chan struct{}), provisionBound: workspace.ProvisionBound,
	}
}

// kind names the link in the launcher's log lines.
func (p *poolLink) kind() string {
	if p.actor {
		return "actor"
	}
	return "pool"
}

// logf writes one line of the pool launcher's own to the container's log.
func (p *poolLink) logf(format string, args ...any) {
	if p.stderr != nil {
		fmt.Fprintf(p.stderr, format+"\n", args...)
	}
}

// adopted is the workspace of the issue the pod was adopted for, once ready is closed.
func (p *poolLink) adopted() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.workspace
}

// adoptedRoles are the roles an actor's first adoption named, once ready is closed.
func (p *poolLink) adoptedRoles() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.roles)
}

// run serves the pool connection on a goroutine of its own until ctx ends, redialling between
// connections as a role's launcher does (manager.serveUntil), with the same dial, so a wss://
// address reaches the daemon over TLS here too, and answers a channel closed once that goroutine
// has returned.
func (p *poolLink) run(ctx context.Context, address string, dial transport.Dial) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		clk := p.clock
		if clk == nil {
			clk = clock.Real()
		}
		var failed redial.Log
		for {
			acknowledged, err := p.serve(ctx, address, dial)
			if ctx.Err() != nil {
				return
			}
			if acknowledged {
				failed.Connected()
			}
			switch failed.Failed(clk.Now(), err) {
			case redial.Failure:
				p.logf("launcher: %s connection: %v; reconnecting", p.kind(), err)
			case redial.Still:
				p.logf("launcher: %s connection: %v; still failing, %d failures since %s; reconnecting", p.kind(),
					err, failed.Failures(), failed.Since().UTC().Format(time.RFC3339))
			}
			select {
			case <-ctx.Done():
				return
			case <-clk.After(reconnectPause(failed.Failures())):
			}
		}
	}()
	return done
}

func (p *poolLink) serve(ctx context.Context, address string, dial transport.Dial) (acknowledged bool, err error) {
	if p.tokens != nil {
		// The first hello takes the token the source keeps; each reconnect asks for a fresh one, so a
		// token the daemon refused, or one kept across a suspension of the actor, is not said again.
		token, err := p.tokens(ctx, p.connects > 0)
		if err != nil {
			return false, err
		}
		p.token = token
		p.connects++
	}
	conn, err := dial(ctx, address)
	if err != nil {
		return false, fmt.Errorf("dial %s: %w", address, err)
	}
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	return p.converse(ctx, conn, address)
}

func (p *poolLink) converse(ctx context.Context, conn net.Conn, address string) (acknowledged bool, err error) {
	writer := shimwire.NewWriter(conn)
	hello := shimwire.LauncherHello{Token: p.token, Sandbox: p.cfg.Sandbox, PodUID: p.cfg.PodUID, LauncherID: p.launcherID, Pool: !p.actor, Actor: p.actor}
	if err := writer.WriteFrame(hello); err != nil {
		return false, fmt.Errorf("hello: %w", err)
	}
	reader := shimwire.NewReader(conn)
	frame, err := readFrame(reader)
	if err != nil {
		return false, fmt.Errorf("hello acknowledgement: %w", err)
	}
	ack, ok := frame.(shimwire.LauncherHelloAck)
	if !ok {
		return false, fmt.Errorf("hello acknowledgement: got %T, want launcher_hello_ack", frame)
	}
	p.logf("launcher: connected to the daemon at %s as the %s launcher %s (sandbox %s, pod %s)", address, p.kind(), p.launcherID, p.cfg.Sandbox, p.cfg.PodUID)
	if p.actor {
		p.attach(writer, ack.ActorFrames)
		defer p.detach(writer)
	}
	for {
		frame, err := readFrame(reader)
		if err != nil {
			return true, fmt.Errorf("read command: %w", err)
		}
		adopt, ok := frame.(shimwire.LauncherAdopt)
		if !ok {
			return true, fmt.Errorf("command: got %T", frame)
		}
		answer := p.adopt(ctx, adopt)
		if answer.OK {
			p.logf("launcher: adopted for %s (workspace %s)", answer.Issue, p.adopted())
		} else {
			p.logf("launcher: adoption %s refused: %s", adopt.ID, answer.Error)
		}
		err = writer.WriteFrame(answer)
		// The roles start only once the daemon has the answer, so no role's hello reaches it before
		// the adoption it is the token of; a write that failed starts them all the same, and the
		// daemon's next adoption on the next connection finds the pod adopted.
		p.markReady()
		if err != nil {
			return true, fmt.Errorf("answer launcher_adopt: %w", err)
		}
	}
}

// adopt handles one adoption. It refuses, writing nothing, a frame Validate refuses, one of
// another issue or workspace than the pod's first adoption named, one whose roles are not exactly
// the roles this launcher serves, and an actor's adoption on a warm pod's link or a warm pod's on
// an actor's; otherwise it writes every file the frame carries (writeAdoption) and, until one has
// succeeded, runs the workspace provision (provision). A provision that failed leaves the pod
// adopted for the issue, so the daemon's next adoption of it runs the provision again; until one
// succeeds no role starts. An actor's launcher serves the roles its first adoption names, and makes
// their directories then (prepareRoleFiles); an actor's adoption with no provision command, a
// controller actor's with no repository, provisions nothing.
func (p *poolLink) adopt(ctx context.Context, f shimwire.LauncherAdopt) shimwire.LauncherAdoptResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	refuse := func(err error) shimwire.LauncherAdoptResult {
		return shimwire.LauncherAdoptResult{ID: f.ID, Issue: p.issue, Error: err.Error()}
	}
	if err := f.Validate(); err != nil {
		return refuse(err)
	}
	switch {
	case f.Actor && !p.actor:
		return refuse(errors.New("launcher: an actor's adoption reached a warm pod's launcher; nothing was written"))
	case !f.Actor && p.actor:
		return refuse(errors.New("launcher: a warm pod's adoption reached an actor's launcher; nothing was written"))
	case p.issue != "" && p.issue != f.Issue:
		return refuse(fmt.Errorf("launcher: this pod is adopted for %s and serves no other issue; nothing was written", p.issue))
	case p.workspace != "" && p.workspace != f.Workspace:
		return refuse(fmt.Errorf("launcher: this pod is adopted for workspace %s, not %s; nothing was written", p.workspace, f.Workspace))
	}
	named := make([]string, 0, len(f.Roles))
	for role := range f.Roles {
		named = append(named, role)
	}
	slices.Sort(named)
	served := slices.Sorted(slices.Values(p.cfg.Roles))
	if p.actor {
		served = p.roles
		if served == nil {
			served = named
		}
	}
	if !slices.Equal(named, served) {
		return refuse(fmt.Errorf("launcher: the adoption names the roles %s, and this pod runs %s; nothing was written",
			strings.Join(named, ", "), strings.Join(served, ", ")))
	}
	if p.actor && p.roles == nil {
		slots := p.cfg
		slots.Roles = named
		if err := prepareRoleFiles(slots, AgentSecretsTokenDir+"/"+AgentSecretsTokenFile); err != nil {
			return refuse(err)
		}
	}
	if err := p.writeAdoption(f); err != nil {
		return refuse(err)
	}
	p.issue, p.workspace = f.Issue, f.Workspace
	if p.actor {
		p.roles = named
	}
	if !p.provisioned {
		if len(f.InitArgv) != 0 {
			if err := p.provision(ctx, f); err != nil {
				return refuse(err)
			}
		}
		p.provisioned = true
	}
	return shimwire.LauncherAdoptResult{ID: f.ID, Issue: p.issue, OK: true}
}

// markReady closes ready once an adoption's provision has succeeded (adopt), and does nothing
// before that or after the first close.
func (p *poolLink) markReady() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.provisioned {
		return
	}
	select {
	case <-p.ready:
	default:
		close(p.ready)
	}
}

// writeAdoption writes the files an adoption carries where an issue pod's Secret volumes would
// project them: the store-token directory's first, which the vws sidecar reads, then each role's
// launcher token and gh files under its directory of the roles directory. Every file is replaced
// whole (writeAdopted), so a reader sees the last adoption's file or the one before it. An actor
// mounts no store-token volume, so its launcher makes that directory, and its roles say hello with
// the actor token, so it writes no launcher token.
func (p *poolLink) writeAdoption(f shimwire.LauncherAdopt) error {
	store := filepath.Join(p.cfg.RolesDir, StoreTokenDirName)
	if p.actor && len(f.Provision) != 0 {
		if err := os.MkdirAll(store, 0o700); err != nil {
			return fmt.Errorf("launcher: make the store-token directory: %w", err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(f.Provision)) {
		if err := writeAdopted(store, name, f.Provision[name]); err != nil {
			return fmt.Errorf("launcher: write %s of the store-token directory: %w", name, err)
		}
	}
	for _, role := range slices.Sorted(maps.Keys(f.Roles)) {
		slot := filepath.Join(p.cfg.RolesDir, role)
		var err error
		if p.actor {
			err = writeGitHubFiles(filepath.Join(slot, RoleGHDir), f.Roles[role].GH)
		} else {
			err = writeRoleFiles(slot, f.Roles[role])
		}
		if err != nil {
			return fmt.Errorf("launcher: write role %s's credentials: %w", role, err)
		}
	}
	return nil
}

func (m *manager) refreshGitHub(f shimwire.LauncherRefreshGitHub) shimwire.LauncherRefreshGitHubResult {
	answer := shimwire.LauncherRefreshGitHubResult{ID: f.ID}
	if err := writeGitHubFiles(m.ghRoot(nil), f.GH); err != nil {
		answer.Error = err.Error()
		return answer
	}
	answer.OK = true
	return answer
}

func writeRoleFiles(slot string, files shimwire.LauncherAdoptRole) error {
	if err := writeAdopted(filepath.Join(slot, RoleLauncherDir), LauncherTokenFile, files.LauncherToken+"\n"); err != nil {
		return fmt.Errorf("write the launcher token: %w", err)
	}
	return writeGitHubFiles(filepath.Join(slot, RoleGHDir), files.GH)
}

func writeGitHubFiles(dir string, files map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := writeAdopted(dir, name, files[name]); err != nil {
			return fmt.Errorf("write GitHub file %s: %w", name, err)
		}
	}
	return nil
}

func prepareRoleFiles(cfg Config, brokerTokenFile string) error {
	if cfg.RolesDir == "" {
		return nil
	}
	source, err := os.OpenRoot(filepath.Join(cfg.RolesDir, RoleCredentialsDir))
	if err == nil {
		defer source.Close()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("launcher: open role credentials: %w", err)
	} else if !cfg.Pool && !cfg.Actor {
		return nil
	}

	dirs := []string{RoleLauncherDir, RoleGHDir, RolePrivateDir, RoleStateDir}
	_, brokerErr := os.Stat(brokerTokenFile)
	for _, role := range cfg.Roles {
		slot := filepath.Join(cfg.RolesDir, role)
		for _, name := range dirs {
			if err := os.MkdirAll(filepath.Join(slot, name), 0o700); err != nil {
				return fmt.Errorf("launcher: make slot %s's %s directory: %w", role, name, err)
			}
		}
		if brokerErr == nil {
			if err := os.MkdirAll(brokerKeysForSlot(cfg.RolesDir, role), 0o700); err != nil {
				return fmt.Errorf("launcher: make slot %s's broker key directory: %w", role, err)
			}
		}
		if source != nil {
			if err := copyProjectedRole(source, role, slot); err != nil {
				return fmt.Errorf("launcher: copy slot %s's projected credentials: %w", role, err)
			}
		}
	}
	return nil
}

func copyProjectedRole(source *os.Root, role, slot string) error {
	root, err := source.OpenRoot(role)
	if err != nil {
		return err
	}
	defer root.Close()
	token, err := root.ReadFile(filepath.Join(RoleLauncherDir, LauncherTokenFile))
	if err != nil {
		return err
	}
	files := shimwire.LauncherAdoptRole{LauncherToken: strings.TrimSpace(string(token))}
	if gh, err := root.OpenRoot(RoleGHDir); err == nil {
		defer gh.Close()
		files.GH = make(map[string]string)
		if err := fs.WalkDir(gh.FS(), ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			body, err := gh.ReadFile(filepath.FromSlash(name))
			if err != nil {
				return err
			}
			files.GH[name] = string(body)
			return nil
		}); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return writeRoleFiles(slot, files)
}

// provision runs the adoption's workspace provision, `legion workspace-init provision` as the
// daemon rendered it for this pod, as the launcher's own child: with exactly the environment the
// frame names, in the launcher's working directory (the issue volume's root, as the init container
// of an issue pod works in), its output in the container's log, started through the guard so PID
// 1's reaper leaves its exit to this wait. It runs in a process group of its own, which is stopped
// once provisionBound is spent (SIGTERM, then SIGKILL after procgroup.StopGrace) as the container's
// stop stops it: the git and jj it runs go with it, and the adoption is refused naming the bound.
func (p *poolLink) provision(ctx context.Context, f shimwire.LauncherAdopt) error {
	bounded, cancel := context.WithTimeout(ctx, p.provisionBound)
	defer cancel()
	cmd := exec.CommandContext(bounded, f.InitArgv[0], f.InitArgv[1:]...)
	cmd.Env = slices.Clone(f.InitEnv)
	cmd.Stdout, cmd.Stderr = p.stderr, p.stderr
	killed := procgroup.Configure(cmd)
	err := procgroup.Run(cmd, p.guard.starter())
	switch {
	case killed() && ctx.Err() == nil:
		return fmt.Errorf("launcher: the workspace provision of %s did not end within its bound of %s, and was stopped", f.Issue, p.provisionBound)
	case err != nil:
		return fmt.Errorf("launcher: the workspace provision of %s failed: %w", f.Issue, err)
	}
	return nil
}

// writeAdopted writes content as the file name, a slash-separated path under dir, replacing what
// was there whole: into a new file beside it, created exclusively, then renamed over it. It works
// through an os.Root of dir, so neither a directory it makes nor the file it writes is reached
// through a link that leads out of dir: a role's gh directory is bound into that role's namespace,
// where the role may plant one.
func writeAdopted(dir, name, content string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	local := filepath.FromSlash(name)
	if parent := filepath.Dir(local); parent != "." {
		if err := root.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}
	temporary := filepath.Join(filepath.Dir(local), "."+path.Base(name)+"."+randomID())
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, adoptedFileMode)
	if err != nil {
		return err
	}
	_, err = file.WriteString(content)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = root.Rename(temporary, local)
	}
	if err != nil {
		_ = root.Remove(temporary)
		return err
	}
	return nil
}

// errPoolNotReady is servePool's answer where ctx ended before any adoption's provision succeeded;
// errActorNotReady is an actor link's.
var (
	errPoolNotReady  = errors.New("launcher: the container stopped before the daemon adopted this warm pod")
	errActorNotReady = errors.New("launcher: the actor stopped before the daemon adopted it")
)

// servePool is Run's first step in a warm pod (Config.Pool): it serves the pool connection until
// ctx ends and waits until an adoption's provision has succeeded (serveUntilReady).
func servePool(ctx context.Context, cfg Config, address string, dial transport.Dial, guard *pidGuard) (workspace string, served <-chan struct{}, err error) {
	link, err := newPoolLink(cfg, guard)
	if err != nil {
		return "", nil, err
	}
	return link.serveUntilReady(ctx, address, dial)
}

// serveUntilReady serves the link's connection until ctx ends and waits until an adoption's
// provision has succeeded, answering the workspace that adoption named and a channel closed once
// the connection's goroutine has returned.
func (p *poolLink) serveUntilReady(ctx context.Context, address string, dial transport.Dial) (workspace string, served <-chan struct{}, err error) {
	served = p.run(ctx, address, dial)
	select {
	case <-p.ready:
		return p.adopted(), served, nil
	case <-ctx.Done():
		<-served
		if p.actor {
			return "", served, errActorNotReady
		}
		return "", served, errPoolNotReady
	}
}

// attach makes writer the actor link's open connection, and sends the drain kept for one whose
// daemon takes the actor's frames, when this one's does; one whose write fails stays kept.
func (p *poolLink) attach(writer *shimwire.Writer, actorFrames bool) {
	p.linkMu.Lock()
	defer p.linkMu.Unlock()
	p.writer, p.actorFrames = writer, actorFrames
	if p.drain == nil || !actorFrames {
		return
	}
	if err := writer.WriteFrame(*p.drain); err != nil {
		p.logf("launcher: the kept launcher_drain could not be sent: %v; it is sent at the next actor connection", err)
		return
	}
	p.logf("launcher: sent the kept launcher_drain (reason %s, %d active turns)", p.drain.Reason, p.drain.ActiveTurns)
	p.drain = nil
}

// detach forgets writer once its connection has ended.
func (p *poolLink) detach(writer *shimwire.Writer) {
	p.linkMu.Lock()
	defer p.linkMu.Unlock()
	if p.writer == writer {
		p.writer, p.actorFrames = nil, false
	}
}

// sendDrain sends drain on the actor link's open connection when its daemon takes the actor's
// frames, answering whether it was sent; otherwise, or where the write fails, it keeps drain, in
// place of any drain kept before, for the next connection whose daemon does (attach).
func (p *poolLink) sendDrain(drain shimwire.LauncherDrain) (sent bool, err error) {
	p.linkMu.Lock()
	defer p.linkMu.Unlock()
	if p.writer == nil || !p.actorFrames {
		p.drain = &drain
		return false, nil
	}
	if err := p.writer.WriteFrame(drain); err != nil {
		p.drain = &drain
		return false, err
	}
	p.drain = nil
	return true, nil
}
