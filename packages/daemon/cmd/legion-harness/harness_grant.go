package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func (f harnessFlags) flagGrants() (map[event.Actor][]string, error) {
	if len(f.callerGrants) != 0 && len(f.callerFlags) == 0 {
		return nil, errors.New("--caller-acts-for names a --caller; give acts_for in harness.gateway.callers for a caller the file names")
	}
	grants := make(map[event.Actor][]string, len(f.callerGrants))
	for _, text := range f.callerGrants {
		actorText, pattern, _ := strings.Cut(text, "=")
		if actorText == "" || pattern == "" {
			return nil, errors.New("--caller-acts-for needs ACTOR=PATTERN")
		}
		actor, err := parseHarnessActor("--caller-acts-for", actorText)
		if err != nil {
			return nil, err
		}
		grants[actor] = append(grants[actor], pattern)
	}
	return grants, nil
}

func (f harnessFlags) unmatchedGrant(callers []access.Caller) error {
	for _, text := range f.callerGrants {
		actorText, _, _ := strings.Cut(text, "=")
		if !slices.ContainsFunc(callers, func(c access.Caller) bool { return c.Actor.String() == actorText }) {
			return fmt.Errorf("--caller-acts-for %q names no --caller", actorText)
		}
	}
	return nil
}

func listenerGrant(actor event.Actor, patterns []string) (access.Grant, error) {
	if len(patterns) == 0 {
		return access.Grant{}, nil
	}
	grant := access.Grant{Endpoint: access.EndpointListener, Actors: patterns}
	return grant, grant.Check(actor)
}
