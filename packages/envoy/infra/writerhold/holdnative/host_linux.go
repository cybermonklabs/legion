package holdnative

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/infra/writerhold"
)

// Server declares one nats-server child. All servers read one shared configuration
// directory; their explicit environments supply their individual names, ports and stores.
// Ports must be fixed across restarts and bound on 127.0.0.1 by that child itself.
type Server struct {
	Name                    string
	Env                     []string
	ClientPort, MonitorPort int
}

// HostConfig pins the external binary and release and declares how its servers start.
// ConfigDir must be an existing directory inside Run.Dir(), containing only regular
// configuration files. ConfigFile is its entry file. No command-line override is added.
type HostConfig struct {
	Binary, Version, ConfigDir, ConfigFile string
	Servers                                []Server
}

// Host implements only physical hosting, not DiskHost or any hold proof decision.
// Its processes must be started by the driver before any hold command runs.
type Host struct {
	run    *Run
	config HostConfig
	child  map[string]*Process
	http   *http.Client
}

var _ writerhold.Host = (*Host)(nil)

var releaseVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func NewHost(run *Run, config HostConfig) (*Host, error) {
	if run == nil || len(config.Servers) == 0 || !releaseVersion.MatchString(config.Version) || !fileName(config.ConfigFile) {
		return nil, errors.New("a native host needs a run, declared servers, a major.minor.patch version and a configuration entry file")
	}
	dir, err := run.directory(config.ConfigDir)
	if err != nil {
		return nil, err
	}
	config.ConfigDir = dir
	config.Servers = slices.Clone(config.Servers)
	names, ports := map[string]bool{}, map[int]bool{}
	for i := range config.Servers {
		s := &config.Servers[i]
		if !fileName(s.Name) || names[s.Name] {
			return nil, errors.New("a native host's declared server has an invalid or duplicate name")
		}
		names[s.Name] = true
		for _, port := range []int{s.ClientPort, s.MonitorPort} {
			if port < 1 || port > 65535 || ports[port] {
				return nil, errors.New("declared client and monitor ports must be distinct numbers in 1..65535")
			}
			ports[port] = true
		}
		if _, err := environment(s.Env); err != nil {
			return nil, err
		}
	}
	h := &Host{run: run, config: config, child: make(map[string]*Process, len(config.Servers)),
		http: &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}}
	for i, server := range config.Servers {
		p, err := run.NewProcess(Command{Name: server.Name, Path: config.Binary, Dir: dir,
			Args: []string{"--config", filepath.Join(dir, config.ConfigFile)}, Env: server.Env})
		if err != nil {
			return nil, err
		}
		h.child[server.Name] = p
		h.config.Servers[i].Env = nil // The immutable Process command owns the environment.
	}
	return h, nil
}

// Process returns the same logical child before and after a restart. Its History
// retains every generation's PID/starttime, log and reaped exit for the driver.
func (h *Host) Process(server string) (*Process, error) {
	p, ok := h.child[server]
	if !ok {
		return nil, fmt.Errorf("server %q is not declared", server)
	}
	return p, nil
}

func (h *Host) Servers(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	names := make([]string, len(h.config.Servers))
	for i, server := range h.config.Servers {
		names[i] = server.Name
	}
	return names, nil
}

func (h *Host) server(name string) (Server, *Process, error) {
	p, err := h.Process(name)
	if err != nil {
		return Server{}, nil, err
	}
	for _, server := range h.config.Servers {
		if server.Name == name {
			return server, p, nil
		}
	}
	return Server{}, nil, errors.New("the declared server has no launch record")
}

// Reach maps the hold's logical ports to this server's own kernel-observed socket.
// No forwarder is needed; stop releases nothing because the caller owns no listener.
func (h *Host) Reach(ctx context.Context, name string, port int) (string, func(), error) {
	s, p, err := h.server(name)
	if err != nil {
		return "", nil, err
	}
	var physical int
	switch port {
	case writerhold.ClientPort:
		physical = s.ClientPort
	case writerhold.MonitorPort:
		physical = s.MonitorPort
	default:
		return "", nil, fmt.Errorf("logical port %d is neither the client nor monitor port", port)
	}
	if err := listening(ctx, p.current(), physical); err != nil {
		return "", nil, err
	}
	return address(physical), func() {}, nil
}

type fileRecord struct {
	Device, Inode uint64
	Size          int64
	Mode          os.FileMode
	Modified      time.Time
	Changed       syscall.Timespec
}

func record(info os.FileInfo) fileRecord {
	stat := info.Sys().(*syscall.Stat_t)
	return fileRecord{Device: uint64(stat.Dev), Inode: stat.Ino, Size: info.Size(),
		Mode: info.Mode(), Modified: info.ModTime(), Changed: stat.Ctim}
}

