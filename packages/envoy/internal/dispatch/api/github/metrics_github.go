package github

import (
	"time"
)

const (
	SnippetWaitRefresh = "refresh_token"
	SnippetWaitRecheck = "recheck_authority"
)

func (s *Server) TimeGitHubSnippetWait(operation string) func() {
	started := time.Now()
	return func() {
		s.GitHubSnippetWaitSeconds.Observe(time.Since(started).Seconds(), operation)
	}
}
