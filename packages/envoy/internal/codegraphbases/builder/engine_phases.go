package builder

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/procgroup"
)

type enginePhase struct {
	Name        string
	Event       string
	WallSeconds float64
	Counts      map[string]int64
}

var (
	enginePhaseName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	engineCountName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
)

func runTracedEngine(ctx context.Context, cmd *exec.Cmd, tracePath string, emit func(context.Context, enginePhase) error) (commandErr, traceErr error) {
	defer func() {
		if traceErr != nil {
			traceErr = fmt.Errorf("UNKNOWN: engine phase evidence: %w", traceErr)
		}
	}()
	tracePath, err := filepath.Abs(tracePath)
	if err != nil {
		return nil, fmt.Errorf("resolve engine phase trace: %w", err)
	}
	file, err := os.OpenFile(tracePath, os.O_RDONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, fmt.Errorf("create engine phase trace: %w", err)
	}
	defer file.Close()
	cmd.Env = append(cmd.Environ(), "CODEGRAPH_TRACE_SHARED_PHASES="+tracePath)
	if err := cmd.Start(); err != nil {
		return err, nil
	}

	waited := make(chan error, 1)
	var groupMu sync.Mutex
	group := procgroup.Leads(cmd)
	go func() {
		if group {
			procgroup.HoldExit(cmd.Process.Pid)
			groupMu.Lock()
			group = false
			groupMu.Unlock()
		}
		waited <- cmd.Wait()
	}()

	reader := bufio.NewReaderSize(file, bufio.MaxScanTokenSize)
	open := make(map[string]struct{})
	lines := 0
	drain := func(receiptCtx context.Context, finished, succeeded bool) error {
		for {
			if err := receiptCtx.Err(); err != nil {
				if finished {
					return fmt.Errorf("drain engine phase trace: %w", err)
				}
				return nil
			}
			line, err := reader.ReadSlice('\n')
			switch {
			case errors.Is(err, io.EOF):
				if finished && succeeded {
					switch {
					case len(line) != 0:
						return errors.New("engine phase trace has an incomplete final line")
					case lines == 0:
						return errors.New("engine phase trace is empty")
					case len(open) != 0:
						return errors.New("engine phase trace has starts without completions")
					}
				}
				if !finished && len(line) != 0 {
					if _, err := file.Seek(-int64(len(line)), io.SeekCurrent); err != nil {
						return fmt.Errorf("rewind partial engine phase trace line: %w", err)
					}
				}
				return nil
			case errors.Is(err, bufio.ErrBufferFull):
				return fmt.Errorf("engine phase trace line %d exceeds %d bytes", lines+1, bufio.MaxScanTokenSize)
			case err != nil:
				return fmt.Errorf("read engine phase trace: %w", err)
			}
			lines++
			phase, err := decodeEnginePhase(line)
			if err != nil {
				return fmt.Errorf("engine phase trace line %d: %w", lines, err)
			}
			_, active := open[phase.Name]
			if phase.Event == "start" {
				if active {
					return fmt.Errorf("engine phase trace line %d starts a phase twice without a completion", lines)
				}
				const maxOpenPhases = 128
				if len(open) == maxOpenPhases {
					return fmt.Errorf("engine phase trace exceeds %d simultaneous phases", maxOpenPhases)
				}
				open[phase.Name] = struct{}{}
			} else {
				if !active {
					return fmt.Errorf("engine phase trace line %d completes a phase without a start", lines)
				}
				delete(open, phase.Name)
			}
			if err := emit(receiptCtx, phase); err != nil {
				// The phase name is the engine's text (ruling 145): the error names the line instead.
				return fmt.Errorf("emit engine phase trace line %d (%s): %w", lines, phase.Event, err)
			}
		}
	}

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case commandErr := <-waited:
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
			defer cancel()
			return commandErr, drain(flushCtx, true, commandErr == nil)
		case <-ticker.C:
			if err := drain(ctx, false, false); err != nil {
				groupMu.Lock()
				if group {
					procgroup.Kill(cmd.Process.Pid)
				}
				groupMu.Unlock()
				_ = cmd.Process.Kill()
				return <-waited, err
			}
		}
	}
}

func decodeEnginePhase(line []byte) (enginePhase, error) {
	phase := enginePhase{Event: "complete"}
	decoder := json.NewDecoder(bytes.NewReader(line))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return enginePhase{}, errors.New("expected a JSON phase object")
	}
	seen := make(map[string]bool)
	var wallMS *float64
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok || seen[name] {
			return enginePhase{}, errors.New("invalid or repeated phase field")
		}
		seen[name] = true
		switch name {
		case "phase":
			if err := decoder.Decode(&phase.Name); err != nil || !enginePhaseName.MatchString(phase.Name) {
				return enginePhase{}, errors.New("invalid engine phase name")
			}
		case "event":
			phase.Event = ""
			if err := decoder.Decode(&phase.Event); err != nil || (phase.Event != "start" && phase.Event != "complete") {
				return enginePhase{}, errors.New("invalid engine phase event")
			}
		case "wallMs":
			if err := decoder.Decode(&wallMS); err != nil || wallMS == nil || *wallMS < 0 {
				return enginePhase{}, errors.New("invalid engine phase wallMs")
			}
		default:
			var count *int64
			if !engineCountName.MatchString(name) || decoder.Decode(&count) != nil || count == nil || *count < 0 {
				return enginePhase{}, errors.New("invalid engine phase counter")
			}
			if phase.Counts == nil {
				phase.Counts = make(map[string]int64)
			}
			phase.Counts[name] = *count
		}
	}
	if _, err := decoder.Token(); err != nil {
		return enginePhase{}, errors.New("unterminated engine phase object")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return enginePhase{}, errors.New("unexpected data after the engine phase object")
	}
	if phase.Name == "" || wallMS == nil || (phase.Event == "start" && *wallMS != 0) {
		return enginePhase{}, errors.New("engine phase requires a name and wallMs, with zero wallMs for starts")
	}
	phase.WallSeconds = *wallMS / 1000
	return phase, nil
}
