package launcher

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func (c Config) fixedRoot() string {
	if c.roleFixedRoot != "" {
		return c.roleFixedRoot
	}
	return FixedRoot
}

// onRealRoot gives path with the symlinks of root resolved, where path is root or lies below it. Only the image and
// the pod decide what root leads to, and in the image /var/run is a symlink. A walk that follows no symlink takes
// the path from here.
func onRealRoot(root, path string) string {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return path
	}
	rest, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rest) {
		return path
	}
	return filepath.Join(resolved, rest)
}

func (c Config) tempDir() string { return cmp.Or(c.roleTempDir, RoleTempDir) }

func (c Config) controllerPod() bool {
	return slices.Equal(c.Roles, []string{string(claim.RoleController)})
}

// homeLayers is the directory on the pod's volume that holds the home layer of each role of this
// pod: <volume>/.role-homes/<pod UID>. A volume that outlives its pod gives the next pod's roles no
// home layer of the last one's, which would shadow what a newer image ships under the home.
func (c Config) homeLayers() string {
	root := c.roleHomeLayers
	if root == "" {
		root = RoleHomeLayersDir
	}
	return filepath.Join(root, c.PodUID)
}

func (c RoleCover) systemPath(path string) string {
	root := c.systemRoot
	if root == "" {
		root = "/"
	}
	return filepath.Join(root, path)
}

// RoleCover is the directories of an issue pod's roles container that a role's own namespace and
// the cache trimmer's deleter are each built over: the roles directory, which holds every role's
// launcher token and its own gh, private, state and agent-secrets directories; the home mounts
// directory, where the container mounts the pod's shared config home and an operator's mount
// (layout.go); the home, whose files are the lower layer each role's own home overlays; the
// fixed root, under which the role's own directories are bound back at the paths every role is
// told; the roles' temporary directory on the pod's volume, which holds each role's own /tmp and
// /var/tmp; the pod's home layers directory on the pod's volume, which holds each role's home
// overlay outside a microVM; and, in a virtual-mode pod, vwsd's admin directory, which every
// namespace built from it covers.
//
// It is one value rather than a field of each caller's own: the launcher builds it once
// (Config.cover), role-init carries it (RoleInitConfig), every sweep's deleter is given it
// (trimDeleteLaunch, VolumeTrimDelete), one table registers its flags on both command lines and
// writes them back out (roleCoverFlags), and both namespaces are built from the paths it names
// (RoleCover.replaced). What the one table guarantees is that both command lines write and read
// the same directories. A directory added to it is still several edits: its field here, its row
// of roleCoverFlags, its value in Config.cover and in the layout LayOutRole makes, and its row
// of RoleCover.replaced.
//
// systemRoot is test-only and has no command-line flag. Helper plans must carry it separately
// because JSON omits unexported fields.
type RoleCover struct {
	RolesDir   string `json:"rolesDir"`
	Home       string `json:"home"`
	HomeMounts string `json:"homeMounts"`
	FixedRoot  string `json:"fixedRoot"`
	TempDir    string `json:"tempDir"`
	HomeLayers string `json:"homeLayers"`
	AdminDir   string `json:"adminDir"`
	systemRoot string
}

