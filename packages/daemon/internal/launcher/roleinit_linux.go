//go:build linux

package launcher

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/programfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
	"golang.org/x/sys/unix"
)

const roleUID = 1000

func applyRoleNamespace(attr *syscall.SysProcAttr, microVM bool) error {
	flags := uintptr(syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWIPC)
	if !microVM {
		flags |= syscall.CLONE_NEWPID
	}
	attr.Cloneflags |= flags
	attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
	attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
	attr.GidMappingsEnableSetgroups = false
	return nil
}

func roleNamespaceAttr(microVM bool) (*syscall.SysProcAttr, error) {
	attr := &syscall.SysProcAttr{Setpgid: true}
	if err := applyRoleNamespace(attr, microVM); err != nil {
		return nil, err
	}
	return attr, nil
}

func roleInit(stop context.Context, cfg RoleInitConfig) error {
	if err := requireLaunched("role-init", cfg.MicroVM); err != nil {
		return err
	}
	if cfg.MicroVM {
		if err := adoptOrphans(); err != nil {
			return fmt.Errorf("role-init: %w", err)
		}
	}
	exits := make(chan os.Signal, 1)
	signal.Notify(exits, syscall.SIGCHLD)
	defer signal.Stop(exits)
	syscall.CloseOnExec(cfg.StatusFD)
	if cfg.DSNFD != 0 {
		syscall.CloseOnExec(cfg.DSNFD)
	}
	if err := prepareRoleNamespace(cfg); err != nil {
		return fmt.Errorf("role-init: %w", err)
	}
	if err := placeSessionLogin(cfg); err != nil {
		return fmt.Errorf("role-init: %w", err)
	}
	if err := roleWorkspace(stop); err != nil {
		return endFailedSetup(cfg, fmt.Errorf("role-init: %w", err))
	}
	if cfg.RoleCover.AdminDir != "" {
		if err := verifyAdminSocketCover(cfg.RoleCover.AdminDir); err != nil {
			return endFailedSetup(cfg, fmt.Errorf("role-init: %w", err))
		}
	}
	if err := runRoleShim(stop, cfg, exits); errors.Is(err, ErrRoleLeft) {
		return err
	} else if err != nil {
		return endFailedSetup(cfg, err)
	}
	return nil
}

func roleWorkspace(ctx context.Context) error {
	dir := os.Getenv("LEGION_WORKSPACE")
	name, revision := os.Getenv(workspace.TaskWorktreeNameVariable), os.Getenv(workspace.TaskWorktreeHeadVariable)
	taskWorktree := name != "" || revision != ""
	if dir == "" && !taskWorktree {
		return nil
	}
	if repo := os.Getenv(workspace.TaskRepositoryVariable); repo != "" {
		if err := provisionOutsideRepository(ctx, dir, repo); err != nil {
			return fmt.Errorf("prepare the task's original repository: %w", err)
		}
	}
	if taskWorktree {
		git, jj := CompiledOnPath("git"), CompiledOnPath("jj")
		if git == "" || jj == "" {
			return errors.New("the task worktree needs the pod's Git and Jujutsu executables")
		}
		origin, err := workspace.GitOriginFrom(os.LookupEnv)
		if err != nil {
			return err
		}
		run := workspace.NewPodRunnerEntering(roleSetupStarter, workspace.CommandTimeout,
			map[string]string{"git": git, "jj": jj}, enterRoleUserNamespace(0))
		opened, err := workspace.ProvisionPodTaskAt(ctx, run, dir, os.Getenv(workspace.TaskDefaultBranchVariable),
			name, revision, origin, func(line string) { fmt.Fprintln(os.Stderr, "role-init: "+line) })
		if err != nil {
			return fmt.Errorf("prepare the assigned task worktree: %w", err)
		}
		dir = opened.Dir
		if err := errors.Join(os.Setenv("LEGION_WORKSPACE", dir), os.Unsetenv(workspace.TaskWorktreeNameVariable), os.Unsetenv(workspace.TaskWorktreeHeadVariable)); err != nil {
			return err
		}
	}
	if root, err := workspace.ReviewRootOf(dir); err == nil {
		if err := coverReviews(root); err != nil {
			return err
		}
	}
	if err := prepareReviewObjects(ctx, dir); err != nil {
		return err
	}
	if err := os.Chdir(dir); err != nil {
		err = fmt.Errorf("start the role in %s: %w", dir, err)
		if taskWorktree {
			return &workspace.TaskCheckoutUnavailable{Revision: revision, Err: err}
		}
		return err
	}
	return nil
}

const sessionLoginMemory = "size=16k,mode=0700"

func placeSessionLogin(cfg RoleInitConfig) error {
	if cfg.DSNFD == 0 {
		return nil
	}
	from := os.NewFile(uintptr(cfg.DSNFD), "the session store's login")
	body, err := io.ReadAll(io.LimitReader(from, shimwire.MaxSessionDSN+1))
	_ = from.Close()
	switch {
	case err != nil:
		return fmt.Errorf("read the session store's login from the launcher: %w", err)
	case len(body) == 0 || len(body) > shimwire.MaxSessionDSN:
		return fmt.Errorf("the launcher's session store login is empty or longer than %d bytes", shimwire.MaxSessionDSN)
	}
	dir := filepath.Dir(cfg.DSNFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make the directory of the session store's login %s: %w", dir, err)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("the directory of the session store's login %s is no directory: %v", dir, err)
	}
	if err := unix.Mount("tmpfs", dir, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, sessionLoginMemory); err != nil {
		return fmt.Errorf("give the role a memory filesystem of its own at %s for the session store's login: %w", dir, err)
	}
	if err := writeLogin(cfg.DSNFile, body); err != nil {
		return fmt.Errorf("write the session store's login at %s: %w", cfg.DSNFile, err)
	}
	return nil
}

func writeLogin(path string, body []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o400)
	if err != nil {
		return err
	}
	_, err = file.Write(body)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

const roleMemoryDir = "/dev/shm"

