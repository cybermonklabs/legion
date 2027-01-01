package main

import "slices"

const httpGitHubRepositoryHow = "GitHub's REST API names a repository with two path segments, /repos/{owner}/{repo}: the one runtime value after /repos/ stands for both"

func httpGitHubRepository(medium string, segments []string) ([]string, bool) {
	if medium != "github" || len(segments) < 2 || segments[0] != "repos" || segments[1] != "{x}" {
		return nil, false
	}
	if len(segments) > 2 && segments[2] == "{x}" {
		return nil, false
	}
	return slices.Insert(slices.Clone(segments), 2, "{x}"), true
}
