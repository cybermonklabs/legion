package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var (
	roleHome       = Home
	roleHomeMounts = HomeMountsDir
	roleFixedRoot  = FixedRoot
	roleSystemRoot = "/"
)

func systemPath(path string) string { return filepath.Join(roleSystemRoot, path) }

// RoleCover is the directories of an issue pod's roles container that a role's own namespace and
// the cache trimmer's deleter are each built over: the roles directory, which holds every role's
// launcher token and its own gh, private, state and agent-secrets directories; the home mounts
// directory, where the container mounts the pod's shared config home and an operator's mount
// (layout.go); the home, whose files are the lower layer each role's own home overlays; and the
// fixed root, under which the role's own directories are bound back at the paths every role is
// told; and, in a virtual-mode pod, vwsd's admin directory, which every namespace built from it
// covers.
//
// It is one value rather than a field of each caller's own: the launcher builds it once
// (roleCoverFor), role-init carries it (RoleInitConfig), every sweep's deleter is given it
// (trimDeleteLaunch, VolumeTrimDelete), one table registers its flags on both command lines and
// writes them back out (roleCoverFlags), and both namespaces are built from the paths it names
// (RoleCover.replaced). What the one table guarantees is that both command lines write and read
// the same directories. A directory added to it is still several edits: its field here, its row
// of roleCoverFlags, its value in roleCoverFor and in the layout LayOutRole makes, and its row of
// RoleCover.replaced.
type RoleCover struct {
	RolesDir   string `json:"rolesDir"`
	Home       string `json:"home"`
	HomeMounts string `json:"homeMounts"`
	FixedRoot  string `json:"fixedRoot"`
	AdminDir   string `json:"adminDir"`
}

var roleCoverFlags = []struct {
	flag, what, usage string
	def               func() string
	at                func(*RoleCover) *string
	optional          bool
}{
	{
		flag: "roles-dir", what: "roles directory",
		usage: "the container-level per-slot root: each slot's launcher token, gh bundle and private, state and agent-secrets directories under <dir>/<slot>, a slot being named for the agent that runs in it",
		def:   func() string { return "" },
		at:    func(c *RoleCover) *string { return &c.RolesDir },
	},
	{
		flag: "home", what: "home",
		usage: "the home directory a role's own layer covers, and which the deleter covers before it removes anything",
		def:   func() string { return roleHome },
		at:    func(c *RoleCover) *string { return &c.Home },
	},
	{
		flag: "home-mounts", what: "home mounts directory",
		usage: "where the container mounts every volume that belongs under the home, at the same relative path",
		def:   func() string { return roleHomeMounts },
		at:    func(c *RoleCover) *string { return &c.HomeMounts },
	},
	{
		flag: "fixed-root", what: "fixed root",
		usage: "the root the role's own directories are bound back under",
		def:   func() string { return roleFixedRoot },
		at:    func(c *RoleCover) *string { return &c.FixedRoot },
	},
	{
		flag: "admin-dir", what: "vwsd admin directory",
		usage:    "the directory vwsd serves its admin socket in, in a virtual-mode pod: every namespace built from the cover is given an empty read-only filesystem over it; empty in a pod with no vwsd",
		def:      func() string { return "" },
		at:       func(c *RoleCover) *string { return &c.AdminDir },
		optional: true,
	},
}

// CoverFlagSet is where RoleCoverFlags registers the cover's flags: cobra's pflag.FlagSet, which
// the two hidden subcommands read their flags with, and the standard library's flag.FlagSet, which
// a test reads a command line back with, each have this StringVar.
type CoverFlagSet interface {
	StringVar(p *string, name, value, usage string)
}

// RoleCoverFlags registers the cover's flags on flags and answers what they were set to: the one
// registration both hidden subcommands make, so neither can be given a directory the other is not
// (cmd/legion/launcher.go).
func RoleCoverFlags(flags CoverFlagSet) func() RoleCover {
	var cover RoleCover
	for _, named := range roleCoverFlags {
		flags.StringVar(named.at(&cover), named.flag, named.def(), named.usage)
	}
	return func() RoleCover { return cover }
}

func (c RoleCover) flags() []string {
	argv := make([]string, 0, 2*len(roleCoverFlags))
	for _, named := range roleCoverFlags {
		argv = append(argv, "--"+named.flag, *named.at(&c))
	}
	return argv
}

