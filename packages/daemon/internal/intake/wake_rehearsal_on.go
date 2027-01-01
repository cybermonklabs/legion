//go:build legion_stagefault

package intake

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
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

func (h *wakeHolds) names(message jetstream.Msg, metadata *jetstream.MsgMetadata) bool {
	data, err := readOwnerFaults(h.file)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		logMessage(h.logger, slog.LevelError, "intake: could not read OWNER_FAULTS_FILE, so it holds no message", message, "file", h.file, "error", err)
		return false
	}
	named := false
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != holdWakeFault {
			continue
		}
		name := fields[1]
		if _, allowed := h.readers[name]; !allowed {
			if h.rejected.Add(strings.Clone(name)) {
				h.logger.Warn("intake: ignoring a hold-wake line for a reader outside the daemon's own wake readers", "consumer", name, "file", h.file)
			}
			continue
		}
		if name == metadata.Consumer {
			named = true
		}
	}
	return named
}
