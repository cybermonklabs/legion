package githubrate

import (
	"os"
	"strconv"
)

// ProcessName is this process as a github_rate message's process and a rate-limit hold's set_by
// name it: the host name (a pod's name in Kubernetes) and the pid, <host>/<pid>, unknown-host where
// the host name cannot be read. The two must name the same process the same way.
func ProcessName() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown-host"
	}
	return host + "/" + strconv.Itoa(os.Getpid())
}
