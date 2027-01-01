package issuekit

import (
	"slices"
)

// outageIssueGranted reports whether the deployment grants project's proven daemon the opening of
// that project's outage issue (DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS). The daemon's broker token
// never holds issue-create, and the controller that holds it runs on the providers whose outage
// the issue records, so the grant belongs to the outage route alone: the same daemon's create on
// either issue API holds no grant.
func (s *Server) outageIssueGranted(project string) bool {
	return slices.Contains(s.Deps.OutageIssueProjects, project)
}
