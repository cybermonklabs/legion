package main

import "strings"

var removedGitHubFlags = map[string]string{
	"github-owner":     "--github-owner was removed: narrow the profile with --target ACCOUNT",
	"github-repo":      "--github-repo was removed: narrow the profile with --target ACCOUNT/REPOSITORY",
	"github-read-only": "--github-read-only was removed: name a read profile, such as GITHUB_READ, and narrow it with --target ACCOUNT",
	"github-token":     `--github-token was removed: a profile with "value": "token" puts one token in the variable`,
}

func removedGitHubFlag(args []string) (string, bool) {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if message, removed := removedGitHubFlags[name]; removed {
			return message, true
		}
	}
	return "", false
}
