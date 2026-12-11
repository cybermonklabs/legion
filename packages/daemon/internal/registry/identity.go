package registry

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type identityRecord struct {
	Team         string    `json:"team"`
	PID          int       `json:"pid"`
	StartedAt    time.Time `json:"startedAt"`
	ProcessStart string    `json:"processStart"`
	Control      string    `json:"control"`
	Revision     string    `json:"revision"`
}

func identityPath(entry Entry) string {
	key := sha256.Sum256([]byte(entry.Team))
	return filepath.Join(entry.StateDir, fmt.Sprintf(".legion-identity-%x.json", key))
}

func readIdentity(entry *Entry) error {
	if !filepath.IsAbs(entry.StateDir) {
		return nil
	}
	path := identityPath(*entry)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var saved struct {
		Team         *string    `json:"team"`
		PID          *int       `json:"pid"`
		StartedAt    *time.Time `json:"startedAt"`
		ProcessStart string     `json:"processStart"`
		Control      string     `json:"control"`
		Revision     string     `json:"revision"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		return nil
	}
	if saved.Team == nil || saved.PID == nil || saved.StartedAt == nil ||
		*saved.Team != entry.Team || *saved.PID != entry.PID || !saved.StartedAt.Equal(entry.StartedAt) {
		return nil
	}
	if saved.ProcessStart == "" || saved.Control == "" {
		return fmt.Errorf("read daemon identity at %s: missing process start or control socket", path)
	}
	entry.ProcessStart, entry.Control, entry.Revision = saved.ProcessStart, saved.Control, saved.Revision
	return nil
}

func writeIdentity(entry Entry) error {
	return writeIdentityWithSync(entry, (*os.File).Sync)
}

func writeIdentityWithSync(entry Entry, syncFile func(*os.File) error) error {
	if !filepath.IsAbs(entry.StateDir) || entry.ProcessStart == "" || entry.Control == "" {
		return fmt.Errorf("daemon identity requires an absolute state directory, process start and control socket")
	}
	saved := identityRecord{Team: entry.Team, PID: entry.PID, StartedAt: entry.StartedAt, ProcessStart: entry.ProcessStart, Control: entry.Control, Revision: entry.Revision}
	data, err := json.Marshal(saved)
	if err != nil {
		return fmt.Errorf("encode daemon identity: %w", err)
	}
	path := identityPath(entry)
	temp, err := os.CreateTemp(entry.StateDir, ".legion-identity-*")
	if err != nil {
		return fmt.Errorf("write daemon identity at %s: %w", path, err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write daemon identity at %s: %w", path, err)
	}
	if err := syncFile(temp); err != nil {
		_ = temp.Close()
		return fmt.Errorf("sync daemon identity at %s: %w", path, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("write daemon identity at %s: %w", path, err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return fmt.Errorf("replace daemon identity at %s: %w", path, err)
	}
	return nil
}
