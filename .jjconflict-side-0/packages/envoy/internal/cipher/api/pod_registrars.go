package api

import "slices"

type PodRegistrar struct {
	Registrar string
	Pod       string
}

type PodRegistrars map[PodRegistrar]struct{}

func (p PodRegistrars) Lists(registrar, pod string) bool {
	_, listed := p[PodRegistrar{Registrar: registrar, Pod: pod}]
	return listed
}

func (p PodRegistrars) Registrars() []string {
	registrars := make([]string, 0, len(p))
	for pair := range p {
		registrars = append(registrars, pair.Registrar)
	}
	slices.Sort(registrars)
	return slices.Compact(registrars)
}