func (c RoleCover) validate(command string) error {
	for _, named := range roleCoverFlags {
		if path := *named.at(&c); !filepath.IsAbs(path) && !(named.optional && path == "") {
			return fmt.Errorf("%s: %s %q is not absolute", command, named.what, path)
		}
	}
	if overlaps(c.HomeMounts, c.Home) {
		return fmt.Errorf("%s: home mounts %q is not a directory apart from the home %q", command, c.HomeMounts, c.Home)
	}
	return nil
}

func roleCoverFor(rolesDir string, virtualPod bool) RoleCover {
	cover := RoleCover{RolesDir: rolesDir, Home: roleHome, HomeMounts: roleHomeMounts, FixedRoot: roleFixedRoot}
	if virtualPod {
		cover.AdminDir = vwsAdminDir
	}
	return cover
}

type roleReplacementKind int

const (
	roleBound roleReplacementKind = iota
	roleOverlaid
	roleMemory
	roleTerminals
	roleQueues
	roleProc
	roleHidden
	roleAdmin
)

type roleReplacement struct {
	path     string
	kind     roleReplacementKind
	from     func(role, homes string) string
	inHomes  bool
	carried  bool
	optional bool
}

func (c RoleCover) replaced() []roleReplacement {
	fixed := func(name string, optional bool) roleReplacement {
		return roleReplacement{
			path: filepath.Join(c.FixedRoot, name), kind: roleBound, optional: optional,
			from: func(role, _ string) string { return filepath.Join(role, name) },
		}
	}
	temporary := func(path, own string) roleReplacement {
		return roleReplacement{
			path: systemPath(path), kind: roleBound, carried: true, inHomes: true,
			from: func(_, homes string) string { return filepath.Join(homes, own) },
		}
	}
	memory := func(path string) roleReplacement {
		return roleReplacement{path: systemPath(path), kind: roleMemory, carried: true, optional: true}
	}
	replaced := []roleReplacement{
		fixed(RoleGHDir, false),
		fixed(RolePrivateDir, false),
		fixed(RoleStateDir, false),
		fixed(RoleAgentSecretsDir, true),
		{path: c.Home, kind: roleOverlaid},
		temporary("tmp", "tmp"),
		temporary("var/tmp", "var-tmp"),
		memory("run/lock"),
		memory("var/lock"),
		memory("dev/shm"),
		{path: systemPath("dev/pts"), kind: roleTerminals, optional: true},
		{path: systemPath("dev/mqueue"), kind: roleQueues, optional: true},
		{path: c.RolesDir, kind: roleHidden},
		{path: c.HomeMounts, kind: roleHidden},
	}
	if c.AdminDir != "" {
		replaced = append(replaced, roleReplacement{path: c.AdminDir, kind: roleAdmin})
	}
	return append(replaced, roleReplacement{path: systemPath("proc"), kind: roleProc})
}

func eachReplaced(cover RoleCover, replace func(roleReplacement, string) error) error {
	replaced := map[string]bool{}
	for _, candidate := range cover.replaced() {
		path, err := filepath.EvalSymlinks(candidate.path)
		switch {
		case errors.Is(err, fs.ErrNotExist) && candidate.optional:
			continue
		case err != nil:
			return fmt.Errorf("the path %s a namespace of its own replaces: %w", candidate.path, err)
		case replaced[path]:
			continue
		}
		replaced[path] = true
		if err := replace(candidate, path); err != nil {
			return err
		}
	}
	return nil
}

func (c RoleCover) requiredUnder(root string) []string {
	var paths []string
	for _, replaced := range c.replaced() {
		if !replaced.optional && strings.HasPrefix(replaced.path, root+string(filepath.Separator)) {
			paths = append(paths, replaced.path)
		}
	}
	return paths
}

// RoleInitConfig is `legion launcher role-init`'s resolved flags: the cover its namespace is built
// over, the role whose namespaces this process is the init of and the generation it runs, the pipe
// it writes the shim's own wait status to, the shim argv it runs as its child, and whether the pod
// runs in a GKE Sandbox microVM.
type RoleInitConfig struct {
	RoleCover
	Role       string    `json:"role"`
	Generation uint64    `json:"generation"`
	StatusFD   int       `json:"statusFd"`
	Argv       []string  `json:"argv"`
	MicroVM    bool      `json:"microVM"`
	Stdout     io.Writer `json:"-"`
	Stderr     io.Writer `json:"-"`
}

