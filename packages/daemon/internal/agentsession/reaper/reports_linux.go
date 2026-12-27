package reaper

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Reports are kept beside the socket, one JSON line per drain, appended and fsynced before the
// answer is given. A reaper that restarts reads them back, so a drain asked again after a crash
// is answered with the observation it was already given rather than a fresh reading.
const reportsName = "reports.jsonl"

type reportLine struct {
	DrainID     string      `json:"drain_id"`
	Observation Observation `json:"observation"`
}

func reportsPath(socket string) string { return filepath.Join(filepath.Dir(socket), reportsName) }

// keepReport appends the drain's answer durably. The caller holds s.mu.
func (s *Supervisor) keepReport(drain string, seen Observation) error {
	f, err := os.OpenFile(s.reportsPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("reaper: keep report: %w", err)
	}
	line, err := json.Marshal(reportLine{DrainID: drain, Observation: seen})
	if err != nil {
		return errors.Join(fmt.Errorf("reaper: keep report: %w", err), f.Close())
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		return errors.Join(fmt.Errorf("reaper: keep report: %w", err), f.Close())
	}
	if err := f.Sync(); err != nil {
		return errors.Join(fmt.Errorf("reaper: keep report: %w", err), f.Close())
	}
	return f.Close()
}

// readReports reads back what an earlier reaper on this socket answered. A truncated last line is
// a crash during an append, before any answer was given, so it is dropped rather than guessed.
func readReports(path string) (map[string]Observation, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Observation{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reaper: read reports: %w", err)
	}
	defer f.Close()
	kept := map[string]Observation{}
	lines := bufio.NewReader(f)
	for {
		line, err := lines.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return kept, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reaper: read reports: %w", err)
		}
		var entry reportLine
		if err := json.Unmarshal(line, &entry); err != nil {
			return nil, fmt.Errorf("reaper: read reports: %w", err)
		}
		if entry.DrainID == "" {
			return nil, errors.New("reaper: a kept report names no drain")
		}
		if _, repeated := kept[entry.DrainID]; !repeated {
			kept[entry.DrainID] = entry.Observation
		}
	}
}