func configuration(ctx context.Context, dir string) (map[string]string, string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, "", err
	}
	files := make(map[string]string, len(entries))
	records := make(map[string]fileRecord, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		path := filepath.Join(dir, entry.Name())
		before, err := os.Lstat(path)
		if err != nil {
			return nil, "", err
		}
		if !before.Mode().IsRegular() {
			return nil, "", fmt.Errorf("configuration entry %q is not a regular file", entry.Name())
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return nil, "", err
		}
		after, err := os.Lstat(path)
		if err != nil {
			return nil, "", err
		}
		if record(before) != record(after) {
			return nil, "", fmt.Errorf("configuration file %q changed during its read", entry.Name())
		}
		files[entry.Name()], records[entry.Name()] = string(text), record(after)
	}
	version, err := digestRecord(struct {
		Files   map[string]string
		Records map[string]fileRecord
	}{files, records})
	return files, version, err
}

func digestRecord(value any) (string, error) {
	text, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(text)), nil
}

// launch is the actual command, cwd and complete initial environment, without
// generation-specific identity. An unchanged physical restart retains this revision.
type launch struct {
	Name, Executable, Directory string
	Command                     []string
	Environment                 map[string]writerhold.EnvValue
}

func (h *Host) launches(ctx context.Context, digestServer string) ([]ProcessFacts, []writerhold.ServerSource, string, error) {
	facts := make([]ProcessFacts, len(h.config.Servers))
	sources := make([]writerhold.ServerSource, len(facts))
	records := make([]launch, len(facts))
	for i, server := range h.config.Servers {
		f, err := processFacts(ctx, h.child[server.Name].current(), digestServer == "" || digestServer == server.Name)
		if err != nil {
			return nil, nil, "", fmt.Errorf("read server %s's process: %w", server.Name, err)
		}
		env, err := environment(f.Environment)
		if err != nil {
			return nil, nil, "", err
		}
		facts[i] = f
		sources[i] = writerhold.ServerSource{Name: server.Name, Env: env}
		records[i] = launch{Name: server.Name, Executable: f.Executable,
			Directory: f.Directory, Command: f.Command, Environment: env}
	}
	revision, err := digestRecord(records)
	return facts, sources, revision, err
}

// Source reads real files and every live child's /proc records. The release is the
// driver's declared pin, like an image tag; the digest is of executable bytes, not
// an OCI image or the driver's supplied expectation. The core checks /varz's release.
func (h *Host) Source(ctx context.Context) (*writerhold.Source, error) {
	files, version, err := configuration(ctx, h.config.ConfigDir)
	if err != nil {
		return nil, err
	}
	facts, servers, revision, err := h.launches(ctx, "")
	if err != nil {
		return nil, err
	}
	binary := h.child[h.config.Servers[0].Name].command.Path
	digest, err := digestFile(ctx, binary)
	if err != nil {
		return nil, err
	}
	for i, f := range facts {
		p := h.child[h.config.Servers[i].Name]
		if f.Executable != binary || f.Digest != digest || f.Directory != h.config.ConfigDir ||
			len(f.Command) != len(p.command.Args)+1 || f.Command[0] != binary || !slices.Equal(f.Command[1:], p.command.Args) {
			return nil, fmt.Errorf("server %s does not run the declared binary with --config alone in the configuration directory", f.Identity.Name)
		}
		declared, err := environment(p.command.Env)
		if err != nil {
			return nil, err
		}
		if !maps.Equal(declared, servers[i].Env) {
			return nil, fmt.Errorf("server %s's initial environment differs from its launch record (not echoed)", f.Identity.Name)
		}
	}
	return &writerhold.Source{
		Namespace: h.run.dir, ConfigMapName: filepath.Base(h.config.ConfigDir), StatefulSetName: "owned-processes",
		ResourceVersion: version, Files: files, ConfigFile: h.config.ConfigFile,
		Image: writerhold.ImageRef{Reference: "file://" + binary + "@" + digest, Repository: "file://" + binary,
			Tag: h.config.Version, Version: h.config.Version, Digest: digest},
		UpdateRevision: revision, ClaimTemplate: "store", Servers: servers,
	}, nil
}

