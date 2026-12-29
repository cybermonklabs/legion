package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// goingCopyProtection is what a reader needs to read words that a row copies from other rows. Sources that have no keys
// yet are in unfilled.
type goingCopyProtection struct {
	projects []string
	agents   []string
	required bool
	parties  []string
	unfilled []displaymodel.SearchProtection
}

func (p *goingCopyProtection) add(source displaymodel.SearchProtection) {
	if source.Unfilled || deref(source.Project) == "" && source.Owner == nil {
		p.unfilled = append(p.unfilled, source)
		return
	}
	if deref(source.Project) != "" {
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

// goingUnfilledSources refuses a copy while a row can be hidden and nothing says yet who may read its sources.
type goingUnfilledSources struct {
	sources []displaymodel.SearchProtection
}

func (e *goingUnfilledSources) Error() string {
	names := make([]string, len(e.sources))
	for index, source := range e.sources {
		names[index] = strings.TrimSpace(source.Table + " " + source.ID)
	}
	return "no copy was kept, because Dispatch has not stored yet who may read " + strings.Join(names, ", ") + "; try again"
}

// reservedSources says what a source is whose row has a reserved key. No project has such a key, and no fill replaces it.
var reservedSources = map[string]string{
	store.EveryProjectTarget: "the words of a pull request",
	store.NobodyTarget:       "the words of an item that is not stored",
}

// fillGoingSources gives each source without keys its keys, so that the copy gets them too. A copy keeps for good what it
// is stored with, so call this before keepGoingCopyProtection, once per write and outside its transaction. A row that
// cannot be filled now stays in unfilled, and keepGoingCopyProtection decides what that means. It fails where the route does
// not declare store.OwnerFillsCopiedSources or the sources cannot be read, since each copy would then stay closed for good.
func (s *server) fillGoingSources(ctx context.Context, protection *goingCopyProtection) error {
	// Also with nothing to fill, so that a route without store.OwnerFillsCopiedSources is refused at its first copy, and not
	// only at the first source without keys.
	filled, err := s.deps.Store.FillSources(asof.WithoutCut(ctx), protection.unfilled)
	if err != nil && filled == nil {
		return fmt.Errorf("fill the sources of a copy: %w", err)
	}
	if err != nil {
		s.log().WarnContext(ctx, "dispatch: the sources of a copy did not all get their keys", "sources", len(protection.unfilled), "error", err)
	}
	protection.unfilled = nil
	for _, source := range filled {
		protection.add(source)
	}
	return nil
}

// keepGoingCopyProtection stores what a reader of the copy needs. statement sets goingCopiedAssignments on the row id.
func keepGoingCopyProtection(ctx context.Context, q store.Queryer, statement, id string, protection goingCopyProtection) error {
	projects, err := protection.existingProjects(ctx, q)
	if err != nil {
		return err
	}
	if len(projects) == 0 && !protection.required {
		return nil
	}
	var written string
	return q.QueryRow(ctx, statement, id, projects, protection.required, protection.parties).Scan(&written)
}

// existingProjects are the projects that a reader of the copy has to see. For a source without keys that is
// store.EveryProjectTarget while everything is public, so that no write is refused. Once a row can be hidden, such a copy
// is refused: it would stay hidden from its own project after the source has its keys.
func (p *goingCopyProtection) existingProjects(ctx context.Context, q store.Queryer) ([]string, error) {
	if len(p.projects)+len(p.agents)+len(p.unfilled) == 0 {
		return nil, nil
	}
	var projects []string
	if err := store.AsOwnerIn(ctx, q, store.OwnerFindsCopiedProjects, func(q store.Queryer) error {
		return q.QueryRow(ctx, copiedProjectsQuery, p.projects, p.agents).Scan(&projects)
	}); err != nil {
		return nil, fmt.Errorf("find the projects of a copy: %w", err)
	}
	var reserved []string
	refused := goingUnfilledSources{sources: slices.Clone(p.unfilled)}
	for _, key := range []string{store.EveryProjectTarget, store.NobodyTarget} {
		if slices.Contains(p.projects, key) {
			reserved = append(reserved, key)
			refused.sources = append(refused.sources, displaymodel.SearchProtection{Table: reservedSources[key], Unfilled: true})
		} else if key == store.EveryProjectTarget && len(p.unfilled) != 0 {
			reserved = append(reserved, key)
		}
	}
	if len(reserved) == 0 {
		return projects, nil
	}
	hides, err := access.RecipientAccessRequired(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("read whether a copy can be hidden: %w", err)
	}
	if hides {
		return nil, &refused
	}
	return append(projects, reserved...), nil
}

const copiedProjectsQuery = `select coalesce(array_agg(p.key order by p.key), '{}') from public.projects p
	where p.key = any(coalesce($1::text[], '{}') || array(select s.project_key from public.agent_sessions s where s.id = any($2::text[]) and s.project_key is not null))`

const goingCopiedAssignments = `
	copied_project_keys = array(select distinct project from unnest(coalesce(copied_project_keys, '{}') || $2::text[]) project order by project),
	copied_parties = case when $3::boolean and coalesce(copied_owner_required, false)
		then array(select party from unnest(coalesce(copied_parties, '{}')) party where party = any($4::text[]) order by party)
		when $3::boolean then coalesce($4::text[], '{}') else copied_parties end,
	copied_owner_required = coalesce(copied_owner_required, false) or $3::boolean`
