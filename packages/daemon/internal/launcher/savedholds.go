package launcher

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const savedRequestBytes = 16 << 20

// SavedHolds lists the saved reports with no final answer of every role under rolesDir: each
// `<slot>/state/agent/saved/<key>.json` (RoleStateDir, the role's XDG_STATE_HOME) that decodes as a
// launcherwire.SavedReport and has no `<key>.answer.json` beside it. A request file that cannot be
// read or decoded, or that is no regular file, is named in unread, as a path under rolesDir, since
// it may be a hold. A slot whose saved directory does not exist holds nothing; any other error
// reading a directory is err. It reads through an os.Root of rolesDir, so a link a role plants in
// its state directory leads nowhere outside rolesDir, and it opens no file that would block.
func SavedHolds(rolesDir string) (holds []shimwire.LauncherSavedHold, unread []string, err error) {
	root, err := os.OpenRoot(rolesDir)
	if err != nil {
		return nil, nil, fmt.Errorf("open the roles directory: %w", err)
	}
	defer root.Close()
	slots, err := readRootDir(root, ".")
	if err != nil {
		return nil, nil, fmt.Errorf("read the roles directory: %w", err)
	}
	for _, slot := range slots {
		if !slot.IsDir() || strings.HasPrefix(slot.Name(), ".") {
			continue
		}
		dir := path.Join(slot.Name(), RoleStateDir, agentSavedDir)
		files, err := readRootDir(root, dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", dir, err)
		}
		for _, file := range files {
			key, found := strings.CutSuffix(file.Name(), launcherwire.SavedRequestSuffix)
			if !found || strings.HasSuffix(file.Name(), launcherwire.SavedAnswerSuffix) {
				continue
			}
			name := path.Join(dir, file.Name())
			report, ok := readSavedReport(root, name, file.Type())
			switch {
			case !ok:
				unread = append(unread, name)
				continue
			case report == nil:
				continue
			}
			_, err := root.Lstat(path.Join(dir, key+launcherwire.SavedAnswerSuffix))
			switch {
			case err == nil:
				continue
			case !errors.Is(err, fs.ErrNotExist):
				unread = append(unread, name)
				continue
			}
			holds = append(holds, shimwire.LauncherSavedHold{Slot: slot.Name(), Key: key, SavedAt: report.SavedAt})
		}
	}
	slices.SortFunc(holds, func(a, b shimwire.LauncherSavedHold) int {
		return cmp.Or(cmp.Compare(a.Slot, b.Slot), cmp.Compare(a.Key, b.Key))
	})
	slices.Sort(unread)
	return holds, unread, nil
}

func readRootDir(root *os.Root, name string) ([]fs.DirEntry, error) {
	dir, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.ReadDir(-1)
}

func readSavedReport(root *os.Root, name string, kind fs.FileMode) (report *launcherwire.SavedReport, ok bool) {
	if !kind.IsRegular() {
		return nil, false
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(file, savedRequestBytes+1))
	if err != nil || len(data) > savedRequestBytes {
		return nil, false
	}
	request, err := launcherwire.DecodeSavedRequest(data)
	if err != nil {
		return nil, false
	}
	switch request := request.(type) {
	case launcherwire.SavedReport:
		if request.SavedAt.IsZero() {
			return nil, false
		}
		return &request, true
	default:
		return nil, true
	}
}

func savedListResult(id, rolesDir string) shimwire.LauncherSavedListResult {
	holds, unread, err := SavedHolds(rolesDir)
	result := shimwire.LauncherSavedListResult{ID: id}
	if err != nil {
		result.Error = err.Error()
		return result
	}
	var left []string
	if extra := len(holds) - shimwire.MaxSavedListEntries; extra > 0 {
		holds, left = holds[:shimwire.MaxSavedListEntries], append(left, fmt.Sprintf("%d more holds", extra))
	}
	if extra := len(unread) - shimwire.MaxSavedListEntries; extra > 0 {
		unread, left = unread[:shimwire.MaxSavedListEntries], append(left, fmt.Sprintf("%d more unread files", extra))
	}
	result.Holds, result.Unread = holds, unread
	if len(left) != 0 {
		result.Error = "the list is cut at " + fmt.Sprint(shimwire.MaxSavedListEntries) + " entries each: " + strings.Join(left, " and ") + " are not listed"
	}
	return result
}
