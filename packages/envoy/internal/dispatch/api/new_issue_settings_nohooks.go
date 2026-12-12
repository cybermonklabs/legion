//go:build !testhooks

package api

// newIssueOverride answers none: the production build has no new-issue test hook to set the two
// settings, so the read answers what the deployment configured.
func (s *server) newIssueOverride() (newIssueSettings, bool) { return newIssueSettings{}, false }
