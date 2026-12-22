package registry

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
)

func readKernelProcessStart(pid int) (string, bool, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", false, fmt.Errorf("read boot id: %w", err)
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false, fmt.Errorf("read process %d start: %w", pid, err)
	}
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return "", false, fmt.Errorf("process %d has malformed stat", pid)
	}
	var state []byte
	index := 0
	for field := range bytes.FieldsSeq(stat[end+1:]) {
		switch index {
		case 0:
			state = field
		case 19: // The start time is field 22; this tail begins at field 3.
			start := string(field)
			if _, err := strconv.ParseUint(start, 10, 64); err != nil {
				return "", false, fmt.Errorf("process %d start time: %w", pid, err)
			}
			return "linux:" + strings.TrimSpace(string(boot)) + ":" + start, string(state) != "Z" && string(state) != "X" && string(state) != "x", nil
		}
		index++
	}
	return "", false, fmt.Errorf("process %d stat has no start time", pid)
}
