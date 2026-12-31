//go:build testhooks

package apitest

import (
	"regexp"
)

var backlogMoveAlias = regexp.MustCompile(`^backlog_move_event(_[0-9]+)?$`)

func (node AnalyzedNode) IsBacklogMoveRead() bool {
	return node.RelationName == "events" && backlogMoveAlias.MatchString(node.Alias)
}
