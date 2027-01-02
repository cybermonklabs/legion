package dispatchlauncher

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/sjawhar/envoy/launcherwire"
)

// ReadStarted returns the active task identity used by task report and task wait.
func ReadStarted(savedDir string) (launcherwire.TaskStarted, error) {
	state, err := readTaskState(savedDir)
	if err != nil {
		return launcherwire.TaskStarted{}, &Error{Code: "TASK_FILE_READ_FAILED", Detail: "Cannot read task.json. Run dispatch task start first.", cause: err}
	}
	started, ok := state.(launcherwire.TaskStarted)
	if !ok || started.Session == "" || started.Issue == "" || started.TaskKey == "" || started.Attempt == "" || started.BindingID == "" || started.TeamRun == "" {
		return launcherwire.TaskStarted{}, &Error{Code: "TASK_NOT_STARTED", Detail: "Run dispatch task start first."}
	}
	return started, nil
}

func readTaskState(savedDir string) (launcherwire.TaskState, error) {
	data, err := saveReadRegular(filepath.Join(savedDir, launcherwire.TaskFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return launcherwire.DecodeTaskState(data)
}

func updateTaskFile(savedDir string, next func() (launcherwire.TaskState, error)) error {
	dir, err := os.Open(savedDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	state, err := next()
	if err != nil || state == nil {
		return err
	}
	file, err := os.CreateTemp(savedDir, ".task-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := json.NewEncoder(file).Encode(state); err != nil {
		file.Close()
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(savedDir, launcherwire.TaskFile)); err != nil {
		return err
	}
	return dir.Sync()
}
