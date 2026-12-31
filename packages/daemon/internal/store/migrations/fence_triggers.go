package migrations

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// TreeFence is 20261222035058_tree_fence. Its way back drops legion_tree_fence() with cascade, which
// drops every fence trigger, also those on the tables of a later migration that carries no way back.
const TreeFence = 20261222035058

// FenceTrigger is a fence trigger that a migration above TreeFence that carries no way back makes.
type FenceTrigger struct {
	Version   int
	Table     string
	Name      string
	Statement string
}

var (
	fenceTriggerMade = regexp.MustCompile(`(?is)\bcreate\s+trigger\s+(\w+)\s[^;]*?\bon\s+(\w+)\s+for\s+each\s+(?:row|statement)\s+execute\s+(?:function|procedure)\s+legion_tree_fence\s*\([^;]*?\)\s*;`)
	triggerDropped   = regexp.MustCompile(`(?is)\bdrop\s+trigger\s+(?:if\s+exists\s+)?(\w+)\s+on\s+(\w+)\b`)
)

// FenceTriggersWithNoWayBack answers, in migration order, each fence trigger that a migration above
// TreeFence that carries no way back makes with a literal create trigger statement
// (FenceTriggersMadeBy), and that no later such migration drops. A rollback below TreeFence keeps
// these migrations recorded and their tables, and drops these triggers; the roll forward applies
// none of these migrations again.
func FenceTriggersWithNoWayBack(all []Migration) []FenceTrigger {
	var made []FenceTrigger
	for _, migration := range all {
		if migration.Version <= TreeFence {
			continue
		}
		if _, err := wayBackOf(migration); !errors.Is(err, ErrNoWayBack) {
			continue
		}
		for _, dropped := range triggerDropped.FindAllStringSubmatch(withoutCommentLines(migration.SQL), -1) {
			made = slices.DeleteFunc(made, func(trigger FenceTrigger) bool {
				return strings.EqualFold(trigger.Name, dropped[1]) && strings.EqualFold(trigger.Table, dropped[2])
			})
		}
		made = append(made, FenceTriggersMadeBy(migration)...)
	}
	return made
}

// FenceTriggersMadeBy answers the fence triggers that the literal create trigger statements of
// migration make, outside its comment lines.
func FenceTriggersMadeBy(migration Migration) []FenceTrigger {
	var made []FenceTrigger
	for _, statement := range fenceTriggerMade.FindAllStringSubmatch(withoutCommentLines(migration.SQL), -1) {
		made = append(made, FenceTrigger{Version: migration.Version, Table: statement[2], Name: statement[1], Statement: statement[0]})
	}
	return made
}

// withoutCommentLines answers sql without its whole-line comments, so that a header that quotes a
// statement does not read as one.
func withoutCommentLines(sql string) string {
	var out strings.Builder
	for line := range strings.SplitSeq(sql, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String()
}
