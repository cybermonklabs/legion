"""Scratch only (INFRA-10310): mutants of the rollback replay's change base for the previous store tests.

Usage: python3 -I mutants-base-state.py PKG_DIR NAME      applies mutant NAME in place under PKG_DIR
       python3 -I mutants-base-state.py PKG_DIR --check   checks that each mutant applies, without writing
       python3 -I mutants-base-state.py --describe NAME   prints what mutant NAME does
Each (file, old, new) triple must match exactly one place in its file, or the mutant is UNKNOWN and the
script exits 1.
"""

import os
import sys

MUTANTS = {
    "mu_noenv": ("runReplayPackage sets neither RUNFILES_DIR nor DAEMON_MIGRATION_BASE_STATE", [
        ("replay.go",
         'replayDatabases+"="+databases.Name(),\n'
         '\t\t"RUNFILES_DIR="+filepath.Join(buildDir, replayRunfiles), "DAEMON_MIGRATION_BASE_STATE="+replayMigrationBase)\n',
         'replayDatabases+"="+databases.Name())\n'),
    ]),
    "mu_nofile": ("writeReplayMigrationBase removes the state file it wrote (the control: the file is gone)", [
        ("replay.go",
         'as the change base of its tests: %w", previous, err)\n\t}\n\treturn nil\n}\n',
         'as the change base of its tests: %w", previous, err)\n\t}\n\treturn os.Remove(state)\n}\n'),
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
