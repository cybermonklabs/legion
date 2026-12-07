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

// airlockRunner is AirlockConnection.Runner of a grant of enr. A pod enrollment always records its
// ServiceAccount subject; one that recorded none answers "".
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
