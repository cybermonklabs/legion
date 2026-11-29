//go:build linux

package launcher

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/programfile"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"golang.org/x/sys/unix"
)

// roleUID is the uid a role's agent runs as inside its own namespaces: the worker image's
// unprivileged user, so the files it writes are that user's outside too, and every path the
// image lays out for it reads as it does in a container of its own. It holds no capability
// outside that nested namespace.
const roleUID = 1000

// roleNamespaceAttr clones a generation into the role's own namespaces, with the launcher's own
// user mapped to root inside them, so role-init can mount there while nothing it does reaches the
// container or another role. In a gVisor pod they are a user, mount, PID and IPC namespace, which
// gVisor supports exactly (pkg/sentry/kernel/task_clone.go, SupportedCloneFlags).
//
// A microVM pod's (microVM) are a user, mount and IPC namespace with no PID namespace: the guest
// kernel refuses role-init a new /proc while the container's has masked paths (EPERM, measured on
// GKE Sandbox on 2026-11-27), and the role keeps the container's. Its user namespace still
// stands between it and every other role's processes and the launcher's, all of one uid outside:
// Linux opens a process's /proc/<pid>/root, cwd, fd, environ and mem, and lets a process attach to
// it with ptrace, only from inside its user namespace or with CAP_SYS_PTRACE there
// (cap_ptrace_access_check, security/commoncap.c), so a role reads none of those of a process
// outside its own namespaces. The mapping is one uid, so role-init can tell it was started this way
// rather than by hand (launcherUIDMap).
func roleNamespaceAttr(microVM bool) (*syscall.SysProcAttr, error) {
	flags := uintptr(syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS | syscall.CLONE_NEWIPC)
	if !microVM {
		flags |= syscall.CLONE_NEWPID
	}
	return &syscall.SysProcAttr{
		Setpgid:                    true,
		Cloneflags:                 flags,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}, nil
}

// roleInit is `legion launcher role-init`'s body: the namespaces' setup, then the shim as this
// process's child until it ends. Run anywhere but where the launcher clones it, it refuses before
// it mounts anything or starts any process: a gVisor pod's role-init unless it is the init of a PID
// namespace of its own, a microVM pod's unless its user namespace maps the one uid the launcher's
// clone maps (requireLauncherNamespace), since it is no init there.
func roleInit(stop context.Context, cfg RoleInitConfig) error {
	if cfg.MicroVM {
		if err := requireLauncherNamespace("role-init"); err != nil {
			return err
		}
		// With no PID namespace of the role's own, an orphan of the role would go to the
		// container's PID 1, the launcher, and out of role-init's subtree. As the child subreaper
		// role-init is handed every orphan of the role instead, before it starts the shim, so every
		// process the role starts stays its descendant: one that leaves its process group or its
		// session with setpgid or setsid included, and none can leave the subtree, since a clone
		// with CLONE_PARENT from inside the role reaches no parent above role-init.
		if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
			return fmt.Errorf("role-init: make this process the child subreaper of the role's processes: %w", err)
		}
	} else if os.Getpid() != 1 {
		return errors.New("role-init: not the init of a PID namespace of its own")
	}
	// In a gVisor pod role-init is its PID namespace's init, and the kernel delivers a signal to an
	// init only while it handles it. `legion`'s main registers for the launcher's stop (SIGTERM,
	// and SIGINT) before it runs any subcommand, and ends stop on it, so a stop that arrives while
	// the namespace is still being set up reaches the shim the moment it starts, rather than
	// waiting out the launcher's grace for a kill. A stop before main runs misses it, in one of two
	// ways. Before the Go runtime installs its own handlers, in its first instructions, the kernel
	// drops it: role-init goes on to start the shim as though no stop came, and the launcher's
	// SIGKILL at the end of its grace ends the role. From then until main registers, during
	// package initialization, the runtime's handler finds no one registered and ends role-init
	// (runtime/signal_unix.go, dieFromSignal: its raise is ignored by an init, so it exits 128+15),
	// which the launcher reports as that exit rather than as a setup failure. A microVM pod's
	// role-init is no init, so a stop before main registers ends it by the signal itself at either
	// moment, which the launcher reports as that signal. Child exits arrive on a channel of their
	// own; a dropped SIGCHLD costs nothing, since one reap pass takes every exited orphan.
	exits := make(chan os.Signal, 1)
	signal.Notify(exits, syscall.SIGCHLD)
	defer signal.Stop(exits)
	// The shim never inherits the launcher's status pipe: role-init alone reports the role's exit.
	syscall.CloseOnExec(cfg.StatusFD)
	if err := prepareRoleNamespace(cfg); err != nil {
		return fmt.Errorf("role-init: %w", err)
	}
	return runRoleShim(stop, cfg, exits)
}

