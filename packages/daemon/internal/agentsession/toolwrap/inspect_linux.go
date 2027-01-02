package toolwrap

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// HeldScript identifies a regular file that a shell holds as a script. Inode
// numbers are strings on the wire so JavaScript need not round them.
type HeldScript struct {
	PID  int    `json:"pid"`
	Exe  string `json:"exe"`
	Cwd  string `json:"cwd"`
	Path string `json:"path"`
	Dev  string `json:"dev"`
	Ino  string `json:"ino"`
}

// InspectScripts is a one-shot toolwrap process. Only its filesystem credentials
// change: the tool user cannot signal or trace this process and forge a snapshot.
func InspectScripts(in io.Reader, out io.Writer) error {
	var user Identity
	if err := json.NewDecoder(in).Decode(&user); err != nil {
		return err
	}
	if user.UID == 0 {
		return errors.New("script inspection requires a non-root tool user")
	}
	// Linux checks the filesystem UID/GID for /proc/PID/exe and /proc/PID/fd.
	// Keep this locked until the one-shot process exits; credentials are per thread.
	runtime.LockOSThread()
	if err := unix.Setfsgid(int(user.GID)); err != nil {
		return err
	}
	if gid, err := unix.SetfsgidRetGid(-1); err != nil || gid != int(user.GID) {
		return fmt.Errorf("could not set script probe filesystem GID %d (got %d, %v)", user.GID, gid, err)
	}
	if err := unix.Setfsuid(int(user.UID)); err != nil {
		return err
	}
	if uid, err := unix.SetfsuidRetUid(-1); err != nil || uid != int(user.UID) {
		return fmt.Errorf("could not set script probe filesystem UID %d (got %d, %v)", user.UID, uid, err)
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	pids := make([]int, 0, len(entries))
	uid := strconv.FormatUint(uint64(user.UID), 10)
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		status, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "status"))
		if procGone(err) || errors.Is(err, fs.ErrPermission) {
			continue
		}
		if err != nil {
			return err
		}
		_, fields, found := strings.Cut(string(status), "\nUid:")
		if !found {
			return fmt.Errorf("/proc/%d/status has no Uid", pid)
		}
		line, _, _ := strings.Cut(fields, "\n")
		ids := strings.Fields(line)
		if len(ids) != 4 {
			return fmt.Errorf("/proc/%d/status has malformed Uid", pid)
		}
		if ids[1] == uid {
			pids = append(pids, pid)
		}
	}

	return scanAndWriteScripts(pids, out)
}

func scanAndWriteScripts(pids []int, out io.Writer) error {
	files := make([]HeldScript, 0)
	for _, pid := range pids {
		found, err := heldScripts(pid)
		// An individual process can be nondumpable even to its own user.
		if err != nil && !procGone(err) && !errors.Is(err, fs.ErrPermission) {
			return err
		}
		files = append(files, found...)
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return enc.Encode(files)
}

func procGone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func heldScripts(pid int) ([]HeldScript, error) {
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	exe, err := os.Readlink(filepath.Join(proc, "exe"))
	if err != nil {
		return nil, err
	}
	name := filepath.Base(strings.TrimSuffix(exe, " (deleted)"))
	if name == "busybox" {
		cmd, err := os.ReadFile(filepath.Join(proc, "cmdline"))
		if err != nil {
			return nil, err
		}
		argv := strings.SplitN(string(cmd), "\x00", 3)
		name = filepath.Base(argv[0])
		if name == "busybox" && len(argv) >= 2 {
			name = argv[1]
		}
	}
	switch name {
	case "bash", "sh", "dash", "zsh", "ksh", "mksh", "ash", "hush":
	default:
		return nil, nil
	}
	cwd, err := os.Readlink(filepath.Join(proc, "cwd"))
	if err != nil {
		return nil, err
	}
	fds, err := os.ReadDir(filepath.Join(proc, "fd"))
	if err != nil {
		return nil, err
	}
	var result []HeldScript
	for _, fd := range fds {
		n, err := strconv.Atoi(fd.Name())
		if err != nil || n < 10 {
			continue
		}
		script, err := scriptDescriptor(proc, fd.Name())
		if procGone(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if script.Path != "" {
			script.PID, script.Exe, script.Cwd = pid, exe, cwd
			result = append(result, script)
		}
	}
	return result, nil
}

func scriptDescriptor(proc, num string) (HeldScript, error) {
	info, err := os.ReadFile(filepath.Join(proc, "fdinfo", num))
	if err != nil {
		return HeldScript{}, err
	}
	_, rest, ok := strings.Cut(string(info), "\nflags:")
	line, _, _ := strings.Cut(rest, "\n")
	flags, err := strconv.ParseUint(strings.TrimSpace(line), 8, 64)
	if !ok || err != nil {
		return HeldScript{}, fmt.Errorf("%s/fdinfo/%s: missing or invalid flags", proc, num)
	}
	// Shell script descriptors are read-only and close-on-exec. Do not treat
	// saved stdout or a shell's redirected output as a script.
	if flags&unix.O_ACCMODE != unix.O_RDONLY || flags&unix.O_CLOEXEC == 0 {
		return HeldScript{}, nil
	}
	fd := filepath.Join(proc, "fd", num)
	var st unix.Stat_t
	if err := unix.Stat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		return HeldScript{}, err
	}
	path, err := os.Readlink(fd)
	if err != nil {
		return HeldScript{}, err
	}
	return HeldScript{Path: strings.TrimSuffix(path, " (deleted)"), Dev: strconv.FormatUint(uint64(st.Dev), 10), Ino: strconv.FormatUint(st.Ino, 10)}, nil
}
