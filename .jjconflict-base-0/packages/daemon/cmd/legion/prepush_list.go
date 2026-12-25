package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

var prepushRepositoriesFile = sandbox.GHConfigDir + "/" + ghconfig.PrepushRepositoriesFile

func prepushTrusted(list []string, url string) bool {
	return slices.ContainsFunc(list, func(listed string) bool { return prepushSameRepository(listed, url) })
}

func prepushSameRepository(listed, url string) bool {
	if repo := leakguard.RepoFromURL(url); repo != "" {
		return strings.EqualFold(repo, leakguard.RepoFromURL(listed))
	}
	return url == listed
}
