package core

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type goingCopyProtection struct {
	projects []string
	required bool
	parties  []string
	unfilled []displaymodel.SearchProtection
}

func (p *goingCopyProtection) add(source displaymodel.SearchProtection) {
	if source.Unfilled || Deref(source.Project) == "" && source.Owner == nil {
		p.unfilled = append(p.unfilled, source)
		return
	}
	if Deref(source.Project) != "" {
		p.projects = append(p.projects, *source.Project)
	} else {
		p.addParties(source.Parties)
	}
	p.projects = append(p.projects, source.TargetProjectKeys...)
	if source.TargetOwnerRequired {
		p.addParties(source.TargetParties)
	}
}

func (p *goingCopyProtection) addParties(parties []string) {
	if !p.required {
		p.parties = slices.Clone(parties)
		p.required = true
		return
	}
	p.parties = slices.DeleteFunc(p.parties, func(party string) bool { return !slices.Contains(parties, party) })
}
