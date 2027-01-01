package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type tableUse struct {
	name    string
	role    string
	how     string
	catalog bool
}

type statementUses struct {
	uses  []tableUse
	kinds []string
}

func sqlUses(query string) (statementUses, error) {
	tree, err := pgquery.Parse(query)
	if err != nil {
		return statementUses{}, err
	}
	var out statementUses
	for _, raw := range tree.Stmts {
		if raw.Stmt == nil {
			continue
		}
		uses, kind := rawStatementUses(raw)
		out.uses = append(out.uses, uses...)
		out.kinds = append(out.kinds, kind)
	}
	out.uses = distinctUses(out.uses)
	return out, nil
}

func rawStatementUses(raw *pgquery.RawStmt) ([]tableUse, string) {
	a := &accessWalk{}
	stmt := nodeMessage(raw.Stmt.ProtoReflect())
	if stmt == nil {
		return nil, ""
	}
	a.walk(stmt, nil, "read", nil)
	return a.uses, string(stmt.Descriptor().Name())
}

func nodeMessage(m protoreflect.Message) protoreflect.Message {
	if m.Descriptor().Name() != "Node" {
		return m
	}
	var inner protoreflect.Message
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if f.Kind() == protoreflect.MessageKind {
			inner = v.Message()
		}
		return false
	})
	return inner
}

func distinctUses(uses []tableUse) []tableUse {
	seen := map[[2]string]bool{}
	var out []tableUse
	for _, u := range uses {
		key := [2]string{u.role, u.name}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, u)
	}
	slices.SortStableFunc(out, func(a, b tableUse) int {
		return strings.Compare(a.role+" "+a.name, b.role+" "+b.name)
	})
	return out
}

type accessWalk struct {
	uses []tableUse
}

func (a *accessWalk) add(name, role string, path []string, catalog bool) {
	how := "PostgreSQL parse tree: " + strings.Join(path, " > ")
	if bare, ok := sqlPublicTable(name); ok {
		how += fmt.Sprintf(" (written %s, the table %s: an unqualified name resolves in schema public)", name, bare)
		name = bare
	}
	a.uses = append(a.uses, tableUse{name: name, role: role, how: how, catalog: catalog})
}

func (a *accessWalk) addRelation(rv *pgquery.RangeVar, role string, path []string) {
	a.add(rangeVarName(rv), role, path, sqlCatalogRelation(rv.Schemaname, rv.Relname))
}

func sqlPublicTable(name string) (string, bool) {
	bare, ok := strings.CutPrefix(name, "public.")
	return bare, ok && bare != "" && !strings.Contains(bare, ".")
}

var writeTargets = map[protoreflect.Name]bool{"InsertStmt": true, "UpdateStmt": true, "DeleteStmt": true, "MergeStmt": true}

var updateTargets = map[protoreflect.Name]bool{"AlterTableStmt": true, "IndexStmt": true, "CreateTrigStmt": true, "VacuumRelation": true, "ClusterStmt": true, "ReindexStmt": true, "RuleStmt": true, "CreatePolicyStmt": true, "AlterPolicyStmt": true}

var relationObjects = map[pgquery.ObjectType]bool{pgquery.ObjectType_OBJECT_TABLE: true, pgquery.ObjectType_OBJECT_VIEW: true, pgquery.ObjectType_OBJECT_MATVIEW: true, pgquery.ObjectType_OBJECT_FOREIGN_TABLE: true}

