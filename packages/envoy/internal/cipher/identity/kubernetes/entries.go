package kubernetes

import (
	"regexp"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
)

var podNameShape = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

func PodNameForm(name string) bool { return len(name) <= 253 && podNameShape.MatchString(name) }

type AccountEntry struct {
	Account        string
	Project        string
	Person         string
	Job            exchange.JobProjects
	Session        exchange.FixedSessions
	IssueCreatePod string
	Issuers        []string
}

type ReadEntry struct {
	Account string
	Service string
	Session string
	Issuers []string
}
