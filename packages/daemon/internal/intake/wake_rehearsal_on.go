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
	"strconv"
	"strings"
	"syscall"
	"time"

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
	return h.read(message).lines
}

// read reads OWNER_FAULTS_FILE once: its lines `<fault> <reader>` and its cue lines
// `answer-wake <reader> <wake> <answer> [<time>]`.
func (h *wakeHolds) read(message jetstream.Msg) faultFile {
	data, err := readOwnerFaults(h.file)
	if errors.Is(err, fs.ErrNotExist) {
		return faultFile{}
	}
	if err != nil {
		logMessage(h.logger, slog.LevelError, "intake: could not read OWNER_FAULTS_FILE, so no fault line applies", message, "file", h.file, "error", err)
		return faultFile{}
	}
	file := faultFile{lines: map[faultLine]bool{}}
	for text := range strings.Lines(string(data)) {
		fields := strings.Fields(text)
		cue, isCue := parseCue(fields)
		if !isCue && (len(fields) != 2 || (!slices.Contains(wakeFaults, fields[0]) && fields[0] != holdAllWakesFault)) {
			continue
		}
		line := faultLine{fields[0], fields[1]}
		if _, allowed := h.readers[line.consumer]; !allowed {
			if h.rejected.Add(faultLine{strings.Clone(line.fault), strings.Clone(line.consumer)}) {
				h.logger.Warn("intake: ignoring an OWNER_FAULTS_FILE line for a reader outside the daemon's own wake readers", "fault", line.fault, "consumer", line.consumer, "file", h.file)
			}
			continue
		}
		if isCue {
			file.cues = append(file.cues, cue)
		} else {
			file.lines[line] = true
		}
	}
	return file
}

// parseCue parses `answer-wake <reader> <wake> <answer> [<time>]`, where <wake> is first or a
// stream sequence and <time> is an RFC 3339 time, such as 2027-01-02T01:09:00Z.
func parseCue(fields []string) (wakeCue, bool) {
	if len(fields) != 4 && len(fields) != 5 || fields[0] != answerWakeFault {
		return wakeCue{}, false
	}
	answer := slices.Index(cueAnswers, fields[3])
	if answer < 0 {
		return wakeCue{}, false
	}
	cue := wakeCue{consumer: strings.Clone(fields[1]), answer: cueAnswers[answer]}
	if fields[2] != firstHeldWake {
		seq, err := strconv.ParseUint(fields[2], 10, 64)
		if err != nil || seq == 0 {
			return wakeCue{}, false
		}
		cue.seq = seq
	}
	if len(fields) == 5 {
		at, err := time.Parse(time.RFC3339, fields[4])
		if err != nil {
			return wakeCue{}, false
		}
		cue.notBefore = at.UTC()
	}
	return cue, true
}
