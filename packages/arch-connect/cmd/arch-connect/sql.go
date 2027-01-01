package main

import (
	"go/types"
	"maps"
	"slices"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"golang.org/x/tools/go/ssa"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const pgxPkg = "github.com/jackc/pgx/v5"
const storePkg = "github.com/sjawhar/envoy/internal/dispatch/store"
const daemonPGPkg = "github.com/sjawhar/legion/daemon/internal/platform/pg"

func (w *world) sql() []row { return w.sqlWith(nil) }

func (w *world) sqlWith(omp *sqlOmpSchema) []row {
	stores := w.stores()
	rows := stores.migrationRows()
	stores.runtimeSchemas()
	for _, call := range stores.calls {
		f, args := callTarget(call.Common())
		idx := queryArgument(f)
		if idx < 0 || idx >= len(args) {
			continue
		}
		if packagePath(f) == pgxPkg && receiver(f) == "Conn" && f.Name() == "Exec" && len(args) == 3 &&
			w.pgxExecRejectsArguments(args[2], call) {
			continue
		}
		if sqlPrepares(f) {
			continue
		}
		at, ok := w.callSite(call)
		if !ok {
			continue
		}
		r := row{
			Kind: "sql", From: []end{at},
			To: openEnd{"statement depends on a value SSA could not resolve to a constant"}, Join: join{"type", f.FullName()},
		}
		var statement statementVia
		if query, ok := w.statementText(args[idx]); ok && strings.TrimSpace(query) != "" {
			r.Name = query
			tables, err := sqlTables(query)
			switch {
			case err != nil:
				r.To = openEnd{"PostgreSQL could not parse the resolved statement: " + err.Error()}
				statement.open = "PostgreSQL could not parse the resolved statement: " + err.Error()
			default:
				r.To = openEnd{"the PostgreSQL receiver is outside the analyzed Go modules"}
				if len(tables) > 0 {
					r.Join.Detail += "; tables: " + strings.Join(tables, ", ")
				} else {
					r.Join.Detail += "; no table names in the statement"
				}
				parsed, _ := sqlUses(query)
				statement.uses = parsed.uses
				statement.kinds = parsed.kinds
			}
		} else {
			r.Name = "(runtime statement)"
			r.Call = f.Name()
			statement = stores.runtimeStatement(call, args[idx])
		}
		if sqlBatchQueue(f) && !sqlWrapperStatement(args[idx]) {
			statement = stores.batchEnd(&r, call, at, statement)
		} else if made, ok := stores.callerRows(r, call, statement, stores.storeOf(call)); ok {
			rows = append(rows, made...)
			continue
		}
		rows = append(rows, stores.storeRows(r, call, statement, stores.storeOf(call))...)
	}
	links, handed := stores.linkRows()
	return sqlOwners(append(rows, links...), handed, omp)
}

func sqlPrepares(f *types.Func) bool {
	return f.Name() == "Prepare" || f.Name() == "PrepareContext"
}

func queryArgument(f *types.Func) int {
	pkg := packagePath(f)
	if pkg == "" {
		return -1
	}
	name := f.Name()
	if pkg == storePkg && receiver(f) == "WriteBatch" && (name == "Queue" || name == "QueueBuilt") {
		return 1
	}
	if pkg == pgxPkg && receiver(f) == "Batch" && name == "Queue" {
		return 0
	}
	if pkg == "database/sql" {
		switch receiver(f) {
		case "DB", "Tx", "Conn":
		default:
			return -1
		}
		switch name {
		case "Exec", "Query", "QueryRow", "Prepare":
			return 0
		case "ExecContext", "QueryContext", "QueryRowContext", "PrepareContext":
			return 1
		}
	}
	switch name {
	case "Exec", "Query", "QueryRow", "Prepare":
	default:
		return -1
	}
	sig := f.Type().(*types.Signature)
	if sig.Recv() == nil {
		return -1
	}
	if (pkg == pgxPkg || pkg == pgxPkg+"/pgxpool") && sig.Params().Len() > 1 {
		if name == "Prepare" {
			return 2
		}
		return 1
	}
	if pkg != storePkg && !strings.HasPrefix(pkg, "github.com/sjawhar/envoy/") && !strings.HasPrefix(pkg, "github.com/sjawhar/legion/daemon/") {
		return -1
	}
	params := sig.Params()
	if params.Len() == 0 || sig.Results().Len() == 0 {
		return -1
	}
	result, ok := types.Unalias(sig.Results().At(0).Type()).(*types.Named)
	if !ok || result.Obj().Pkg() == nil {
		return -1
	}
	switch result.Obj().Pkg().Path() + "." + result.Obj().Name() {
	case pgxPkg + ".Row", pgxPkg + ".Rows", pgxPkg + "/pgconn.CommandTag":
		index := 0
		if first, ok := types.Unalias(params.At(0).Type()).(*types.Named); ok &&
			first.Obj().Pkg() != nil && first.Obj().Pkg().Path() == "context" && first.Obj().Name() == "Context" {
			index++
		}
		if index < params.Len() {
			t := params.At(index).Type()
			if types.Identical(t.Underlying(), types.Typ[types.String]) || daemonStatement(t) {
				return index
			}
		}
	}
	return -1
}

func daemonStatement(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == daemonPGPkg && named.Obj().Name() == "Statement"
}

func (w *world) statementText(v ssa.Value) (string, bool) {
	if daemonStatement(v.Type()) {
		call, ok := peel(v).(*ssa.Call)
		if !ok {
			return "", false
		}
		f, args := callTarget(call.Common())
		if packagePath(f) != daemonPGPkg || len(args) == 0 {
			return "", false
		}
		switch f.Name() {
		case "Read", "Write", "Observe":
			v = args[0]
		default:
			return "", false
		}
	}
	eval := w.evaluator()
	eval.formatStrings = true
	return eval.text(binding{value: v}, nil)
}

func sqlTables(query string) ([]string, error) {
	tree, err := pgquery.Parse(query)
	if err != nil {
		return nil, err
	}
	tables := map[string]bool{}
	walkSQL(tree.ProtoReflect(), nil, tables, false)
	return slices.Sorted(maps.Keys(tables)), nil
}

func walkSQL(node protoreflect.Message, scope map[string]bool, tables map[string]bool, target bool) {
	switch rv := node.Interface().(type) {
	case *pgquery.LockingClause:
		return
	case *pgquery.RangeVar:
		if rv.Relname != "" && (target || rv.Schemaname != "" || !scope[rv.Relname]) {
			var parts []string
			for _, part := range []string{rv.Catalogname, rv.Schemaname, rv.Relname} {
				if part != "" {
					parts = append(parts, sqlIdentifier(part))
				}
			}
			name := strings.Join(parts, ".")
			if bare, ok := sqlPublicTable(name); ok {
				name = bare
			}
			tables[name] = true
		}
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
					walkSQL(cte.Ctequery.ProtoReflect(), local, tables, false)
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
		if f.IsList() {
			l := v.List()
			for i := range l.Len() {
				walkSQL(l.Get(i).Message(), scope, tables, false)
			}
		} else {
			walkSQL(v.Message(), scope, tables, f.Name() == "relation")
		}
		return true
	})
}

func sqlIdentifier(s string) string {
	for i, c := range s {
		if !(c >= 'a' && c <= 'z' || c == '_' || i > 0 && (c >= '0' && c <= '9' || c == '$')) {
			return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
		}
	}
	return s
}
