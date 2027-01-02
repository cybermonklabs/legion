package api

import (
	"slices"
	"strings"
	"sync"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
)

var transferredLegion = ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))

func servesOneOf(repos ...ghrepo.Repository) func(ghrepo.Repository) bool {
	return func(repo ghrepo.Repository) bool {
		return slices.ContainsFunc(repos, func(served ghrepo.Repository) bool { return strings.EqualFold(served.String(), repo.String()) })
	}
}

type transferGitHub struct {
	url     string
	serving string
	mu      sync.Mutex
	made    []string
}

func (g *transferGitHub) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.made)
}
