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

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

const savedRequestBytes = 16 << 20

// SavedHolds lists the saved reports with no final answer of every role whose XDG_STATE_HOME is
// under stateRoot (RoleStateHomeRoot in an actor): each `<slot>/agent/saved/<key>.json`, where the
// agent run of that slot saves its requests, that decodes as a launcherwire.SavedReport and has no
// `<key>.answer.json` beside it. A request file that cannot be read or decoded, or that is no
// regular file, is named in unread, as a path under stateRoot, since it may be a hold; so is a slot
// that is a symbolic link, by its name, since its saved reports are not read through the link.
// A stateRoot or a slot's saved directory that does not exist holds nothing, since an agent run
// makes its saved directory before it saves a request there; any other error opening or reading a
// directory is err. It reads through an os.Root of stateRoot, so a link a role plants in its state
// home leads nowhere outside stateRoot, and it opens no file that would block.
func SavedHolds(stateRoot string) (holds []shimwire.LauncherSavedHold, unread []string, err error) {
	root, err := os.OpenRoot(stateRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("open the roles' state homes: %w", err)
	}
	defer root.Close()
	slots, err := readRootDir(root, ".")
	if err != nil {
		return nil, nil, fmt.Errorf("read the roles' state homes %s: %w", stateRoot, err)
	}
	for _, slot := range slots {
		switch {
		case strings.HasPrefix(slot.Name(), "."):
			continue
		case slot.Type()&fs.ModeSymlink != 0:
			unread = append(unread, slot.Name())
			continue
		case !slot.IsDir():
			continue
		}
		dir := path.Join(slot.Name(), agentSavedDir)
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

func savedListResult(id, stateRoot string) shimwire.LauncherSavedListResult {
	holds, unread, err := SavedHolds(stateRoot)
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
