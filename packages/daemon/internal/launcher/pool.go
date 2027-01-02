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
// adoption takes as its temporary directory. In an actor, CipherTokenDirName holds the actor token
// for Cipher's audience (AgentSecretsTokenFile), which the actor's launcher keeps fresh there from
// the cipher token route its adoption names, in place of a pod's projected token.
const (
	PoolTokenDirName         = ".pool"
	StoreTokenDirName        = ".store-token"
	WorkspaceInitTempDirName = ".workspace-init-tmp"
	CipherTokenDirName       = ".cipher-token"
)

// ProvisionTokenFile is the store-token file that holds the GitHub token the workspace provision
// clones and fetches with, and ProvisionTokenFileEnv the variable that names its path to `legion
// workspace-init provision`. An actor's adoption carries the token; its launcher writes it under
// its own roles directory, which the actor's template sets and the daemon cannot name, so the
// launcher adds that variable to the provision's environment. It names each other file an actor's
// adoption carries for the provision, NAME, in NAME_FILE the same way, as the git origin's CA
// bundle (workspace.GitOriginCASecret) in workspace.GitOriginCAFileVariable.
const (
	ProvisionTokenFile    = "LEGION_PROVISION_TOKEN"
	ProvisionTokenFileEnv = ProvisionTokenFile + "_FILE"
)

// cipherTokenCheck is how often the actor's launcher reads the cipher token again: a read before the
// token's renewal answers the token it holds, and one after it fetches a fresh token and writes it.
const cipherTokenCheck = time.Minute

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

	actor    bool
	tokens   func(ctx context.Context, fresh bool) (string, error)
	connects int
	roles    []string
	addRoles func([]string)
	added    []string
	// cipher is the source of the actor token for Cipher's audience, from the cipher token route
	// the first adoption named; nil until then, and in a warm pod.
	cipher *actorTokenSource
	// activation reads the actor's current activation UID at each call; nil in a warm pod.
	activation func() (string, error)

	linkMu      sync.Mutex
	writer      *shimwire.Writer
	conn        io.Closer
	actorFrames bool
	// drain is the notice that the daemon has not yet said it has (launcher_drain_taken), kept for
	// each later actor connection; turns counts the active turns each time the notice is written.
	drain *shimwire.LauncherDrain
	turns func() int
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

func newActorLink(cfg Config, guard *pidGuard) *poolLink {
	return &poolLink{
		cfg: cfg, actor: true, tokens: cfg.actorTokens.get, activation: cfg.actorActivation, launcherID: randomID(), guard: guard,
		stderr: redact.Writer(cfg.Stderr), ready: make(chan struct{}), provisionBound: workspace.ProvisionBound,
	}
}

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

func (p *poolLink) adoptedRoles() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.roles)
}

func (p *poolLink) provisionedIssue() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.provisioned {
		return ""
	}
	return p.issue
}

func (p *poolLink) helloActivation() string {
	activation, err := p.currentActivation()
	if err != nil {
		p.logf("launcher: UNKNOWN: the actor's activation could not be read: %v; the hello names no activation", err)
	}
	return activation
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
	if p.actor {
		hello.ActivationUID, hello.AdoptedIssue, hello.AdoptedRoles = p.helloActivation(), p.provisionedIssue(), p.adoptedRoles()
		hello.ProbesImage, hello.ExecsTests = true, execsTests
	}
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
		p.attach(writer, conn, ack.ActorFrames)
		defer p.detach(writer)
	}
	probing, stopProbes := context.WithCancel(ctx)
	defer stopProbes()
	for {
		frame, err := readFrame(reader)
		if err != nil {
			return true, fmt.Errorf("read command: %w", err)
		}
		if list, ok := frame.(shimwire.LauncherSavedList); ok && p.actor {
			result := p.savedList(list.ID)
			p.logf("launcher: launcher_saved_list %s: %d holds, %d unread files", list.ID, len(result.Holds), len(result.Unread))
			if err := writer.WriteFrame(result); err != nil {
				return true, fmt.Errorf("answer launcher_saved_list: %w", err)
			}
			continue
		}
		if taken, ok := frame.(shimwire.LauncherDrainTaken); ok && p.actor {
			if p.drainTaken(taken.ID) {
				p.logf("launcher: the daemon has launcher_drain %s; it is no longer kept", taken.ID)
			}
			continue
		}
		if probe, ok := frame.(shimwire.LauncherProbeImage); ok && p.actor {
			p.logf("launcher: launcher_probe_image %s: running the image's probe within %s", probe.ID, time.Duration(probe.BudgetMs)*time.Millisecond)
			go func() {
				result := p.probeImage(probing, probe)
				p.logf("launcher: launcher_probe_image %s: exit code %d (%s), %d bytes of output (cut: %t), error %q", probe.ID, result.ExitCode, result.Ended, len(result.Output), result.Cut, result.Error)
				if err := writeBounded(conn, writer, result); err != nil {
					p.logf("launcher: answer launcher_probe_image %s: %v", probe.ID, err)
				}
			}()
			continue
		}
		if run, ok := frame.(shimwire.LauncherTestExec); ok && p.actor {
			p.logf("launcher: launcher_test_exec %s: running %q within %s", run.ID, run.Argv, time.Duration(run.TimeoutMs)*time.Millisecond)
			go func() {
				result := p.testExec(probing, run)
				p.logf("launcher: launcher_test_exec %s: exit code %d (%s), error %q", run.ID, result.ExitCode, result.Ended, result.Error)
				if err := writeBounded(conn, writer, result); err != nil {
					p.logf("launcher: answer launcher_test_exec %s: %v", run.ID, err)
				}
			}()
			continue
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
		p.startAdded()
		if err != nil {
			return true, fmt.Errorf("answer launcher_adopt: %w", err)
		}
	}
}