func (a *accessWalk) walk(node protoreflect.Message, scope map[string]bool, role string, path []string) {
	name := node.Descriptor().Name()
	switch n := node.Interface().(type) {
	case *pgquery.LockingClause:
		return
	case *pgquery.RangeVar:
		if n.Relname != "" && (role != "read" || n.Schemaname != "" || !scope[n.Relname]) {
			a.addRelation(n, role, path)
		}
		return
	case *pgquery.RenameStmt:
		if n.Relation == nil {
			return
		}
		at := append(slices.Clone(path), "RenameStmt.relation")
		if relationObjects[n.RenameType] && n.Newname != "" {
			a.addRelation(n.Relation, "delete", at)
			renamed := &pgquery.RangeVar{Catalogname: n.Relation.Catalogname, Schemaname: n.Relation.Schemaname, Relname: n.Newname}
			a.addRelation(renamed, "create", append(slices.Clone(path), "RenameStmt.newname"))
			return
		}
		a.addRelation(n.Relation, "update", at)
		return
	case *pgquery.DropStmt:
		if !relationObjects[n.RemoveType] {
			return
		}
		for _, object := range n.Objects {
			if parts := stringList(object); len(parts) > 0 {
				raw := rawStringList(object)
				schema := ""
				if len(raw) >= 2 {
					schema = raw[len(raw)-2]
				}
				a.add(strings.Join(parts, "."), "delete", append(slices.Clone(path), "DropStmt.objects"), sqlCatalogRelation(schema, raw[len(raw)-1]))
			}
		}
		return
	case *pgquery.CreateStmt:
		if n.Relation != nil {
			at := "CreateStmt.relation"
			if n.Relation.Relpersistence == "t" {
				at += " (temporary table)"
			}
			a.addRelation(n.Relation, "create", append(slices.Clone(path), at))
		}
		return
	case *pgquery.CommentStmt, *pgquery.GrantStmt, *pgquery.AlterOwnerStmt, *pgquery.AlterObjectSchemaStmt, *pgquery.CreateFunctionStmt, *pgquery.DoStmt:
		return
	}
	if field := node.Descriptor().Fields().ByName("with_clause"); field != nil && node.Has(field) {
		if with, ok := node.Get(field).Message().Interface().(*pgquery.WithClause); ok {
			local := map[string]bool{}
			maps.Copy(local, scope)
			if with.Recursive {
				for _, n := range with.Ctes {
					if cte := n.GetCommonTableExpr(); cte != nil {
						local[cte.Ctename] = true
					}
				}
			}
			for _, n := range with.Ctes {
				if cte := n.GetCommonTableExpr(); cte != nil && cte.Ctequery != nil {
					if inner := nodeMessage(cte.Ctequery.ProtoReflect()); inner != nil {
						a.walk(inner, local, "read", append(slices.Clone(path), fmt.Sprintf("%s.with_clause", name), "CommonTableExpr "+cte.Ctename))
					}
					local[cte.Ctename] = true
				}
			}
			scope = local
		}
	}
	node.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if f.Name() == "with_clause" || f.Kind() != protoreflect.MessageKind {
			return true
		}
		child := childRole(node, name, f.Name())
		if child == "" {
			return true
		}
		at := path
		if keepInPath(name) {
			at = append(slices.Clone(path), string(name)+"."+string(f.Name()))
		}
		visit := func(m protoreflect.Message) {
			if m = nodeMessage(m); m != nil {
				a.walk(m, scope, child, at)
			}
		}
		if f.IsList() {
			l := v.List()
			for i := range l.Len() {
				visit(l.Get(i).Message())
			}
		} else {
			visit(v.Message())
		}
		return true
	})
}

func childRole(node protoreflect.Message, name, field protoreflect.Name) string {
	switch {
	case writeTargets[name] && field == "relation":
		return "write"
	case name == "TruncateStmt" && field == "relations":
		return "write"
	case name == "CopyStmt" && field == "relation":
		if node.Interface().(*pgquery.CopyStmt).IsFrom {
			return "write"
		}
		return "read"
	case name == "IntoClause" && field == "rel":
		return "create"
	case name == "IntoClause":
		return ""
	case name == "ViewStmt" && field == "view":
		return "create"
	case updateTargets[name] && field == "relation":
		return "update"
	case name == "VacuumStmt" && field == "rels":
		return "read"
	case name == "AlterTableStmt" || name == "IndexStmt" || name == "CreateTrigStmt":
		return ""
	}
	return "read"
}

func keepInPath(name protoreflect.Name) bool {
	n := string(name)
	return strings.HasSuffix(n, "Stmt") || n == "SubLink" || n == "RangeSubselect" || n == "IntoClause" || n == "VacuumRelation" || n == "JoinExpr"
}

func rangeVarName(rv *pgquery.RangeVar) string {
	var parts []string
	for _, part := range []string{rv.Catalogname, rv.Schemaname, rv.Relname} {
		if part != "" {
			parts = append(parts, sqlIdentifier(part))
		}
	}
	return strings.Join(parts, ".")
}

func stringList(n *pgquery.Node) []string {
	list := n.GetList()
	if list == nil {
		return nil
	}
	var parts []string
	for _, item := range list.Items {
		s := item.GetString_()
		if s == nil {
			return nil
		}
		parts = append(parts, sqlIdentifier(s.Sval))
	}
	return parts
}

func rawStringList(n *pgquery.Node) []string {
	var parts []string
	for _, item := range n.GetList().GetItems() {
		parts = append(parts, item.GetString_().GetSval())
	}
	return parts
}
