package main

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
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