func provisionOutsideRepository(ctx context.Context, dir, name string) error {
	repo, err := ghrepo.Parse("the outside task repository", name)
	if err != nil {
		return err
	}
	issue := os.Getenv("LEGION_ISSUE")
	where, err := workspace.Location(virtualStateDir, repo, issue)
	if err != nil {
		return err
	}
	if where.Dir != dir {
		return fmt.Errorf("the task names workspace %s and repository %s, whose workspace is %s", dir, repo, where.Dir)
	}
	git, jj := CompiledOnPath("git"), CompiledOnPath("jj")
	if git == "" || jj == "" {
		return errors.New("the task's repository needs the pod's Git and Jujutsu executables")
	}
	origin, err := workspace.GitOriginFrom(os.LookupEnv)
	if err != nil {
		return err
	}
	log := func(line string) { fmt.Fprintln(os.Stderr, "role-init: "+line) }
	token := func() (string, error) {
		if _, err := os.Stat(roleMemoryDir); err != nil {
			return "", fmt.Errorf("the GitHub token of %s goes to memory only, and the role has none for it: %w", repo, err)
		}
		return ghconfig.DirToken(os.Getenv("GH_CONFIG_DIR"))
	}
	run := workspace.NewPodRunnerEntering(roleSetupStarter, workspace.CommandTimeout,
		map[string]string{"git": git, "jj": jj}, enterRoleUserNamespace(0))
	_, err = workspace.ProvisionOutsideRepository(ctx, run, workspace.Request{
		StateDir: virtualStateDir, Repo: repo, Issue: issue, DefaultBranch: os.Getenv(workspace.TaskDefaultBranchVariable),
		CredentialHelper: workspace.GitHubCredentialHelper,
		Source:           workspace.ForIssuePod(token, roleMemoryDir, "", "", clock.Real(), 0, procgroup.NoReaper, log),
		Log:              log, Origin: origin,
	})
	return err
}

func prepareReviewObjects(ctx context.Context, dir string) error {
	head := os.Getenv(workspace.ReviewHeadEnv)
	if head == "" {
		return nil
	}
	git := CompiledOnPath("git")
	if git == "" {
		return errors.New("review requires a compiled Git executable")
	}
	run := workspace.NewPodRunnerEntering(roleSetupStarter, workspace.CommandTimeout, map[string]string{"git": git}, enterRoleUserNamespace(0))
	base := os.Getenv(workspace.ReviewBaseEnv)
	if os.Getenv(workspace.ReviewCheckoutOnlyEnv) == "1" {
		base = ""
		if err := os.Unsetenv(workspace.ReviewBaseEnv); err != nil {
			return err
		}
	}
	if err := workspace.PreparePodReviewObjects(ctx, run, dir, base, head, os.Getenv(workspace.GitBaseURLVariable)); err != nil {
		return fmt.Errorf("prepare the recorded review commits: %w", err)
	}
	fmt.Fprintf(os.Stderr, "role-init: recorded review commits verified in %s: head %s, base %s\n", dir, head, base)
	return os.Setenv(workspace.ReviewGitExecEnv, git)
}

func roleSetupStarter(cmd *exec.Cmd) (func(), error) {
	return func() {}, cmd.Start()
}

func coverReviews(root string) error {
	if info, err := os.Lstat(root); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("cover %s: it is a link", root)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cover %s: %w", root, err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("cover %s: %w", root, err)
	}
	if err := mountTmpfs(root, "size=1m,mode=0755"); err != nil {
		return fmt.Errorf("cover %s: %w", root, err)
	}
	return nil
}

func commandsOwnHomes(cfg RoleInitConfig, homes string) (string, error) {
	if !cfg.OwnHome {
		return homes, nil
	}
	own := os.Getenv(roleCommandHomeEnv)
	if err := os.Unsetenv(roleCommandHomeEnv); err != nil {
		return "", fmt.Errorf("take %s out of the command's environment: %w", roleCommandHomeEnv, err)
	}
	if own == "" {
		commands := filepath.Join(homes, roleCommandsDir)
		if err := os.MkdirAll(commands, 0o755); err != nil {
			return "", fmt.Errorf("make the directory the role's commands run under: %w", err)
		}
		made, err := os.MkdirTemp(commands, "command-")
		if err != nil {
			return "", fmt.Errorf("make this command's own directory under the role's: %w", err)
		}
		return made, nil
	}
	if err := os.MkdirAll(own, 0o755); err != nil {
		return "", fmt.Errorf("make this command's own directory, %s: %w", own, err)
	}
	return own, nil
}

