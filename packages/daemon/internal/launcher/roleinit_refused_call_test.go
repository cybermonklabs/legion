//go:build linux

package launcher

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"unsafe"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const refusedCallEnv = "LEGION_TEST_REFUSED_CALL"

func init() {
	helperChildVariables = append(helperChildVariables, refusedCallEnv)
}

func TestRoleInitDoesNotSayThatItsRoleEndedWhereItCannotEndIt(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]int{"kill": unix.SYS_PIDFD_SEND_SIGNAL, "reap": unix.SYS_WAIT4} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			helper := exec.Command(self, reentry(t, "TestRefusedCallHelper")...)
			helper.Env = append(os.Environ(), refusedCallEnv+"="+strconv.Itoa(call))
			if output, err := helper.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
		})
	}
}

//nolint:paralleltest // a helper child, whose kernel refuses it one system call; here it returns at once.
func TestRefusedCallHelper(t *testing.T) {
	if os.Getenv(refusedCallEnv) == "" {
		return
	}
	call, err := strconv.ParseUint(os.Getenv(refusedCallEnv), 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	left := exec.Command("/bin/sleep", "600")
	if err := left.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(left.Process.Pid, syscall.SIGKILL) }()
	if listed, err := roleDescendants(os.Getpid()); err != nil || len(listed) != 1 || listed[0].pid != left.Process.Pid {
		t.Fatalf("role-init would end the processes %+v (%v), want only %d, which this helper started: nothing was signalled", listed, err, left.Process.Pid)
	}
	refuseCall(t, uint32(call))
	var ended error
	testwait.Returns(t, "role-init's end where it cannot end a process of its role", func() {
		ended = endRoleProcesses(RoleInitConfig{MicroVM: true, Stderr: os.Stderr}, true)
	})
	if !errors.Is(ended, ErrRoleLeft) || !errors.Is(ended, unix.EPERM) {
		t.Errorf("role-init's end where it cannot end a process of its role: %v, want ErrRoleLeft for the refused call's EPERM", ended)
	}
}

func refuseCall(t *testing.T, call uint32) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: call, Jf: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	}
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	thread, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&program)))
	if errno != 0 || thread != 0 {
		t.Fatalf("set the filter on every thread: errno %d, refused by thread %d", errno, thread)
	}
}