// prepareRoleNamespace is everything the role's mount namespace holds that the container's does
// not: the role's own layers under the roles directory, and then what the role is given at every
// path its namespace replaces, in the order the one list both this and the deletions' namespace
// are built from names them (RoleCover.replaced, roleinit.go). That order matters: every mount
// whose source is under the roles directory is made before the cover goes over it, and, in a
// gVisor pod, the role's own /proc last, so the role sees its own processes alone from the moment
// it starts. A microVM pod's role keeps the container's /proc there.
func prepareRoleNamespace(cfg RoleInitConfig) error {
	role := filepath.Join(cfg.RolesDir, cfg.Role)
	homes := filepath.Join(cfg.RolesDir, RoleHomesDir, cfg.Role)
	stage := filepath.Join(homes, "stage")
	works := filepath.Join(homes, "work")
	work := filepath.Join(works, shimwire.GenerationDir(cfg.Generation))
	if err := privateMounts(); err != nil {
		return fmt.Errorf("hold this role's mounts to itself: %w", err)
	}
	// A generation that failed midway left its stage's empty stand-ins behind, whose mounts went
	// with its namespace, so nothing under the stage is a mount here; every other generation left
	// the stage itself, empty (carryOver). Every removal role-init makes under the role's homes,
	// which the role writes, follows no link (rolefile.RemoveTree).
	if err := rolefile.RemoveTree(stage); err != nil {
		return fmt.Errorf("clear the role's stage: %w", err)
	}
	// The role's own directory of every path the list binds from role-init's own directory under
	// the role-homes directory (roleReplacement.inHomes, RoleCover.replaced), its temporary
	// directories among them, so a path added to that list is given its directory here with no
	// edit of this one. A gVisor role's home layer is on the volume, its upper directory and the
	// generation's work directory; a microVM role's is a memory filesystem of its own, mounted on
	// the volume's homeLayerDir (privateHome), and the volume holds neither directory of it.
	dirs := []string{filepath.Join(homes, "upper"), work, stage}
	if cfg.MicroVM {
		dirs = []string{filepath.Join(homes, homeLayerDir), stage}
	}
	for _, replaced := range cfg.replaced() {
		if replaced.inHomes {
			dirs = append(dirs, replaced.from(role, homes))
		}
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("make the role's own %s directory: %w", filepath.Base(dir), err)
		}
	}
	// Each generation's overlay works in a directory of its own, so its mount never waits on the
	// previous generation's namespace letting go of one, which the kernel may finish after that
	// generation's init is reaped. The upper layer is the role's across generations, as a role
	// container's own filesystem was. What earlier generations' overlays left is cleared; a
	// leftover only costs disk, so one that cannot be cleared is logged and the role starts. A
	// microVM role's work directory went with its earlier generation's memory filesystem.
	if !cfg.MicroVM {
		entries, err := os.ReadDir(works)
		if err != nil {
			return fmt.Errorf("read the role's overlay work directories: %w", err)
		}
		for _, entry := range entries {
			if entry.Name() == filepath.Base(work) {
				continue
			}
			if err := rolefile.RemoveTree(filepath.Join(works, entry.Name())); err != nil {
				roleLogf(cfg, "role-init: clear an earlier generation's overlay work directory: %v", err)
			}
		}
	}
	// The log of the pod's test database, at the fixed path every role is told (testPGEnv): the
	// one file from under the roles directory a role reads, so a role whose connect was refused
	// reads what the server said of it. A pod that serves no test database has no such file, and
	// its role starts with the image's empty mount point there. It is bound before the list's
	// cover goes over the roles directory, and it is not on the list (RoleCover.replaced), which
	// holds directories: the deleter walks the same list, and has nothing to cover at a file.
	//
	// The file is bound, read-only, and never the directory it is in. Under gVisor a read-only
	// bind is not locked: measured in an issue pod on 2026-11-17, a role's own `unshare -Urm`
	// remounted one read-write, which Linux refuses, while the cover over the roles directory
	// held (its unmount answered EINVAL). A bound directory would therefore be writable to a
	// role that tried, and that role could replace the log with a link, which the next `pg_ctl
	// --log` or the script's own append would follow: into postgresql.auto.conf, say, where a
	// line the role made the server log becomes configuration of a server that runs in the
	// launcher's namespace. A role that remounts its view of the bound file read-write can write
	// it, truncate it or chmod it, and can neither replace it with a link or another file nor
	// remove it, since it is a mount point: measured in an issue pod on 2026-11-18, a rename,
	// an unlink and a link over it from such a namespace each answered EBUSY. legion-testpg puts
	// the log's mode back before each start, so a chmod cannot stop a restart, and nothing that
	// reads the cluster's configuration reads the log.
	//
	// The source is opened without following a link and bound through that descriptor, and
	// anything but a regular file is refused: a link planted at the source would otherwise bind
	// its target into every role. Nothing can plant one today, since the directory is behind the
	// locked cover, and the check costs nothing.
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
	// Everything the role's namespace holds that the container's does not, in the order the one
	// list both namespaces are built from names it (RoleCover.replaced, roleinit.go): the role's
	// own directories at the fixed paths every role is told, so neither the shim nor the agent
	// learns a path of its own and its launcher token is bound nowhere; its own layer over the
	// home; its own temporary directories, on the pod's disk as a container filesystem is; its
	// own small memory filesystems where the image has one for the whole container; its own
	// pseudo-terminals and message queues; the covers; and, in a gVisor pod, its own /proc.
	return eachReplaced(cfg.RoleCover, func(replaced roleReplacement, path string) error {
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
			if err := place(func() error { return bindMount(source, path) }); err != nil {
				return fmt.Errorf("bind %s at %s: %w", source, path, err)
			}
		case roleOverlaid:
			return privateHome(cfg, path, homes, work)
		case roleMemory:
			if err := place(func() error { return mountTmpfs(path, "size=64m") }); err != nil {
				return fmt.Errorf("give the role its own %s: %w", path, err)
			}
		case roleTerminals:
			return privateTerminals(path)
		case roleQueues:
			return privateQueues(path)
		case roleHidden:
			// The covers are the last mounts made from under them: every role's directories go
			// behind an empty filesystem, this role's launcher token with them, and so does the
			// container's view of the home's volumes, which the role now sees at their own paths
			// alone.
			if err := mountTmpfs(path, "size=1m,mode=0755"); err != nil {
				return fmt.Errorf("cover %s: %w", path, err)
			}
		case roleProc:
			// A microVM role keeps the container's /proc, as it shares the container's PID
			// namespace: the guest kernel refuses a new procfs while the container's has masked
			// paths. What it opens there of another role's processes or the launcher's is what its
			// user namespace lets it open (roleNamespaceAttr).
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

// homeLayerDir is the directory under a microVM role's own directory of the role-homes volume that
// the memory filesystem of its home layer is mounted on (privateHome), behind the cover over the
// roles directory as everything else of the role's there is.
const homeLayerDir = "home-layer"

// homeLayerOptions is that memory filesystem, beside the 64 MiB of each memory filesystem a role
// is given where the image has one (prepareRoleNamespace): 256 MiB, mode 0755. A microVM pod's
// role-homes volume is a virtiofs share, on which the overlay's upper and work directories fail
// EACCES (measured on GKE Sandbox on 2026-11-27), so a microVM role's home layer is in memory and
// lasts one generation of the role: what it writes under its home, outside its own config home,
// goes with its mount namespace, and counts against the pod's memory while it lasts. The size is a
// constant and no setting. A fresh role wrote 5.43 MiB under its home in its first minutes
// (measured in an issue pod's role on 2026-11-29): the plugins its setup installs again at every
// start, Oh My Pi's database WAL files and the session's spilled tool outputs; a write to Oh My
// Pi's 8.5 MiB model database copies that file up whole. 256 MiB holds that with room for a long
// session, a write past it fails ENOSPC rather than taking more of the pod's memory, and six roles
// bound the worst case at 1.5 GiB of an 8 GiB pod.
const homeLayerOptions = "size=256m,mode=0755"

// privateTerminals gives the role its own pseudo-terminals where the image's /dev has them, at
// the pts directory the one list names (RoleCover.replaced). A new devpts instance there: the
// container's lists, and lets the opener of a sibling's terminal read and write it, every
// terminal of every role, all the same user outside their namespaces; the new one holds only
// those the role opens, with the image's ptmx opening into it (bound over a ptmx that is a node;
// a link to pts/ptmx already resolves there). Linux lets the owner of a user namespace mount
// devpts, and gVisor registers it as mountable there (runsc/boot/vfs.go: devpts AllowUserMount,
// which takes newinstance). ptmxmode 0666 is what container runtimes give /dev/ptmx, so the
// role's unprivileged agent can open it.
func privateTerminals(pts string) error {
	if err := unix.Mount("devpts", pts, "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "newinstance,ptmxmode=0666"); err != nil {
		return fmt.Errorf("give the role its own %s: %w", pts, err)
	}
	ptmx := systemPath("dev/ptmx")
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

// privateQueues gives the role its own view of POSIX message queues where the image's /dev has
// them. The mqueue filesystem mounted from inside the role's own IPC namespace shows that
// namespace's queues alone, where the container's mount showed — and let a role create — queues
// of the container's IPC namespace, a channel every sibling could read. Linux lets the owner of a
// user namespace mount it, and gVisor registers mqfs as mountable there (runsc/boot/vfs.go), a
// new IPC namespace getting its own POSIX queue registry (task_clone.go).
func privateQueues(mqueue string) error {
	if err := unix.Mount("mqueue", mqueue, "mqueue", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("give the role its own %s: %w", mqueue, err)
	}
	return nil
}

// mountProc puts a procfs of this namespace's own PID namespace at path, so the processes it
// shows are its own and none of the container's.
func mountProc(path string) error {
	return unix.Mount("proc", path, "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "")
}

// privateHome gives the role a writable layer of its own over the image's home, then puts every
// volume the home carries — the shared config home, an operator's mount — back at its
// own path on top. The container mounts those volumes under the home mounts directory rather than
// under the home itself, so the overlay's lower layer, the home, has no mount under it: Linux
// refuses an overlay whose lower layer has mounts under it that a more privileged namespace locked
// (clone_private_mount), and every mount the container carries is locked in the role's namespaces.
// A home that carries a mount anyway is refused, naming it, rather than overlaid on one kernel and
// hidden on another. What the role writes anywhere else under its home is its own: no sibling role
// and nothing in the container sees it. Each volume's place is made in the role's own layer
// without following a link the role left there (makeLike). The pod's shared config home is the
// one volume not bound back: the role's own config home goes at its path instead (ownConfigHome),
// and a mount under the shared one is bound back on top of the role's.
//
// A gVisor role's layer is on the role-homes volume and lasts across its generations: the upper
// directory under homes, and work, the generation's own work directory. A microVM role's is a
// memory filesystem of the role's own mounted on homes' homeLayerDir (homeLayerOptions), which
// holds both the upper and the work directory and goes with the role's mount namespace.
func privateHome(cfg RoleInitConfig, home, homes, work string) error {
	if _, carried, err := mountsUnder(home); err != nil {
		return err
	} else if len(carried) > 0 {
		return fmt.Errorf("the home %s carries mounts (%s): the container mounts what belongs under the home under %s instead",
			home, strings.Join(carried, ", "), cfg.HomeMounts)
	}
	upper := filepath.Join(homes, "upper")
	if cfg.MicroVM {
		layer := filepath.Join(homes, homeLayerDir)
		if err := mountTmpfs(layer, homeLayerOptions); err != nil {
			return fmt.Errorf("give the role a memory filesystem of its own for its home layer at %s: %w", layer, err)
		}
		upper, work = filepath.Join(layer, "upper"), filepath.Join(layer, "work")
		for _, dir := range []string{upper, work} {
			if err := os.Mkdir(dir, 0o755); err != nil {
				return fmt.Errorf("make the %s directory of the role's home layer: %w", filepath.Base(dir), err)
			}
		}
	}
	options := homeOverlayOptions(home, upper, work)
	if err := unix.Mount("overlay", home, "overlay", 0, options); err != nil {
		return fmt.Errorf("give the role its own layer over %s with %s: %w", home, options, err)
	}
	// The image reaches the home mounts directory through a link (its /var/run is /run), and
	// mountinfo names each mount by the path the link resolves to, so each is placed relative to
	// that resolved directory.
	homeMounts, mounts, err := mountsUnder(cfg.HomeMounts)
	if err != nil {
		return err
	}
	// A mount under another is carried by that one's recursive bind, so only the outermost of
	// each nest is bound; mountsUnder lists a mount above another first.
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

// homeOverlayOptions is the option string for the role's own layer over its home. userxattr is
// there because gVisor marks a renamed directory opaque by writing the extended attribute
// trusted.overlay.opaque, which a task in a nested user namespace may not write, and gVisor panics
// when that write is refused, which ends the pod's whole sandbox. userxattr puts the mark in the
// user.overlay. namespace instead, which the role's own upper layer keeps and its owner may write.
// gVisor turns the option on by itself only when the upper layer is a gofer mount, and a role's
// upper layer is a sandbox tmpfs.
func homeOverlayOptions(home, upper, work string) string {
	return "lowerdir=" + home + ",upperdir=" + upper + ",workdir=" + work + ",userxattr"
}

// ownConfigHome is the role's own config home, own, made the first time a generation of the role
// starts in the pod as a copy of the pod's shared one, shared, and the role's from then on: what
// workspace-init wrote there (Legion's jj configuration of the issue's clone, which jj keeps in
// the config home) is what the role's jj reads, and what the role writes there stays its own
// across its generations. A git `core.fsmonitor` or a jj alias one role sets in its config home
// would otherwise run in every sibling's git or jj, with the sibling's credentials. The copy
// leaves out every mount under the shared config home (among mounts, mountinfo's list), which
// privateHome binds back over the role's copy, and is made under a name of its own, finished with
// the marker file configHomeMarker, and renamed into place. An own that is not a directory
// holding that marker is no finished copy of role-init's — a generation that stopped midway, or a
// directory something else made at that path — and is removed and made again, so a role never
// starts without workspace-init's jj configuration. The marker is in the role's own config home,
// so a role that removes it has its config home copied afresh at its next generation.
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

// configHomeMarker is the file ownConfigHome writes into a role's own config home last, before it
// renames the copy into place.
const configHomeMarker = ".legion-config-home-complete"

// configHomeComplete reports whether own is a finished copy of ownConfigHome's: a directory, not a
// link, holding the regular file configHomeMarker.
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

// copyRegular copies the regular file source to target, which it creates with perm exactly. A copy
// keeps an execute bit, so the file may be a program that something in the role runs from its
// config home, and programfile.Write writes it.
func copyRegular(source, target string, perm fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	return programfile.Write(target, os.O_EXCL, perm, in)
}

// carryOver puts the role's own filesystem at dir (place) while keeping every mount strictly
// under dir that a path reaches — an operator's volume under /tmp, say — visible on top of it:
// the outermost mount of each nest is held aside on the role's stage first and bound back at its
// own path after, since the new filesystem would otherwise hide it and what the role writes there
// would never reach the volume. Its recursive bind brings every mount inside it, so role-init
// resolves no path inside a carried mount: a volume every role may write, where a sibling role
// could put a link in the way of a mount inside it. A mount already hidden beneath another mount
// is not carried (mountsUnder): the role could not reach it in the container either, and its path
// reaches something else, or nothing. What the role writes anywhere else under dir is its own: no
// sibling role and nothing in the container sees it. The home is not carried this way
// (privateHome): an overlay's lower layer may have no mount under it at all.
//
// The directory it holds the mounts aside in is its own, and it removes it once every stand-in in
// it is let go of, so it leaves nothing on the stage whichever entry of the list comes after it:
// the stage is under the roles directory, which a cover goes over (RoleCover.replaced).
func carryOver(cfg RoleInitConfig, dir, stage string, place func() error) error {
	root, mounts, err := mountsUnder(dir)
	if err != nil {
		return err
	}
	// mountsUnder lists a mount above another first.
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

// runRoleShim runs the generation's shim as this init's own child, in a nested user namespace as
// the image's unprivileged user with no capability outside it. role-init reaps the orphans the
// role leaves behind and reports the shim's own wait status. In a gVisor pod it stays the role's
// PID 1, and the role's processes are every process of its PID namespace. A microVM pod's
// role-init runs in the container's PID namespace, where no namespace of the role's ends with it;
// it is the child subreaper of the role's processes instead (roleInit), so the orphans the role
// leaves come to it all the same, and the role's processes are its descendants by parent chain in
// the container's /proc (roleDescendants), which no process of the role can leave. A generation
// ends down one of two paths, and on either of them every process of the role is asked to leave
// before anything is killed.
//
// On the launcher's stop (stop's end, held since role-init began) role-init forwards it to every
// process of the role as SIGTERM, once, and the shim has the launcher's stop grace to end. In a
// gVisor pod the launcher's SIGKILL of role-init at the end of that grace ends the namespace with
// it, without asking, and is the only other signal the launcher sends; in a microVM pod the
// launcher's sweep at the end of the grace kills role-init and every process of the role's user
// namespace instead (endGeneration).
//
// A shim that exits on its own is the other path, and there is no stop and no grace on it: role-
// init sends that SIGTERM itself once it has reported the shim's status, and waits up to
// roleNamespaceDrain for the role's processes to go before the SIGKILL below ends them.
// Without it a git or a jj the role left running would be killed outright and leave its lock in
// the issue's shared clone, which stops every jj command of every role of the pod.
//
// On either path role-init then kills what is left. In a gVisor pod one kill(-1) does it and the
// kernel ends the PID namespace with its init. A microVM pod's role-init has no namespace to end:
// it sends SIGKILL to every descendant and reaps, until it has none, and only then returns
// (killDescendants). Every signal a microVM role-init sends goes through a pidfd opened on its
// process, sent only once a fresh reading of the process's parent chain, made after the open,
// still reaches role-init (signalDescendant): a number the kernel handed to another process since
// the listing is never signalled, and no other role's process or the launcher's ever is.
//
// The shim runs in role-init's own process group, not one of its own. Oh My Pi and every process
// it starts without a group of its own are in the shim's group, and an orphan they leave (a `cmd
// &` whose shell exits) comes to role-init, which reaps it. The cluster's gVisor keeps a count,
// per process group, of the members whose parent is in another group of the session: it takes one
// from that count when such a member is reaped, and adds none when a member is reparented
// (gVisor's pkg/sentry/kernel: the count is `ancestors` in sessions.go, taken from on a reap in
// task_exit.go, and left as it is by reparentLocked there). With the shim in a group of its own,
// each orphan role-init reaped took the count of the shim's group one lower, until it read 0
// while the shim still ran; gVisor then treated the group as orphaned, and a member stopped at
// that moment brought SIGHUP and SIGCONT to the whole group, which ended the shim and Oh My Pi.
// In role-init's group every such orphan is reaped by a parent in its own group, which takes
// nothing from the count, and the group's one member with a parent outside it is role-init
// itself, whose parent is the launcher: the group cannot read as orphaned while role-init lives.
// Nothing here signals the shim's group: role-init signals every process of the role, with kill(-1)
// as a gVisor pod's PID 1 (signalGeneration) and through pidfds as a microVM pod's
// (signalDescendants), and the launcher signals role-init alone (signalChild). A process of the
// role can signal the group itself, and role-init is in it: with kill(0), or with the group's
// number, which in a gVisor pod is 1 in the role's PID namespace, role-init's own pid, so `kill --
// -<pgid>` there is kill(-1), which reaches every process of the role but role-init, and which in
// a microVM pod is role-init's own pid in the container's. What a signal to the group does to
// role-init: SIGTERM and SIGINT start its stop, as the launcher's stop does, SIGTERM to the whole
// role and no drain after the shim's exit; SIGCHLD asks for a reap; each other signal the Go
// runtime ends a process on when it is sent (roleInitDropped, SIGHUP and SIGQUIT among them)
// role-init catches and drops, so it ends only the processes that take it as theirs, and
// role-init reports the shim's status and drains the role as it does for any shim that exits on
// its own (`legion worker-shim` takes SIGHUP as its stop). It catches them rather than ignoring
// them: an ignored signal stays ignored across exec, in the shim and in Oh My Pi, and a caught
// one goes back to its default there. Every other signal the Go runtime takes no action on. Oh My
// Pi sends no signal to its own group in its normal run (its embedded shell refuses kill 0).
func runRoleShim(stop context.Context, cfg RoleInitConfig, exits <-chan os.Signal) error {
	cmd := exec.Command(cfg.Argv[0], cfg.Argv[1:]...)
	cmd.Env = os.Environ()
	cmd.Stdout, cmd.Stderr = cfg.Stdout, cfg.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: 0, Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: roleUID, HostID: 0, Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	dropped := make(chan os.Signal, len(roleInitDropped))
	signal.Notify(dropped, roleInitDropped...)
	defer signal.Stop(dropped)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("role-init: start the role's shim: %w", err)
	}
	// What the role's processes are, by sandbox: every process of a gVisor role's PID namespace,
	// whose PID 1 this is, and a microVM role-init's descendants (roleDescendants). A reap leaves
	// each process of skip, the shim while its own wait reads it, to that wait. The reap at each
	// SIGCHLD is reapNamespace's in both: it waits on every pid of /proc with WNOHANG, which reaps
	// this process's own exited children alone, and reads no process's stat; the drain below counts
	// what is left, which a microVM role-init reads from its descendants.
	self := os.Getpid()
	terminate := func() error {
		if cfg.MicroVM {
			return signalDescendants(self, syscall.SIGTERM)
		}
		return signalGeneration(cmd.Process.Pid, syscall.SIGTERM)
	}
	drain := func() (bool, error) {
		if cfg.MicroVM {
			return reapDescendants(self)
		}
		return reapNamespace()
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
			// Every process of the role, a detached one included. The stop is forwarded once: the
			// channel goes to nil so this arm, ready for good once the stop's end is closed, stops
			// being chosen, and stopArrived is what the drain below reads.
			stopped, stopArrived = nil, true
			if err := terminate(); err != nil {
				roleLogf(cfg, "role-init: %v", err)
			}
		}
	}
	reportStatus(cfg, cmd.ProcessState)
	// The role's processes are asked to leave before the kill below takes them: a git or a jj the
	// shim left running, killed outright, leaves its lock behind in the issue's shared clone.
	// Where the launcher's stop arrived its SIGTERM is that signal, sent once and already
	// answered through the stop grace, so this path is the one where no stop came, and no role of
	// a container's stop pays this wait twice. A stop that arrives during the wait does not cut
	// it short: every process it waits for has this init's SIGTERM in hand, and ending the wait
	// there would send the SIGKILL below to a git a few milliseconds after it was asked to leave,
	// which is the one thing this wait exists to prevent. It holds the container's stop up by
	// nothing worth having: roleNamespaceDrain is two seconds, inside the shortest stop grace the
	// daemon allows, and the wait ends the moment the role has no process left.
	if !stopArrived {
		if err := terminate(); err != nil {
			roleLogf(cfg, "role-init: %v", err)
		}
		// Each pass reaps as it counts, so the zombies this init adopts as the role's processes
		// end are not counted as processes that keep the wait running. How the wait ended goes to
		// the role's log: whether the role's processes left on the signal, or the bound came first
		// and the kill below ends what is left, which is where a git or a jj can leave a lock.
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
	// Nothing of the role outlives its report.
	if cfg.MicroVM {
		killDescendants(cfg, self)
		return nil
	}
	// The kernel ends a PID namespace with its init, and this kill makes that certain before the
	// launcher admits the role's next generation.
	_ = syscall.Kill(-1, syscall.SIGKILL)
	return nil
}

// descendant is one process of a microVM role-init's subtree as one listing of /proc read it: its
// pid, its parent's, how many steps its parent chain takes to reach role-init (1 for a child of
// role-init's), and whether it is live (liveTask).
type descendant struct {
	pid, parent, depth int
	live               bool
}

// roleDescendants is every process of the container's /proc whose parent chain reaches self, a
// microVM role-init: the role's processes while role-init lives, since as their child subreaper it
// is handed every orphan of theirs and none can leave its subtree (roleInit). It is one listing,
// each process's stat read once (statStateParentAndGroup), and a process whose stat cannot be
// read, gone between the listing and the read, is in no answer. The answer is in the order
// descendantsIn gives it, every process after its ancestors.
func roleDescendants(self int) ([]descendant, error) {
	pids, err := procPIDs("/proc")
	if err != nil {
		return nil, fmt.Errorf("list the role's processes: %w", err)
	}
	read := make(map[int]descendant, len(pids))
	for _, pid := range pids {
		if state, ppid, _, ok := statStateParentAndGroup("/proc", pid); ok {
			read[pid] = descendant{pid: pid, parent: ppid, live: liveTask("/proc", pid, state) != 0}
		}
	}
	return descendantsIn(read, self), nil
}

// exitedState reports whether a /proc stat's state is a task that has exited: a zombie (Z), or
// one being reaped (X).
func exitedState(state string) bool { return state == "Z" || state == "X" }

// liveTask is a task of the process at pid, in the /proc mounted at root, that has not exited, 0
// when none has not: pid itself where its own stat's state, leader, says it runs, and else the
// first other thread of its thread group whose /proc/<pid>/task/<tid>/stat says it runs. A
// process lives while any of its threads does, and Linux shows its thread-group leader as a
// zombie from the leader's own exit until its last thread's, so a leader's state alone would read
// a process whose other threads still run as gone: a drain would end early, and a kill and a
// sweep would pass it over.
func liveTask(root string, pid int, leader string) int {
	if !exitedState(leader) {
		return pid
	}
	tasks := root + "/" + strconv.Itoa(pid) + "/task"
	entries, err := os.ReadDir(tasks)
	if err != nil {
		return 0
	}
	for _, entry := range entries {
		tid, err := strconv.Atoi(entry.Name())
		if err != nil || tid == pid {
			continue
		}
		if state, _, _, ok := statStateParentAndGroup(tasks, tid); ok && !exitedState(state) {
			return tid
		}
	}
	return 0
}

// descendantsIn is every process of read, one listing by pid, whose parent chain reaches self,
// each with its depth below self, ordered by depth and then by pid, so every process comes after
// all of its ancestors. A chain is followed for at most as many steps as the listing holds
// processes, so no reading of a parent in between can make it loop.
//
// The order is what a stop sent process by process needs (signalDescendants): each process's
// SIGTERM is pending before any of its children's is sent, so a process that starts a child again
// when one ends — a shell's loop that traps SIGTERM — has its own signal in hand before it can see
// that child end, and starts no child the stop never reaches. kill(-1), a gVisor role's stop,
// holds every fork back until it has signalled every process. A process the role starts after the
// listing for any other reason is not signalled, and the kill at role-init's end ends it
// (killDescendants).
func descendantsIn(read map[int]descendant, self int) []descendant {
	var found []descendant
	for _, process := range read {
		at, depth := process.parent, 1
		for ; at > 1 && at != self && depth <= len(read); depth++ {
			at = read[at].parent
		}
		if at == self && process.pid != self {
			process.depth = depth
			found = append(found, process)
		}
	}
	slices.SortFunc(found, func(a, b descendant) int {
		return cmp.Or(cmp.Compare(a.depth, b.depth), cmp.Compare(a.pid, b.pid))
	})
	return found
}

// descends reads pid's parent chain afresh, a stat at a time, and reports whether it reaches
// ancestor within steps: the check signalDescendant makes once it holds a pidfd on pid.
func descends(pid, ancestor, steps int) bool {
	for at := pid; steps > 0; steps-- {
		_, ppid, _, ok := statStateParentAndGroup("/proc", at)
		switch {
		case !ok:
			return false
		case ppid == ancestor:
			return true
		case ppid <= 1:
			return false
		}
		at = ppid
	}
	return false
}

// signalDescendant sends sig to pid, a descendant of self's in an earlier listing of steps
// processes (signalThroughPidfd), once a fresh reading of its parent chain still reaches self.
func signalDescendant(self, pid, steps int, sig syscall.Signal) error {
	return signalThroughPidfd(pid, sig, "signal", func() (bool, error) { return descends(pid, self, steps), nil })
}

// signalThroughPidfd sends sig to pid through a pidfd opened on it, and only once still, a fresh
// reading made after the open, says pid is still the process the caller listed: a descendant of
// role-init's (signalDescendant), or a process of the role's user namespace (sweepUserNamespace).
// The pidfd names the process that held the number at the open and no other, so what the reading
// finds is that process, or a process that has taken the number since that one exited, which the
// signal through the pidfd then cannot reach: a number the kernel handed to a process outside the
// role since the listing is never signalled. The signal reaches the whole thread group, a leader
// that has exited ahead of its other threads included. A process gone before the open, or before
// the signal, is passed over; a reading that fails is answered, and so is a refused signal, which
// verb names.
func signalThroughPidfd(pid int, sig syscall.Signal, verb string, still func() (bool, error)) error {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open role process %d: %w", pid, err)
	}
	defer unix.Close(fd)
	if listed, err := still(); err != nil || !listed {
		return err
	}
	if err := unix.PidfdSendSignal(fd, sig, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("%s role process %d: %w", verb, pid, err)
	}
	return nil
}

// signalDescendants sends sig to every live descendant of self's, a microVM role-init, once, each
// through its own pidfd (signalDescendant), every process after its ancestors (descendantsIn).
// Every process is tried: the first failure is answered once the rest have had their signal.
func signalDescendants(self int, sig syscall.Signal) error {
	listed, err := roleDescendants(self)
	if err != nil {
		return err
	}
	var first error
	for _, process := range listed {
		if !process.live {
			continue
		}
		if err := signalDescendant(self, process.pid, len(listed)+1, sig); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// reapDescendants is a microVM role-init's reap pass: it reaps each exited child of self's but
// skip's, the shim while its own wait reads it, and answers whether a live descendant is left,
// from one listing (roleDescendants). Each child is reaped by its own pid, so the shim's exit is
// never taken from its wait, and no clone that sends no SIGCHLD is ever reaped (reapListed).
func reapDescendants(self int, skip ...int) (bool, error) {
	listed, err := roleDescendants(self)
	if err != nil {
		return false, err
	}
	remaining := false
	for _, process := range listed {
		if process.parent == self && !process.live && !slices.Contains(skip, process.pid) {
			if _, err := syscall.Wait4(process.pid, nil, syscall.WNOHANG, nil); err != nil && !errors.Is(err, syscall.ECHILD) && !errors.Is(err, syscall.EINTR) {
				return false, fmt.Errorf("reap role process %d: %w", process.pid, err)
			}
		}
		remaining = remaining || process.live && !slices.Contains(skip, process.pid)
	}
	return remaining, nil
}

// killDescendants is a microVM role-init's end: SIGKILL to every live descendant through its
// pidfd, a reap, and again every namespaceReapPoll until role-init has no descendant at all, a
// zombie included, so nothing of the role outlives role-init's own exit, which the launcher reads
// as the generation's end. A process that leaves the subtree cannot: an orphan comes to role-init,
// its subreaper, and is killed and reaped here. A listing it cannot read, or a kill it cannot
// send, ends it, logged once, and the launcher's sweep after role-init's exit ends what is left
// (manager.wait).
func killDescendants(cfg RoleInitConfig, self int) {
	for {
		listed, err := roleDescendants(self)
		if err != nil {
			roleLogf(cfg, "role-init: %v", err)
			return
		}
		if len(listed) == 0 {
			return
		}
		for _, process := range listed {
			if !process.live {
				continue
			}
			if err := signalDescendant(self, process.pid, len(listed)+1, syscall.SIGKILL); err != nil {
				roleLogf(cfg, "role-init: %v", err)
				return
			}
		}
		if _, err := reapDescendants(self); err != nil {
			roleLogf(cfg, "role-init: %v", err)
			return
		}
		time.Sleep(namespaceReapPoll)
	}
}

// namespaceParent opens the parent of the user namespace file holds (NS_GET_PARENT, _IO(0xb7, 0x2)
// in include/uapi/linux/nsfs.h). The kernel refuses it, with EPERM, for a parent outside the
// caller's own user namespace and those under it.
func namespaceParent(file *os.File) (*os.File, error) {
	fd, err := unix.IoctlRetInt(int(file.Fd()), unix.NS_GET_PARENT)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "parent user namespace"), nil
}

// inUserNamespace reports whether the live process at pid runs in the user namespace role, a
// stat of its namespace file, or in one nested under it: the namespace its user namespace link
// opens, or one of the parents NS_GET_PARENT opens above it, up to the first the kernel refuses
// with EPERM, which is above this process's own. The link is the process's own, or, where its
// thread-group leader has exited ahead of its other threads, a live thread's
// (/proc/<pid>/task/<tid>/ns/user, liveTask): a process lives while any of its threads does. A
// process that is gone, one with no live thread, and one whose namespace the kernel will not show
// this process (EACCES, EPERM) are in none. Any other refusal is an error: a process whose
// namespace cannot be read, for want of a descriptor say, may be the role's, and a kernel that
// answers NS_GET_PARENT with ENOTTY, as gVisor does, cannot say which processes are in a nested
// namespace; a sweep that took either for no is one that leaves them running.
func inUserNamespace(pid int, role unix.Stat_t) (bool, error) {
	state, _, _, ok := statStateParentAndGroup("/proc", pid)
	if !ok {
		return false, nil
	}
	task := liveTask("/proc", pid, state)
	if task == 0 {
		return false, nil
	}
	link := "/proc/" + strconv.Itoa(pid) + "/ns/user"
	if task != pid {
		link = "/proc/" + strconv.Itoa(pid) + "/task/" + strconv.Itoa(task) + "/ns/user"
	}
	file, err := os.Open(link)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ESRCH), errors.Is(err, fs.ErrPermission):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("open the user namespace of process %d: %w", pid, err)
	}
	defer func() { _ = file.Close() }()
	// More than the 32 levels of user namespaces the kernel allows.
	for range 33 {
		var each unix.Stat_t
		if err := unix.Fstat(int(file.Fd()), &each); err != nil {
			return false, fmt.Errorf("read the user namespace of process %d: %w", pid, err)
		}
		if each.Dev == role.Dev && each.Ino == role.Ino {
			return true, nil
		}
		parent, err := namespaceParent(file)
		if errors.Is(err, unix.EPERM) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read the parent of the user namespace of process %d: %w", pid, err)
		}
		_ = file.Close()
		file = parent
	}
	return false, nil
}

// sweepUserNamespace is the launcher's end of a microVM pod's role: SIGKILL to every process whose
// user namespace is user's, the namespace the launcher cloned role-init into, or one nested under
// it, role-init included, and again every namespaceReapPoll until a listing of /proc finds none
// left live. No process of the role can leave that subtree: a process can leave its process
// group, its session, its mount and its IPC namespace, and can only make user namespaces under its
// own. The launcher owns user, so it may read the namespace of every process in it, and every
// process outside it is in another role's, the launcher's own or one above, which the walk stops
// at (inUserNamespace). Each is signalled through a pidfd opened on it, and only once a reading of
// its namespace made after the open still places it in user's subtree (signalThroughPidfd), so a
// number the kernel has handed to a process outside the role is never signalled. user is held
// open for the whole sweep, so no namespace made since takes its number. The processes it kills
// that reparented to the launcher, PID 1 of the container, are reaped by its orphan reaper
// (reapOrphans), and the zombies they leave meanwhile are no process of the role's. A pass that
// could not place a process kills every process it did place and then answers the first such
// failure, since no later pass could say the role is gone.
func sweepUserNamespace(user *os.File) error {
	var role unix.Stat_t
	if err := unix.Fstat(int(user.Fd()), &role); err != nil {
		return fmt.Errorf("read the role's user namespace: %w", err)
	}
	self := os.Getpid()
	for {
		pids, err := procPIDs("/proc")
		if err != nil {
			return fmt.Errorf("list the role's processes: %w", err)
		}
		found := false
		var unplaced error
		for _, pid := range pids {
			if pid == self {
				continue
			}
			in, err := inUserNamespace(pid, role)
			if err != nil {
				unplaced = cmp.Or(unplaced, err)
				continue
			}
			if !in {
				continue
			}
			found = true
			if err := signalThroughPidfd(pid, syscall.SIGKILL, "kill", func() (bool, error) { return inUserNamespace(pid, role) }); err != nil {
				return err
			}
		}
		if unplaced != nil {
			return unplaced
		}
		if !found {
			return nil
		}
		time.Sleep(namespaceReapPoll)
	}
}

// roleInitDropped are the signals role-init catches and drops while its shim runs (runRoleShim):
// each signal the Go runtime ends a process on when another process sends it, but SIGINT and
// SIGTERM, which are role-init's stop. os/signal delivers SIGSEGV, SIGBUS, SIGFPE, SIGILL and
// SIGTRAP to a channel only when they are sent, so a fault of role-init's own still ends it.
var roleInitDropped = []os.Signal{
	syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGABRT, syscall.SIGILL, syscall.SIGTRAP,
	syscall.SIGSYS, syscall.SIGSTKFLT, syscall.SIGBUS, syscall.SIGFPE, syscall.SIGSEGV,
}

// reportStatus writes the shim's own wait status to the launcher's pipe, so the daemon is told
// the role's exit code and signal rather than its namespace init's. It writes the status as the
// 32 bits a syscall.WaitStatus is, which is the width parseStatus reads back.
func reportStatus(cfg RoleInitConfig, state *os.ProcessState) {
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok {
		return
	}
	file := os.NewFile(uintptr(cfg.StatusFD), "role status")
	if file == nil {
		roleLogf(cfg, "role-init: no status pipe at descriptor %d", cfg.StatusFD)
		return
	}
	if _, err := fmt.Fprintf(file, "%d", uint32(status)); err != nil {
		roleLogf(cfg, "role-init: report the shim's status: %v", err)
	}
	_ = file.Close()
}

// roleLogf writes one line of role-init's own to cfg.Stderr, through the URL rule
// (redact.URLCredentials): cfg.Stderr is the stream the role's shim is handed as its own, so the
// rule is applied to this line alone rather than to the stream.
func roleLogf(cfg RoleInitConfig, format string, args ...any) {
	if cfg.Stderr == nil {
		return
	}
	fmt.Fprintln(cfg.Stderr, redact.URLCredentials(fmt.Sprintf(format, args...)))
}

// mountsUnder are the mount points strictly under dir that a path reaches, sorted, so a mount
// above another comes first and is bound back first, and the path dir resolves to, by which
// mountinfo names them: a dir reached through a link (the image's /var/run is a link to /run) is
// listed by its target, so dir as given would match none of its mounts. A mount the table lists
// that no path reaches, one hidden beneath a later mount on /tmp say, is left out
// (reachableMount): every caller acts on a mount by its path, which reaches something else there,
// or nothing. The table's order is not used: a table may list a mount before the mount it sits on.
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

// reachableUnder are the mount points in table strictly under dir that a path reaches
// (reachableMount), sorted: of two that a path reaches, one under the other sits in that one's
// tree, so sorting puts each mount after every mount it sits in.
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

// tableMount is one line of mountinfo: the mount's id, the id of the mount it sits on, and its
// mount point.
type tableMount struct {
	id, parent, point string
}

// reachableMount reports whether a path reaches mount, decided as a lookup goes: at a mount point
// it goes into the mount there, and a mount over another sits on that one's root, so the one it
// covers is its parent. A mount is hidden when another mount sits on its root, when another mount
// on the same parent sits at its mount point or at a directory above it, or when the mount it sits
// on is hidden. The chain of parents decides it and the table's order does not: a table may list a
// mount after the mount that hides it, as one made beneath a mount through a handle on the covered
// directory is, and as gVisor may list two mounts on one parent in a namespace it copies, which it
// numbers in the order it walks a Go map (cloneMountTree, pkg/sentry/vfs/mount.go).
//
// The chain ends at the top of the table, which has one of two shapes. In the first, the top
// mount's parent is a mount the table does not list. Linux writes the table this way, and so does
// gVisor in a runsc container, an issue pod's included: runsc mounts the container's root
// filesystem over a dummy root mount of the namespace (createMountNamespace, runsc/boot/vfs.go),
// and mountinfo lists only the mounts from the process's root down (GenerateProcMountInfo,
// pkg/sentry/vfs/mount.go), which leaves the dummy root out. In the second, the top mount is its
// own parent: gVisor writes this for a namespace's root mount, which has no parent, and lists that
// mount only when the process's root is on it.
func reachableMount(table []tableMount, byID map[string]tableMount, mount tableMount) bool {
	for _, other := range table {
		if other.parent == mount.id && other.id != mount.id && other.point == mount.point {
			return false
		}
	}
	// Each step goes one mount up a tree, so a chain longer than the table is a loop, which no
	// kernel lists.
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

// pathAtOrAbove reports whether the absolute path above is path or a directory path is under.
func pathAtOrAbove(above, path string) bool {
	return above == path || strings.HasPrefix(path, strings.TrimSuffix(above, "/")+"/")
}

// unescapeMount reads mountinfo's octal escapes for the characters it cannot write plainly.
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

// makeLike makes target, a path under root, a mount point of source's kind — a directory for a
// directory, an empty file for anything else — so a bind of source has somewhere to land, and
// follows no link below root on the way (mountPointBeneath). A file already there is the mount
// point itself, and is left as it is: it is never opened for writing.
func makeLike(cfg RoleInitConfig, source, root, target string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	return mountPointBeneath(root, target, info.IsDir(), func(link string) {
		roleLogf(cfg, "role-init: %s was a link, which role-init does not follow on the way to a mount point: replaced it with the mount point's place", link)
	})
}

// mountPointBeneath makes target, a path under root, a mount point — a directory when dir is
// set, an empty file otherwise — following no link at or below root's entries. root is a directory
// role-init named itself (the home, a temporary directory, the stage); what lies below it is one
// of the role's own layers, which an earlier generation of the role wrote, so a link there could
// name any path the container shows, another role's directory under the roles directory among
// them, before the covers go on, and a walk that followed it would make directories there: inside
// a config home that already carries its marker, what the walk makes there is what a sibling then
// keeps as its own. A link in the way is the role's own entry, and is removed and replaced by the
// directory or file the mount needs, with replaced told its path; any other entry in the way that
// is not a directory is refused. Each component is decided from a handle the walk opened and read:
// the kind comes from fstat of the handle, never from a flag of the open and never by comparing
// two readings of the name. Nothing of the role runs while role-init does, and no other role
// reaches the role's layers, so the path the walk made is the path the bind that follows lands on.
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
	// read opens the component named name and reads the handle it opened. The open is O_PATH,
	// so it opens the entry itself whatever that entry is, a symlink included, and then
	// the kind comes from fstat of the handle, not from a flag of the open. It reads parent
	// and path at each call, which the loop below moves to the component it descends from.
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
			// An entry that appeared under the walk answers EEXIST here; the read below
			// decides it, whatever it is, and there is no second attempt.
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
		// Whether the walk found this component or made it, it descends only from a directory.
		// No link reaches here: the one the first read saw was removed above, and one that appeared
		// at the name after Mkdirat was refused where the second read decided it.
		if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
			_ = unix.Close(entry)
			return fmt.Errorf("%s is neither a directory nor a link, where a mount point's directory goes (kind %#o)", path, stat.Mode&unix.S_IFMT)
		}
		_ = unix.Close(parent)
		parent = entry
	}
	return nil
}

