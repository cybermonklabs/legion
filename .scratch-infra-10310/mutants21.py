#!/usr/bin/env python3
"""Apply one named mutant of run21 to the rollback check in DIR. Usage: mutants21.py NAME DIR
Each edit must match its file exactly once; otherwise it prints MUTANT UNKNOWN and exits 1."""
import sys

name, root = sys.argv[1], sys.argv[2]
d = root.rstrip("/") + "/packages/daemon/cmd/migration-rollback-check/"

MUTANTS = {
    # checkReferences reads a change of the migration's own temporary relation again.
    "m1": [("main.go", "\t\t\tif change.temporary {\n\t\t\t\tcontinue\n\t\t\t}\n", "")],
    # own() counts a temporary type as a relation.
    "m3": [("sql.go", 'schema == "" && temporary[name]&rowRelation != 0', 'schema == "" && temporary[name] != 0')],
    # own() counts a name with a schema other than pg_temp.
    "m4": [("sql.go", 'return schema == "pg_temp" || schema == "" && temporary[name]&rowRelation != 0',
            'return schema == "pg_temp" || temporary[name]&rowRelation != 0')],
    # ownTemporary reads the temporary relations after publicNames applied the statement.
    "mo": [("sql.go",
            "\t\townTemporary(stmt, part.changes, temporary)\n\t\tshadow := shadowOf(stmt, result.names, temporary)\n"
            "\t\tpublicNames(stmt, result.names.public, result.names.indexes, temporary)\n",
            "\t\tshadow := shadowOf(stmt, result.names, temporary)\n"
            "\t\tpublicNames(stmt, result.names.public, result.names.indexes, temporary)\n\t\townTemporary(stmt, part.changes, temporary)\n")],
    # Every DISCARD ends pg_temp (run17's mdiscard).
    "md": [("names.go", "target == pgquery.DiscardMode_DISCARD_TEMP || target == pgquery.DiscardMode_DISCARD_ALL {",
            "target == pgquery.DiscardMode_DISCARD_TEMP || target != pgquery.DiscardMode_DISCARD_TEMP {")],
    # found() reads public.X as the temporary X.
    "mp": [("names.go", '\t\tif schema == "" && temporary[name]&kinds != 0 {',
            '\t\tif (schema == "" || schema == "public") && temporary[name]&kinds != 0 {')],
    # SET SCHEMA moves a relation out of pg_temp.
    "ms": [("names.go", 'if from := found(move.GetRelation().GetSchemaname(), name, relationKinds); from != "pg_temp" && to != "pg_temp" {',
            'if from := found(move.GetRelation().GetSchemaname(), name, relationKinds); to != "pg_temp" {')],
    # A temporary relation that a DROP ended stays ended: the migration cannot make it again.
    "ma": [("names.go", "\tdrop := func(schema, name string) {\n\t\tremove(schema, name, relationKinds)\n",
            '\tdrop := func(schema, name string) {\n\t\tif schema == "pg_temp" {\n\t\t\ttemporary["\\x00"+name] = rowRelation\n\t\t}\n\t\tremove(schema, name, relationKinds)\n'),
           ("names.go", '\t\tif of := in(schema); of != nil && name != "" {\n\t\t\tof[name] |= kind\n',
            '\t\tif of := in(schema); of != nil && name != "" && (schema != "pg_temp" || temporary["\\x00"+name] == 0) {\n\t\t\tof[name] |= kind\n')],
    # previousNames' error ends the check again, as before #19552's merge of main 0f26f041.
    "mj": [("main.go", "\tnames, err := previousNames(files)\n\tif err != nil {\n\t\tproblems = append(problems, err)\n\t}\n",
            "\tnames, err := previousNames(files)\n\tif err != nil {\n\t\treturn err\n\t}\n")],
}

if name not in MUTANTS:
    print(f"MUTANT UNKNOWN: no mutant {name}")
    sys.exit(1)
for path, old, new in MUTANTS[name]:
    text = open(d + path).read()
    if text.count(old) != 1:
        print(f"MUTANT UNKNOWN: {name}: {path} holds {text.count(old)} copies of {old!r}")
        sys.exit(1)
    open(d + path, "w").write(text.replace(old, new))
    print(f"MUTANT {name} applied to {path}: {old!r} -> {new!r}")