func prepareRoleNamespace(cfg RoleInitConfig) error {
	role := filepath.Join(cfg.RolesDir, cfg.Role)
	homes := filepath.Join(cfg.RolesDir, RoleHomesDir, cfg.Role)
	apart, err := commandsOwnHomes(cfg, homes)
	if err != nil {
		return err
	}
	stage := filepath.Join(apart, "stage")
	works := filepath.Join(cfg.homeLayerOf(cfg.Role), "work")
	if err := privateMounts(); err != nil {
		return fmt.Errorf("hold this role's mounts to itself: %w", err)
	}
	if err := rolefile.RemoveTree(stage); err != nil {
		return fmt.Errorf("clear the role's stage: %w", err)
	}
	replaced := cfg.replaced()
	if err := makeUnlinked(cfg.homeLayersRoot()); err != nil {
		if !cfg.MicroVM || !noRoom(err) {
			return fmt.Errorf("make the pods' home layers directory before covering it: %w", err)
		}
		// A microVM role's home layer is in memory, so it needs no room on the volume: on a volume
		// too full to make the pods' home layers directory, it starts with the directory absent,
		// which holds nothing to hide.
		replaced = leavingAbsent(replaced, map[string]bool{cfg.homeLayersRoot(): true})
	}
	// Outside a microVM the role's home layer is on the pod's volume, which no ephemeral-storage
	// limit counts, under this pod's own directory there (RoleCover.HomeLayers).
	layer := homeLayer{upper: filepath.Join(cfg.homeLayerOf(cfg.Role), "upper"), work: filepath.Join(works, shimwire.GenerationDir(cfg.Generation))}
	dirs := []string{stage}
	if cfg.MicroVM || cfg.OwnHome {
		memory := filepath.Join(apart, homeLayerDir)
		layer = homeLayer{upper: filepath.Join(memory, "upper"), work: filepath.Join(memory, "work"), memory: memory}
		dirs = []string{memory, stage}
	} else {
		pods, pod := cfg.homeLayersRoot(), filepath.Base(cfg.HomeLayers)
		for _, own := range [][]string{{"upper"}, {"work", filepath.Base(layer.work)}} {
			if err := makeUnlinked(pods, append([]string{pod, cfg.Role}, own...)...); err != nil {
				return fmt.Errorf("make the role's own home layer %s directory: %w", own[0], err)
			}
		}
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("make the role's own %s directory: %w", filepath.Base(dir), err)
		}
	}
	for _, replaced := range cfg.replaced() {
		if !replaced.temporary {
			continue
		}
		volume := filepath.Dir(cfg.TempDir)
		own, err := filepath.Rel(volume, replaced.from(role, homes))
		if err == nil {
			err = makeUnlinked(volume, strings.Split(own, string(filepath.Separator))...)
		}
		if err != nil {
			return fmt.Errorf("make the role's own %s directory: %w", own, err)
		}
	}
	if layer.memory == "" {
		entries, err := os.ReadDir(works)
		if err != nil {
			return fmt.Errorf("read the role's overlay work directories: %w", err)
		}
		for _, entry := range entries {
			if entry.Name() == filepath.Base(layer.work) {
				continue
			}
			if err := rolefile.RemoveTree(filepath.Join(works, entry.Name())); err != nil {
				roleLogf(cfg, "role-init: clear an earlier generation's overlay work directory: %v", err)
			}
		}
	}
	source, target := testPGLog(cfg.RolesDir), filepath.Join(cfg.FixedRoot, RoleTestPGLog)
	switch fd, err := unix.Open(source, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0); {
	case errors.Is(err, unix.ENOENT):
	case err != nil:
		return fmt.Errorf("the pod's test database log %s: %w", source, err)
	default:
		err := bindRegularFileReadOnly(fd, target)
		_ = unix.Close(fd)
		if err != nil {
			return fmt.Errorf("bind %s read-only at %s: %w", source, target, err)
		}
	}
	configHomes := homes
	if cfg.OwnHome {
		complete, err := configHomeComplete(filepath.Join(homes, RoleConfigHomeDir))
		if err != nil {
			return fmt.Errorf("read the role's own config home: %w", err)
		}
		if !complete {
			configHomes = apart
		}
	}
	if err := coverDockerRuntime(cfg.FixedRoot); err != nil {
		return err
	}
	return eachReplacedOf(replaced, func(replaced roleReplacement, path string) error {
		place := func(mount func() error) error {
			if !replaced.carried {
				return mount()
			}
			return carryOver(cfg, path, stage, mount)
		}
		switch replaced.kind {
		case roleBound:
			source := replaced.from(role, homes)
			if _, err := os.Stat(source); err != nil {
				if replaced.optional && errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return fmt.Errorf("the role's %s directory: %w", filepath.Base(source), err)
			}
			bind := bindMount
			if replaced.readOnly {
				bind = bindReadOnly
			}
			if err := place(func() error { return bind(source, path) }); err != nil {
				return fmt.Errorf("bind %s at %s: %w", source, path, err)
			}
		case roleOverlaid:
			return privateHome(cfg, path, configHomes, layer)
		case roleMemory:
			if err := place(func() error { return mountTmpfs(path, "size=64m") }); err != nil {
				return fmt.Errorf("give the role its own %s: %w", path, err)
			}
		case roleTerminals:
			return privateTerminals(path, cfg.systemPath("dev/ptmx"))
		case roleQueues:
			return privateQueues(path)
		case roleHidden:
			if err := mountTmpfs(path, "size=1m,mode=0755"); err != nil {
				return fmt.Errorf("cover %s: %w", path, err)
			}
		case roleAdmin:
			return hideAdminSocket(path)
		case roleProc:
			if cfg.MicroVM {
				return nil
			}
			if err := mountProc(path); err != nil {
				return fmt.Errorf("mount the role's own %s: %w", path, err)
			}
		}
		return nil
	})
}

// coverDockerRuntime binds the directory of the actor's dockerd socket read-only, so that the role
// cannot put a socket of its own at its path, and covers dockerd's runtime directory, which holds
// rootlesskit's state. An image without them has neither.
func coverDockerRuntime(fixedRoot string) error {
	for _, dir := range []struct {
		name  string
		cover func(string) error
	}{
		{dockerDirName, func(path string) error { return bindReadOnly(path, path) }},
		{dockerRunDirName, mountEmptyReadOnlyDir},
	} {
		path := filepath.Join(fixedRoot, dir.name)
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return fmt.Errorf("the actor's Docker directory %s: %w", path, err)
		case !info.IsDir():
			return fmt.Errorf("the actor's Docker directory %s is no directory", path)
		}
		if err := dir.cover(path); err != nil {
			return fmt.Errorf("cover the actor's Docker directory %s: %w", path, err)
		}
	}
	return nil
}

const homeLayerDir = "home-layer"

type homeLayer struct {
	upper, work, memory string
}

const homeLayerOptions = "size=256m,mode=0755"

func privateTerminals(pts, ptmx string) error {
	if err := unix.Mount("devpts", pts, "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "newinstance,ptmxmode=0666"); err != nil {
		return fmt.Errorf("give the role its own %s: %w", pts, err)
	}
	info, err := os.Lstat(ptmx)
	switch {
	case errors.Is(err, fs.ErrNotExist), err == nil && info.Mode()&fs.ModeSymlink != 0:
	case err != nil:
		return fmt.Errorf("give the role its own %s: %w", ptmx, err)
	default:
		if err := unix.Mount(filepath.Join(pts, "ptmx"), ptmx, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("give the role its own %s: %w", ptmx, err)
		}
	}
	return nil
}

func privateQueues(mqueue string) error {
	if err := unix.Mount("mqueue", mqueue, "mqueue", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("give the role its own %s: %w", mqueue, err)
	}
	return nil
}

