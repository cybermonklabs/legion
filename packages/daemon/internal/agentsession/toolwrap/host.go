package toolwrap

import "strconv"

// HelperProtocol is the version of the wire between the executor, the helper and the reaper. The
// three are installed under names carrying this number, so a helper never speaks to a reaper of
// another version, and an upgrade can install the new three beside the running ones.
const HelperProtocol = 1

// HostLibexecDir is where the host installs the versioned helper and reaper.
const HostLibexecDir = "/usr/local/libexec/legion"

// HostHelperPath is the installed helper of this protocol.
func HostHelperPath() string {
	return HostLibexecDir + "/legion-toolwrap-p" + strconv.Itoa(HelperProtocol)
}

// HostReaperPath is the installed reaper of this protocol.
func HostReaperPath() string {
	return HostLibexecDir + "/legion-toolreap-p" + strconv.Itoa(HelperProtocol)
}
