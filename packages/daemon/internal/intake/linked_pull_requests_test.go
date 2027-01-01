package intake

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
)

const (
	linkedIssue        = "ACME-5768"
	linkedIssueSubject = "notifications.dispatch.issue.ACME-5768.issue.updated"
	linkedHead         = "fix/several-pull-requests"
)

var (
	ownRepository      = ghrepo.MustParse("acme/widgets")
	otherRepository    = ghrepo.MustParse("acme/deploy")
	linkedRepositories = []ghrepo.Repository{ownRepository, otherRepository}
)

func with(fields, changes map[string]string) map[string]string {
	out := make(map[string]string, len(fields)+len(changes))
	for key, value := range fields {
		out[key] = value
	}
	for key, value := range changes {
		out[key] = value
	}
	return out
}
