package launchreport

import (
	"errors"
	"os"
)

// Kind identifies one phase of a generation's launch report.
type Kind byte

const (
	Slot Kind = iota + 1
	Arm
	Prepare
	Commit
)

// Sender holds process credentials from the receiving kernel.
type Sender struct {
	PID, UID, GID int
}

// Message carries one launch phase and, for Slot and Prepare, a live process descriptor.
// The receiver owns Process and must close it. Value is the sender-relative process ID
// for Slot and Prepare, the monotonic clock value in nanoseconds for Arm, and zero for Commit.
type Message struct {
	Kind    Kind
	Value   int64
	Sender  Sender
	Process *os.File
}

// ProcessIdentity names a live process in the receiver's PID namespace and all its nested namespaces.
type ProcessIdentity struct {
	PID           int
	NamespacePIDs []int
}

// ErrUnsupported reports that the kernel launch reporting transport is unavailable.
var ErrUnsupported = errors.New("launch reports require Linux")

// ErrInvalidMessage reports a malformed launch packet or an unexpected descriptor count.
var ErrInvalidMessage = errors.New("invalid launch report")

// ErrNotProcess reports an attached descriptor that is not a PID descriptor. Errors that wrap it
// also wrap ErrInvalidMessage.
var ErrNotProcess = errors.New("report descriptor is not a process descriptor")

// ErrProcessGone reports a PID descriptor whose process has exited, whether or not it was reaped.
// Errors that wrap it also wrap ErrInvalidMessage.
var ErrProcessGone = errors.New("reported process has exited")

// ErrWrongProcess reports a live PID descriptor that names a process other than the sender's
// reported direct child. Errors that wrap it also wrap ErrInvalidMessage.
var ErrWrongProcess = errors.New("report descriptor names a different process")
