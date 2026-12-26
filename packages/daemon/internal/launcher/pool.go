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

const adoptedFileMode = 0o400

type poolLink struct {
	cfg            Config
	token          string
	launcherID     string
	guard          *pidGuard
	stderr         io.Writer
	clock          redialClock
	provisionBound time.Duration

	mu          sync.Mutex
	issue       string
	workspace   string
	provisioned bool
	ready       chan struct{}
}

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

func (p *poolLink) logf(format string, args ...any) {
	if p.stderr != nil {
		fmt.Fprintf(p.stderr, format+"\n", args...)
	}
}

func (p *poolLink) adopted() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.workspace
}

func (p *poolLink) run(ctx context.Context, address string) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		clk := p.clock
		if clk == nil {
			clk = clock.Real()
		}
		var failed redial.Log
		for {
			acknowledged, err := p.serve(ctx, address)
			if ctx.Err() != nil {
				return
			}
			if acknowledged {
				failed.Connected()
			}
			switch failed.Failed(clk.Now(), err) {
			case redial.Failure:
				p.logf("launcher: pool connection: %v; reconnecting", err)
			case redial.Still:
				p.logf("launcher: pool connection: %v; still failing, %d failures since %s; reconnecting",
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

func (p *poolLink) serve(ctx context.Context, address string) (acknowledged bool, err error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return false, fmt.Errorf("dial %s: %w", address, err)
	}
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	writer := shimwire.NewWriter(conn)
	hello := shimwire.LauncherHello{Token: p.token, Sandbox: p.cfg.Sandbox, PodUID: p.cfg.PodUID, LauncherID: p.launcherID, Pool: true}
	if err := writer.WriteFrame(hello); err != nil {
		return false, fmt.Errorf("hello: %w", err)
	}
	reader := shimwire.NewReader(conn)
	frame, err := readFrame(reader)
	if err != nil {
		return false, fmt.Errorf("hello acknowledgement: %w", err)
	}
	if _, ok := frame.(shimwire.LauncherHelloAck); !ok {
		return false, fmt.Errorf("hello acknowledgement: got %T, want launcher_hello_ack", frame)
	}
	p.logf("launcher: connected to the daemon at %s as the pool launcher %s (sandbox %s, pod %s)", address, p.launcherID, p.cfg.Sandbox, p.cfg.PodUID)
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
		p.markReady()
		if err != nil {
			return true, fmt.Errorf("answer launcher_adopt: %w", err)
		}
	}
}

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
	if !slices.Equal(named, served) {
		return refuse(fmt.Errorf("launcher: the adoption names the roles %s, and this pod runs %s; nothing was written",
			strings.Join(named, ", "), strings.Join(served, ", ")))
	}
	if err := p.writeAdoption(f); err != nil {
		return refuse(err)
	}
	p.issue, p.workspace = f.Issue, f.Workspace
	if !p.provisioned {
		if err := p.provision(ctx, f); err != nil {
			return refuse(err)
		}
		p.provisioned = true
	}
	return shimwire.LauncherAdoptResult{ID: f.ID, Issue: p.issue, OK: true}
}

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

func (p *poolLink) writeAdoption(f shimwire.LauncherAdopt) error {
	store := filepath.Join(p.cfg.RolesDir, StoreTokenDirName)
	for _, name := range slices.Sorted(maps.Keys(f.Provision)) {
		if err := writeAdopted(store, name, f.Provision[name]); err != nil {
			return fmt.Errorf("launcher: write %s of the store-token directory: %w", name, err)
		}
	}
	for _, role := range slices.Sorted(maps.Keys(f.Roles)) {
		if err := writeRoleFiles(filepath.Join(p.cfg.RolesDir, role), f.Roles[role]); err != nil {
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
	} else if !cfg.Pool {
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

var errPoolNotReady = errors.New("launcher: the container stopped before the daemon adopted this warm pod")

func servePool(ctx context.Context, cfg Config, address string, guard *pidGuard) (workspace string, served <-chan struct{}, err error) {
	link, err := newPoolLink(cfg, guard)
	if err != nil {
		return "", nil, err
	}
	served = link.run(ctx, address)
	select {
	case <-link.ready:
		return link.adopted(), served, nil
	case <-ctx.Done():
		<-served
		return "", served, errPoolNotReady
	}
}
