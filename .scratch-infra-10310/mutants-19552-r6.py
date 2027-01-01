"""Scratch only (INFRA-10310, legion #19552 round 6): Tester19552's fault R15 in publicNames, sql.go.

Usage: python3 -I mutants-19552-r6.py SQL_GO NAME   applies mutant NAME in place
       python3 -I mutants-19552-r6.py SQL_GO --check checks that each mutant applies, without writing
       python3 -I mutants-19552-r6.py --describe NAME prints what mutant NAME does
Each (old, new) pair must match exactly one place, or the mutant is UNKNOWN and the script exits 1.
"""

import sys

MUTANTS = {
    "t_R15": ("Tester19552's R15: a rename of an index leaves its table recorded under the old name", [
        ("\t\tif table, ok := indexes[[2]string{schemaOf(schema), name}]; ok {\n"
         "\t\t\tdelete(indexes, [2]string{schemaOf(schema), name})\n"
         "\t\t\tindexes[[2]string{schemaOf(toSchema), toName}] = table\n"
         "\t\t}\n", ""),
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
