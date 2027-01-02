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
	// Challenge is written when a drain is first asked, before any answer exists, so the binding
	// between a drain id and its challenge survives a restart on its own. Without that, a reaper
	// that crashed while a drain was still pending would admit a different tuple under the same
	// id afterwards: the terminal report is not written until the reading is empty, so it cannot
	// be what carries the binding.
	Challenge *Challenge `json:"challenge,omitempty"`
}

// keepChallenge records a drain's challenge at its first ask, durably and before the answer.
// The caller holds s.mu.
func (s *Supervisor) keepChallenge(drain string, c Challenge) error {
	return s.appendLine(reportLine{DrainID: drain, Challenge: &c})
}

func reportsPath(socket string) string { return filepath.Join(filepath.Dir(socket), reportsName) }

// keepReport appends the drain's answer durably. The caller holds s.mu.
func (s *Supervisor) keepReport(drain string, seen Observation) error {
	return s.appendLine(reportLine{DrainID: drain, Observation: seen})
}

func (s *Supervisor) appendLine(record reportLine) error {
	f, err := os.OpenFile(s.reportsPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("reaper: keep report: %w", err)
	}
	line, err := json.Marshal(record)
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
func readReports(path string) (map[string]Observation, map[string]Challenge, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Observation{}, map[string]Challenge{}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reaper: read reports: %w", err)
	}
	defer f.Close()
	kept, asked := map[string]Observation{}, map[string]Challenge{}
	lines := bufio.NewReader(f)
	for {
		line, err := lines.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return kept, asked, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("reaper: read reports: %w", err)
		}
		var entry reportLine
		if err := json.Unmarshal(line, &entry); err != nil {
			return nil, nil, fmt.Errorf("reaper: read reports: %w", err)
		}
		if entry.DrainID == "" {
			return nil, nil, errors.New("reaper: a kept report names no drain")
		}
		if entry.Challenge != nil {
			// A binding line, written at the first ask. It is what refuses a changed tuple
			// under this drain after a restart, while the drain is still pending.
			if _, bound := asked[entry.DrainID]; !bound {
				asked[entry.DrainID] = *entry.Challenge
			}
			continue
		}
		if _, repeated := kept[entry.DrainID]; !repeated {
			kept[entry.DrainID] = entry.Observation
			if _, bound := asked[entry.DrainID]; !bound {
				asked[entry.DrainID] = entry.Observation.Challenge
			}
		}
	}
}
