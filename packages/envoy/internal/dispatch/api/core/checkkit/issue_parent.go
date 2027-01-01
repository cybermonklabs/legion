package checkkit

import (
	"context"

	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// RefuseParentTooDeep refuses a parent link that would put an issue, or the deepest issue under
func RefuseParentTooDeep(ctx context.Context, q core.Queryer, child, parent string) error {
	var above, below int
	if err := q.QueryRow(ctx, `
		with recursive up as (
			select parent_key, 1 as depth from issues where key = $1
			union all
			select i.parent_key, u.depth + 1
			from issues i join up u on i.key = u.parent_key
			where u.depth <= $3
		), down as (
			select key, 0 as depth from issues where key = $2
			union all
			select i.key, d.depth + 1
			from issues i join down d on i.parent_key = d.key
			where d.depth <= $3
		)
		select coalesce((select max(depth) from up), 0), coalesce((select max(depth) from down), 0)
	`, parent, child, core.ParentDepthCap).Scan(&above, &below); err != nil {
		return err
	}
	if above+below <= core.ParentDepthCap {
		return nil
	}
	depth := strconv.Itoa(above+below) + " links"
	if above > core.ParentDepthCap || below > core.ParentDepthCap {
		depth = "more than " + core.ParentDepthCapSQL + " links"
	}
	if child == "" {
		return core.Errorf(apicode.ParentTooDeep,
			"an issue under %s would sit %s below its root; an issue sits at most %d links below its root", parent, depth, core.ParentDepthCap)
	}
	return core.Errorf(apicode.ParentTooDeep,
		"moving %s under %s would put the deepest issue under it %s below its root; an issue sits at most %d links below its root", child, parent, depth, core.ParentDepthCap)
}