func mountProc(path string) error {
	return unix.Mount("proc", path, "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "")
}

func privateHome(cfg RoleInitConfig, home, homes string, layer homeLayer) error {
	if _, carried, err := mountsUnder(home); err != nil {
		return err
	} else if len(carried) > 0 {
		return fmt.Errorf("the home %s carries mounts (%s): the container mounts what belongs under the home under %s instead",
			home, strings.Join(carried, ", "), cfg.HomeMounts)
	}
	if layer.memory != "" {
		if err := mountTmpfs(layer.memory, homeLayerOptions); err != nil {
			return fmt.Errorf("give the role a memory filesystem of its own for its home layer at %s: %w", layer.memory, err)
		}
		for _, dir := range []string{layer.upper, layer.work} {
			if err := os.Mkdir(dir, 0o755); err != nil {
				return fmt.Errorf("make the %s directory of the role's home layer: %w", filepath.Base(dir), err)
			}
		}
	}
	options := homeOverlayOptions(home, layer.upper, layer.work)
	if err := unix.Mount("overlay", home, "overlay", 0, options); err != nil {
		return fmt.Errorf("give the role its own layer over %s with %s: %w", home, options, err)
	}
	homeMounts, mounts, err := mountsUnder(cfg.HomeMounts)
	if err != nil {
		return err
	}
	var bound []string
	for _, mount := range mounts {
		if slices.ContainsFunc(bound, func(outer string) bool { return strings.HasPrefix(mount, outer+"/") }) {
			continue
		}
		rel, err := filepath.Rel(homeMounts, mount)
		if err != nil {
			return err
		}
		target := filepath.Join(home, rel)
		source := mount
		if rel == ConfigHomeDir {
			if source, err = ownConfigHome(mount, filepath.Join(homes, RoleConfigHomeDir), mounts); err != nil {
				return fmt.Errorf("give the role its own config home: %w", err)
			}
		}
		if err := makeLike(cfg, source, home, target); err != nil {
			return fmt.Errorf("make %s's place in the role's home: %w", target, err)
		}
		if err := bindMount(source, target); err != nil {
			return fmt.Errorf("bind %s at %s: %w", source, target, err)
		}
		if source == mount {
			bound = append(bound, mount)
		}
	}
	return nil
}

func homeOverlayOptions(home, upper, work string) string {
	return "lowerdir=" + home + ",upperdir=" + upper + ",workdir=" + work + ",userxattr"
}

func ownConfigHome(shared, own string, mounts []string) (string, error) {
	switch complete, err := configHomeComplete(own); {
	case err != nil:
		return "", err
	case complete:
		return own, nil
	}
	if err := rolefile.RemoveTree(own); err != nil {
		return "", err
	}
	partial := own + ".partial"
	if err := rolefile.RemoveTree(partial); err != nil {
		return "", err
	}
	err := filepath.WalkDir(shared, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != shared && slices.Contains(mounts, path) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(shared, path)
		if err != nil {
			return err
		}
		target := filepath.Join(partial, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.Mkdir(target, info.Mode().Perm())
		case entry.Type().IsRegular():
			return copyRegular(path, target, info.Mode().Perm())
		case entry.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		default:
			return fmt.Errorf("%s is neither a directory, a regular file nor a link", path)
		}
	})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(partial, configHomeMarker), nil, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(partial, own); err != nil {
		return "", err
	}
	return own, nil
}

const configHomeMarker = ".legion-config-home-complete"

func configHomeComplete(own string) (bool, error) {
	info, err := os.Lstat(own)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case !info.IsDir():
		return false, nil
	}
	marker, err := os.Lstat(filepath.Join(own, configHomeMarker))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	return marker.Mode().IsRegular(), nil
}

func copyRegular(source, target string, perm fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	return programfile.Write(target, os.O_EXCL, perm, in)
}

func carryOver(cfg RoleInitConfig, dir, stage string, place func() error) error {
	root, mounts, err := mountsUnder(dir)
	if err != nil {
		return err
	}
	carried := mounts[:0]
	for _, mount := range mounts {
		if !slices.ContainsFunc(carried, func(outer string) bool { return strings.HasPrefix(mount, outer+"/") }) {
			carried = append(carried, mount)
		}
	}
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return err
	}
	held, err := os.MkdirTemp(stage, "held-")
	if err != nil {
		return err
	}
	for index, mount := range carried {
		aside := filepath.Join(held, strconv.Itoa(index))
		if err := makeLike(cfg, mount, held, aside); err != nil {
			return fmt.Errorf("hold %s aside: %w", mount, err)
		}
		if err := bindMount(mount, aside); err != nil {
			return fmt.Errorf("hold %s aside: %w", mount, err)
		}
	}
	if err := place(); err != nil {
		return err
	}
	for index, mount := range carried {
		aside := filepath.Join(held, strconv.Itoa(index))
		if err := makeLike(cfg, aside, root, mount); err != nil {
			return fmt.Errorf("put %s back: %w", mount, err)
		}
		if err := bindMount(aside, mount); err != nil {
			return fmt.Errorf("put %s back: %w", mount, err)
		}
		if err := unix.Unmount(aside, unix.MNT_DETACH); err != nil {
			return fmt.Errorf("let go of %s's stand-in: %w", mount, err)
		}
	}
	if err := rolefile.RemoveTree(held); err != nil {
		return fmt.Errorf("clear the stand-ins of %s: %w", dir, err)
	}
	return nil
}

func enterRoleUserNamespace(host int) func(*syscall.SysProcAttr) {
	return func(attr *syscall.SysProcAttr) {
		attr.Cloneflags |= syscall.CLONE_NEWUSER
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: host, Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: host, Size: 1}}
		attr.GidMappingsEnableSetgroups = false
	}
}

