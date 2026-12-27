package codexacp

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func (w *Wakes) codex() (running []int, known bool) {
	if w.adapter == 0 {
		return nil, false
	}
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil {
		return nil, false
	}
	for _, path := range stats {
		pid, parent, ok := liveProcess(path)
		if !ok {
			continue
		}
		known = known || pid == w.adapter
		if parent == w.adapter {
			running = append(running, pid)
		}
	}
	return running, known
}

func liveProcess(path string) (pid, parent int, ok bool) {
	stat, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	end := strings.LastIndexByte(string(stat), ')')
	fields := strings.Fields(string(stat[end+1:]))
	if end < 0 || len(fields) < 2 || fields[0] == "Z" {
		return 0, 0, false
	}
	pid, pidErr := strconv.Atoi(filepath.Base(filepath.Dir(path)))
	parent, parentErr := strconv.Atoi(fields[1])
	return pid, parent, pidErr == nil && parentErr == nil
}
