package requests

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// The runners of an airlock connection that are no pod's ServiceAccount name
// (AirlockConnection.Runner).
const (
	RunnerMachine = "machine"
	RunnerMinted  = "minted"
)

// airlockRunner is the runner of a connection of a grant of enr (AirlockConnection.Runner): the
// name of a pod's ServiceAccount, read from the subject the pod's own token proved, and
// RunnerMachine for a session, the one other kind of enrollment. A pod enrollment always records
// its ServiceAccount subject; one that recorded none answers "".
func airlockRunner(enr enrollmentRow) string {
	if enr.Kind != "pod" {
		return RunnerMachine
	}
	if enr.Subject == nil {
		return ""
	}
	rest, account := strings.CutPrefix(*enr.Subject, oauthwire.AccountSubjectPrefix)
	_, name, named := strings.Cut(rest, ":")
	if !account || !named {
		return ""
	}
	return name
}
