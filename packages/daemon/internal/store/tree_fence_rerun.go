package store

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// fenceTriggersWithNoWayBackAgain answers the SQL that runs after the statements of the tree fence
// (migrations.TreeFence), in its transaction. On a fresh database no migration above the tree fence
// is recorded yet, so it makes nothing. The way back of the tree fence drops legion_tree_fence() with
// cascade, which drops every fence trigger. A migration above it that carries no way back stays
// recorded with its tables, and the roll forward never applies it again; so when the roll forward
// applies the tree fence again, this SQL makes again each fence trigger of such a migration whose
// migration is recorded, whose table exists and which is missing. It runs at the tree fence's place
// in the order, so a later migration that the roll forward applies again and that drops such a
// trigger on purpose drops it again.
func fenceTriggersWithNoWayBackAgain(kept []migrations.FenceTrigger) string {
	if len(kept) == 0 {
		return ""
	}
	rows := make([]string, 0, len(kept))
	for _, trigger := range kept {
		rows = append(rows, fmt.Sprintf("(%d::bigint, %s, %s, %s)", trigger.Version, sqlLiteral(trigger.Table), sqlLiteral(trigger.Name),
			sqlLiteral(strings.TrimSuffix(strings.TrimSpace(trigger.Statement), ";"))))
	}
	return `
do $fence_triggers_with_no_way_back$
declare
  kept record;
begin
  for kept in select * from (values
    ` + strings.Join(rows, ",\n    ") + `
  ) v(version, relation, name, statement) loop
    if exists (select from schema_version where version = kept.version)
      and to_regclass(kept.relation) is not null
      and not exists (select from pg_trigger where tgrelid = to_regclass(kept.relation) and tgname = kept.name) then
      execute kept.statement;
    end if;
  end loop;
end $fence_triggers_with_no_way_back$;
`
}

func sqlLiteral(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "''") + "'"
}
