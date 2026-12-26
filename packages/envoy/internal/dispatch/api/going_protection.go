package api

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type goingCopyProtection struct {
	projects []string
	required bool
	parties  []string
}

func (p *goingCopyProtection) add(source displaymodel.SearchProtection) {
	if source.Project != nil && *source.Project != "" {
		p.projects = append(p.projects, *source.Project)
	} else if source.Owner != nil {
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

const (
	keepGoingRunProtection = `update going_runs set ` + goingCopiedAssignments + `
		where id=$1::uuid returning id::text`
	keepGoingRequestProtection = `update going_requests set ` + goingCopiedAssignments + `
		where id=$1::uuid returning id::text`
	keepCheckResultProtection = `update check_results set ` + goingCopiedAssignments + `
		where id=$1::uuid returning id::text`
)

func keepGoingCopyProtection(ctx context.Context, q store.Queryer, statement, id string, protection goingCopyProtection) error {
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
	if len(protection.projects) == 0 && !protection.required {
		return nil
	}
	var written int
	return q.QueryRow(ctx, `update going_plans set `+goingCopiedAssignments+`
		where run_id=$1::uuid and plan=$5 returning plan`,
		run, protection.projects, protection.required, protection.parties, plan).Scan(&written)
}