func (h *Host) Verify(ctx context.Context, r *writerhold.Render, name string) ([]string, error) {
	if r == nil {
		return nil, errors.New("there is no checked render")
	}
	if _, err := h.Process(name); err != nil {
		return nil, err
	}
	files, version, err := configuration(ctx, h.config.ConfigDir)
	if err != nil {
		return nil, err
	}
	facts, _, revision, err := h.launches(ctx, name)
	if err != nil {
		return nil, err
	}
	var findings []string
	if version != r.ResourceVersion || !maps.Equal(files, r.Files) {
		findings = append(findings, "the native configuration files changed since step 1")
	}
	if revision != r.UpdateRevision {
		findings = append(findings, "the native command, executable path, directory or environment changed since step 1")
	}
	for _, f := range facts {
		if f.Identity.Name == name && f.Digest != r.Image.Digest {
			findings = append(findings, fmt.Sprintf("server %s runs executable %s, not step 1's %s", name, f.Digest, r.Image.Digest))
		}
	}
	return findings, nil
}

// storeDirectory reads only the physical storage path from the real server's /varz.
// It neither supplies nor judges server-id, version, config_digest or any proof result.
// nats-server reports the effective directory including its /jetstream suffix.
func (h *Host) storeDirectory(ctx context.Context, name string) (string, os.FileInfo, error) {
	s, p, err := h.server(name)
	if err != nil {
		return "", nil, err
	}
	g := p.current()
	if err := listening(ctx, g, s.MonitorPort); err != nil {
		return "", nil, err
	}
	var observed struct {
		JetStream struct {
			Config struct {
				StoreDir string `json:"store_dir"`
			} `json:"config"`
		} `json:"jetstream"`
	}
	monitor := writerhold.NewHTTPMonitor("http://"+address(s.MonitorPort), h.http)
	if err := monitor.Get(ctx, "/varz", &observed); err != nil {
		return "", nil, err
	}
	if err := live(g); err != nil {
		return "", nil, err
	}
	dir, err := h.run.directory(observed.JetStream.Config.StoreDir)
	if err != nil {
		return "", nil, fmt.Errorf("read server %s's actual JetStream directory inside this run: %w", name, err)
	}
	info, err := h.run.pinDirectory(dir)
	return dir, info, err
}

// Store uses the real effective JetStream directory's device/inode, not a name or
// an invented persistent disk id. Replacing the directory changes Volume. No file
// inside it is created, removed or rewritten by this adapter.
func (h *Host) Store(ctx context.Context, r *writerhold.Render, name, step string) (writerhold.ClaimBinding, string, error) {
	if r == nil {
		return writerhold.ClaimBinding{}, "", errors.New("there is no checked render")
	}
	dir, info, err := h.storeDirectory(ctx, name)
	if err != nil {
		return writerhold.ClaimBinding{}, "", err
	}
	stat := info.Sys().(*syscall.Stat_t)
	binding := writerhold.ClaimBinding{Claim: r.Claim(name),
		Volume: fmt.Sprintf("file://%s#device=%d,inode=%d", dir, stat.Dev, stat.Ino)}
	for _, other := range h.config.Servers {
		if other.Name == name {
			continue
		}
		otherDir, otherInfo, err := h.storeDirectory(ctx, other.Name)
		if err != nil {
			return writerhold.ClaimBinding{}, "", err
		}
		if os.SameFile(info, otherInfo) || strings.HasPrefix(dir+"/", otherDir+"/") || strings.HasPrefix(otherDir+"/", dir+"/") {
			return binding, fmt.Sprintf("servers %s and %s have shared or overlapping JetStream directories", name, other.Name), nil
		}
	}
	return binding, "", nil
}

const stopGrace = 10 * time.Second

// Restart holds the run's lifecycle lock while checking every declared peer's own
// sockets, stopping/reaping the old child, starting its replacement, and waiting for
// its own sockets. The core then performs its unchanged proof before the next stop.
func (h *Host) Restart(ctx context.Context, name string, limit time.Duration) (writerhold.Exit, error) {
	if limit <= 0 {
		return writerhold.Exit{}, errors.New("a physical restart requires a positive bound")
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if err := h.run.lock(ctx); err != nil {
		return writerhold.Exit{}, err
	}
	defer h.run.unlock()
	_, p, err := h.server(name)
	if err != nil {
		return writerhold.Exit{}, err
	}
	for _, server := range h.config.Servers {
		g := h.child[server.Name].current()
		for _, port := range []int{server.ClientPort, server.MonitorPort} {
			if err := listening(ctx, g, port); err != nil {
				return writerhold.Exit{}, fmt.Errorf("do not stop %s while declared server %s is down or unreadable: %w", name, server.Name, err)
			}
		}
	}
	exit, err := p.stop(ctx, stopGrace)
	if err != nil {
		return exit, err
	}
	if _, err := p.start(ctx); err != nil {
		return exit, err
	}
	s, _, _ := h.server(name)
	for _, port := range []int{s.ClientPort, s.MonitorPort} {
		if err := p.WaitListening(ctx, port); err != nil {
			return exit, err
		}
	}
	return exit, nil
}
