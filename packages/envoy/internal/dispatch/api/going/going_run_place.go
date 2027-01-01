package going

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
		case at > 0 && segments[at-1] == "projects" && core.ProjectKeyPattern.MatchString(segment):
			sources.add(sourceProject, segment)
		}
	}
	values, _ := url.ParseQuery(query)
	for _, key := range values["project"] {
		if core.ProjectKeyPattern.MatchString(key) {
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
// is lost, as the issue that stood under it may stand in a project its person cannot read. A place
// in a project that does not exist is dropped as a hidden one is, so that its answer tells neither.
func (s *Server) HideLostPlaces(ctx context.Context, reader model.Actor, places ...**goingrun.Context) error {
	return hideLostPlaces(ctx, s.Deps.Store.Pool, places, func(wanted goingSources) (goingSources, error) {
		return s.HiddenSources(ctx, reader, wanted)
	})
}

// HideLostPlacesSeenBy is HideLostPlaces for a request whose viewer is resolved already. It
// judges no session.
func (s *Server) HideLostPlacesSeenBy(ctx context.Context, reader model.Actor, viewer model.Viewer, places ...**goingrun.Context) error {
	return hideLostPlaces(ctx, s.Deps.Store.Pool, places, func(wanted goingSources) (goingSources, error) {
		return hiddenRows(ctx, s.Deps.Store.Pool, reader, viewer, wanted)
	})
}

func (s *Server) hideLostStartPlace(ctx context.Context, reader model.Actor, place **goingrun.Context) error {
	if *place == nil {
		return nil
	}
	named := goingPlaceSources(*place)
	delete(named, goingSource{sourceProject, (*place).Project})
	delete(named, goingSource{sourcePlace, (*place).Issue})
	if len(named) == 0 {
		return nil
	}
	hidden, err := s.HiddenSources(ctx, reader, named)
	if err != nil {
		return err
	}
	absent, err := absentPlaceProjects(ctx, s.Deps.Store.Pool, named)
	if err != nil {
		return err
	}
	for source := range named {
		if hidden[source] || absent[placeProjectOf(source)] {
			if about := *place; about.Project != "" || about.Issue != "" {
				*place = &goingrun.Context{Project: about.Project, Issue: about.Issue}
			} else {
				*place = nil
			}
			return nil
		}
	}
	return nil
}

func hideLostPlaces(ctx context.Context, q core.Queryer, places []**goingrun.Context, hiddenOf func(goingSources) (goingSources, error)) error {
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
	absent, err := absentPlaceProjects(ctx, q, wanted)
	if err != nil {
		return err
	}
	for _, place := range places {
		for source := range goingPlaceSources(*place) {
			if hidden[source] || absent[placeProjectOf(source)] {
				*place = nil
				break
			}
		}
	}
	return nil
}

func placeProjectOf(source goingSource) string {
	switch source.kind {
	case sourceProject:
		return source.id
	case sourcePlace:
		project, _, _ := strings.Cut(source.id, "-")
		return project
	}
	return ""
}

func absentPlaceProjects(ctx context.Context, q core.Queryer, wanted goingSources) (map[string]bool, error) {
	var keys []string
	for source := range wanted {
		if project := placeProjectOf(source); project != "" {
			keys = append(keys, project)
		}
	}
	absent := make(map[string]bool)
	if len(keys) == 0 {
		return absent, nil
	}
	rows, err := q.Query(ctx, `select k.key from unnest($1::text[]) as k(key) where not exists (select from projects p where p.key = k.key)`, keys)
	if err != nil {
		return nil, fmt.Errorf("read which projects of the places exist: %w", err)
	}
	keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which projects of the places exist: %w", err)
	}
	for _, key := range keys {
		absent[key] = true
	}
	return absent, nil
}
