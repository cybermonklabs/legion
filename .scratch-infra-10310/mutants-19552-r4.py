"""Scratch only (INFRA-10310, legion #19552 round 4): mutants of publicNames in sql.go.

Usage: python3 -I mutants-19552-r4.py SQL_GO NAME   applies mutant NAME in place
       python3 -I mutants-19552-r4.py SQL_GO --check checks that each mutant applies, without writing
       python3 -I mutants-19552-r4.py --describe NAME prints what mutant NAME does
Each (old, new) pair must match exactly one place, or the mutant is UNKNOWN and the script exits 1.
"""

import sys

MUTANTS = {
    "m_view": ("publicNames reads no CREATE VIEW", [
        ("\t\trelation(typed.ViewStmt.GetView())\n", "\t\t_ = typed\n"),
    ]),
    "m_ctas": ("publicNames reads no CREATE TABLE AS or CREATE MATERIALIZED VIEW", [
        ("\t\trelation(typed.CreateTableAsStmt.GetInto().GetRel())\n", "\t\t_ = typed\n"),
    ]),
    "m_sequence": ("publicNames reads no CREATE SEQUENCE (Tester19552's R11)", [
        ("\t\trelation(typed.CreateSeqStmt.GetSequence())\n", "\t\t_ = typed\n"),
    ]),
    "m_index": ("publicNames adds no name for CREATE INDEX (it still records the index's table)", [
        ("\t\t\tadd(table.GetSchemaname(), index)\n", "\t\t\t_ = index\n"),
    ]),
    "m_domain": ("publicNames reads no CREATE DOMAIN", [
        ("\t\tadd(split(typed.CreateDomainStmt.GetDomainname()))\n", "\t\t_ = typed\n"),
    ]),
    "m_range": ("publicNames reads no CREATE TYPE AS RANGE", [
        ("\t\tadd(split(typed.CreateRangeStmt.GetTypeName()))\n", "\t\t_ = typed\n"),
    ]),
    "m_foreign": ("publicNames reads no CREATE FOREIGN TABLE", [
        ("\t\trelation(typed.CreateForeignTableStmt.GetBaseStmt().GetRelation())\n", "\t\t_ = typed\n"),
    ]),
    "m_relrename": ("publicNames reads no rename of a relation (table, view, index, sequence)", [
        ("\t\t\trelocate(rename.GetRelation().GetSchemaname(), rename.GetRelation().GetRelname(), rename.GetRelation().GetSchemaname(), rename.GetNewname())\n",
         "\t\t\t_ = rename\n"),
    ]),
    "m_typerename": ("publicNames reads no rename of a type or domain (Tester19552's R1b)", [
        ("\t\t\tschema, name := split(rename.GetObject().GetList().GetItems())\n\t\t\tremove(schema, name)\n\t\t\tadd(schema, rename.GetNewname())\n",
         "\t\t\t_ = rename\n"),
    ]),
    "m_relmove": ("publicNames reads no SET SCHEMA of a relation", [
        ("\t\t\trelocate(move.GetRelation().GetSchemaname(), move.GetRelation().GetRelname(), move.GetNewschema(), move.GetRelation().GetRelname())\n",
         "\t\t\t_ = move\n"),
    ]),
    "m_typemove": ("publicNames reads no SET SCHEMA of a type or domain", [
        ("\t\t\tschema, name := split(move.GetObject().GetList().GetItems())\n\t\t\tremove(schema, name)\n\t\t\tadd(move.GetNewschema(), name)\n",
         "\t\t\t_ = move\n"),
    ]),
    "m_droptype": ("publicNames reads no DROP TYPE or DROP DOMAIN", [
        ("\t\t\t\tremove(split(object.GetTypeName().GetNames()))\n", "\t\t\t\t_ = object\n"),
    ]),
    "m_dropindexes": ("a DROP of a table keeps the names of its indexes (the L3 gap)", [
        ("\t\tdelete(indexes, [2]string{schemaOf(schema), name})\n\t\tfor _, index := range on(schema, name) {\n\t\t\tdelete(indexes, index)\n\t\t\tremove(schema, index[1])\n\t\t}\n\t}\n\trelation :=",
         "\t\tdelete(indexes, [2]string{schemaOf(schema), name})\n\t}\n\trelation :="),
    ]),
    "m_relocateindexes": ("a rename or SET SCHEMA of a table leaves its indexes where they were", [
        ("\t\tfor _, index := range on(schema, name) {\n\t\t\tdelete(indexes, index)\n\t\t\tremove(schema, index[1])\n\t\t\tindexes[[2]string{schemaOf(toSchema), index[1]}] = toName\n\t\t\tadd(toSchema, index[1])\n\t\t}\n",
         ""),
    ]),
    "t_R2": ("Tester19552's R2: publicNames reads no SET SCHEMA", [
        ("\t\t\trelocate(move.GetRelation().GetSchemaname(), move.GetRelation().GetRelname(), move.GetNewschema(), move.GetRelation().GetRelname())\n",
         "\t\t\t_ = move\n"),
        ("\t\t\tschema, name := split(move.GetObject().GetList().GetItems())\n\t\t\tremove(schema, name)\n\t\t\tadd(move.GetNewschema(), name)\n",
         "\t\t\t_ = move\n"),
    ]),
    "t_R2b": ("Tester19552's R2b: a SET SCHEMA of a relation removes its name but adds none", [
        ("\t\t\trelocate(move.GetRelation().GetSchemaname(), move.GetRelation().GetRelname(), move.GetNewschema(), move.GetRelation().GetRelname())\n",
         "\t\t\tremove(move.GetRelation().GetSchemaname(), move.GetRelation().GetRelname())\n"),
    ]),
    "t_R2c": ("Tester19552's R2c: a SET SCHEMA of a relation adds its name but removes none", [
        ("\t\t\trelocate(move.GetRelation().GetSchemaname(), move.GetRelation().GetRelname(), move.GetNewschema(), move.GetRelation().GetRelname())\n",
         "\t\t\tadd(move.GetNewschema(), move.GetRelation().GetRelname())\n"),
    ]),
    "t_R3": ("Tester19552's R3: previousNames skips a previous migration that does not parse", [
        ("\t\t\treturn nil, fmt.Errorf(\"cannot parse previous migration %s: %w\", filename, err)\n", "\t\t\tcontinue\n"),
    ]),
    "t_R4": ("Tester19552's R4: a name in any schema counts as one in public", [
        ('\t\tif name != "" && schemaOf(schema) == "public" {\n', '\t\tif name != "" {\n'),
        ('\tremove := func(schema, name string) {\n\t\tif schemaOf(schema) == "public" {\n\t\t\tdelete(names, name)\n\t\t}\n\t}\n',
         '\tremove := func(schema, name string) {\n\t\t_ = schema\n\t\tdelete(names, name)\n\t}\n'),
    ]),
    "t_R4b": ("Tester19552's R4b: a name given as public.name counts as one in another schema", [
        ('\t\tif name != "" && schemaOf(schema) == "public" {\n', '\t\tif name != "" && schema == "" {\n'),
        ('\t\tif schemaOf(schema) == "public" {\n\t\t\tdelete(names, name)\n', '\t\tif schema == "" {\n\t\t\tdelete(names, name)\n'),
    ]),
    "t_R10": ("Tester19552's R10: publicNames reads no CREATE INDEX", [
        ("\tcase *pgquery.Node_IndexStmt:\n\t\ttable, index := typed.IndexStmt.GetRelation(), typed.IndexStmt.GetIdxname()\n"
         "\t\tif table.GetRelpersistence() != \"t\" && index != \"\" {\n"
         "\t\t\t// An index of a name that exists already fails, or with IF NOT EXISTS does nothing.\n"
         "\t\t\tif _, ok := indexes[[2]string{schemaOf(table.GetSchemaname()), index}]; !ok {\n"
         "\t\t\t\tindexes[[2]string{schemaOf(table.GetSchemaname()), index}] = table.GetRelname()\n"
         "\t\t\t}\n\t\t\tadd(table.GetSchemaname(), index)\n\t\t}\n", ""),
    ]),
}


def apply(text, name):
    description, pairs = MUTANTS[name]
    for old, new in pairs:
        if text.count(old) != 1:
            return None, f"MUTANT {name} UNKNOWN: holds {text.count(old)} copies of {old!r}"
        text = text.replace(old, new)
    return text, f"MUTANT {name} applied: {description}"


def main():
    if sys.argv[1] == "--describe":
        print(MUTANTS[sys.argv[2]][0])
        return
    path, name = sys.argv[1], sys.argv[2]
    text = open(path).read()
    if name == "--check":
        bad = 0
        for each in MUTANTS:
            out, message = apply(text, each)
            print(message)
            bad += out is None
        sys.exit(1 if bad else 0)
    if name not in MUTANTS:
        print(f"MUTANT {name} UNKNOWN: no such mutant")
        sys.exit(1)
    out, message = apply(text, name)
    print(message)
    if out is None:
        sys.exit(1)
    open(path, "w").write(out)


main()