// adopt handles one adoption. It refuses, writing nothing, a frame Validate refuses, one of
// another issue or workspace than the pod's first adoption named, a warm pod's whose roles are not
// exactly the roles its launcher serves, and an actor's that leaves out a role its launcher serves;
// otherwise it writes every file the frame carries (writeAdoption) and, until one has succeeded,
// runs the workspace provision (provision). A provision that failed leaves the pod adopted for the
// issue, so the daemon's next adoption of it runs the provision again; until one succeeds no role
// starts. The roles an actor's later adoption adds start once its answer is written (startAdded).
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
	var added []string
	if p.actor {
		if left := slices.DeleteFunc(slices.Clone(p.roles), func(role string) bool { return slices.Contains(named, role) }); len(left) > 0 {
			return refuse(fmt.Errorf("launcher: the adoption names the roles %s, and this actor runs %s too, which it serves for its whole life; nothing was written",
				strings.Join(named, ", "), strings.Join(left, ", ")))
		}
		added = slices.DeleteFunc(slices.Clone(named), func(role string) bool { return slices.Contains(p.roles, role) })
	} else if served := slices.Sorted(slices.Values(p.cfg.Roles)); !slices.Equal(named, served) {
		return refuse(fmt.Errorf("launcher: the adoption names the roles %s, and this pod runs %s; nothing was written",
			strings.Join(named, ", "), strings.Join(served, ", ")))
	}
	if p.actor && p.cipher == nil && f.CipherTokenURL != "" {
		if err := p.startCipherToken(ctx, f.CipherTokenURL); err != nil {
			return refuse(err)
		}
	}
	if len(added) > 0 {
		slots := p.cfg
		slots.Roles = added
		if err := prepareRoleFiles(slots, podTokenFileOf(p.cfg)); err != nil {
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
	if p.addRoles != nil {
		p.added = append(p.added, added...)
	}
	return shimwire.LauncherAdoptResult{ID: f.ID, Issue: p.issue, OK: true}
}

func (p *poolLink) watchRoles(add func([]string)) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.addRoles = add
	return slices.Clone(p.roles)
}

func (p *poolLink) startAdded() {
	p.mu.Lock()
	add, added := p.addRoles, p.added
	p.added = nil
	p.mu.Unlock()
	if add != nil && len(added) > 0 {
		add(added)
	}
}

// startCipherToken fetches the actor token for Cipher's audience from origin, the cipher token
// route, writes it where each role's login reads a pod's projected token (podTokenFileOf), and keeps
// it fresh there until ctx ends, as the kubelet keeps a pod's projected token fresh. The first write
// comes before any role's files are made, so each slot gets its broker key directory
// (prepareRoleFiles), as in a pod that projects the token.
func (p *poolLink) startCipherToken(ctx context.Context, origin string) error {
	source, err := newActorTokenSource(origin, p.cfg.ActorTokenCAFile, time.Now)
	if err != nil {
		return err
	}
	token, err := source.get(ctx, false)
	if err != nil {
		return fmt.Errorf("launcher: the actor token for Cipher: %w", err)
	}
	file := podTokenFileOf(p.cfg)
	if err := writeAdopted(p.cfg.RolesDir, CipherTokenDirName+"/"+AgentSecretsTokenFile, token); err != nil {
		return fmt.Errorf("launcher: write the actor token for Cipher to %s: %w", file, err)
	}
	p.cipher = source
	mirrored := token
	if err := p.mirrorCipherToken(token); err != nil {
		p.logf("launcher: %v; an enrolled role's shim reads no fresh token there until the next check", err)
		mirrored = ""
	}
	go p.keepCipherToken(ctx, source, token, mirrored)
	return nil
}

