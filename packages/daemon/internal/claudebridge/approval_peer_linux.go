package claudebridge

import (
	"bytes"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func approvalPeerPID(fd int) int {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0
	}
	return int(cred.Pid)
}

func approvalProcess(pid int) approvalPeer {
	dir := "/proc/" + strconv.Itoa(pid)
	status, err := os.ReadFile(dir + "/status")
	if err != nil {
		return approvalPeer{}
	}
	args, err := os.ReadFile(dir + "/cmdline")
	if err != nil {
		return approvalPeer{}
	}
	_, rest, ok := bytes.Cut(args, []byte{0})
	if !ok {
		return approvalPeer{}
	}
	entry, _, _ := bytes.Cut(rest, []byte{0})
	for line := range strings.SplitSeq(string(status), "\n") {
		if value, found := strings.CutPrefix(line, "PPid:"); found {
			parent, err := strconv.Atoi(strings.TrimSpace(value))
			if err == nil {
				return approvalPeer{parent: parent, entry: string(entry)}
			}
		}
	}
	return approvalPeer{}
}
