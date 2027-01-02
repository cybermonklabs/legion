package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func (d *Deps) ResultsGitHubForAPI() *githubapp.Client {
	if d.ResultsGitHub != nil {
		return d.ResultsGitHub
	}
	return d.GitHub
}
