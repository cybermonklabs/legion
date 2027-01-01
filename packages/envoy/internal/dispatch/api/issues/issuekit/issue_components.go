package issuekit

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type IssueComponentsInput struct {
	Mode   *string   `json:"mode" required:"true"`
	IDs    *[]string `json:"ids"`
	Reason *string   `json:"reason"`
}

func parseIssueComponents(raw json.RawMessage) (*core.ComponentsInput, bool, error) {
	return apiform.TriState(raw, func() *core.ComponentsInput {
		return &core.ComponentsInput{Mode: "inherit"}
	}, parseIssueComponentsValue)
}

func parseIssueComponentsValue(raw json.RawMessage) (*core.ComponentsInput, error) {
	var input IssueComponentsInput
	if err := json.Unmarshal(raw, &input); err != nil || input.Mode == nil {
		return nil, core.Errorf(apicode.ComponentsInput, "components must be null or an object with mode inherit, explicit, or none")
	}
	parsed := &core.ComponentsInput{Mode: strings.TrimSpace(*input.Mode)}
	switch parsed.Mode {
	case "inherit":
		return parsed, nil
	case "explicit":
		if input.IDs == nil || len(*input.IDs) == 0 {
			return nil, core.InputErrorf("components.ids", apicode.ComponentsInput, "components.ids must name at least one component for mode explicit")
		}
		if len(*input.IDs) > contracts.MaxIssueComponents {
			return nil, apiform.CountExceeded(apicode.ComponentsInput, "components.ids", len(*input.IDs), contracts.MaxIssueComponents)
		}
		seen := make(map[string]struct{}, len(*input.IDs))
		for _, raw := range *input.IDs {
			id := strings.TrimSpace(raw)
			if !text.IsComponentID(id) {
				return nil, core.Errorf(apicode.ComponentsInput, "%q is not a component id (a lowercase slug such as web or dispatch-server)", raw)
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
			reason = strings.TrimSpace(lineending.ToLF(*input.Reason))
		}
		if reason == "" {
			return nil, core.InputErrorf("components.reason", apicode.ComponentsInput, "components.reason must say why the issue is not architectural for mode none")
		}
		parsed.Reason = reason
		return parsed, nil
	}
	return nil, core.Errorf(apicode.ComponentsInput, "components.mode must be inherit, explicit, or none")
}

func writeIssueComponents(ctx context.Context, tx pgx.Tx, key, project string, input core.ComponentsInput) error {
	if err := ComponentsInputRefusal(ctx, tx, project, input); err != nil {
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

func ComponentsInputRefusal(ctx context.Context, q core.Queryer, project string, input core.ComponentsInput) error {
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
		return core.Errorf(apicode.ComponentsInput, "%s has no component %s in its current architecture model", project, strings.Join(unknown, ", "))
	}
	if len(external) > 0 {
		return core.Errorf(apicode.ComponentsInput, "external components cannot be attached: %s", strings.Join(external, ", "))
	}
	return nil
}

var IssueComponentsTermsAtCut = IssueComponentsTermsAtCutOver(refs.IssueComponentOwnerTerms(core.IssueComponentsWalk))

func IssueComponentsTermsAtCutOver(owners string) string {
	return owners + `, comp as (
		select o.key, o.owner_key, o.mode, o.reason, '{}'::text[] as ids, '{}'::text[] as unknown
		from comp_owner o
	)`
}

// IssueComponentsTermsAtCutOn are the component terms of a list at a past time, over the parent chain
// that the statement walked.
func IssueComponentsTermsAtCutOn(chain string) string {
	return IssueComponentsTermsAtCutOver(refs.IssueComponentOwnerTermsByKey(refs.IssueComponentChainOn(chain)))
}

const IssueComponentsColumns = `comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown`

type ComponentsScan struct {
	OwnerKey *string  `json:"-" dispatch:"private"`
	Mode     *string  `json:"-" dispatch:"private"`
	Reason   *string  `json:"-" dispatch:"private"`
	Ids      []string `json:"-" dispatch:"private"`
	Unknown  []string `json:"-" dispatch:"private"`
}

func (c *ComponentsScan) Targets() []any {
	return []any{&c.OwnerKey, &c.Mode, &c.Reason, &c.Ids, &c.Unknown}
}

func (c ComponentsScan) Resolve(issueKey string) model.IssueComponents {
	components := model.IssueComponents{Mode: "inherit", IDs: []string{}, Unknown: []string{}}
	if c.OwnerKey == nil {
		return components
	}
	components.Mode = *c.Mode
	components.Reason = c.Reason
	if c.Ids != nil {
		components.IDs = c.Ids
	}
	if c.Unknown != nil {
		components.Unknown = c.Unknown
	}
	if *c.OwnerKey != issueKey {
		components.InheritedFrom = c.OwnerKey
	}
	return components
}
