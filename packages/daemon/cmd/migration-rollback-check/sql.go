//go:build cgo

package main

import (
	"fmt"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type relation struct {
	schema string
	table  string
}

type column struct {
	relation
	name string
}

func (c column) String() string {
	return fmt.Sprintf("%s.%s.%s", c.schema, c.table, c.name)
}

type columnChange struct {
	column   column
	renameTo string
}

func (change columnChange) description() string {
	if change.renameTo != "" {
		return fmt.Sprintf("renames %s to %q", change.column, change.renameTo)
	}
	return fmt.Sprintf("drops %s", change.column)
}

func tableOf(node *pgquery.RangeVar) relation {
	schema := node.GetSchemaname()
	if schema == "" {
		schema = "public"
	}
	return relation{schema: schema, table: node.GetRelname()}
}

func changesInMigration(sql string) ([]columnChange, error) {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	var changes []columnChange
	for _, statement := range parsed.GetStmts() {
		node := statement.GetStmt()
		if alter := node.GetAlterTableStmt(); alter != nil {
			for _, command := range alter.GetCmds() {
				drop := command.GetAlterTableCmd()
				if drop.GetSubtype() == pgquery.AlterTableType_AT_DropColumn {
					changes = append(changes, columnChange{column: column{tableOf(alter.GetRelation()), drop.GetName()}})
				}
			}
		}
		if rename := node.GetRenameStmt(); rename.GetRenameType() == pgquery.ObjectType_OBJECT_COLUMN {
			changes = append(changes, columnChange{
				column:   column{tableOf(rename.GetRelation()), rename.GetSubname()},
				renameTo: rename.GetNewname(),
			})
		}
	}
	return changes, nil
}

func walkSQL(message protoreflect.Message, visit func(protoreflect.ProtoMessage)) {
	visit(message.Interface())
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := range list.Len() {
				walkSQL(list.Get(i).Message(), visit)
			}
		} else {
			walkSQL(value.Message(), visit)
		}
		return true
	})
}

func queryReads(node *pgquery.Node, targets []columnChange) []column {
	aliases := map[relation]map[string]bool{}
	var refs []*pgquery.ColumnRef
	walkSQL(node.ProtoReflect(), func(message protoreflect.ProtoMessage) {
		switch item := message.(type) {
		case *pgquery.RangeVar:
			table := tableOf(item)
			alias := item.GetAlias().GetAliasname()
			if alias == "" {
				alias = table.table
			}
			if aliases[table] == nil {
				aliases[table] = map[string]bool{}
			}
			aliases[table][alias] = true
		case *pgquery.ColumnRef:
			refs = append(refs, item)
		}
	})
	var reads []column
	for _, change := range targets {
		c := change.column
		for _, ref := range refs {
			if readsColumn(ref, c, aliases[c.relation]) {
				reads = append(reads, c)
				break
			}
		}
	}
	return reads
}

func readsColumn(ref *pgquery.ColumnRef, c column, aliases map[string]bool) bool {
	if len(aliases) == 0 {
		return false
	}
	fields := ref.GetFields()
	name := fields[len(fields)-1]
	if name.GetAStar() == nil && name.GetString_().GetSval() != c.name {
		return false
	}
	switch len(fields) {
	case 1:
		return true
	case 2:
		return aliases[fields[0].GetString_().GetSval()]
	case 3:
		return fields[0].GetString_().GetSval() == c.schema && aliases[fields[1].GetString_().GetSval()]
	}
	return false
}
