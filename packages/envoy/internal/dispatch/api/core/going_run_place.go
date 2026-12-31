package core

import (
	"context"
	"maps"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func goingPlaceSources(place *goingrun.Context) goingSources {
	sources := make(goingSources)
	if place == nil {
		return sources
	}
	sources.add(sourceProject, place.Project)
	sources.add(sourcePlace, place.Issue)
	sources.add(sourceSession, place.Session)
	path, query, _ := strings.Cut(place.Path, "?")
	segments := strings.Split(path, "/")
	for at, segment := range segments {
		if unescaped, err := url.PathUnescape(segment); err == nil {
			segment = unescaped
		}
		switch {
		case text.IsIssueKey(segment):
			sources.add(sourcePlace, segment)
		case text.IsSessionID(segment):
			sources.add(sourceSession, segment)
		case at > 0 && segments[at-1] == "projects" && ProjectKeyPattern.MatchString(segment):
			sources.add(sourceProject, segment)
		}
	}
	values, _ := url.ParseQuery(query)
	for _, key := range values["project"] {
		if ProjectKeyPattern.MatchString(key) {
			sources.add(sourceProject, key)
		}
	}
	for _, key := range values["issue"] {
		if text.IsIssueKey(key) {
			sources.add(sourcePlace, key)
		}
	}
	return sources
}

// HideLostPlaces sets each place to nil whose person can no longer read something it names: its
// issue, its project, its session, or an issue, project or session that its page's path names.
// A place is a source of its run, so no route names one that its person lost. An issue key that
// no issue holds is judged by the project its prefix names, so a place may name an issue not yet
// created; a key that an issue held once (below its project's next number) and no issue holds now
// is lost, as the issue that stood under it may stand in a project its person cannot read.
func (s *Server) HideLostPlaces(ctx context.Context, reader model.Actor, places ...**goingrun.Context) error {
	return hideLostPlaces(places, func(wanted goingSources) (goingSources, error) {
		return s.HiddenSources(ctx, reader, wanted)
	})
}

// HideLostPlacesSeenBy is HideLostPlaces for a request whose viewer is resolved already. It
// judges no session.
func (s *Server) HideLostPlacesSeenBy(ctx context.Context, reader model.Actor, viewer model.Viewer, places ...**goingrun.Context) error {
	return hideLostPlaces(places, func(wanted goingSources) (goingSources, error) {
		return hiddenRows(ctx, s.Deps.Store.Pool, reader, viewer, wanted)
	})
}

func hideLostPlaces(places []**goingrun.Context, hiddenOf func(goingSources) (goingSources, error)) error {
	wanted := make(goingSources)
	for _, place := range places {
		maps.Copy(wanted, goingPlaceSources(*place))
	}
	if len(wanted) == 0 {
		return nil
	}
	hidden, err := hiddenOf(wanted)
	if err != nil {
		return err
	}
	for _, place := range places {
		for source := range goingPlaceSources(*place) {
			if hidden[source] {
				*place = nil
				break
			}
		}
	}
	return nil
}
