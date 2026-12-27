package api

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type componentsInput struct {
	Mode   string
	IDs    []string
	Reason string
}

type issueComponentsInput struct {
	Mode   *string   `json:"mode" required:"true"`
	IDs    *[]string `json:"ids"`
	Reason *string   `json:"reason"`
}

func parseIssueComponents(raw json.RawMessage) (*componentsInput, bool, error) {
	return decodeTriState(raw, func() *componentsInput {
		return &componentsInput{Mode: "inherit"}
	}, parseIssueComponentsValue)
}

func parseIssueComponentsValue(raw json.RawMessage) (*componentsInput, error) {
	var input issueComponentsInput
	if err := json.Unmarshal(raw, &input); err != nil || input.Mode == nil {
		return nil, errorf(apicode.ComponentsInput, "components must be null or an object with mode inherit, explicit, or none")
	}
	parsed := &componentsInput{Mode: strings.TrimSpace(*input.Mode)}
	switch parsed.Mode {
	case "inherit":
		return parsed, nil
	case "explicit":
		if input.IDs == nil || len(*input.IDs) == 0 {
			return nil, inputErrorf("components.ids", apicode.ComponentsInput, "components.ids must name at least one component for mode explicit")
		}
		if len(*input.IDs) > contracts.MaxIssueComponents {
			return nil, countExceededError(apicode.ComponentsInput, "components.ids", len(*input.IDs), contracts.MaxIssueComponents)
		}
		seen := make(map[string]struct{}, len(*input.IDs))
		for _, raw := range *input.IDs {
			id := strings.TrimSpace(raw)
			if !text.IsComponentID(id) {
				return nil, errorf(apicode.ComponentsInput, "%q is not a component id (a lowercase slug such as web or dispatch-server)", raw)
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			parsed.IDs = append(parsed.IDs, id)
		}
		sort.Strings(parsed.IDs)
		return parsed, nil
	case "none":
		reason := ""
		if input.Reason != nil {
			reason = strings.TrimSpace(pmdoc.LineFeeds(*input.Reason))
		}
		if reason == "" {
			return nil, inputErrorf("components.reason", apicode.ComponentsInput, "components.reason must say why the issue is not architectural for mode none")
		}
		parsed.Reason = reason
		return parsed, nil
	}
	return nil, errorf(apicode.ComponentsInput, "components.mode must be inherit, explicit, or none")
}

func writeIssueComponents(ctx context.Context, tx pgx.Tx, key, project string, input componentsInput) error {
	if err := componentsInputRefusal(ctx, tx, project, input); err != nil {
		return err
	}
	if input.Mode == "inherit" {
		_, err := tx.Exec(ctx, `delete from issue_components where issue_key = $1`, key)
		return err
	}
	var reason any
	if input.Mode == "none" {
		reason = input.Reason
	}
	if _, err := tx.Exec(ctx, `
		with cleared as (delete from issue_component_members where issue_key = $1)
		insert into issue_components (issue_key, mode, reason) values ($1, $2, $3)
		on conflict (issue_key) do update set mode = excluded.mode, reason = excluded.reason,
			created_at = excluded.created_at, updated_at = excluded.updated_at
	`, key, input.Mode, reason); err != nil {
		return err
	}
	if input.Mode == "explicit" {
		if _, err := tx.Exec(ctx, `
			insert into issue_component_members (issue_key, project_key, component_id)
			select $1, $2, unnest($3::text[])
		`, key, project, input.IDs); err != nil {
			return err
		}
	}
	return nil
}

func componentsInputRefusal(ctx context.Context, q queryer, project string, input componentsInput) error {
	if input.Mode != "explicit" {
		return nil
	}
	rows, err := q.Query(ctx, `select id, external from components where project_key = $1 and id = any($2)`, project, input.IDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	present := make(map[string]bool, len(input.IDs))
	for rows.Next() {
		var id string
		var external bool
		if err := rows.Scan(&id, &external); err != nil {
			return err
		}
		present[id] = external
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var unknown, external []string
	for _, id := range input.IDs {
		isExternal, ok := present[id]
		switch {
		case !ok:
			unknown = append(unknown, id)
		case isExternal:
			external = append(external, id)
		}
	}
	if len(unknown) > 0 {
		return errorf(apicode.ComponentsInput, "%s has no component %s in its current architecture model", project, strings.Join(unknown, ", "))
	}
	if len(external) > 0 {
		return errorf(apicode.ComponentsInput, "external components cannot be attached: %s", strings.Join(external, ", "))
	}
	return nil
}

var issueComponentsTerms = issueComponentsTermsWith(issueComponentsWalk, false)

func issueComponentsTermsWith(chain string, byteOrder bool) string {
	if !byteOrder {
		return refs.IssueComponentOwnerTerms(chain, false) + `, comp as (
		select o.key, o.owner_key, o.mode, o.reason,
		       ` + issueComponentsMemberArrays + `
		from comp_owner o
		left join issue_component_members m on m.issue_key = o.owner_key
		` + issueComponentsModelJoin + `
		group by o.key, o.owner_key, o.mode, o.reason
	)`
	}
	return refs.IssueComponentOwnerTerms(chain, true) + issueComponentsMembersByOwner
}

const issueComponentsMembersByOwner = `, comp_members as (
		select m.issue_key collate "C" as owner_key,
		       ` + issueComponentsMemberArrays + `
		from issue_component_members m
		` + issueComponentsModelJoin + `
		where m.issue_key in (select owner_key from comp_owner)
		group by 1
	), comp as (
		select o.key, o.owner_key, o.mode, o.reason, coalesce(cm.ids, '{}'::text[]) as ids, coalesce(cm.unknown, '{}'::text[]) as unknown
		from comp_owner o left join comp_members cm on cm.owner_key = o.owner_key
	)`

const issueComponentsTermsResolved = `comp_owner as (
		select r.issue_key as key, r.component_owner as owner_key, ic.mode, ic.reason
		from listed_resolved r
		join issue_components ic on ic.issue_key = r.component_owner
	)` + issueComponentsMembersByOwner

const issueComponentsMemberArrays = `coalesce(array_agg(m.component_id order by m.component_id) filter (where x.id is not null), '{}'::text[]) as ids,
		       coalesce(array_agg(m.component_id order by m.component_id) filter (where m.component_id is not null and x.id is null), '{}'::text[]) as unknown`

const issueComponentsModelJoin = `left join components x on x.project_key = m.project_key and x.id = m.component_id`

var issueComponentsWalk = `comp_chain as (
		select s.key as start, i.project_key, i.key, i.parent_key, 0 as depth
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, c.project_key, p.key, p.parent_key, c.depth + 1
		from comp_chain c join issues p on p.key = c.parent_key and ` + refs.IssueParentInProject + `
		where c.depth < ` + parentDepthCapSQL + `
	)`

var issueComponentsTermsAtCut = issueComponentsTermsAtCutWith(issueComponentsWalk, false)

func issueComponentsTermsAtCutWith(chain string, byteOrder bool) string {
	return refs.IssueComponentOwnerTerms(chain, byteOrder) + `, comp as (
		select o.key, o.owner_key, o.mode, o.reason, '{}'::text[] as ids, '{}'::text[] as unknown
		from comp_owner o
	)`
}

func issueComponentsTermsOn(chain string) string {
	return issueComponentsTermsWith(refs.IssueComponentChainOn(chain), true)
}

func issueComponentsTermsAtCutOn(chain string) string {
	return issueComponentsTermsAtCutWith(refs.IssueComponentChainOn(chain), true)
}

const issueComponentsJoin = `left join comp on comp.key = i.key`

const issueComponentsColumns = `comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown`

type componentsScan struct {
	ownerKey *string
	mode     *string
	reason   *string
	ids      []string
	unknown  []string
}

func (c *componentsScan) targets() []any {
	return []any{&c.ownerKey, &c.mode, &c.reason, &c.ids, &c.unknown}
}

func (c componentsScan) resolve(issueKey string) model.IssueComponents {
	components := model.IssueComponents{Mode: "inherit", IDs: []string{}, Unknown: []string{}}
	if c.ownerKey == nil {
		return components
	}
	components.Mode = *c.mode
	components.Reason = c.reason
	if c.ids != nil {
		components.IDs = c.ids
	}
	if c.unknown != nil {
		components.Unknown = c.unknown
	}
	if *c.ownerKey != issueKey {
		components.InheritedFrom = c.ownerKey
	}
	return components
}
