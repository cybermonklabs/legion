package appauth

import (
	"errors"
	"log/slog"
	"strings"
	"sync"
)

type leftOutDirectory struct {
	role   AppRole
	owner  string
	reason string
}

var (
	saidLeftOutMu sync.Mutex
	saidLeftOut   = map[leftOutDirectory]bool{}
)

func sayLeftOut(log *slog.Logger, role AppRole, owner, reason string, status error) {
	key := leftOutDirectory{role: role, owner: strings.ToLower(strings.TrimSpace(owner)), reason: reason}
	saidLeftOutMu.Lock()
	said := saidLeftOut[key]
	saidLeftOut[key] = true
	saidLeftOutMu.Unlock()
	if said {
		return
	}
	if log == nil {
		log = slog.Default()
	}
	log.Warn("appauth: an owner's directory is left out of the role's gh bundle",
		"app", string(role), "owner", owner, "reason", reason, "status", status.Error())
}

const noDirectoryReason = "no directory name"

func leaveOutReason(err error) string {
	cause, left := leaveOutCause(err)
	if !left {
		return ""
	}
	return leaveOutReasons[cause]
}

func leaveOutCause(err error) (leaveOut, bool) {
	var trouble *TransientError
	switch {
	case errors.As(err, &trouble):
		return 0, false
	case errors.Is(err, ErrNotInstalled):
		return leaveOutNotInstalled, true
	case errors.Is(err, errInstallationSuspended):
		return leaveOutSuspended, true
	case errors.Is(err, errGrantedNone):
		return leaveOutGrantedNone, true
	case errors.Is(err, ErrNarrowingRefused):
		return leaveOutNarrowingRefused, true
	}
	return 0, false
}

type leaveOut int

const (
	leaveOutNotInstalled leaveOut = iota + 1
	leaveOutSuspended
	leaveOutGrantedNone
	leaveOutNarrowingRefused
)

var leaveOutReasons = map[leaveOut]string{
	leaveOutNotInstalled:     "not installed",
	leaveOutSuspended:        "suspended",
	leaveOutGrantedNone:      "granted none",
	leaveOutNarrowingRefused: "narrowing refused",
}
