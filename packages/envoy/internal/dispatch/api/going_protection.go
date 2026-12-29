package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

func (p *goingCopyProtection) join(other *goingCopyProtection) {
	p.projects = append(p.projects, other.projects...)
	p.agents = append(p.agents, other.agents...)
	p.unfilled = append(p.unfilled, other.unfilled...)
	if other.required {
		p.addParties(other.parties)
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

func (p *goingCopyProtection) addAgent(agent contracts.DispatchWorkflowActor) {
	if agent.Kind == "session" {
		p.projects = append(p.projects, agent.Projects()...)
		p.agents = append(p.agents, agent.Sessions()...)
	}
}

func (p *goingCopyProtection) addAgents(answer []byte) error {
	agents, err := contracts.FindDispatchAgents(answer)
	for _, agent := range agents.Named() {
		p.addAgent(agent)
	}
	return err
}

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

var reservedSources = map[string]string{
	store.EveryProjectTarget: "the words of a pull request",
	store.NobodyTarget:       "the words of an item that is not stored",
}

func (s *server) fillSources(ctx context.Context, sources []displaymodel.SearchProtection) ([]displaymodel.SearchProtection, error) {
	filled, err := s.deps.Store.FillSources(asof.WithoutCut(ctx), sources)
	if err != nil && filled == nil {
		return nil, fmt.Errorf("fill the sources of a copy: %w", err)
	}
	if err != nil {
		s.log().WarnContext(ctx, "dispatch: the sources of a copy did not all get their keys", "sources", len(sources), "error", err)
	}
	return filled, nil
}

func (s *server) fillGoingSources(ctx context.Context, protection *goingCopyProtection) error {
	filled, err := s.fillSources(ctx, protection.unfilled)
	if err != nil {
		return err
	}
	protection.unfilled = nil
	for _, source := range filled {
		protection.add(source)
	}
	return nil
}

func (s *server) withGoingSources(ctx context.Context, keep func(filled bool) error) error {
	err := keep(false)
	var refused *goingUnfilledSources
	if !errors.As(err, &refused) {
		return err
	}
	if err := s.fillGoingSources(ctx, &goingCopyProtection{unfilled: refused.sources}); err != nil {
		return err
	}
	return keep(true)
}

func (p *goingCopyProtection) refuseUnfilled() error {
	if len(p.unfilled) == 0 {
		return nil
	}
	return &goingUnfilledSources{sources: p.unfilled}
}

const (
	keepGoingRunProtection = `update going_runs set ` + goingCopiedAssignments + `
		where id=$1::uuid returning id::text`
	keepGoingRequestProtection = `update going_requests set ` + goingCopiedAssignments + `
		where id=$1::uuid returning id::text`
)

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

func keepGoingPlanProtection(ctx context.Context, q store.Queryer, run string, plan int, protection goingCopyProtection) error {
	projects, err := protection.existingProjects(ctx, q)
	if err != nil {
		return err
	}
	if len(projects) == 0 && !protection.required {
		return nil
	}
	var written int
	return q.QueryRow(ctx, `update going_plans set `+goingCopiedAssignments+`
		where run_id=$1::uuid and plan=$5 returning plan`,
		run, projects, protection.required, protection.parties, plan).Scan(&written)
}