// MicroVMFlag is the flag `legion launcher` itself, `legion launcher role-init`, `legion launcher
// volume-trim-delete`, `legion launcher workspace-read`, `legion launcher pack-refs` and `legion
// launcher watchman` are each told a microVM pod by: the pod builder renders it on a microVM pod's
// launcher (runtime/sandbox's microVMLauncher), the launcher writes it on each of its subcommands'
// command lines from Config.MicroVM (roleInitLaunch, trimDeleteLaunch, workspaceReadLaunch,
// packLaunch, watchmanLaunch), and all six commands register it under this name with
// MicroVMFlagUsage, the subcommands beside their cover (RoleCoverFlags). It is a bool, which
// CoverFlagSet, a table of directories, does not register.
const (
	MicroVMFlag      = "microvm"
	MicroVMFlagUsage = "the pod runs in a GKE Sandbox microVM rather than under gVisor"
)

func launcherUIDMap(text string) bool {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 1 {
		return false
	}
	fields := strings.Fields(lines[0])
	if len(fields) != 3 || fields[0] != "0" || fields[2] != "1" {
		return false
	}
	_, err := strconv.ParseUint(fields[1], 10, 32)
	return err == nil
}

func requireLauncherNamespace(command string) error {
	body, err := os.ReadFile("/proc/self/uid_map")
	if err != nil {
		return fmt.Errorf("%s: read this process's user namespace map: %w", command, err)
	}
	if launcherUIDMap(string(body)) {
		return nil
	}
	var lines []string
	for line := range strings.Lines(string(body)) {
		if fields := strings.Fields(line); len(fields) > 0 {
			lines = append(lines, strings.Join(fields, " "))
		}
	}
	return fmt.Errorf("%s: runs only under the launcher, which clones it into a user namespace of its own that maps one uid, `0 <uid> 1`; this process's /proc/self/uid_map reads %q",
		command, strings.Join(lines, "; "))
}

func requireLaunched(command string, microVM bool) error {
	if microVM {
		return requireLauncherNamespace(command)
	}
	if os.Getpid() != 1 {
		return fmt.Errorf("%s: not the init of a PID namespace of its own", command)
	}
	return nil
}

const roleStatusFD = 3

const roleNamespaceDrain = 2 * time.Second

var roleDrainBound = roleNamespaceDrain

var coverAdminDir = mountAdminDir

const (
	roleDrainEmptied = "the role's namespace emptied"
	roleDrainBounded = "the role's processes still ran"
)

// RoleInitSetupFailedExit is the exit status `legion launcher role-init` uses for one thing alone:
// it failed before it started the shim, setting up the role's namespaces or starting the shim
// itself. Every other end of role-init is told apart from it: once the shim started, role-init
// reports the shim's own wait status and exits 0, a role-init that panics exits 2, and one that
// Go's runtime ends for a signal no one registered for exits 128 plus the signal (roleInit).
// sysexits' EX_OSERR, an operating-system error, which is what such a failure is.
const RoleInitSetupFailedExit = 71

// RoleInitCheckoutMismatchExit means the requested commit is not in the requested ref.
const RoleInitCheckoutMismatchExit = 72

func (c RoleInitConfig) validate() error {
	if err := c.RoleCover.validate("role-init"); err != nil {
		return err
	}
	switch {
	case c.Role == "":
		return errors.New("role-init: no role")
	case c.Generation == 0:
		return errors.New("role-init: no generation")
	case c.StatusFD < roleStatusFD:
		return fmt.Errorf("role-init: status descriptor %d is not one the launcher passes", c.StatusFD)
	case len(c.Argv) == 0:
		return errors.New("role-init: no shim argv")
	}
	return nil
}

// RoleInit is `legion launcher role-init`: the first process of one role generation's own
// namespaces, which the launcher clones into them and nothing else ever runs. In a gVisor pod they
// are a user, mount, PID and IPC namespace, and role-init is the init of the PID namespace; in a
// microVM pod (cfg.MicroVM) they are a user, mount and IPC namespace, role-init runs in the
// container's PID namespace as the child subreaper of the role's processes, and the role keeps
// the container's /proc (roleNamespaceAttr). It hides every other role's credentials and its own
// launcher token, binds the role's own directories back at the fixed paths and the log of the
// pod's test database read-only beside them, gives the role a private home overlay, its own
// config home, private temporary directories and its own pseudo-terminals and message queues,
// starts the shim as its child in a nested user namespace as the image's unprivileged user,
// forwards the launcher's stop to it, reaps the orphans the role leaves, and reports the shim's
// own wait status. Every failure it can hit is this role's exit and never the launcher's. stop
// ends at the launcher's stop: the context `legion`'s main ends on SIGTERM or SIGINT, the signals
// it registers for in its first statement. Every error it returns is a failure before the shim
// started, which `legion launcher role-init` exits RoleInitSetupFailedExit for.
func RoleInit(stop context.Context, cfg RoleInitConfig) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	return roleInit(stop, cfg)
}

