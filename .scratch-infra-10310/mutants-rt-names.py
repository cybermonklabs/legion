"""Scratch only (INFRA-10310): mutants of runtimeNames, the rollback check's read of the names that the
previous daemon's Go source gives at run time.

Usage: python3 -I mutants-rt-names.py PKG_DIR NAME      applies mutant NAME in place under PKG_DIR
       python3 -I mutants-rt-names.py PKG_DIR --check   checks that each mutant applies, without writing
       python3 -I mutants-rt-names.py --describe NAME   prints what mutant NAME does
Each (file, old, new) triple must match exactly one place in its file, or the mutant is UNKNOWN and the
script exits 1.
"""

import os
import sys

MUTANTS = {
    "mu_nomerge": ("check drops the run-time names: maps.Copy(atRunTime, existing) in place of maps.Copy(existing, atRunTime)", [
        ("main.go", "\tmaps.Copy(existing, atRunTime)\n", "\tmaps.Copy(atRunTime, existing)\n"),
    ]),
    "mu_nostrings": ("runtimeNames reads no string of the source: daemonStrings(nil)", [
        ("reads.go", "\t}\n\tfound, err := daemonStrings(sources)\n", "\t}\n\tfound, err := daemonStrings(nil)\n"),
    ]),
    "mu_noguard": ("runtimeNames passes with no Go source: the guard returns errors.Join(), which is nil", [
        ("reads.go", "\t\treturn nil, errors.New(\"found no Go source in the previous daemon\")\n", "\t\treturn nil, errors.Join()\n"),
    ]),
    "mu_sharedset": ("runtimeNames applies each statement to one set, so a DROP in the source takes a name away", [
        ("reads.go",
         "\t\tfor _, statement := range parsed.GetStmts() {\n"
         "\t\t\tgiven := map[string]bool{}\n"
         "\t\t\tpublicNames(statement.GetStmt(), given, map[[2]string]string{})\n"
         "\t\t\tmaps.Copy(names, given)\n"
         "\t\t}\n",
         "\t\tfor _, statement := range parsed.GetStmts() {\n"
         "\t\t\tpublicNames(statement.GetStmt(), names, map[[2]string]string{})\n"
         "\t\t}\n"),
    ]),
    "mu_tests": ("the check reads the test files of the source: daemonSources and daemonStrings keep *_test.go", [
        ("main.go", "!strings.HasSuffix(file.Name, \".go\") || strings.HasSuffix(file.Name, \"_test.go\") {", "!strings.HasSuffix(file.Name, \".go\") {"),
        ("reads.go", "if !strings.HasSuffix(filename, \".go\") || strings.HasSuffix(filename, \"_test.go\") {", "if !strings.HasSuffix(filename, \".go\") {"),
    ]),
}


def apply(texts, name):
    description, triples = MUTANTS[name]
    texts = dict(texts)
    for file, old, new in triples:
        text = texts[file]
        if text.count(old) != 1:
            return None, f"MUTANT {name} UNKNOWN: {file} holds {text.count(old)} copies of {old!r}"
        texts[file] = text.replace(old, new)
    return texts, f"MUTANT {name} applied: {description}"


def main():
    if sys.argv[1] == "--describe":
        print(MUTANTS[sys.argv[2]][0])
        return
    pkg, name = sys.argv[1], sys.argv[2]
    files = sorted({file for _, triples in MUTANTS.values() for file, _, _ in triples})
    texts = {file: open(os.path.join(pkg, file)).read() for file in files}
    if name == "--check":
        bad = 0
        for each in MUTANTS:
            out, message = apply(texts, each)
            print(message)
            bad += out is None
        sys.exit(1 if bad else 0)
    if name not in MUTANTS:
        print(f"MUTANT {name} UNKNOWN: no such mutant")
        sys.exit(1)
    out, message = apply(texts, name)
    print(message)
    if out is None:
        sys.exit(1)
    for file in files:
        if out[file] != texts[file]:
            open(os.path.join(pkg, file), "w").write(out[file])


main()
