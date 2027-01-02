//go:build !linux

package launchreport

import (
	"os"
	"time"
)

// Socketpair returns ErrUnsupported on non-Linux systems.
func Socketpair() (*os.File, *os.File, error) { return nil, nil, ErrUnsupported }

// WireSlot returns ErrUnsupported on non-Linux systems.
func WireSlot(int) (*os.File, error) { return nil, ErrUnsupported }

// SendSlot returns ErrUnsupported on non-Linux systems.
func SendSlot(*os.File, int) error { return ErrUnsupported }

// Send returns ErrUnsupported on non-Linux systems.
func Send(*os.File, Kind, int64, *os.File) error { return ErrUnsupported }

// Receive returns ErrUnsupported on non-Linux systems.
func Receive(*os.File, time.Time) (Message, error) { return Message{}, ErrUnsupported }

// IdentifyProcess returns ErrUnsupported on non-Linux systems.
func IdentifyProcess(*os.File) (ProcessIdentity, error) { return ProcessIdentity{}, ErrUnsupported }

// ReportedChild returns ErrUnsupported on non-Linux systems.
func ReportedChild(Message) (ProcessIdentity, error) { return ProcessIdentity{}, ErrUnsupported }

// MonotonicNow returns ErrUnsupported on non-Linux systems.
func MonotonicNow() (int64, error) { return 0, ErrUnsupported }
