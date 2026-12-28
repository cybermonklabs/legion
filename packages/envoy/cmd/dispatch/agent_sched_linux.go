package main

import "golang.org/x/sys/unix"

const schedIdle = unix.SCHED_IDLE

func threadPolicy(id int) (int, error) {
	attr, err := unix.SchedGetAttr(id, 0)
	if err != nil {
		return 0, err
	}
	return int(attr.Policy), nil
}

func setThreadIdle(id int) error {
	return unix.SchedSetAttr(id, &unix.SchedAttr{Policy: schedIdle}, 0)
}
