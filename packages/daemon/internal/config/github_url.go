package config

import (
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// githubURLKey is the top-level key that names the deployment's GitHub base.
const githubURLKey = "github_url"

// readGitHubURL is `github_url`: a GitHub base as workspace.ParseGitHubURL reads one, an absolute
// http or https URL naming a host and nothing after it, with its scheme and host lowercased, and
// the zero base for GitHub's own URL however it is written, so a file that writes
// https://github.com resolves to what a file that names no key does. nil is an unset key (absent,
// or null); an empty string, and every value ParseGitHubURL refuses, is refused naming the key and
// why.
func readGitHubURL(value *yaml.Node, key string) (*string, error) {
	read, err := readString(value, key)
	if err != nil || read == nil {
		return read, err
	}
	base, err := workspace.ParseGitHubURL(key, *read)
	if err != nil {
		return nil, err
	}
	return &base, nil
}
