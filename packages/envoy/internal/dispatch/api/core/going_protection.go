package core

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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type GoingCopyProtection struct {
	Projects []string
	agents   []string
	required bool
	parties  []string
	unfilled []displaymodel.SearchProtection
}

func (p *GoingCopyProtection) Add(source displaymodel.SearchProtection) {
	if source.Unfilled || Deref(source.Project) == "" && source.Owner == nil {
		p.unfilled = append(p.unfilled, source)
		return
	}
	if Deref(source.Project) != "" {
		p.Projects = append(p.Projects, *source.Project)
	} else {
		p.addParties(source.Parties)
	}
	p.Projects = append(p.Projects, source.TargetProjectKeys...)
	if source.TargetOwnerRequired {
		p.addParties(source.TargetParties)
	}
}

func (p *GoingCopyProtection) Join(other *GoingCopyProtection) {
	p.Projects = append(p.Projects, other.Projects...)
	p.agents = append(p.agents, other.agents...)
	p.unfilled = append(p.unfilled, other.unfilled...)
	if other.required {
		p.addParties(other.parties)
	}
}

func (p *GoingCopyProtection) addParties(parties []string) {
	if !p.required {
		p.parties = slices.Clone(parties)
		p.required = true
		return
	}
	p.parties = slices.DeleteFunc(p.parties, func(party string) bool { return !slices.Contains(parties, party) })
}

func (p *GoingCopyProtection) AddAgent(agent contracts.DispatchWorkflowActor) {
	if agent.Kind == "session" {
		p.Projects = append(p.Projects, agent.Projects()...)
		p.agents = append(p.agents, agent.Sessions()...)
	}
}

func (p *GoingCopyProtection) AddClaimant(claimant model.Actor) { p.AddAgent(workflowActor(claimant)) }

// ClaimantSessions are the sessions by which claimant names an agent, and none where a person claims.
func ClaimantSessions(claimant model.Actor) []string {
	if claimant.Kind != "session" {
		return nil
	}
	return workflowActor(claimant).Sessions()
}

func (p *GoingCopyProtection) addAgents(answer []byte) error {
	agents, err := contracts.FindDispatchAgents(answer)
	for _, agent := range agents.Named() {
		p.AddAgent(agent)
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
	return "the run kept no copy, because Dispatch has not stored yet who may read " + strings.Join(names, ", ") + "; try again"
}

var reservedSources = map[string]string{
	store.EveryProjectTarget: "the words of a pull request",
	store.NobodyTarget:       "the words of an item that is not stored",
}

type goingSourcesFilledKey struct{}

func goingSourcesFilled(ctx context.Context) bool {
	filled, _ := ctx.Value(goingSourcesFilledKey{}).(bool)
	return filled
}

// FillGoingSources gives the sources of protection that have no keys yet the keys that their rows get. A caller runs it
// outside its transaction and once for each save. A source that could not be filled stays, and KeepGoingCopyProtection
// takes it, under the context that this returns, as the words of an item that anyone may be kept from.
func (s *Server) FillGoingSources(ctx context.Context, protection *GoingCopyProtection) (context.Context, error) {
	filled, err := s.fillSources(ctx, protection.unfilled)
	if err != nil {
		return ctx, err
	}
	protection.unfilled = nil
	for _, source := range filled {
		protection.Add(source)
	}
	return context.WithValue(ctx, goingSourcesFilledKey{}, true), nil
}

func (s *Server) fillSources(ctx context.Context, sources []displaymodel.SearchProtection) ([]displaymodel.SearchProtection, error) {
	filled, err := s.Deps.Store.FillSources(asof.WithoutCut(ctx), sources)
	if err != nil && filled == nil {
		return nil, err
	}
	if err != nil {
		s.Log().WarnContext(ctx, "dispatch going: some sources of a copy have no keys yet", "error", err)
	}
	return filled, nil
}

func (s *Server) withGoingSources(ctx context.Context, keep func(context.Context) error) error {
	err := keep(ctx)
	var refused *goingUnfilledSources
	if !errors.As(err, &refused) {
		return err
	}
	if _, err := s.fillSources(ctx, refused.sources); err != nil {
		return err
	}
	return keep(context.WithValue(ctx, goingSourcesFilledKey{}, true))
}

const (
	keepGoingRunProtection = `update going_runs set ` + goingCopiedAssignments + `
		where id=$1::uuid returning id::text`
	KeepGoingRequestProtection = `update going_requests set ` + goingCopiedAssignments + `
		where id=$1::uuid returning id::text`
)

func KeepGoingCopyProtection(ctx context.Context, q store.Queryer, statement, id string, protection GoingCopyProtection) error {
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

func (p *GoingCopyProtection) existingProjects(ctx context.Context, q store.Queryer) ([]string, error) {
	if len(p.unfilled) != 0 && !goingSourcesFilled(ctx) {
		return nil, &goingUnfilledSources{sources: p.unfilled}
	}
	if len(p.Projects)+len(p.agents)+len(p.unfilled) == 0 {
		return nil, nil
	}
	var projects []string
	if err := store.AsOwnerIn(ctx, q, store.OwnerFindsCopiedProjects, func(q store.Queryer) error {
		return q.QueryRow(ctx, copiedProjectsQuery, p.Projects, p.agents).Scan(&projects)
	}); err != nil {
		return nil, fmt.Errorf("find the projects of a run's copy: %w", err)
	}
	var reserved []string
	refused := goingUnfilledSources{sources: p.unfilled}
	if len(p.unfilled) != 0 {
		reserved = append(reserved, store.EveryProjectTarget)
	}
	for _, key := range []string{store.EveryProjectTarget, store.NobodyTarget} {
		if slices.Contains(p.Projects, key) {
			if !slices.Contains(reserved, key) {
				reserved = append(reserved, key)
			}
			refused.sources = append(refused.sources, displaymodel.SearchProtection{Table: reservedSources[key], Unfilled: true})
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

func keepGoingPlanProtection(ctx context.Context, q store.Queryer, run string, plan int, protection GoingCopyProtection) error {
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
