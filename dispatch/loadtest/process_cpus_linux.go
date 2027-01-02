package main

import "golang.org/x/sys/unix"

func processCPUs(pid int) int {
	var mask unix.CPUSet
	if pid <= 0 || unix.SchedGetaffinity(pid, &mask) != nil {
		return 0
	}
	return mask.Count()
}