// LayOutRole lays out under dir the layout one generation of role needs to run over a cover of its
// own, outside an issue pod, and answers that cover: the roles directory, the home, the home mounts
// directory and the fixed root at dir's roles, home, home-mounts and fixed, with every path under
// them that a role's namespace must replace (RoleCover.replaced), role's own gh, private and state
// directories under the roles directory, and the log of a test database under the roles directory
// with its empty mount point under the fixed root. The home is an empty directory on dir's volume
// and the home mounts directory carries no mount. CheckRoleNamespaces lays its probe out with it,
// and so does the legacy cross-release review-clone harness (reviewclonereplay), which runs a
// legion binary's real role-init over the same layout.
func LayOutRole(dir, role string) (RoleCover, error) {
	cover := RoleCover{
		RolesDir: filepath.Join(dir, "roles"), Home: filepath.Join(dir, "home"),
		HomeMounts: filepath.Join(dir, "home-mounts"), FixedRoot: filepath.Join(dir, "fixed"),
	}
	dirs := append(cover.requiredUnder(dir), testPGDir(cover.RolesDir))
	own, homes := filepath.Join(cover.RolesDir, role), filepath.Join(cover.RolesDir, RoleHomesDir, role)
	for _, replaced := range cover.replaced() {
		if replaced.kind == roleBound && !replaced.optional && !replaced.inHomes {
			dirs = append(dirs, replaced.from(own, homes))
		}
	}
	for _, path := range dirs {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return RoleCover{}, err
		}
	}
	for _, path := range []string{testPGLog(cover.RolesDir), filepath.Join(cover.FixedRoot, RoleTestPGLog)} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			return RoleCover{}, err
		}
	}
	return cover, nil
}

// CheckRoleNamespaces runs one role generation as a gVisor issue pod's launcher runs every role —
// its role-init cloned into a user, mount, PID and IPC namespace of its own, which sets the
// namespaces up and starts its shim in a nested user namespace as the image's unprivileged user —
// over a layout of its own under dir, with shim as the shim's argv, and refuses unless the shim
// ran and exited 0. `legion probe-image --role-namespaces` runs it in the daemon's probe pod,
// placed and secured as every issue pod is, with dir on a disk volume as the role homes volume is
// and its own `legion version` as the shim, so a runtime or node that refuses a role's namespaces
// or one of the mounts role-init makes in them fails the daemon's boot rather than every role's
// start.
// The layout is the cover role-init's flags name — the roles directory, the home, the home mounts
// directory and the fixed root — with every path under it that a role's namespace must replace
// (RoleCover.replaced), the one role's gh, private and state directories, and the log of a test
// database under the roles directory with its empty mount point under the fixed root, and nothing
// else: the home is an empty directory on dir's volume and the home mounts directory carries no
// mount. So the check makes an overlay over a home on that volume, the role's binds, the
// read-only bind of one file that gives every role the test database's log (bindReadOnly's
// remount, which a runtime may refuse where it allows the bind), its own /tmp and /var/tmp, its
// memory filesystems, devpts and mqueue, the covers and its /proc; it does not make the overlay
// over the image's own home, whose lower layer is on the container's root filesystem, bind a
// home's volume back, or copy a config home (ownConfigHome). Those first run at a role's start in
// an issue pod. LayOutRole lays the layout out, for a role named probe.
func CheckRoleNamespaces(dir string, shim ...string) error {
	if len(shim) == 0 {
		return errors.New("role namespaces: no shim argv")
	}
	const role = "probe"
	cover, err := LayOutRole(dir, role)
	if err != nil {
		return fmt.Errorf("role namespaces: make the probe's layout: %w", err)
	}
	cfg := RoleInitConfig{RoleCover: cover, Role: role, Generation: 1, Argv: shim}
	var output bytes.Buffer
	process, err := newRoleProcess(cfg, os.Environ(), &output, &output)
	if err != nil {
		return fmt.Errorf("role namespaces: %w", err)
	}
	if err := process.start(); err != nil {
		return fmt.Errorf("role namespaces: start role-init in namespaces of its own: %w", err)
	}
	raw, _ := io.ReadAll(process.status)
	_ = process.status.Close()
	waitErr := process.cmd.Wait()
	if status := parseStatus(raw); waitErr != nil || status == nil || status.ExitStatus() != 0 || status.Signaled() {
		shim := "none, it never ran or never ended"
		if status != nil {
			shim = fmt.Sprintf("%+v", exitOfStatus(*status, cfg.Generation))
		}
		return fmt.Errorf("role namespaces: a role generation over a probe layout under %s did not run its shim to a clean exit (role-init: %v; the shim's exit: %s): %s",
			dir, waitErr, shim, strings.TrimSpace(output.String()))
	}
	return nil
}

