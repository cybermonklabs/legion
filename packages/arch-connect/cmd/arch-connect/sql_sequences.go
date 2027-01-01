package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

type sqlSequence struct {
	at          string
	ownerTable  string
	ownerColumn string
}

var sqlSerialTypes = map[string]bool{"serial": true, "serial4": true, "bigserial": true, "serial8": true, "smallserial": true, "serial2": true}

func (s *sqlStores) sqlNoteSequences(store, file, query string, raw *pgquery.RawStmt) {
	if s.sequences == nil {
		s.sequences = map[string]map[string]*sqlSequence{}
	}
	if s.sequences[store] == nil {
		s.sequences[store] = map[string]*sqlSequence{}
	}
	seqs := s.sequences[store]
	start := skipSQLSpace(query, int(raw.StmtLocation))
	at := fmt.Sprintf("%s:%d", file, 1+strings.Count(query[:min(start, len(query))], "\n"))
	column := func(table *pgquery.RangeVar, def *pgquery.ColumnDef) {
		if def == nil || table == nil {
			return
		}
		if names := def.TypeName.GetNames(); len(names) == 1 && !def.TypeName.PctType && sqlSerialTypes[names[0].GetString_().GetSval()] {
			s.sqlAddSequence(store, s.sqlImplicitSequence(store, table, def.Colname), at, table, def.Colname)
		}
		for _, c := range def.Constraints {
			if c.GetConstraint().GetContype() == pgquery.ConstrType_CONSTR_IDENTITY {
				s.sqlAddIdentity(store, at, table, def.Colname, c.GetConstraint())
			}
		}
	}
	switch n := nodeMessage(raw.Stmt.ProtoReflect()).Interface().(type) {
	case *pgquery.CreateSeqStmt:
		name := sqlRelationName(n.Sequence)
		seqs[name] = &sqlSequence{at: at}
		sqlOwnedBy(seqs[name], n.Options)
	case *pgquery.AlterSeqStmt:
		if seq := seqs[sqlRelationName(n.Sequence)]; seq != nil {
			sqlOwnedBy(seq, n.Options)
		}
	case *pgquery.CreateStmt:
		for _, element := range n.TableElts {
			column(n.Relation, element.GetColumnDef())
		}
	case *pgquery.AlterTableStmt:
		for _, c := range n.Cmds {
			cmd := c.GetAlterTableCmd()
			switch cmd.GetSubtype() {
			case pgquery.AlterTableType_AT_AddColumn:
				column(n.Relation, cmd.GetDef().GetColumnDef())
			case pgquery.AlterTableType_AT_AddIdentity:
				s.sqlAddIdentity(store, at, n.Relation, cmd.GetName(), cmd.GetDef().GetConstraint())
			}
		}
	case *pgquery.RenameStmt:
		if n.RenameType == pgquery.ObjectType_OBJECT_SEQUENCE && n.Relation != nil && n.Newname != "" {
			old := sqlRelationName(n.Relation)
			if seq := seqs[old]; seq != nil {
				delete(seqs, old)
				seqs[sqlRelationName(&pgquery.RangeVar{Schemaname: n.Relation.Schemaname, Relname: n.Newname})] = seq
			}
		}
	case *pgquery.DropStmt:
		for _, object := range n.Objects {
			raw := rawStringList(object)
			if len(raw) == 0 {
				continue
			}
			rv := &pgquery.RangeVar{Relname: raw[len(raw)-1]}
			if len(raw) >= 2 {
				rv.Schemaname = raw[len(raw)-2]
			}
			name := sqlRelationName(rv)
			switch n.RemoveType {
			case pgquery.ObjectType_OBJECT_SEQUENCE:
				delete(seqs, name)
			case pgquery.ObjectType_OBJECT_TABLE:
				for seqName, seq := range seqs {
					if seq.ownerTable == name {
						delete(seqs, seqName)
					}
				}
			}
		}
	}
}

func (s *sqlStores) sqlAddIdentity(store, at string, table *pgquery.RangeVar, column string, c *pgquery.Constraint) {
	if table == nil || c == nil {
		return
	}
	name := ""
	for _, option := range c.Options {
		if d := option.GetDefElem(); d != nil && d.Defname == "sequence_name" {
			if parts := rawStringList(d.Arg); len(parts) > 0 {
				rv := &pgquery.RangeVar{Relname: parts[len(parts)-1], Schemaname: table.Schemaname}
				if len(parts) >= 2 {
					rv.Schemaname = parts[len(parts)-2]
				}
				name = sqlRelationName(rv)
			}
		}
	}
	if name == "" {
		name = s.sqlImplicitSequence(store, table, column)
	}
	s.sqlAddSequence(store, name, at, table, column)
}

func (s *sqlStores) sqlAddSequence(store, name, at string, table *pgquery.RangeVar, column string) {
	if name == "" {
		return
	}
	s.sequences[store][name] = &sqlSequence{at: at, ownerTable: sqlRelationName(table), ownerColumn: column}
}

func sqlOwnedBy(seq *sqlSequence, options []*pgquery.Node) {
	for _, option := range options {
		d := option.GetDefElem()
		if d == nil || d.Defname != "owned_by" {
			continue
		}
		parts := rawStringList(d.Arg)
		if len(parts) < 2 {
			seq.ownerTable, seq.ownerColumn = "", ""
			continue
		}
		rv := &pgquery.RangeVar{Relname: parts[len(parts)-2]}
		if len(parts) >= 3 {
			rv.Schemaname = parts[len(parts)-3]
		}
		seq.ownerTable, seq.ownerColumn = sqlRelationName(rv), parts[len(parts)-1]
	}
}

func sqlRelationName(rv *pgquery.RangeVar) string {
	name := rangeVarName(rv)
	if bare, ok := sqlPublicTable(name); ok {
		return bare
	}
	return name
}

func (s *sqlStores) sqlImplicitSequence(store string, table *pgquery.RangeVar, column string) string {
	for pass := 0; ; pass++ {
		label := "seq"
		if pass > 0 {
			label += strconv.Itoa(pass)
		}
		a, b := table.Relname, column
		for avail := 63 - len(label) - 2; len(a)+len(b) > avail; {
			if len(a) > len(b) {
				a = a[:len(a)-1]
			} else {
				b = b[:len(b)-1]
			}
		}
		name := sqlRelationName(&pgquery.RangeVar{Schemaname: table.Schemaname, Relname: a + "_" + b + "_" + label})
		_, isTable := s.owners[store][name]
		_, isSequence := s.sequences[store][name]
		if !isTable && !isSequence || pass > 100 {
			return name
		}
	}
}

func (s *sqlStores) sqlSplitSequences(store string, uses []tableUse) (tables []tableUse, sequences []string) {
	seqs := s.sequences[store]
	for _, u := range uses {
		seq := seqs[u.name]
		if seq == nil {
			tables = append(tables, u)
			continue
		}
		note := fmt.Sprintf("%s (%s; created at %s", u.name, u.how, seq.at)
		if seq.ownerTable != "" {
			note += fmt.Sprintf(", owned by %s.%s", seq.ownerTable, seq.ownerColumn)
		}
		sequences = append(sequences, note+")")
	}
	slices.Sort(sequences)
	return tables, slices.Compact(sequences)
}

func sqlSequenceNote(sequences []string) string {
	return fmt.Sprintf("sequence: the statement names %s, which this store's migrations create as a sequence; a sequence holds one counter, not rows, so its use draws no table line (the table that owns it has its own lines)", strings.Join(sequences, ", "))
}
