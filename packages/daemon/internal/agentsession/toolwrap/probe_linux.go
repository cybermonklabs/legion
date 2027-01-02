//go:build linux

package toolwrap

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ProbeNamespaceTool runs a fixed held tool before enabling namespaces for any
// call. A mounted procfs alone does not prove that this runtime can run and
// account for a detached child. The executor bounds the entire probe; exiting
// this namespace's init also ends its synthetic child.
//
// With a tool user, the held tool runs as that user in a directory of its own,
// its detached child must carry that user, and toolwrap must then stop it: the
// switch and the signal across users are what such a namespace relies on.
func ProbeNamespaceTool(dir string, tool *Identity) error {
	work := dir
	if tool != nil {
		work = filepath.Join(dir, "tool")
		if err := os.Mkdir(work, 0o700); err != nil {
			return fmt.Errorf("make the tool user's probe directory: %w", err)
		}
		if err := os.Chmod(work, 0o777); err != nil {
			return fmt.Errorf("open the probe directory to the tool user: %w", err)
		}
	}
	spec := Spec{
		Record: filepath.Join(dir, "record"), Output: filepath.Join(dir, "output"), Dir: work,
		Argv: []string{"/bin/sh", "-ec", `
			setsid /bin/sh -ec 'echo $$ > child; exec /bin/sleep 30' &
			until [ -s child ]; do /bin/sleep .02; done
			read -r pid < child
			until [ "$(cat /proc/$pid/comm 2>/dev/null)" = sleep ]; do /bin/sleep .02; done
		`},
		Env:          []string{"PATH=/usr/bin:/bin"},
		User:         tool,
		NamespacePID: 1,
	}
	w, err := startHeld(&spec)
	if err != nil {
		return fmt.Errorf("hold probe tool: %w", err)
	}
	if err := w.release(); err != nil {
		w.abort()
		return fmt.Errorf("release probe tool: %w", err)
	}
	waitErr := w.cmd.Wait()
	w.completeCapture(false)
	if waitErr != nil {
		return fmt.Errorf("run probe tool: %w", waitErr)
	}
	pidText, err := os.ReadFile(filepath.Join(work, "child"))
	if err != nil {
		return fmt.Errorf("read detached probe process ID: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidText)))
	if err != nil || pid <= 1 {
		return fmt.Errorf("invalid detached probe process ID %q", pidText)
	}
	children, err := namespaceChildren()
	if err != nil {
		return fmt.Errorf("list detached probe processes: %w", err)
	}
	for _, child := range children {
		if child.PID != pid || child.Command != "sleep" {
			continue
		}
		if tool == nil {
			return nil
		}
		if uid, err := realUID(pid); err != nil || uid != tool.UID {
			return fmt.Errorf("detached probe process %d runs as user %d, %v; want the tool user %d", pid, uid, err, tool.UID)
		}
		if err := stopNamespace(); err != nil {
			return fmt.Errorf("stop the tool user's detached probe process: %w", err)
		}
		return nil
	}
	return fmt.Errorf("detached probe process %d did not appear in the tool namespace", pid)
}

// realUID reads the real user of pid as this namespace sees it.
func realUID(pid int) (uint32, error) {
	status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			fields := strings.Fields(rest)
			if len(fields) == 0 {
				break
			}
			uid, err := strconv.ParseUint(fields[0], 10, 32)
			return uint32(uid), err
		}
	}
	return 0, fmt.Errorf("process %d has no Uid line", pid)
}