func runRoleShim(stop context.Context, cfg RoleInitConfig, exits <-chan os.Signal) error {
	cmd := exec.Command(cfg.Argv[0], cfg.Argv[1:]...)
	cmd.Env = os.Environ()
	if cfg.Preloads {
		cmd.Env = shimwire.PreloadedAgentEnv(cmd.Env, nil, os.Getpid())
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout, cmd.Stderr = cfg.Stdout, cfg.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	enterRoleUserNamespace(0)(cmd.SysProcAttr)
	dropped := make(chan os.Signal, len(roleInitDropped))
	signal.Notify(dropped, roleInitDropped...)
	defer signal.Stop(dropped)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("role-init: start the role's shim: %w", err)
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	stopped := stop.Done()
	stopArrived := false
	for running := true; running; {
		select {
		case <-ended:
			running = false
		case <-exits:
			if _, err := reapNamespace(cmd.Process.Pid); err != nil {
				roleLogf(cfg, "role-init: %v", err)
			}
		case sig := <-dropped:
			roleLogf(cfg, "role-init: dropped a signal sent to the role's process group (%v): it ends only the processes of the role that take it", sig)
		case <-stopped:
			stopped, stopArrived = nil, true
			if err := terminateRole(cfg); err != nil {
				roleLogf(cfg, "role-init: %v", err)
			}
		}
	}
	reportStatus(cfg, cmd.ProcessState)
	return endRoleProcesses(cfg, stopArrived)
}

func terminateRole(cfg RoleInitConfig) error {
	if cfg.MicroVM {
		return signalDescendants(os.Getpid(), syscall.SIGTERM)
	}
	return signalGeneration(os.Getpid(), syscall.SIGTERM)
}

func endRoleProcesses(cfg RoleInitConfig, terminated bool) error {
	self := os.Getpid()
	drain := func() (bool, error) { return reapNamespace() }
	if cfg.MicroVM {
		drain = func() (bool, error) { return reapDescendants(self) }
	}
	if !terminated {
		if err := terminateRole(cfg); err != nil {
			roleLogf(cfg, "role-init: %v", err)
		}
		ticks := time.NewTicker(namespaceReapPoll)
		began := time.Now()
		drained := began.Add(roleDrainBound)
		for draining := true; draining; {
			remaining, err := drain()
			switch {
			case err != nil:
				roleLogf(cfg, "role-init: %v", err)
				draining = false
			case !remaining:
				roleLogf(cfg, "role-init: %s %s after its SIGTERM", roleDrainEmptied, time.Since(began).Round(time.Millisecond))
				draining = false
			case !time.Now().Before(drained):
				roleLogf(cfg, "role-init: %s %s after its SIGTERM, the drain's bound of %s: killing them", roleDrainBounded, time.Since(began).Round(time.Millisecond), roleDrainBound)
				draining = false
			default:
				<-ticks.C
			}
		}
		ticks.Stop()
	}
	if cfg.MicroVM {
		if err := killDescendants(self); err != nil {
			return fmt.Errorf("%w: %w", ErrRoleLeft, err)
		}
		return nil
	}
	for {
		_ = syscall.Kill(-1, syscall.SIGKILL)
		remaining, err := reapNamespace()
		if err != nil {
			roleLogf(cfg, "role-init: %v", err)
			return nil
		}
		if !remaining {
			return nil
		}
		time.Sleep(namespaceReapPoll)
	}
}

func endFailedSetup(cfg RoleInitConfig, err error) error {
	running, uncounted := runningRoleProcesses(cfg)
	left := endRoleProcesses(cfg, false)
	if left != nil {
		roleLogf(cfg, "role-init: its setup failed, and it may leave processes of the role: %v", left)
	} else if uncounted != nil {
		roleLogf(cfg, "role-init: its setup failed; it ended every process of the role before reporting the failure, but could not count them: %v", uncounted)
	} else {
		roleLogf(cfg, "role-init: its setup failed; it ended every process of the role that still ran, %d in all, before reporting the failure", running)
	}
	return err
}

func runningRoleProcesses(cfg RoleInitConfig) (int, error) {
	self, running := os.Getpid(), 0
	if cfg.MicroVM {
		listed, err := roleDescendants(self)
		if err != nil {
			return 0, err
		}
		for _, process := range listed {
			if process.live {
				running++
			}
		}
		return running, nil
	}
	pids, err := procPIDs("/proc")
	if err != nil {
		return 0, fmt.Errorf("list the role's processes: %w", err)
	}
	for _, pid := range pids {
		if state, _, _, ok := statStateParentAndGroup("/proc", pid); ok && pid != self && liveTask("/proc", pid, state) != 0 {
			running++
		}
	}
	return running, nil
}

var roleInitDropped = []os.Signal{
	syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGABRT, syscall.SIGILL, syscall.SIGTRAP,
	syscall.SIGSYS, syscall.SIGSTKFLT, syscall.SIGBUS, syscall.SIGFPE, syscall.SIGSEGV,
}

func reportStatus(cfg RoleInitConfig, state *os.ProcessState) {
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok {
		return
	}
	writeWaitStatus(cfg.StatusFD, "role status", status, func(format string, args ...any) {
		roleLogf(cfg, "role-init: "+format, args...)
	})
}

func roleLogf(cfg RoleInitConfig, format string, args ...any) {
	if cfg.Stderr == nil {
		return
	}
	fmt.Fprintln(cfg.Stderr, redact.URLCredentials(fmt.Sprintf(format, args...)))
}

func mountsUnder(dir string) (string, []string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", nil, fmt.Errorf("resolve %s: %w", dir, err)
	}
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return "", nil, fmt.Errorf("read this namespace's mounts: %w", err)
	}
	defer file.Close()
	var table []tableMount
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 5 {
			continue
		}
		table = append(table, tableMount{id: fields[0], parent: fields[1], point: unescapeMount(fields[4])})
	}
	if err := lines.Err(); err != nil {
		return "", nil, fmt.Errorf("read this namespace's mounts: %w", err)
	}
	return resolved, reachableUnder(table, resolved), nil
}

func reachableUnder(table []tableMount, dir string) []string {
	byID := make(map[string]tableMount, len(table))
	for _, mount := range table {
		byID[mount.id] = mount
	}
	var under []string
	for _, mount := range table {
		if strings.HasPrefix(mount.point, dir+string(filepath.Separator)) && reachableMount(table, byID, mount) {
			under = append(under, mount.point)
		}
	}
	slices.Sort(under)
	return under
}

type tableMount struct {
	id, parent, point string
}

func reachableMount(table []tableMount, byID map[string]tableMount, mount tableMount) bool {
	for _, other := range table {
		if other.parent == mount.id && other.id != mount.id && other.point == mount.point {
			return false
		}
	}
	for range len(table) {
		if mount.parent == mount.id {
			return true
		}
		for _, other := range table {
			if other.id != mount.id && other.id != mount.parent && other.parent == mount.parent && pathAtOrAbove(other.point, mount.point) {
				return false
			}
		}
		parent, listed := byID[mount.parent]
		if !listed {
			return true
		}
		mount = parent
	}
	return false
}

func pathAtOrAbove(above, path string) bool {
	return above == path || strings.HasPrefix(path, strings.TrimSuffix(above, "/")+"/")
}