var roleCoverFlags = []struct {
	flag, what, usage string
	def               string
	at                func(*RoleCover) *string
	optional          bool
}{
	{
		flag: "roles-dir", what: "roles directory",
		usage: "the container-level per-slot root: each slot's launcher token, gh bundle and private and state directories under <dir>/<slot>, a slot being named for the agent that runs in it; its broker keys are in <dir>/.broker-keys/<slot>, the controller's in <dir>/controller/agent-secrets",
		def:   "",
		at:    func(c *RoleCover) *string { return &c.RolesDir },
	},
	{
		flag: "home", what: "home",
		usage: "the home directory a role's own layer covers, and which the deleter covers before it removes anything",
		def:   Home,
		at:    func(c *RoleCover) *string { return &c.Home },
	},
	{
		flag: "home-mounts", what: "home mounts directory",
		usage: "where the container mounts every volume that belongs under the home, at the same relative path",
		def:   HomeMountsDir,
		at:    func(c *RoleCover) *string { return &c.HomeMounts },
	},
	{
		flag: "fixed-root", what: "fixed root",
		usage: "the root the role's own directories are bound back under",
		def:   FixedRoot,
		at:    func(c *RoleCover) *string { return &c.FixedRoot },
	},
	{
		flag: "temp-dir", what: "roles' temporary directory",
		usage: "the directory on the pod's volume that holds each role's own /tmp and /var/tmp, as <dir>/<role>/tmp and <dir>/<role>/var-tmp, and in the controller's pod as <dir>/<pod UID>/<role>/tmp and <dir>/<pod UID>/<role>/var-tmp, which every namespace built from the cover is given an empty filesystem over",
		def:   RoleTempDir,
		at:    func(c *RoleCover) *string { return &c.TempDir },
	},
	{
		flag: "home-layers", what: "pod's home layers directory",
		usage: "the directory on the pod's volume, <volume>/.role-homes/<pod UID>, that holds the home layer of each role of this pod outside a microVM, the upper and work directories of the overlay over its home, as <dir>/<role>/upper and <dir>/<role>/work/<generation>; every namespace built from the cover is given an empty filesystem over its parent, which holds every pod's",
		def:   "",
		at:    func(c *RoleCover) *string { return &c.HomeLayers },
	},
	{
		flag: "admin-dir", what: "vwsd admin directory",
		usage:    "the directory vwsd serves its admin socket in, in a virtual-mode pod: every namespace built from the cover is given an empty read-only filesystem over it; empty in a pod with no vwsd",
		def:      "",
		at:       func(c *RoleCover) *string { return &c.AdminDir },
		optional: true,
	},
}

type CoverFlagSet interface {
	StringVar(p *string, name, value, usage string)
}

