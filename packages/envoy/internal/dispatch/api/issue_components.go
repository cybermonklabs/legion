package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// componentsInput is the decoded `components` field of an issue write. Mode "inherit" deletes
// the issue's own row (the default state); "explicit" replaces it with IDs; "none" records a
// Reason the issue is not architectural.
type componentsInput struct {
	Mode   string
	IDs    []string
	Reason string
}

// issueComponentsInput is the object the `components` field of an issue write holds: the shape
// createIssueInput and updateIssueInput both carry as json.RawMessage, so absent and explicit
// null stay apart (parseIssueComponents).
type issueComponentsInput struct {
	Mode   *string   `json:"mode" required:"true"`
	IDs    *[]string `json:"ids"`
	Reason *string   `json:"reason"`
}

// parseIssueComponents decodes the tri-state `components` field of an issue write. Absent →
// (nil, false): leave it alone. JSON null or {"mode":"inherit"} → back to inheriting.
// {"mode":"explicit","ids":[...]} needs one or more bare component ids (`web`, `daemon`);
// {"mode":"none","reason":"..."} needs a non-blank reason. Anything else → 400 COMPONENTS_INPUT.
func parseIssueComponents(raw json.RawMessage) (*componentsInput, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return &componentsInput{Mode: "inherit"}, true, nil
	}
	var input issueComponentsInput
	if err := json.Unmarshal(raw, &input); err != nil || input.Mode == nil {
		return nil, true, errorf(http.StatusBadRequest, "COMPONENTS_INPUT", "components must be null or an object with mode inherit, explicit, or none")
	}
	parsed := &componentsInput{Mode: strings.TrimSpace(*input.Mode)}
	switch parsed.Mode {
	case "inherit":
		return parsed, true, nil
	case "explicit":
		if input.IDs == nil || len(*input.IDs) == 0 {
			return nil, true, errorf(http.StatusBadRequest, "COMPONENTS_INPUT", "components.ids must name at least one component for mode explicit")
		}
		if len(*input.IDs) > contracts.MaxIssueComponents {
			return nil, true, countExceededError("COMPONENTS_INPUT", "components.ids", len(*input.IDs), contracts.MaxIssueComponents)
		}
		seen := make(map[string]struct{}, len(*input.IDs))
		for _, raw := range *input.IDs {
			id := strings.TrimSpace(raw)
			if !text.IsComponentID(id) {
				return nil, true, errorf(http.StatusBadRequest, "COMPONENTS_INPUT", "%q is not a component id (a lowercase slug such as web or dispatch-server)", raw)
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			parsed.IDs = append(parsed.IDs, id)
		}
		sort.Strings(parsed.IDs)
		return parsed, true, nil
	case "none":
		if input.Reason == nil || strings.TrimSpace(*input.Reason) == "" {
			return nil, true, errorf(http.StatusBadRequest, "COMPONENTS_INPUT", "components.reason must say why the issue is not architectural for mode none")
		}
		parsed.Reason = strings.TrimSpace(*input.Reason)
		return parsed, true, nil
	}
	return nil, true, errorf(http.StatusBadRequest, "COMPONENTS_INPUT", "components.mode must be inherit, explicit, or none")
}