var roleInitLaunch = func(cfg RoleInitConfig) (argv, env []string, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("find this binary: %w", err)
	}
	argv = append([]string{self, "launcher", RoleInitSubcommand}, cfg.flags()...)
	if cfg.MicroVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	argv = append(argv,
		"--role", cfg.Role, "--generation", strconv.FormatUint(cfg.Generation, 10),
		"--status-fd", strconv.Itoa(cfg.StatusFD), "--",
	)
	return append(argv, cfg.Argv...), nil, nil
}

// RoleInitArgv is the command line roleInitLaunch runs one generation's role-init with for cfg,
// which the test of `legion launcher role-init` reads back through that command (cmd/legion): a
// flag written here that the command does not register would end every generation with
// role-init's usage, and no case of this package can see that, since a test binary is not
// `legion` and its cases re-enter their own helper instead.
func RoleInitArgv(cfg RoleInitConfig) ([]string, error) {
	argv, _, err := roleInitLaunch(cfg)
	return argv, err
}

func overlaps(a, b string) bool {
	under := func(child, parent string) bool { return parent == "/" || strings.HasPrefix(child, parent+"/") }
	return a == b || under(a, b) || under(b, a)
}

// RoleInitSubcommand is `legion launcher`'s hidden subcommand, the one the launcher runs itself.
const RoleInitSubcommand = "role-init"

type roleProcess struct {
	cmd    *exec.Cmd
	status *os.File
	write  *os.File
	output []io.Writer
}

func newRoleProcess(cfg RoleInitConfig, env []string, stdout, stderr io.Writer) (*roleProcess, error) {
	attr, err := roleNamespaceAttr(cfg.MicroVM)
	if err != nil {
		return nil, err
	}
	cfg.StatusFD = roleStatusFD
	argv, extra, err := roleInitLaunch(cfg)
	if err != nil {
		return nil, err
	}
	read, write, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("role %s status pipe: %w", cfg.Role, err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = mergeEnv(env, extra)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.ExtraFiles = []*os.File{write}
	cmd.SysProcAttr = attr
	if cfg.MicroVM {
		cmd.WaitDelay = roleNamespaceDrain
	}
	return &roleProcess{cmd: cmd, status: read, write: write}, nil
}

func (p *roleProcess) start() error {
	err := p.cmd.Start()
	_ = p.write.Close()
	if err != nil {
		_ = p.status.Close()
	}
	return err
}

// RoleNamespaceAttr is the clone a gVisor pod's launcher starts each generation's role-init with
// (roleNamespaceAttr, newRoleProcess): a user, mount, PID and IPC namespace of its own, the
// caller's uid and gid mapped to root inside them with setgroups off, in a process group of its
// own. The legacy cross-release review-clone harness (reviewclonereplay) starts a legion binary's
// real role-init with it, in the namespaces the launcher gives every role.
func RoleNamespaceAttr() (*syscall.SysProcAttr, error) { return roleNamespaceAttr(false) }

// CompiledOnPath is the first compiled executable named name on an absolute PATH entry,
// or "" when there is none. Recorded-object preparation and the legacy cross-release
// review-clone harness use the same lookup for the image's tools behind their wrappers.
func CompiledOnPath(name string) string {
	return lookpath.CompiledOn(os.Getenv("PATH"), name)
}

func parseStatus(raw []byte) *syscall.WaitStatus {
	value, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 32)
	if err != nil {
		return nil
	}
	status := syscall.WaitStatus(value)
	return &status
}

func exitOfStatus(status syscall.WaitStatus, generation uint64) shimwire.LauncherExit {
	exit := shimwire.LauncherExit{Generation: generation, Code: status.ExitStatus()}
	if status.Signaled() {
		exit.Signal = status.Signal().String()
	}
	return exit
}