func RoleCoverFlags(flags CoverFlagSet) func() RoleCover {
	var cover RoleCover
	for _, named := range roleCoverFlags {
		flags.StringVar(named.at(&cover), named.flag, named.def, named.usage)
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
	if !isOneName(filepath.Base(c.HomeLayers)) || c.homeLayersRoot() == string(filepath.Separator) {
		return fmt.Errorf("%s: pod's home layers directory %q is not one pod's directory in a directory of its own below the root", command, c.HomeLayers)
	}
	for _, other := range []string{c.RolesDir, c.Home, c.HomeMounts, c.FixedRoot, c.TempDir, c.AdminDir} {
		if other != "" && overlaps(c.homeLayersRoot(), other) {
			return fmt.Errorf("%s: the directory %q that holds every pod's home layers, which the cover hides whole, holds or lies in %q", command, c.homeLayersRoot(), other)
		}
	}
	return nil
}

func brokerKeysForSlot(rolesDir, role string) string {
	if role == string(claim.RoleController) {
		return filepath.Join(rolesDir, role, RoleAgentSecretsDir)
	}
	return filepath.Join(rolesDir, RoleBrokerKeysDir, role)
}

func (c RoleCover) roleTemp(role string) string {
	if role == string(claim.RoleController) {
		return filepath.Join(c.TempDir, filepath.Base(c.HomeLayers), role)
	}
	return filepath.Join(c.TempDir, role)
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
	path      string
	kind      roleReplacementKind
	from      func(role, homes string) string
	temporary bool
	carried   bool
	optional  bool
	// readOnly is a roleBound the role reads and never writes, which role-init binds read-only
	// (bindReadOnly) whatever the volume under it allows: the role's gh directory, which a warm
	// pod's container mounts writable for its launcher's writes at adoption.
	readOnly bool
}

func (c RoleCover) replaced() []roleReplacement {
	fixed := func(name string, optional bool) roleReplacement {
		return roleReplacement{
			path: filepath.Join(c.FixedRoot, name), kind: roleBound, optional: optional,
			from: func(role, _ string) string { return filepath.Join(role, name) },
		}
	}
	readOnly := func(r roleReplacement) roleReplacement {
		r.readOnly = true
		return r
	}
	temporary := func(path, own string) roleReplacement {
		return roleReplacement{
			path: c.systemPath(path), kind: roleBound, carried: true, temporary: true,
			from: func(role, _ string) string { return filepath.Join(c.roleTemp(filepath.Base(role)), own) },
		}
	}
	memory := func(path string) roleReplacement {
		return roleReplacement{path: c.systemPath(path), kind: roleMemory, carried: true, optional: true}
	}
	replaced := []roleReplacement{
		readOnly(fixed(RoleGHDir, false)),
		fixed(RolePrivateDir, false),
		fixed(RoleStateDir, false),
		{
			path: filepath.Join(c.FixedRoot, RoleAgentSecretsDir), kind: roleBound, optional: true,
			from: func(role, _ string) string { return brokerKeysForSlot(c.RolesDir, filepath.Base(role)) },
		},
		{path: c.Home, kind: roleOverlaid},
		temporary("tmp", "tmp"),
		temporary("var/tmp", "var-tmp"),
		memory("run/lock"),
		memory("var/lock"),
		memory("dev/shm"),
		{path: c.systemPath("dev/pts"), kind: roleTerminals, optional: true},
		{path: c.systemPath("dev/mqueue"), kind: roleQueues, optional: true},
		{path: c.RolesDir, kind: roleHidden},
		{path: c.TempDir, kind: roleHidden},
		{path: c.homeLayersRoot(), kind: roleHidden},
		{path: c.HomeMounts, kind: roleHidden},
	}
	if c.AdminDir != "" {
		replaced = append(replaced, roleReplacement{path: c.AdminDir, kind: roleAdmin})
	}
	return append(replaced, roleReplacement{path: c.systemPath("proc"), kind: roleProc})
}

// homeLayersRoot is the directory that holds every pod's home layers on the volume, which the cover
// hides whole, so a role sees neither a sibling's home layer nor what a pod before it left there.
func (c RoleCover) homeLayersRoot() string { return filepath.Dir(filepath.Clean(c.HomeLayers)) }

// homeLayerOf is the directory that holds role's home layer outside a microVM: its overlay's upper
// directory and a work directory for each generation.
func (c RoleCover) homeLayerOf(role string) string { return filepath.Join(c.HomeLayers, role) }

func makeUnlinked(root string, names ...string) error {
	path := root
	for _, name := range append([]string{""}, names...) {
		path = filepath.Join(path, name)
		if err := os.Mkdir(path, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is a %s, not a directory", path, rolefile.Kind(info.Mode()))
		}
	}
	return nil
}

func eachReplaced(cover RoleCover, replace func(roleReplacement, string) error) error {
	return eachReplacedOf(cover.replaced(), replace)
}

func eachReplacedOf(list []roleReplacement, replace func(roleReplacement, string) error) error {
	replaced := map[string]bool{}
	for _, candidate := range list {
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

// RoleInitConfig is one run of role-init. OwnHome says that this role-init runs a command of the
// launcher for the role (the skill installer, agent-secrets, dispatch), not the role's program: it
// then builds a home layer of its own in memory and a stage of its own, and touches neither of the
// program's, which the program holds for as long as it lives. Every other directory of the role is
// the same as the program's, so such a command reads and writes the role's private, state,
// agent-secrets and gh directories and the issue's disk. DSNFile, with DSNFD, is where the role
// reads the session store's login (OMP_SESSION_SQL_DSN_FILE): role-init reads the login from the
// launcher's descriptor DSNFD and writes it there, mode 0400, in a memory filesystem it mounts for
// the role over the file's directory, a directory of its own directly under FixedRoot.
//
// Preloads says that Argv starts Oh My Pi itself and not the shim, so role-init gives it the preload that the
// environment names, as the shim does (shimwire.PreloadedAgentEnv).
type RoleInitConfig struct {
	RoleCover
	Role       string    `json:"role"`
	Generation uint64    `json:"generation"`
	StatusFD   int       `json:"statusFd"`
	Argv       []string  `json:"argv"`
	MicroVM    bool      `json:"microVM"`
	OwnHome    bool      `json:"ownHome,omitempty"`
	Preloads   bool      `json:"preloads,omitempty"`
	DSNFile    string    `json:"dsnFile,omitempty"`
	DSNFD      int       `json:"dsnFd,omitempty"`
	Stdout     io.Writer `json:"-"`
	Stderr     io.Writer `json:"-"`
	launch     roleInitLauncher
	login      shimwire.Secret
}

type roleInitLauncher func(cfg RoleInitConfig) (argv, env []string, err error)

const (
	MicroVMFlag      = "microvm"
	MicroVMFlagUsage = "the pod runs in a GKE Sandbox microVM rather than under gVisor"

	PreloadsFlag      = "preloads"
	PreloadsFlagUsage = "this role-init starts Oh My Pi itself and no shim, so it gives it the preload that its environment names"

	OwnHomeFlag      = "own-home"
	OwnHomeFlagUsage = "this role-init runs a command of the launcher for the role, so it builds a home layer of its own in memory and a stage of its own, and leaves the role's program's home layer and stage alone"

	DSNFileFlag      = "session-dsn-file"
	DSNFileFlagUsage = "where the role reads the session store's login: role-init writes it there, mode 0400, in a memory filesystem of the role's own over the file's directory, a directory of its own directly under the fixed root; given with --" + DSNFDFlag

	DSNFDFlag      = "session-dsn-fd"
	DSNFDFlagUsage = "the descriptor role-init reads the session store's login from, which the launcher writes and closes; given with --" + DSNFileFlag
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

var coverAdminDir = mountEmptyReadOnlyDir

const (
	roleDrainEmptied = "the role's namespace emptied"
	roleDrainBounded = "the role's processes still ran"
)

const RoleInitSetupFailedExit = 71
const RoleInitMissingCheckoutExit = 72

const RoleLeftExit = 1

var ErrRoleLeft = errors.New("role-init: it cannot tell that nothing of the role still runs")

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
	case c.DSNFD == 0 && c.DSNFile == "":
		return nil
	case c.DSNFD <= roleStatusFD || c.DSNFD == c.StatusFD:
		return fmt.Errorf("role-init: session store login descriptor %d is not one the launcher passes", c.DSNFD)
	}
	return c.RoleCover.checkLoginFile("role-init", c.DSNFile)
}

func (c RoleCover) checkLoginFile(command, file string) error {
	dir := filepath.Dir(file)
	if !filepath.IsAbs(file) || filepath.Clean(file) != file || !isOneName(filepath.Base(file)) || filepath.Dir(dir) != filepath.Clean(c.FixedRoot) {
		return fmt.Errorf("%s: the session store's login file %q is not a file in a directory of its own directly under the fixed root %s", command, file, c.FixedRoot)
	}
	placed := []string{filepath.Join(c.FixedRoot, RoleTestPGLog)}
	for _, replaced := range c.replaced() {
		placed = append(placed, replaced.path)
	}
	for _, other := range placed {
		if other != "" && overlaps(dir, other) {
			return fmt.Errorf("%s: the session store's login directory %s holds or lies in %s, which the role's cover places", command, dir, other)
		}
	}
	return nil
}

func RoleInit(stop context.Context, cfg RoleInitConfig) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	return roleInit(stop, cfg)
}

func LayOutRole(dir, role string) (RoleCover, error) {
	cover := RoleCover{
		RolesDir: filepath.Join(dir, "roles"), Home: filepath.Join(dir, "home"),
		HomeMounts: filepath.Join(dir, "home-mounts"), FixedRoot: filepath.Join(dir, "fixed"),
		TempDir: filepath.Join(dir, "role-tmp"), HomeLayers: filepath.Join(dir, "role-homes", "pod"),
	}
	dirs := append(cover.requiredUnder(dir), testPGDir(cover.RolesDir))
	own, homes := filepath.Join(cover.RolesDir, role), filepath.Join(cover.RolesDir, RoleHomesDir, role)
	for _, replaced := range cover.replaced() {
		if replaced.kind == roleBound && !replaced.optional && !replaced.temporary {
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

func CheckRoleNamespaces(dir string, shim ...string) error {
	return checkRoleNamespaces(dir, nil, shim...)
}

func checkRoleNamespaces(dir string, launch roleInitLauncher, shim ...string) error {
	if len(shim) == 0 {
		return errors.New("role namespaces: no shim argv")
	}
	const role = "probe"
	cover, err := LayOutRole(dir, role)
	if err != nil {
		return fmt.Errorf("role namespaces: make the probe's layout: %w", err)
	}
	cfg := RoleInitConfig{RoleCover: cover, Role: role, Generation: 1, Argv: shim, launch: launch}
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

func roleInitLaunch(cfg RoleInitConfig) (argv, env []string, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("find this binary: %w", err)
	}
	argv = append([]string{self, "launcher", RoleInitSubcommand}, cfg.flags()...)
	if cfg.MicroVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	if cfg.OwnHome {
		argv = append(argv, "--"+OwnHomeFlag)
	}
	if cfg.Preloads {
		argv = append(argv, "--"+PreloadsFlag)
	}
	if cfg.DSNFD != 0 {
		argv = append(argv, "--"+DSNFileFlag, cfg.DSNFile, "--"+DSNFDFlag, strconv.Itoa(cfg.DSNFD))
	}
	argv = append(argv,
		"--role", cfg.Role, "--generation", strconv.FormatUint(cfg.Generation, 10),
		"--status-fd", strconv.Itoa(cfg.StatusFD), "--",
	)
	return append(argv, cfg.Argv...), nil, nil
}

func RoleInitArgv(cfg RoleInitConfig) ([]string, error) {
	argv, _, err := roleInitLaunch(cfg)
	return argv, err
}

// overlaps tells whether a and b are one directory or one lies in the other, compared as clean
// paths, so a trailing slash or a dot segment does not hide an overlap.
func overlaps(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	under := func(child, parent string) bool { return parent == "/" || strings.HasPrefix(child, parent+"/") }
	return a == b || under(a, b) || under(b, a)
}

const RoleInitSubcommand = "role-init"

type roleProcess struct {
	cmd    *exec.Cmd
	status *os.File
	write  *os.File
	login  *os.File
	output []io.Writer
}

func newRoleProcess(cfg RoleInitConfig, env []string, stdout, stderr io.Writer) (*roleProcess, error) {
	attr, err := roleNamespaceAttr(cfg.MicroVM)
	if err != nil {
		return nil, err
	}
	cfg.StatusFD = roleStatusFD
	if cfg.login != "" {
		cfg.DSNFD = roleStatusFD + 1
	}
	launch := cfg.launch
	if launch == nil {
		launch = roleInitLaunch
	}
	argv, extra, err := launch(cfg)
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
	process := &roleProcess{cmd: cmd, status: read, write: write}
	if cfg.login != "" {
		if process.login, err = loginPipe(cfg.login); err != nil {
			_, _ = read.Close(), write.Close()
			return nil, fmt.Errorf("role %s session store login pipe: %w", cfg.Role, err)
		}
		cmd.ExtraFiles = append(cmd.ExtraFiles, process.login)
	}
	return process, nil
}

func loginPipe(login shimwire.Secret) (*os.File, error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	_, err = write.WriteString(string(login))
	if closeErr := write.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = read.Close()
		return nil, err
	}
	return read, nil
}

func (p *roleProcess) start() error {
	err := p.cmd.Start()
	_ = p.write.Close()
	if p.login != nil {
		_ = p.login.Close()
	}
	if err != nil {
		_ = p.status.Close()
	}
	return err
}

func RoleNamespaceAttr() (*syscall.SysProcAttr, error) { return roleNamespaceAttr(false) }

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