// writeIssueComponents replaces the issue's own attachment row inside tx. For mode explicit
// every id must be a component of the issue's project that is not external; the 400 names each
// id that is unknown (never imported, or retired by a re-import) and each that is external.
//
// Each component the issue holds as its own is an affects tuple from the issue's node to the
// component's (R9 of the issue-tree spec), which its issue_component_members row projects, naming
// the issue's node. It answers the affects tuples the write appends and retracts, which it reads
// against the ones the issue's node states now so it states only what moved, dated at the time its
// issue_components row records, at for a write that leaves the issue inheriting, held for the
// issue's own event to cause (queueIssueRelations). A component past the store's bound
// (graphstore.MaxAddressBytes) is no node of the store, so its row names no node and no tuple is
// stated of it.
func writeIssueComponents(ctx context.Context, tx pgx.Tx, key, project string, input componentsInput, at time.Time) ([]graphstore.Tuple, error) {
	if input.Mode == "explicit" {
		rows, err := tx.Query(ctx, `select id, external from components where project_key = $1 and id = any($2)`, project, input.IDs)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		present := make(map[string]bool, len(input.IDs))
		for rows.Next() {
			var id string
			var external bool
			if err := rows.Scan(&id, &external); err != nil {
				return nil, err
			}
			present[id] = external
		}
		if err := rows.Err(); err != nil {
			return nil, err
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
			return nil, errorf(http.StatusBadRequest, "COMPONENTS_INPUT", "%s has no component %s in its current architecture model", project, strings.Join(unknown, ", "))
		}
		if len(external) > 0 {
			return nil, errorf(http.StatusBadRequest, "COMPONENTS_INPUT", "external components cannot be attached: %s", strings.Join(external, ", "))
		}
	}
	held, err := graphstore.CurrentOut(ctx, tx, graphstore.KindIssue, key, []string{graphstore.TupleAffects})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `delete from issue_components where issue_key = $1`, key); err != nil {
		return nil, err
	}
	var affects []string
	if input.Mode != "inherit" {
		var reason any
		if input.Mode == "none" {
			reason = input.Reason
		}
		if err := tx.QueryRow(ctx, `
			insert into issue_components (issue_key, mode, reason) values ($1, $2, $3) returning updated_at
		`, key, input.Mode, reason).Scan(&at); err != nil {
			return nil, err
		}
	}
	if input.Mode == "explicit" {
		marked := make([]string, 0, len(input.IDs))
		affects = make([]string, 0, len(input.IDs))
		for _, id := range input.IDs {
			if address := graphstore.ComponentAddress(project, id); graphstore.AddressFits(address) {
				marked = append(marked, id)
				affects = append(affects, address)
			}
		}
		if _, err := tx.Exec(ctx, `
			with inserted as (
				insert into issue_component_members (issue_key, project_key, component_id)
				select $1, $2, id from unnest($3::text[]) as id
				returning issue_key, component_id
			)
			insert into issue_component_member_nodes (issue_key, component_id, node_kind, node_address)
			select issue_key, component_id, $5, $1 from inserted
			where component_id = any($4::text[])
		`, key, project, input.IDs, marked, graphstore.KindIssue); err != nil {
			return nil, err
		}
	}
	return graphstore.SetChanges(held, graphstore.TupleAffects, affects, func(to string, asserted bool) graphstore.Tuple {
		return graphstore.ComponentRelation(graphstore.KindIssue, key, graphstore.TupleAffects, to, asserted, model.Actor{}, at)
	}), nil
}

// issueComponentsTerms resolve the effective attachment of every issue of `subjects`, the
// one-column term of issue keys each statement that splices these defines before them: for each
// of those issues the nearest issue of its own project on its parent chain (itself first) with an
// issue_components row of either mode, that row's members split into ids still in the project's
// component model and ids a re-import retired. The walk carries the subject's project and climbs
// only to a parent of that project, so it ends at the first ancestor of another project as at a
// root: component ids belong to one project's model, and a parent of another project passes on
// no attachment. One walk climbs every subject's chain together and one grouped
// read splits every owner's members, so a listing pays one set of joins rather than a walk and
// two subqueries per row; `comp` holds a row for each issue an ancestor chose for, and
// issueComponentsJoin leaves the columns null for an issue none chose for, as the per-row lateral
// this replaced did. The walk climbs with `union all` bounded by parentDepthCap, like
// refs.IssueRepoTerms, so it terminates even if a raced reparent ever commits a cycle: a row carries
// its depth, so no two rows of one chain are equal and `union`'s distinct step would remove
// nothing.
var issueComponentsTerms = `comp_chain as (
		select s.key as start, i.project_key, i.key, i.parent_key, 0 as depth
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, c.project_key, p.key, p.parent_key, c.depth + 1
		from comp_chain c join issues p on p.key = c.parent_key and p.project_key = c.project_key
		where c.depth < ` + parentDepthCapSQL + `
	), comp_owner as (
		select distinct on (c.start) c.start as key, c.key as owner_key, ic.mode, ic.reason
		from comp_chain c join issue_components ic on ic.issue_key = c.key
		order by c.start, c.depth
	), comp as (
		select o.key, o.owner_key, o.mode, o.reason,
		       coalesce(array_agg(m.component_id order by m.component_id) filter (where x.id is not null), '{}'::text[]) as ids,
		       coalesce(array_agg(m.component_id order by m.component_id) filter (where m.component_id is not null and x.id is null), '{}'::text[]) as unknown
		from comp_owner o
		left join issue_component_members m on m.issue_key = o.owner_key
		left join components x on x.project_key = m.project_key and x.id = m.component_id
		group by o.key, o.owner_key, o.mode, o.reason
	)`

// issueComponentsJoin attaches issueComponentsTerms' answer to the issue aliased `i` in the
// enclosing query. It yields one row per issue, all null when no ancestor chose.
const issueComponentsJoin = `left join comp on comp.key = i.key`

// issueComponentsColumns are comp's columns in the order componentsScan expects.
const issueComponentsColumns = `comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown`

// componentsScan receives issueComponentsColumns for one issue.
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

// resolve turns the scanned columns into the issue's effective attachment.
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
