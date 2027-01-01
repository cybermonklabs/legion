package kubernetes

import (
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var podNameShape = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

func PodNameForm(name string) bool { return len(name) <= 253 && podNameShape.MatchString(name) }

func accountSubjectForm(subject string) bool {
	_, name, _ := strings.Cut(strings.TrimPrefix(subject, oauthwire.AccountSubjectPrefix), ":")
	return oauthwire.AccountSubject.MatchString(subject) && PodNameForm(name)
}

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
