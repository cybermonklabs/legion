package claudebridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

func goalWakeInput(session, wake string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("legion:dispatch:goal.wake:"+session+":"+wake)).String()
}

// The launcher restores the native transcript with the session, even when the old bridge and
// its socket are gone. The input UUID, unlike the inbox reply ID, survives that restart.
func acceptedGoalWakeInputs(cfg Config) (map[string]struct{}, error) {
	accepted := make(map[string]struct{})
	if cfg.Seed {
		return accepted, nil
	}
	id, err := uuid.Parse(cfg.SessionID)
	if err != nil || !strings.EqualFold(id.String(), cfg.SessionID) {
		return accepted, nil
	}
	config := envValue(cfg.Env, "CLAUDE_CONFIG_DIR")
	if config == "" {
		home := envValue(cfg.Env, "HOME")
		if home == "" {
			return accepted, nil
		}
		config = filepath.Join(home, ".claude")
	}
	projects := filepath.Join(config, "projects")
	entries, err := os.ReadDir(projects)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		file := filepath.Join(projects, entry.Name(), cfg.SessionID+".jsonl")
		if err := readGoalWakeInputs(file, cfg.SessionID, accepted); err != nil {
			return nil, err
		}
	}
	return accepted, nil
}

func readGoalWakeInputs(path, session string, accepted map[string]struct{}) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()

	// Wake inputs are bounded cards. An unrelated long tool-result row must not hide shorter
	// wake rows later in the file or make this read allocate its full size.
	reader := bufio.NewReaderSize(file, 64<<10)
	skip := false
	for {
		line, readErr := reader.ReadSlice('\n')
		if readErr == bufio.ErrBufferFull {
			skip = true
			continue
		}
		if !skip && bytes.Contains(line, []byte(`"user"`)) {
			var row struct {
				Type    string `json:"type"`
				UUID    string `json:"uuid"`
				Session string `json:"sessionId"`
				Message struct {
					Role string `json:"role"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &row) == nil && row.Type == "user" && row.Message.Role == "user" &&
				(row.Session == "" || row.Session == session) {
				if id, err := uuid.Parse(row.UUID); err == nil && id.Version() == 5 {
					accepted[id.String()] = struct{}{}
				}
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
		skip = false
	}
}
