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
func ProbeNamespaceTool(dir string) error {
	spec := Spec{
		Record: filepath.Join(dir, "record"), Output: filepath.Join(dir, "output"), Dir: dir,
		Argv: []string{"/bin/sh", "-ec", `
			setsid /bin/sh -ec 'echo $$ > child; exec /bin/sleep 30' &
			until [ -s child ]; do /bin/sleep .02; done
			read -r pid < child
			until [ "$(cat /proc/$pid/comm 2>/dev/null)" = sleep ]; do /bin/sleep .02; done
		`},
		Env:          []string{"PATH=/usr/bin:/bin"},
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
	pidText, err := os.ReadFile(filepath.Join(dir, "child"))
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
		if child.PID == pid && child.Command == "sleep" {
			return nil
		}
	}
	return fmt.Errorf("detached probe process %d did not appear in the tool namespace", pid)
}
