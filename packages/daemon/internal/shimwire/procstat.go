package shimwire

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
)

type ProcessStat struct {
	Start uint64
	CPU   uint64
	State byte
}

func ReadProcessStat(pid int) (ProcessStat, error) {
	body, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ProcessStat{}, err
	}
	end := bytes.LastIndexByte(body, ')')
	if end < 0 {
		return ProcessStat{}, fmt.Errorf("process %d: no comm field in stat", pid)
	}
	fields := bytes.Fields(body[end+1:])
	// proc_pid_stat(5): state (3), utime (14), stime (15), starttime (22).
	if len(fields) < 20 || len(fields[0]) != 1 {
		return ProcessStat{}, fmt.Errorf("process %d: incomplete stat", pid)
	}
	user, userErr := strconv.ParseUint(string(fields[11]), 10, 64)
	system, sysErr := strconv.ParseUint(string(fields[12]), 10, 64)
	start, startErr := strconv.ParseUint(string(fields[19]), 10, 64)
	if userErr != nil || sysErr != nil || startErr != nil {
		return ProcessStat{}, fmt.Errorf("process %d: invalid CPU or start time in stat", pid)
	}
	return ProcessStat{Start: start, CPU: user + system, State: fields[0][0]}, nil
}