// privateMounts holds every mount this namespace makes or drops to itself, so nothing it does
// propagates back to the container or to another role.
func privateMounts() error {
	return unix.Mount("none", "/", "", unix.MS_REC|unix.MS_PRIVATE, "")
}

// containDeletions is the cache trimmer's deleter put where it sees no more than a role sees:
// this process's mounts held to itself, then an empty filesystem over every path a role's own
// namespace replaces, a procfs of its own PID namespace where a gVisor pod's role is given one,
// and its working directory at the root of its own namespace. /legion is left as the container
// mounted it, since the deletions are made there.
//
// It is built from the one list a role's namespace is built from (RoleCover.replaced, which says
// what is in it and what is not) under the clone flags a role generation of the same sandbox runs
// under (roleNamespaceAttr), made for a process that only deletes. The removal it makes follows no
// link (removeEntryAt, volumedir_linux.go); this is the bound behind that one: a link a removal
// did follow would reach, at every path of that list, an empty filesystem of this process's own
// (volumedelete.go, which says what that bounds and what it does not).
//
// Where a role is given something of its own — its temporary directories, its memory
// filesystems, its devices, a writable layer over the home — this process is given an empty
// filesystem instead: a role reads what the image lays out there and writes under it, while this
// process reads nothing anywhere, so the whole of its reach at such a path is what it would put
// there itself. At /proc a gVisor pod's deleter is the init of a PID namespace of its own, as a
// role there is, and is given that namespace's procfs, which shows it alone and whose links name
// its own root. A microVM pod's (microVM) has no PID namespace of its own, and the guest kernel
// refuses it a procfs as it refuses role-init one, so its /proc is an empty filesystem as every
// other path is, and no /proc/<pid>/root of any process is a path in its namespace. It opens the
// descriptors the listing passed it through no /proc in either sandbox (openPassedDir,
// volumedelete.go).
//
// The working directory is the launcher's until this chdir: a child inherits it, and an inherited
// directory is a handle the cover over its path does not take away, which /proc/self/cwd names
// wherever the deleter has a procfs. At the root of the namespace it names what a link to `/`
// names, which no cover of a process that must reach /legion could take away either.
//
// A path that cannot be covered is a refusal rather than a deletion made uncovered: the deleter
// holds descriptors on the pod's cache directories, and the whole of what this is for is that
// what a removal followed out of them would reach only the role's own.
func containDeletions(cover RoleCover, microVM bool) error {
	if err := privateMounts(); err != nil {
		return fmt.Errorf("hold the deletions' mounts to themselves: %w", err)
	}
	if err := eachReplaced(cover, func(replaced roleReplacement, path string) error {
		if replaced.kind == roleProc && !microVM {
			if err := mountProc(path); err != nil {
				return fmt.Errorf("mount the deletions' own %s: %w", path, err)
			}
			return nil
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

func mountTmpfs(path, options string) error {
	return unix.Mount("tmpfs", path, "tmpfs", 0, options)
}

func bindMount(source, target string) error {
	return unix.Mount(source, target, "", unix.MS_BIND|unix.MS_REC, "")
}

// bindReadOnly binds source at target and makes that one mount read-only, which takes a second
// call: the kernel ignores every flag but MS_REC on the call that makes a bind, so a bind is born
// with its source mount's flags. The remount names, beside MS_RDONLY, each flag the new mount
// already carries, read from statfs. Linux locks the nosuid, nodev, noexec and access-time flags
// of every mount a user namespace was given by a more privileged one, which in a role's is every
// mount of the container; a bind of such a mount inherits the locks, and a remount that would
// drop or change a locked flag is refused with EPERM.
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

// bindRegularFileReadOnly binds the file fd was opened on read-only at target, through the
// descriptor's own /proc/self/fd entry, so the mount is of that file and never of whatever its
// name names by the time the mount runs. fd is an O_PATH|O_NOFOLLOW descriptor, which on Linux
// opens a link itself rather than failing, so a link is refused here, with anything else that is
// no regular file.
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