func unescapeMount(field string) string {
	if !strings.Contains(field, `\`) {
		return field
	}
	var out strings.Builder
	for index := 0; index < len(field); index++ {
		if field[index] == '\\' && index+3 < len(field) {
			if value, err := strconv.ParseUint(field[index+1:index+4], 8, 8); err == nil {
				out.WriteByte(byte(value))
				index += 3
				continue
			}
		}
		out.WriteByte(field[index])
	}
	return out.String()
}

func makeLike(cfg RoleInitConfig, source, root, target string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	return mountPointBeneath(root, target, info.IsDir(), func(link string) {
		roleLogf(cfg, "role-init: %s was a link, which role-init does not follow on the way to a mount point: replaced it with the mount point's place", link)
	})
}

func mountPointBeneath(root, target string, dir bool, replaced func(link string)) error {
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("%s is not under %s", target, root)
	}
	if rel == "." {
		if !dir {
			return fmt.Errorf("%s is a directory, where a file's mount point goes", target)
		}
		return nil
	}
	parent, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", root, err)
	}
	defer func() { _ = unix.Close(parent) }()
	names := strings.Split(rel, string(filepath.Separator))
	path := root
	read := func(name string) (int, unix.Stat_t, error) {
		var stat unix.Stat_t
		fd, err := unix.Openat(parent, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return -1, stat, fmt.Errorf("open %s: %w", path, err)
		}
		if err := unix.Fstat(fd, &stat); err != nil {
			_ = unix.Close(fd)
			return -1, stat, fmt.Errorf("read %s: %w", path, err)
		}
		return fd, stat, nil
	}
	for index, name := range names {
		path = filepath.Join(path, name)
		file := !dir && index == len(names)-1
		entry, stat, err := read(name)
		if err == nil && stat.Mode&unix.S_IFMT == unix.S_IFLNK {
			_ = unix.Close(entry)
			if err := unix.Unlinkat(parent, name, 0); err != nil {
				return fmt.Errorf("remove the link %s: %w", path, err)
			}
			replaced(path)
			entry, err = -1, unix.ENOENT
		}
		switch {
		case errors.Is(err, unix.ENOENT) && file:
			fd, err := unix.Openat(parent, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
			if err != nil {
				return fmt.Errorf("make %s: %w", path, err)
			}
			return unix.Close(fd)
		case errors.Is(err, unix.ENOENT):
			if err := unix.Mkdirat(parent, name, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
				return fmt.Errorf("make %s: %w", path, err)
			}
			entry, stat, err = read(name)
			if err != nil {
				return err
			}
			if stat.Mode&unix.S_IFMT == unix.S_IFLNK {
				_ = unix.Close(entry)
				return fmt.Errorf("%s became a link under the walk, where a mount point's directory goes", path)
			}
		case err != nil:
			return err
		case file:
			_ = unix.Close(entry)
			return nil
		}
		if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
			_ = unix.Close(entry)
			return fmt.Errorf("%s is neither a directory nor a link, where a mount point's directory goes (kind %#o)", path, stat.Mode&unix.S_IFMT)
		}
		_ = unix.Close(parent)
		parent = entry
	}
	return nil
}

func privateMounts() error {
	return unix.Mount("none", "/", "", unix.MS_REC|unix.MS_PRIVATE, "")
}

func hideAdminSocket(dir string) error {
	if err := coverAdminDir(dir); err != nil {
		return fmt.Errorf("hide vwsd's admin socket: cover %s: %w", dir, err)
	}
	return verifyAdminSocketCover(dir)
}

func mountEmptyReadOnlyDir(dir string) error {
	return unix.Mount("tmpfs", dir, "tmpfs", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "size=4k,mode=0555")
}

func verifyAdminSocketCover(dir string) error {
	var cover, parent unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, dir, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, &cover); err != nil {
		return fmt.Errorf("inspect admin socket cover: %w", err)
	}
	if err := unix.Statx(unix.AT_FDCWD, filepath.Dir(dir), unix.AT_SYMLINK_NOFOLLOW, unix.STATX_MNT_ID, &parent); err != nil {
		return fmt.Errorf("inspect admin socket cover parent: %w", err)
	}
	if cover.Mask&unix.STATX_MNT_ID == 0 || parent.Mask&unix.STATX_MNT_ID == 0 || cover.Mnt_id == parent.Mnt_id {
		return fmt.Errorf("admin socket cover at %s is not a separate mount", dir)
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return fmt.Errorf("verify admin socket cover: %w", err)
	}
	const flags = unix.ST_RDONLY | unix.ST_NOSUID | unix.ST_NODEV | unix.ST_NOEXEC
	if stat.Type != unix.TMPFS_MAGIC || stat.Flags&flags != flags {
		return fmt.Errorf("admin socket cover at %s is not a restricted tmpfs", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		return fmt.Errorf("admin socket cover at %s is not empty: %v", dir, err)
	}
	return nil
}

func containDeletions(cover RoleCover, microVM bool) error {
	proc := procOwn
	if microVM {
		proc = procEmpty
	}
	return containCovered(cover, proc, true)
}

type procCover int

const (
	procOwn procCover = iota
	procEmpty
	procContainer
)

// containCovered builds a namespace over the cover. The roles' temporary directory and the pods'
// home layers directory are made before they are covered when they are not there yet, so a
// namespace built before any role made one still hides what a role later writes there. The
// deleter (absentMayStay) leaves one of them uncovered when the volume has no room to make it: it
// runs no code of a role and removes only through the descriptors the trimmer passed it, so a
// directory that is not there holds nothing it could reach, and making it would take room from the
// full volume the deleter is there to free.
func containCovered(cover RoleCover, proc procCover, absentMayStay bool) error {
	if err := privateMounts(); err != nil {
		return fmt.Errorf("hold the deletions' mounts to themselves: %w", err)
	}
	absent := map[string]bool{}
	for _, made := range []struct{ path, what string }{
		{cover.TempDir, "the roles' temporary directory"},
		{cover.homeLayersRoot(), "the pods' home layers directory"},
	} {
		err := makeUnlinked(filepath.Dir(made.path), filepath.Base(made.path))
		switch {
		case err == nil:
		case absentMayStay && noRoom(err):
			absent[made.path] = true
		default:
			return fmt.Errorf("make %s before covering it: %w", made.what, err)
		}
	}
	if err := eachReplacedOf(leavingAbsent(cover.replaced(), absent), func(replaced roleReplacement, path string) error {
		switch {
		case replaced.kind == roleAdmin:
			return hideAdminSocket(path)
		case replaced.kind == roleProc:
			switch proc {
			case procContainer:
				return nil
			case procOwn:
				if err := mountProc(path); err != nil {
					return fmt.Errorf("mount the deletions' own %s: %w", path, err)
				}
				return nil
			}
		}
		if err := mountTmpfs(path, "size=1m,mode=0755"); err != nil {
			return fmt.Errorf("cover %s: %w", path, err)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("stand the deletions at the root of their own namespace: %w", err)
	}
	return nil
}

// noRoom tells whether err says the filesystem has no room left: no block or inode (ENOSPC), or
// none under its quota (EDQUOT).
func noRoom(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// leavingAbsent marks optional each replaced path that absent names, so a namespace built from the
// list leaves that path uncovered while it is not there.
func leavingAbsent(replaced []roleReplacement, absent map[string]bool) []roleReplacement {
	for i := range replaced {
		if absent[replaced[i].path] {
			replaced[i].optional = true
		}
	}
	return replaced
}

func containEveryRoleCover(cover RoleCover, reviews string, microVM bool) error {
	proc := procOwn
	if microVM {
		proc = procContainer
	}
	if err := containCovered(cover, proc, false); err != nil {
		return err
	}
	if reviews != "" {
		if err := coverReviews(reviews); err != nil {
			return err
		}
	}
	return nil
}

func containDockerd(cover RoleCover, reviews, runDir string) error {
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		return fmt.Errorf("end with the process that started it: %w", err)
	}
	if err := starterLives(dockerdStarterFD); err != nil {
		return err
	}
	if err := lockDockerRuntime(runDir); err != nil {
		return err
	}
	sockets := filepath.Join(cover.FixedRoot, dockerDirName)
	if err := listenDockerSocket(sockets); err != nil {
		return err
	}
	if err := containCovered(cover, procOwn, false); err != nil {
		return fmt.Errorf("cover what every role's cover hides: %w", err)
	}
	if reviews != "" {
		if err := coverReviews(reviews); err != nil {
			return fmt.Errorf("cover what every role's cover hides: %w", err)
		}
	}
	if err := bindReadOnly(sockets, sockets); err != nil {
		return fmt.Errorf("bind the directory of dockerd's socket %s read-only: %w", sockets, err)
	}
	// A mount point, locked with the rest, that neither dockerd nor a container can rename or remove:
	// the lock file's name stays on the inode that dockerd's processes hold.
	lock := filepath.Join(runDir, dockerdLockName)
	if err := bindReadOnly(lock, lock); err != nil {
		return fmt.Errorf("bind dockerd's lock file %s onto itself: %w", lock, err)
	}
	if err := coverRootlesskitState(filepath.Join(runDir, dockerStateDirName)); err != nil {
		return err
	}
	if err := enterLockedMounts(); err != nil {
		return err
	}
	// listen(2) records the process that calls it as the socket's peer, which SO_PEERPIDFD hands to
	// whoever connects: this process, which execs dockerd, over the locked mounts.
	if err := unix.Listen(dockerdListenFD, unix.SOMAXCONN); err != nil {
		return fmt.Errorf("listen on dockerd's socket: %w", err)
	}
	return nil
}

// dockerdListenFD is the first descriptor that socket activation (LISTEN_FDS) passes, and
// dockerdLockFD the lowest the runtime directory's lock moves to, so that it leaves that one free.
const (
	dockerdListenFD = 3
	dockerdLockFD   = 10
)

// listenDockerSocket makes dockerd's socket in dir, before the init binds dir read-only, on the
// descriptor dockerd's --host fd:// serves.
func listenDockerSocket(dir string) error {
	path := filepath.Join(dir, dockerSocketName)
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return fmt.Errorf("make dockerd's socket: %w", err)
	}
	if fd != dockerdListenFD {
		_ = unix.Close(fd)
		return fmt.Errorf("make dockerd's socket: it took descriptor %d, not %d, which socket activation passes", fd, dockerdListenFD)
	}
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: path}); err != nil {
		_ = unix.Close(fd)
		return fmt.Errorf("make dockerd's socket %s: %w", path, err)
	}
	if err := unix.Chmod(path, 0o600); err != nil {
		_ = unix.Close(fd)
		return fmt.Errorf("make dockerd's socket %s its user's alone: %w", path, err)
	}
	if err := unix.Listen(fd, unix.SOMAXCONN); err != nil {
		_ = unix.Close(fd)
		return fmt.Errorf("listen on dockerd's socket %s: %w", path, err)
	}
	return nil
}

// rootlesskitKept is what dockerd takes from rootlesskit's state directory: the API socket, which
// rootlesskit's parent serves outside rootlesskit's user namespace, and the network namespace that
// --detach-netns binds there. The rest, rootlesskit's child's port socket among it, is covered.
var rootlesskitKept = []string{"api.sock", "netns"}

func coverRootlesskitState(state string) error {
	trees := map[string]int{}
	defer func() {
		for _, fd := range trees {
			_ = unix.Close(fd)
		}
	}()
	for _, name := range rootlesskitKept {
		fd, err := unix.OpenTree(unix.AT_FDCWD, filepath.Join(state, name), unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_SYMLINK_NOFOLLOW)
		switch {
		case errors.Is(err, unix.ENOENT):
			continue
		case err != nil:
			return fmt.Errorf("keep rootlesskit's %s for dockerd: %w", name, err)
		}
		trees[name] = fd
	}
	if err := unix.Mount("tmpfs", state, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "size=16k,mode=0700"); err != nil {
		return fmt.Errorf("cover rootlesskit's state directory %s: %w", state, err)
	}
	for _, name := range slices.Sorted(maps.Keys(trees)) {
		target := filepath.Join(state, name)
		fd, err := unix.Open(target, unix.O_CREAT|unix.O_EXCL|unix.O_RDONLY|unix.O_CLOEXEC, 0o600)
		if err != nil {
			return fmt.Errorf("make the place of rootlesskit's %s under its cover: %w", name, err)
		}
		_ = unix.Close(fd)
		if err := unix.MoveMount(trees[name], "", unix.AT_FDCWD, target, unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
			return fmt.Errorf("give dockerd rootlesskit's %s: %w", name, err)
		}
	}
	return nil
}

const dockerdStarterFD = 3

// starterLives checks, after PR_SET_PDEATHSIG, that the process that started this one still holds
// the write end of the pipe on fd: a parent that died before the call sent no signal.
func starterLives(fd int) error {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFIFO {
		return fmt.Errorf("end with the process that started it: no pipe from it on descriptor %d", fd)
	}
	defer func() { _ = unix.Close(fd) }()
	if err := unix.SetNonblock(fd, true); err != nil {
		return fmt.Errorf("end with the process that started it: %w", err)
	}
	for {
		n, err := unix.Read(fd, make([]byte, 1))
		switch {
		case errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.EAGAIN):
			return nil
		case err != nil:
			return fmt.Errorf("end with the process that started it: %w", err)
		case n == 0:
			return errors.New("the process that started it has ended")
		}
	}
}

// lockDockerRuntime takes the lock of runDir's lock file and leaves its descriptor open across the
// exec, so that dockerd and every process it starts hold it: the next dockerd starts only once all
// have ended. A directory's descriptor would lead a container that reads dockerd's /proc into the
// tree this process opened it in, which loses its covers once dockerd's exec leaves it.
func lockDockerRuntime(runDir string) error {
	path := filepath.Join(runDir, dockerdLockName)
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("lock dockerd's runtime directory: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("lock dockerd's runtime directory: %s is no regular file", path)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return fmt.Errorf("a process of the last dockerd still holds %s", path)
		}
		return fmt.Errorf("lock dockerd's runtime directory %s: %w", path, err)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD, dockerdLockFD); err != nil {
		return fmt.Errorf("lock dockerd's runtime directory %s: %w", path, err)
	}
	return nil
}

// dockerRuntimeHeld is the launcher's test, before it clears anything, that no process of the last
// dockerd still holds runDir's lock: its socket and state would be live ones. Only a lock file that
// no dockerd has made yet lets it go on unlocked.
func dockerRuntimeHeld(runDir string) error {
	path := filepath.Join(runDir, dockerdLockName)
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case err != nil:
		return fmt.Errorf("test the lock of dockerd's runtime directory %s: %w", path, err)
	}
	defer func() { _ = unix.Close(fd) }()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("test the lock of dockerd's runtime directory: %s is no regular file", path)
	}
	switch err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); {
	case errors.Is(err, unix.EWOULDBLOCK):
		return fmt.Errorf("a process of the last dockerd still holds %s", path)
	case err != nil:
		return fmt.Errorf("test the lock of dockerd's runtime directory %s: %w", path, err)
	}
	return nil
}

func enterLockedMounts() error {
	cat, err := exec.LookPath("cat")
	if err != nil {
		return fmt.Errorf("lock the covers: no cat on PATH (%s) to hold a copy of the mounts", os.Getenv("PATH"))
	}
	read, write, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("lock the covers: %w", err)
	}
	defer func() { _ = write.Close() }()
	holder := exec.Command(cat)
	holder.Stdin = read
	pidfd := -1
	holder.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS, PidFD: &pidfd}
	err = holder.Start()
	_ = read.Close()
	if err != nil {
		return fmt.Errorf("lock the covers: copy the mounts into a user namespace of their own: %w", err)
	}
	defer func() {
		_ = unix.Close(pidfd)
		_ = holder.Process.Kill()
		_ = holder.Wait()
	}()
	runtime.LockOSThread()
	if err := unix.Unshare(unix.CLONE_FS); err != nil {
		return fmt.Errorf("lock the covers: give this thread a root and directory of its own: %w", err)
	}
	if err := unix.Setns(pidfd, unix.CLONE_NEWNS); err != nil {
		return fmt.Errorf("lock the covers: enter the copy of the mounts: %w", err)
	}
	return nil
}

func startDockerdInit(marker string) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 1, fmt.Errorf("%s: find this binary: %w", DockerdSubcommand, err)
	}
	alive, held, err := os.Pipe()
	if err != nil {
		return 1, fmt.Errorf("%s: make the pipe that tells dockerd this process lives: %w", DockerdSubcommand, err)
	}
	defer func() { _ = held.Close() }()
	runtime.LockOSThread()
	init := exec.Command(self, os.Args[1:]...)
	init.Env = append(os.Environ(), marker+"=1")
	init.Stdin, init.Stdout, init.Stderr = os.Stdin, os.Stdout, os.Stderr
	init.ExtraFiles = []*os.File{alive}
	init.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWPID | syscall.CLONE_NEWNS}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(signals)
	err = init.Start()
	_ = alive.Close()
	if err != nil {
		return 1, fmt.Errorf("%s: start dockerd in a PID namespace of its own: %w", DockerdSubcommand, err)
	}
	waited := make(chan error, 1)
	go func() { waited <- init.Wait() }()
	for {
		select {
		case sig := <-signals:
			_ = init.Process.Signal(sig)
		case err := <-waited:
			if init.ProcessState == nil {
				return 1, fmt.Errorf("%s: wait for dockerd: %w", DockerdSubcommand, err)
			}
			if status, ok := init.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return 128 + int(status.Signal()), nil
			}
			return init.ProcessState.ExitCode(), nil
		}
	}
}

func containWorkspaceRead(cover RoleCover, dir string, microVM bool) (home string, release func(), err error) {
	reviews, _ := workspace.ReviewRootOf(dir)
	if err := containEveryRoleCover(cover, reviews, microVM); err != nil {
		return "", nil, err
	}
	home, err = os.MkdirTemp("", "legion-workspace-read-")
	if err != nil {
		return "", nil, fmt.Errorf("make the read's own home: %w", err)
	}
	if err := mountTmpfs(home, workspaceReadHome); err != nil {
		_ = os.Remove(home)
		return "", nil, fmt.Errorf("give the read's home a filesystem of its own: %w", err)
	}
	return home, func() {
		_ = unix.Unmount(home, unix.MNT_DETACH)
		_ = os.Remove(home)
	}, nil
}

const workspaceReadHome = "size=64m,mode=0700"

func nestedReadStarter(cmd *exec.Cmd) (func(), error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	enterRoleUserNamespace(0)(cmd.SysProcAttr)
	return func() {}, cmd.Start()
}

func mountTmpfs(path, options string) error {
	return unix.Mount("tmpfs", path, "tmpfs", 0, options)
}

func bindMount(source, target string) error {
	return unix.Mount(source, target, "", unix.MS_BIND|unix.MS_REC, "")
}

func bindReadOnly(source, target string) error {
	if err := bindMount(source, target); err != nil {
		return err
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(target, &stat); err != nil {
		return fmt.Errorf("read the mount's flags: %w", err)
	}
	flags := uintptr(unix.MS_BIND | unix.MS_REMOUNT | unix.MS_RDONLY)
	for _, carried := range []struct{ held, remount uintptr }{
		{unix.ST_NOSUID, unix.MS_NOSUID},
		{unix.ST_NODEV, unix.MS_NODEV},
		{unix.ST_NOEXEC, unix.MS_NOEXEC},
		{unix.ST_NOATIME, unix.MS_NOATIME},
		{unix.ST_NODIRATIME, unix.MS_NODIRATIME},
		{unix.ST_RELATIME, unix.MS_RELATIME},
	} {
		if uintptr(stat.Flags)&carried.held != 0 {
			flags |= carried.remount
		}
	}
	if err := unix.Mount("", target, "", flags, ""); err != nil {
		return fmt.Errorf("make the mount read-only: %w", err)
	}
	return nil
}

func bindRegularFileReadOnly(fd int, target string) error {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return fmt.Errorf("read what the file is: %w", err)
	}
	if kind := stat.Mode & unix.S_IFMT; kind != unix.S_IFREG {
		return fmt.Errorf("it is no regular file (kind %#o)", kind)
	}
	return bindReadOnly("/proc/self/fd/"+strconv.Itoa(fd), target)
}
