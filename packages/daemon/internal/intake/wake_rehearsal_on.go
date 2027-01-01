//go:build legion_stagefault

package intake

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/nats-io/nats.go/jetstream"
)

const maxOwnerFaultsBytes = 64 * 1024

// OwnerFaultsFileFromEnv reads OWNER_FAULTS_FILE in a legion_stagefault build.
func OwnerFaultsFileFromEnv() string { return os.Getenv("OWNER_FAULTS_FILE") }

func readOwnerFaults(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("mode %s is not a regular file", info.Mode())
	}
	data, err := io.ReadAll(io.LimitReader(file, maxOwnerFaultsBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxOwnerFaultsBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxOwnerFaultsBytes)
	}
	return data, nil
}

func (h *wakeHolds) lines(message jetstream.Msg) map[faultLine]bool {
	data, err := readOwnerFaults(h.file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		logMessage(h.logger, slog.LevelError, "intake: could not read OWNER_FAULTS_FILE, so no fault line applies", message, "file", h.file, "error", err)
		return nil
	}
	lines := map[faultLine]bool{}
	for text := range strings.Lines(string(data)) {
		fields := strings.Fields(text)
		if len(fields) != 2 || !slices.Contains(wakeFaults, fields[0]) {
			continue
		}
		line := faultLine{fields[0], fields[1]}
		if _, allowed := h.readers[line.consumer]; !allowed {
			if h.rejected.Add(faultLine{strings.Clone(line.fault), strings.Clone(line.consumer)}) {
				h.logger.Warn("intake: ignoring an OWNER_FAULTS_FILE line for a reader outside the daemon's own wake readers", "fault", line.fault, "consumer", line.consumer, "file", h.file)
			}
			continue
		}
		lines[line] = true
	}
	return lines
}
