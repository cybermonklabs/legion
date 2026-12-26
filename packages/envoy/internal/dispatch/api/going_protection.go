package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type goingCopyProtection struct {
	projects []string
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

// goingUnfilledSources refuses to keep a copy of words whose protection is not stored yet. A later try can keep it.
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

func (s *server) fillGoingSources(ctx context.Context, protection *goingCopyProtection) error {
	filled, err := s.deps.Store.FillSources(ctx, protection.unfilled)
	if err != nil {
		return err
	}
	protection.unfilled = nil
	for _, source := range filled {
		protection.add(source)
	}
	return nil
}

// withGoingSources runs keep, whose transaction holds the run's row while it reads and copies words. Where keep refuses
// a source without keys, it fills the source once that transaction has ended, and runs keep once more: the store's lock
// order places every source before a run.
func (s *server) withGoingSources(ctx context.Context, keep func() error) error {
	err := keep()
	var refused *goingUnfilledSources
	if !errors.As(err, &refused) {
		return err
	}
	if _, err := s.deps.Store.FillSources(ctx, refused.sources); err != nil {
		return err
	}
	return keep()
}

const (
	keepGoingRunProtection = `update going_runs set ` + goingCopiedAssignments + `
		where id=$1::uuid returning id::text`
	keepGoingRequestProtection = `update going_requests set ` + goingCopiedAssignments + `
		where id=$1::uuid returning id::text`
)

func keepGoingCopyProtection(ctx context.Context, q store.Queryer, statement, id string, protection goingCopyProtection) error {
	if len(protection.unfilled) != 0 {
		return &goingUnfilledSources{sources: protection.unfilled}
	}
	if len(protection.projects) == 0 && !protection.required {
		return nil
	}
	var written string
	return q.QueryRow(ctx, statement, id, protection.projects, protection.required, protection.parties).Scan(&written)
}

const goingCopiedAssignments = `
	copied_project_keys = array(select distinct project from unnest(coalesce(copied_project_keys, '{}') || $2::text[]) project where project <> '' order by project),
	copied_parties = case when $3::boolean and coalesce(copied_owner_required, false)
		then array(select party from unnest(coalesce(copied_parties, '{}')) party where party = any($4::text[]) order by party)
		when $3::boolean then coalesce($4::text[], '{}') else copied_parties end,
	copied_owner_required = coalesce(copied_owner_required, false) or $3::boolean`

func keepGoingPlanProtection(ctx context.Context, q store.Queryer, run string, plan int, protection goingCopyProtection) error {
	if len(protection.unfilled) != 0 {
		return &goingUnfilledSources{sources: protection.unfilled}
	}
	if len(protection.projects) == 0 && !protection.required {
		return nil
	}
	var written int
	return q.QueryRow(ctx, `update going_plans set `+goingCopiedAssignments+`
		where run_id=$1::uuid and plan=$5 returning plan`,
		run, protection.projects, protection.required, protection.parties, plan).Scan(&written)
}
