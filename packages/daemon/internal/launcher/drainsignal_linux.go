//go:build linux && (amd64 || arm64)

package launcher

import (
	"encoding/binary"
	"fmt"
	"os"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

var drainEventFD int32
var drainEventWord uint64 = 1
var drainInstalled atomic.Bool

func drainHandlerPC() uintptr
func drainRestorerPC() uintptr

// Go unblocks SIGTERM on new runtime threads, so a sigwaitinfo thread would
// race the runtime's handler. Keep the kernel's sender information in a
// SA_SIGINFO handler and wake Go through one nonblocking eventfd write.
// The descriptor belongs to PID 1 until exit, even after its reader stops:
// a signal already entering the handler must never write a reused descriptor.
func watchActorDrain(report func(uint64)) (func(), error) {
	if !drainInstalled.CompareAndSwap(false, true) {
		return nil, fmt.Errorf("actor drain signal is already installed")
	}
	fd, err := unix.Eventfd(0, unix.EFD_NONBLOCK|unix.EFD_CLOEXEC)
	if err != nil {
		drainInstalled.Store(false)
		return nil, fmt.Errorf("actor drain eventfd: %w", err)
	}
	drainEventFD = int32(fd)
	// amd64 and arm64's Linux rt_sigaction ABI uses a 64-bit mask.
	action := struct {
		handler  uintptr
		flags    uint64
		restorer uintptr
		mask     uint64
	}{drainHandlerPC(), 0x08000000 | 0x10000000 | 0x04000000 | 4, drainRestorerPC(), 0} // SA_ONSTACK | SA_RESTART | SA_RESTORER | SA_SIGINFO
	if _, _, errno := unix.RawSyscall6(unix.SYS_RT_SIGACTION, uintptr(syscall.SIGTERM), uintptr(unsafe.Pointer(&action)), 0, unsafe.Sizeof(action.mask), 0, 0); errno != 0 {
		_ = unix.Close(fd)
		drainInstalled.Store(false)
		return nil, fmt.Errorf("install actor SIGTERM handler: %w", errno)
	}
	// The duplicate lets Run cancel its reader without closing the descriptor
	// the async handler uses. Nothing is inherited across exec.
	readerFD, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("duplicate actor drain eventfd: %w", err)
	}
	reader := os.NewFile(uintptr(readerFD), "actor-drain")
	done := make(chan struct{})
	go func() {
		defer close(done)
		var word [8]byte
		for {
			if _, err := reader.Read(word[:]); err != nil {
				return
			}
			report(binary.NativeEndian.Uint64(word[:]))
		}
	}()
	return func() { _ = reader.Close(); <-done }, nil
}
