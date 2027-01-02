//go:build testhooks

package lists

import "strings"

func (f v2IssueFilterSet) prefix() string {
	var parts []string
	if !f.hasFilter() {
		parts = append(parts, "plain")
	}
	for _, part := range []struct {
		set  bool
		name string
	}{{f.Ancestor, "ancestor"}, {f.Key, "key"}, {f.ChangedAfter, "changed_after"}, {f.ProjectScan, "project"}} {
		if part.set {
			parts = append(parts, part.name)
		}
	}
	return strings.Join(parts, "_")
}

func (o v2Order) name() string {
	return [...]string{"", "_status_desc", "_rank", "_rank_desc", "_created", "_created_desc", "_closed", "_closed_desc"}[o]
}

func (k v2IssueListTextKey) Name() string {
	if k.keptKeys {
		return "route_status_continued"
	}
	name := k.filters.prefix()
	if k.examined {
		return name + "_examined"
	}
	if k.everyProject {
		name += "_every_project"
	}
	if k.pinned {
		name += "_pinned"
	}
	if k.index {
		name += "_index"
	}
	if k.allStatuses {
		name += "_all_statuses"
	}
	if k.board {
		name += "_board"
	}
	if k.stored {
		name += "_stored"
	}
	if k.drops {
		name += "_drops"
	}
	if k.counted {
		name += "_counted"
	}
	if k.routed {
		name += "_routed"
	}
	switch {
	case k.continued:
		for _, part := range []struct {
			set  bool
			name string
		}{{k.terms.Priority, "_priority"}, {k.terms.Advances, "_advances"}, {k.routes, "_routes"}} {
			if part.set {
				name += part.name
			}
		}
		name += "_continued"
	case k.routes:
		name += "_routes"
	case k.count:
		name += "_count"
	case !k.filters.hasFilter():
		name += "_keys"
	default:
		name += "_paged"
	}
	name += k.order.name()
	if k.behind {
		name += "_behind"
	}
	return name
}
