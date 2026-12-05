package claudebridge

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// nativeWrites reads only this session's native user UUIDs. Neither the plugin's handled markers
// nor matching text prove that Claude wrote a turn. A failed read cannot prove an existing write.
func (cfg Config) nativeWrites() (map[string]struct{}, error) {
	written := make(map[string]struct{})
	if cfg.SessionID == "" || filepath.Base(cfg.SessionID) != cfg.SessionID {
		return nil, errors.New("the native transcript needs this session's id")
	}
	config := envValue(cfg.Env, "CLAUDE_CONFIG_DIR")
	if config == "" {
		home := envValue(cfg.Env, "HOME")
		if home == "" {
			var err error
			home, err = os.UserHomeDir()
			if err != nil {
				return nil, err
			}
		}
		config = filepath.Join(home, ".claude")
	}
	projects := filepath.Join(config, "projects")
	directories, err := os.ReadDir(projects)
	if errors.Is(err, os.ErrNotExist) {
		return written, nil
	}
	if err != nil {
		return nil, err
	}
	for _, directory := range directories {
		if !directory.IsDir() {
			continue
		}
		path := filepath.Join(projects, directory.Name(), cfg.SessionID+".jsonl")
		file, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		err = readNativeWrites(file, written)
		closeErr := file.Close()
		if err != nil {
			return nil, fmt.Errorf("read native user UUIDs: %w", err)
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	return written, nil
}

func readNativeWrites(source io.Reader, written map[string]struct{}) error {
	reader := bufio.NewReader(source)
	for {
		line, err := reader.ReadBytes('\n')
		// Claude may still be appending the last row. Only newline-terminated rows are evidence.
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(line) > 0 {
			var row struct {
				Type    string `json:"type"`
				UUID    string `json:"uuid"`
				Message struct {
					Role string `json:"role"`
				} `json:"message"`
			}
			if parseErr := json.Unmarshal(line, &row); parseErr != nil {
				return parseErr
			}
			if row.Type == "user" && row.Message.Role == "user" && row.UUID != "" {
				written[row.UUID] = struct{}{}
			}
		}
	}
}
