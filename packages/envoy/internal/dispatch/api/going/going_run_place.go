package going

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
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
// A place whose person can no longer read the document that holds one of its blocks, or one of
// whose blocks is not a document's block as CanonicalBlockRef writes it (a finding of a lens, say),
// keeps the rest of the page but loses its blocks and the text selected in them.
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

func hideLostPlaces(ctx context.Context, q core.Queryer, places []**goingrun.Context, hiddenOf func(goingSources) (goingSources, error)) error {
	held, err := placeBlocksHeld(ctx, q, places)
	if err != nil {
		return err
	}
	holders := func(place *goingrun.Context) goingSources {
		sources := make(goingSources)
		if place != nil {
			for _, block := range append([]string{place.Block}, place.Blocks...) {
				if holder, named := held[block]; named {
					sources[holder] = true
				}
			}
		}
		return sources
	}
	wanted := make(goingSources)
	for _, place := range places {
		maps.Copy(wanted, goingPlaceSources(*place))
		maps.Copy(wanted, holders(*place))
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
	lost := func(sources goingSources) bool {
		for source := range sources {
			if hidden[source] || absent[placeProjectOf(source)] {
				return true
			}
		}
		return false
	}
	for _, place := range places {
		switch {
		case lost(goingPlaceSources(*place)):
			*place = nil
		case lost(holders(*place)):
			kept := **place
			kept.Block, kept.Blocks, kept.Selection = "", nil, ""
			*place = &kept
		}
	}
	return nil
}

func placeBlocksHeld(ctx context.Context, q core.Queryer, places []**goingrun.Context) (map[string]goingSource, error) {
	held, documents := make(map[string]goingSource), make(map[string][]string)
	for _, place := range places {
		if *place == nil {
			continue
		}
		for _, block := range append([]string{(*place).Block}, (*place).Blocks...) {
			switch ref, ok := text.CanonicalBlockRef(block); {
			case block == "":
			case ok && ref.Item == "":
				document := text.TargetID(text.Ref{Kind: "artifact", IssueKey: ref.IssueKey, Project: ref.Project, ID: ref.ID})
				held[block] = goingSource{sourceUnknown, block}
				documents[document] = append(documents[document], block)
			default:
				held[block] = goingSource{sourceUnknown, block}
			}
		}
	}
	if len(documents) == 0 {
		return held, nil
	}
	rows, err := q.Query(ctx, `select ref_key, id::text from artifacts where ref_key = any($1::text[])`, slices.Collect(maps.Keys(documents)))
	if err != nil {
		return nil, fmt.Errorf("read the documents that hold the blocks of the places: %w", err)
	}
	var document, id string
	if _, err := pgx.ForEachRow(rows, []any{&document, &id}, func() error {
		for _, block := range documents[document] {
			held[block] = goingSource{sourceDocument, id}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the documents that hold the blocks of the places: %w", err)
	}
	return held, nil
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