// keepCipherToken writes each fresh actor token for Cipher's audience over the last one until ctx
// ends. A fetch or a write that fails leaves the last token in place and is tried again at the next
// check.
func (p *poolLink) keepCipherToken(ctx context.Context, source *actorTokenSource, written, mirrored string) {
	clk := p.clock
	if clk == nil {
		clk = clock.Real()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-clk.After(cipherTokenCheck):
		}
		token, err := source.get(ctx, false)
		if err != nil {
			if ctx.Err() == nil {
				p.logf("launcher: the actor token for Cipher: %v; the roles keep the last token until the next check", err)
			}
			continue
		}
		if token == written && token == mirrored {
			continue
		}
		if token != written {
			if err := writeAdopted(p.cfg.RolesDir, CipherTokenDirName+"/"+AgentSecretsTokenFile, token); err != nil {
				p.logf("launcher: write the actor token for Cipher: %v; the roles keep the last token until the next check", err)
				continue
			}
			written = token
		}
		if err := p.mirrorCipherToken(token); err != nil {
			p.logf("launcher: %v; an enrolled role's shim keeps the last token until the next check", err)
			continue
		}
		mirrored = token
	}
}

func (p *poolLink) mirrorCipherToken(token string) error {
	if err := writeAdopted(p.cfg.fixedRoot(), agentSecretsTokenDirName+"/"+AgentSecretsTokenFile, token); err != nil {
		return fmt.Errorf("write the actor token for Cipher to %s, where an enrolled role's shim reads it: %w",
			filepath.Join(p.cfg.fixedRoot(), agentSecretsTokenDirName, AgentSecretsTokenFile), err)
	}
	return nil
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
// whole (writeAdopted), so a reader sees the last adoption's file or the one before it.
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
	if p.actor {
		for _, name := range slices.Sorted(maps.Keys(f.Provision)) {
			cmd.Env = append(cmd.Env, name+"_FILE="+filepath.Join(p.cfg.RolesDir, StoreTokenDirName, name))
		}
	}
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

var (
	errPoolNotReady  = errors.New("launcher: the container stopped before the daemon adopted this warm pod")
	errActorNotReady = errors.New("launcher: the actor stopped before the daemon adopted it")
)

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

func (p *poolLink) attach(writer *shimwire.Writer, conn io.Closer, actorFrames bool) {
	p.linkMu.Lock()
	defer p.linkMu.Unlock()
	p.writer, p.conn, p.actorFrames = writer, conn, actorFrames
	if p.drain == nil || !actorFrames || p.dropStaleDrain() {
		return
	}
	drain := p.counted(*p.drain)
	if err := writeBounded(conn, writer, drain); err != nil {
		p.logf("launcher: the kept launcher_drain %s could not be sent: %v; it is sent at the next actor connection", drain.ID, err)
		return
	}
	p.logf("launcher: sent the kept launcher_drain %s (reason %s, %d active turns); it is kept until the daemon answers that it has it",
		drain.ID, drain.Reason, drain.ActiveTurns)
}

func (p *poolLink) detach(writer *shimwire.Writer) {
	p.linkMu.Lock()
	defer p.linkMu.Unlock()
	if p.writer == writer {
		p.writer, p.conn, p.actorFrames = nil, nil, false
	}
}

// countTurns sets how the link counts the active turns in a drain notice that it writes.
func (p *poolLink) countTurns(turns func() int) {
	p.linkMu.Lock()
	defer p.linkMu.Unlock()
	p.turns = turns
}

// counted is drain with the active turns counted now.
func (p *poolLink) counted(drain shimwire.LauncherDrain) shimwire.LauncherDrain {
	if p.turns != nil {
		drain.ActiveTurns = p.turns()
	}
	return drain
}

// sendDrain reports a drain for reason: the notice that the daemon does not have yet, or a new one.
// The link keeps it until the daemon answers launcher_drain_taken of its ID, and writes it now when
// a connection whose daemon takes it is open. sent says whether it was written; err why a write
// failed.
func (p *poolLink) sendDrain(reason string) (drain shimwire.LauncherDrain, sent bool, err error) {
	p.linkMu.Lock()
	defer p.linkMu.Unlock()
	p.dropStaleDrain()
	if p.drain == nil {
		activation, readErr := p.currentActivation()
		if readErr != nil {
			p.logf("launcher: UNKNOWN: the actor's activation could not be read: %v; the drain names no activation", readErr)
		}
		p.drain = &shimwire.LauncherDrain{ID: "drain-" + randomID(), Reason: reason, ActivationUID: activation}
	}
	drain = p.counted(*p.drain)
	if p.writer == nil || !p.actorFrames {
		return drain, false, nil
	}
	if err := writeBounded(p.conn, p.writer, drain); err != nil {
		return drain, false, err
	}
	return drain, true, nil
}

// currentActivation reads the actor's activation UID now. Agent Substrate writes a new one at each
// resume while PID 1 runs, so the link reads it at each use and keeps only the one each drain notice
// came in. "" with no error means the link has no reader (a warm pod).
func (p *poolLink) currentActivation() (string, error) {
	if p.activation == nil {
		return "", nil
	}
	return p.activation()
}

// dropStaleDrain drops the kept drain notice when the actor runs another activation than the one
// its SIGTERM came in, and answers whether it did: Agent Substrate stops only the signaled
// activation's process, and a resume since then made a new activation, which the SIGTERM does not
// stop. It holds linkMu. A notice that names no activation, or an activation that cannot be read
// now, keeps the notice: the daemon only logs a drain and alerts on it.
func (p *poolLink) dropStaleDrain() bool {
	if p.drain == nil || p.drain.ActivationUID == "" {
		return false
	}
	current, err := p.currentActivation()
	switch {
	case err != nil:
		p.logf("launcher: UNKNOWN: the actor's activation could not be read: %v; the kept launcher_drain %s of activation %s is kept", err, p.drain.ID, p.drain.ActivationUID)
		return false
	case current == "" || current == p.drain.ActivationUID:
		return false
	}
	p.logf("launcher: the kept launcher_drain %s came in activation %s, and the actor runs activation %s since a resume: the SIGTERM no longer stops it, so the notice is dropped",
		p.drain.ID, p.drain.ActivationUID, current)
	p.drain = nil
	return true
}

// savedList answers launcher_saved_list with the saved reports of the actor's roles only once the
// issue volume that holds them is mounted. Before that, a read of the state homes finds nothing, which
// the daemon would take as no saved report and delete the actor with its volume; the answer is an
// error in its place, which keeps them.
func (p *poolLink) savedList(id string) shimwire.LauncherSavedListResult {
	mounted := p.cfg.volumeMounted
	if mounted == nil {
		mounted = func() (bool, error) { return volumeMountedAt(VolumeRoot) }
	}
	switch ok, err := mounted(); {
	case err != nil:
		return shimwire.LauncherSavedListResult{ID: id, Error: fmt.Sprintf("launcher: cannot tell whether the issue volume %s is mounted, so the saved reports are not read: %v", VolumeRoot, err)}
	case !ok:
		return shimwire.LauncherSavedListResult{ID: id, Error: fmt.Sprintf("launcher: the issue volume %s is not mounted, so no saved report can be read yet", VolumeRoot)}
	}
	return savedListResult(id, p.cfg.roleStateHomes())
}

// drainTaken forgets the kept notice id, which the daemon says it has, and says whether it was the
// kept one.
func (p *poolLink) drainTaken(id string) bool {
	p.linkMu.Lock()
	defer p.linkMu.Unlock()
	if p.drain == nil || p.drain.ID != id {
		return false
	}
	p.drain = nil
	return true
}

const actorWriteBound = 10 * time.Second

func writeBounded(conn io.Closer, writer *shimwire.Writer, frame shimwire.Frame) error {
	ctx, cancel := context.WithTimeout(context.Background(), actorWriteBound)
	defer cancel()
	wrote := make(chan error, 1)
	go func() { wrote <- writer.WriteFrameContext(ctx, frame) }()
	select {
	case err := <-wrote:
		return err
	case <-ctx.Done():
		if conn != nil {
			_ = conn.Close()
		}
		return fmt.Errorf("the %s frame was not written within %s, so its connection is closed", frame.FrameType(), actorWriteBound)
	}
}
