//go:build !testhooks

package api

func (s *server) newIssueOverride() (newIssueSettings, bool) { return newIssueSettings{}, false }
