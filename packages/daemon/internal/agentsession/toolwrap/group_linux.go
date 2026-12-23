package toolwrap

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// finishToolGroup follows the leader's reap with a bounded wait for its descendants. A group ID
// can then be reused, so only the supervisor's own Unix session supplies targets and
// each signal uses a process file descriptor bound to the checked member.
func finishToolGroup(rec *Record, grace time.Duration) error {
	gone := func() bool {
		for {
			pid, _ := unix.Wait4(-rec.PGID, nil, unix.WNOHANG, nil)
			if pid <= 0 {
				return GroupGone(rec.PGID)
			}
		}
	}
	if WaitFor(grace, gone) {
		rec.GroupStopped = true
		return nil
	}
	deadline := time.Now().Add(KillBound)
	for {
		members, err := groupMembers(rec.PGID, rec.Supervisor)
		if err != nil {
			rec.GroupStopped = false
			return err
		}
		if len(members) == 0 {
			rec.GroupStopped = true
			return nil
		}
		if !time.Now().Before(deadline) {
			rec.GroupStopped, rec.GroupRemaining = false, members
			return fmt.Errorf("process group %d still has surviving members", rec.PGID)
		}
		if err := stopMembers(rec, members, 0); err != nil {
			gone() // Reap any newly exited adopted children.
			return err
		}
		if gone() {
			return nil
		}
	}
}

// StopExitedGroup retries a stop without acting on a historical group ID alone.
// Survivors are saved when the supervisor cannot confirm its stop. Older records
// can supply a live matching supervisor or leader as evidence of the call's session.
func StopExitedGroup(rec *Record, grace time.Duration) error {
	if rec.GroupStopped || rec.PGID <= 1 || GroupGone(rec.PGID) {
		return nil
	}
	members := rec.GroupRemaining
	if Alive(rec.Supervisor, rec.SupervisorStart) || Alive(rec.PID, rec.Start) {
		if rec.Supervisor <= 1 {
			return fmt.Errorf("cannot verify process group %d without its session", rec.PGID)
		}
		var err error
		members, err = groupMembers(rec.PGID, rec.Supervisor)
		if err != nil {
			return err
		}
		if !Alive(rec.Supervisor, rec.SupervisorStart) && !Alive(rec.PID, rec.Start) {
			// The old Unix session could have ended while we enumerated it.
			members = rec.GroupRemaining
		}
	}
	if len(members) == 0 {
		if GroupGone(rec.PGID) {
			return nil
		}
		return fmt.Errorf("cannot verify surviving members of process group %d from the exited record", rec.PGID)
	}
	return stopMembers(rec, members, grace)
}

func groupMembers(pgid, sid int) ([]ProcessRef, error) {
	proc, err := os.Open("/proc")
	if err != nil {
		return nil, err
	}
	defer proc.Close()
	var members []ProcessRef
	for {
		names, err := proc.Readdirnames(64)
		for _, name := range names {
			pid, err := strconv.Atoi(name)
			if err != nil || pid <= 1 {
				continue
			}
			if group, err := unix.Getpgid(pid); err != nil || group != pgid {
				continue
			}
			fields := liveProcessFields(pid)
			if fields == nil {
				continue
			}
			group, err := strconv.Atoi(string(fields[2]))
			if err != nil || group != pgid {
				continue
			}
			if sid > 0 {
				if session, err := strconv.Atoi(string(fields[3])); err != nil || session != sid {
					continue
				}
			}
			if start, err := strconv.ParseUint(string(fields[19]), 10, 64); err == nil {
				members = append(members, ProcessRef{PID: pid, Start: start})
			}
		}
		if errors.Is(err, io.EOF) {
			return members, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func stopMembers(rec *Record, members []ProcessRef, grace time.Duration) error {
	live := func(member ProcessRef) bool {
		fields := liveProcessFields(member.PID)
		if fields == nil {
			return false
		}
		group, groupErr := strconv.Atoi(string(fields[2]))
		session, sessionErr := strconv.Atoi(string(fields[3]))
		start, startErr := strconv.ParseUint(string(fields[19]), 10, 64)
		return groupErr == nil && group == rec.PGID && sessionErr == nil && session == rec.Supervisor &&
			startErr == nil && member.Start != 0 && start == member.Start
	}
	gone := func() bool {
		for _, member := range members {
			if live(member) {
				return false
			}
		}
		return true
	}
	signal := func(sig unix.Signal) error {
		var errs error
		for _, member := range members {
			if !live(member) {
				continue
			}
			fd, err := unix.PidfdOpen(member.PID, 0)
			if err == nil {
				if live(member) {
					err = unix.PidfdSendSignal(fd, sig, nil, 0)
				}
				_ = unix.Close(fd)
			}
			if err != nil && !errors.Is(err, unix.ESRCH) {
				errs = errors.Join(errs, fmt.Errorf("signal tool process %d with %s: %w", member.PID, sig, err))
			}
		}
		return errs
	}
	var err error
	if grace > 0 {
		err = signal(unix.SIGTERM)
		WaitFor(grace, gone)
	}
	if !gone() {
		err = errors.Join(err, signal(unix.SIGKILL))
		WaitFor(KillBound, gone)
	}
	rec.GroupRemaining = nil
	for _, member := range members {
		if live(member) {
			rec.GroupRemaining = append(rec.GroupRemaining, member)
		}
	}
	rec.GroupStopped = len(rec.GroupRemaining) == 0
	if !rec.GroupStopped {
		err = errors.Join(err, fmt.Errorf("process group %d did not stop after SIGKILL", rec.PGID))
	}
	return err
}
