package store

import (
	"fmt"
	"slices"
	"strings"
)

// A partitioned application form replaces one root, not the deployment metadata
// group. Every real partition derives its rights from that root's one policy.
type partitionedAuditRights struct {
	Root                   string                  `json:"root"`
	UnpartitionedKind      string                  `json:"unpartitioned_kind"`
	PartitionedKind        string                  `json:"partitioned_kind"`
	PartitionKind          string                  `json:"partition_kind"`
	PartitionKey           string                  `json:"partition_key"`
	MinimumPartitions      int                     `json:"minimum_partitions"`
	MinimumMonthPartitions int                     `json:"minimum_month_partitions"`
	HistoryBoundPrefix     string                  `json:"history_bound_prefix"`
	DefaultBound           string                  `json:"default_bound"`
	RightsFrom             string                  `json:"rights_from"`
	RefusalTriggers        []catalogRefusalTrigger `json:"refusal_triggers"`
	Objects                []DatabaseObjectRights  `json:"objects"`
}

type catalogRelation struct {
	IsPartition    bool                    `json:"is_partition"`
	Parents        []string                `json:"parents"`
	Detaching      bool                    `json:"detaching"`
	PartitionKey   string                  `json:"partition_key"`
	Bound          string                  `json:"bound"`
	PartitionCount int                     `json:"partition_count"`
	ColumnACL      bool                    `json:"column_acl"`
	Triggers       []catalogRefusalTrigger `json:"triggers"`
}

type catalogRefusalTrigger struct {
	Name              string `json:"name"`
	Function          string `json:"function"`
	Type              int    `json:"type"`
	Enabled           string `json:"enabled"`
	Constraint        bool   `json:"constraint"`
	Deferrable        bool   `json:"deferrable"`
	InitiallyDeferred bool   `json:"initially_deferred"`
	Arguments         string `json:"arguments"`
	Columns           string `json:"columns"`
	When              bool   `json:"when"`
}

// auditForm admits either the original root alone or the complete converted
// catalog, even before a pending migration. A half conversion is not repairable
// by an old scoped grant writer. The returned names require exact ACLs now.
func (g *rightsGuard) auditForm(schema string, catalog []catalogRight, expected map[string]DatabaseObjectRights) (map[string]bool, error) {
	form := g.policy.PartitionedAudit
	var strict map[string]bool
	var root *catalogRight
	helperPresent := false
	for i := range catalog {
		object := &catalog[i]
		if object.Name == form.Root && object.Relation != nil {
			root = object
		}
		if slices.ContainsFunc(form.Objects, func(want DatabaseObjectRights) bool { return want.Name == object.Name }) {
			helperPresent = true
		}
	}
	if root == nil || root.Kind == form.UnpartitionedKind {
		if helperPresent || (root != nil && (root.Parent != "" || root.Relation.IsPartition || len(root.Relation.Parents) != 0 || root.Relation.PartitionCount != 0)) {
			return nil, fmt.Errorf("cipher rights: incomplete or mixed audit application form")
		}
		return strict, nil
	}
	if root.Kind != form.PartitionedKind || root.Parent != "" || root.Relation.IsPartition || len(root.Relation.Parents) != 0 || root.Relation.PartitionKey != form.PartitionKey {
		return nil, fmt.Errorf("cipher rights: unsupported partitioned audit application form")
	}
	originalKey := objectRightsKey(form.UnpartitionedKind, form.RightsFrom, "")
	rights, ok := expected[originalKey]
	if !ok || form.RightsFrom != form.Root {
		return nil, fmt.Errorf("cipher rights: missing canonical audit rights")
	}
	strict = make(map[string]bool, root.Relation.PartitionCount+len(form.Objects)+1)
	delete(expected, originalKey)
	rights.Kind = form.PartitionedKind
	expected[objectRightsKey(rights.Kind, rights.Name, "")] = rights
	strict[root.Name] = true
	for _, helper := range form.Objects {
		if !slices.ContainsFunc(catalog, func(actual catalogRight) bool {
			return actual.Parent == "" && actual.Kind == helper.Kind && actual.Name == helper.Name && actual.Arguments == helper.Arguments
		}) {
			return nil, fmt.Errorf("cipher rights: incomplete partitioned audit form: missing %s", helper.Identity)
		}
		expected[objectRightsKey(helper.Kind, helper.Name, helper.Arguments)] = helper
		strict[helper.Name] = true
	}
	parts, history, months, defaults := 0, 0, 0, 0
	for _, object := range catalog {
		if object.Parent != form.Root || object.Relation == nil || !object.Relation.IsPartition {
			continue
		}
		relation := object.Relation
		if object.Kind != form.PartitionKind || relation.Detaching || !slices.Equal(relation.Parents, []string{schema + "." + form.Root}) || relation.PartitionCount != 0 {
			return nil, fmt.Errorf("cipher rights: unsafe audit partition %s", object.Identity)
		}
		partitionRights := rights
		partitionRights.Kind, partitionRights.Name, partitionRights.Identity = object.Kind, object.Name, object.Identity
		expected[objectRightsKey(object.Kind, object.Name, "")] = partitionRights
		strict[object.Name] = true
		parts++
		switch {
		case relation.Bound == form.DefaultBound:
			defaults++
		case strings.HasPrefix(relation.Bound, form.HistoryBoundPrefix):
			history++
		case strings.HasPrefix(relation.Bound, "FOR VALUES FROM ("):
			months++
		default:
			return nil, fmt.Errorf("cipher rights: unsupported audit partition bound %s", object.Identity)
		}
		if err := form.checkRefusals(schema, object); err != nil {
			return nil, err
		}
	}
	if parts != root.Relation.PartitionCount || parts < form.MinimumPartitions || history != 1 || defaults != 1 || months < form.MinimumMonthPartitions {
		return nil, fmt.Errorf("cipher rights: incomplete partitioned audit form: history/month/default coverage")
	}
	if err := form.checkRefusals(schema, *root); err != nil {
		return nil, err
	}
	return strict, nil
}

func (form partitionedAuditRights) checkRefusals(schema string, object catalogRight) error {
	if object.Relation.ColumnACL {
		return fmt.Errorf("cipher rights: audit column ACL on %s", object.Identity)
	}
	if len(object.Relation.Triggers) != len(form.RefusalTriggers) {
		return fmt.Errorf("cipher rights: incomplete audit refusal triggers on %s", object.Identity)
	}
	for _, trigger := range form.RefusalTriggers {
		trigger.Function = schema + "." + trigger.Function
		if !slices.Contains(object.Relation.Triggers, trigger) {
			return fmt.Errorf("cipher rights: unsafe audit refusal trigger %s on %s", trigger.Name, object.Identity)
		}
	}
	return nil
}
