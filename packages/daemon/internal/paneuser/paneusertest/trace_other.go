//go:build !linux

package paneusertest

import "errors"

func processStart() (int64, error) {
	return 0, errors.New("a process's start is read from /proc, which only Linux has")
}

// SchedStat is the run and wait time of this process, which only Linux reports.
func SchedStat() (run, wait int64, err error) {
	return 0, 0, errors.New("a process's run and wait times are read from /proc, which only Linux has")
}
