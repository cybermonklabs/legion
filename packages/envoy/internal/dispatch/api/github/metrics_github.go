package github

import (
	"time"
)

func (s *Server) TimeGitHubSnippetWait(operation string) func() {
	started := time.Now()
	return func() {
		s.GitHubSnippetWaitSeconds.Observe(time.Since(started).Seconds(), operation)
	}
}
