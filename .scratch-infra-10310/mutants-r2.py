"""Scratch only (INFRA-10310, #20851 round 2): mutants of the rollback check's change-base step.

Usage: python3 -I mutants-r2.py ROOT NAME | ROOT --check NAME... | --describe NAME
Each mutant replaces text that must occur exactly once in its file.
"""

import os
import subprocess
import sys

REPLAY = "packages/daemon/cmd/migration-rollback-check/replay.go"

OLD_CALL = ("\tif err := writeReplayMigrationBase(base, previous); err != nil {\n"
            "\t\treturn err\n"
            "\t}\n"
            "\ttree := filepath.Join(previousTree, daemon)\n")
NEW_CALL = ("\tif err := writeReplayMigrationBase(base, previous); err != nil {\n"
            "\t\treturn \"\", \"\", err\n"
            "\t}\n")
ARCHIVE = ("\tarchive := exec.Command(\"git\", \"archive\", \"--format=tar\", \"-o\", filepath.Join(filepath.Dir(state), \"files.tar\"), previous, daemon+\"/internal/store/migrations/\")\n"
           "\tarchive.Stderr = os.Stderr\n"
           "\tif err := archive.Run(); err != nil {\n"
           "\t\treturn fmt.Errorf(\"archive the store migrations of previous release %s as the change base of its tests: %w\", previous, err)\n"
           "\t}\n"
           "\treturn nil\n"
           "}\n")
EMBEDDED = ("\tall, err := migrations.All()\n"
            "\tif err != nil {\n"
            "\t\treturn err\n"
            "\t}\n"
            "\tvar files bytes.Buffer\n"
            "\tw := tar.NewWriter(&files)\n"
            "\tfor _, m := range all {\n"
            "\t\tif err := w.WriteHeader(&tar.Header{Name: daemon + \"/internal/store/migrations/\" + m.Name, Mode: 0o600, Size: int64(len(m.SQL)), Typeflag: tar.TypeReg}); err != nil {\n"
            "\t\t\treturn err\n"
            "\t\t}\n"
            "\t\tif _, err := w.Write([]byte(m.SQL)); err != nil {\n"
            "\t\t\treturn err\n"
            "\t\t}\n"
            "\t}\n"
            "\tif err := w.Close(); err != nil {\n"
            "\t\treturn err\n"
            "\t}\n"
            "\treturn os.WriteFile(filepath.Join(filepath.Dir(state), \"files.tar\"), files.Bytes(), 0o600)\n"
            "}\n")
ENV = "\t\t\"RUNFILES_DIR=\"+filepath.Join(buildDir, replayRunfiles), \"DAEMON_MIGRATION_BASE_STATE=\"+replayMigrationBase)\n"
ABSOLUTE = "\t\t\"RUNFILES_DIR=/\", \"DAEMON_MIGRATION_BASE_STATE=\"+filepath.Join(buildDir, replayRunfiles, replayMigrationBase))\n"

TEST = "packages/daemon/cmd/migration-rollback-check/rollback_test.go"

MUTANTS = {
    "h1_sevenargs": ("the change-base test calls runReplayPackage with the seven arguments it had before #20109", [
        (TEST, 'runReplayPackage(io.Discard, tree, build, "", migrationsDir, store, 0, nil)', 'runReplayPackage(io.Discard, tree, build, "", migrationsDir, store, 0)')]),
    "m1_nocall_old": ("replayMigrations does not call writeReplayMigrationBase (the code before the M1 fix)", [
        (REPLAY, OLD_CALL, "\ttree := filepath.Join(previousTree, daemon)\n")]),
    "m1_candidate_old": ("replayMigrations writes the change base of the candidate (the code before the M1 fix)", [
        (REPLAY, OLD_CALL, OLD_CALL.replace("(base, previous)", "(base, candidate)"))]),
    "m1_nocall": ("prepareReplayPrevious does not call writeReplayMigrationBase", [
        (REPLAY, NEW_CALL, "")]),
    "m1_head": ("prepareReplayPrevious writes the change base of HEAD, which on the release runner is the candidate", [
        (REPLAY, NEW_CALL, NEW_CALL.replace("(base, previous)", "(base, \"HEAD\")"))]),
    "l1_embedded": ("writeReplayMigrationBase archives the migrations that the checker embeds, not the previous commit's", [
        (REPLAY, "import (\n\t\"bufio\"\n", "import (\n\t\"archive/tar\"\n\t\"bufio\"\n"),
        (REPLAY, ARCHIVE, EMBEDDED)]),
    "l2_absolute": ("runReplayPackage gives the tests RUNFILES_DIR=/ and an absolute DAEMON_MIGRATION_BASE_STATE", [
        (REPLAY, ENV, ABSOLUTE)]),
}


def apply(read, name):
    description, triples = MUTANTS[name]
    out = {}
    for file, old, new in triples:
        text = out.get(file) or read(file)
        if text.count(old) != 1:
            return None, f"MUTANT {name} UNKNOWN: {file} holds {text.count(old)} copies of {old[:60]!r}"
        out[file] = text.replace(old, new)
    return out, f"MUTANT {name} applied: {description}"


def main():
    if sys.argv[1] == "--describe":
        print(MUTANTS[sys.argv[2]][0])
        return
    root = sys.argv[1]
    read = lambda file: open(os.path.join(root, file)).read()
    if sys.argv[2] == "--check":
        bad = 0
        for name in sys.argv[3:]:
            out, line = apply(read, name)
            print(line)
            if out is None:
                bad += 1
                continue
            for file, text in out.items():
                fmt = subprocess.run(["gofmt", "-l"], input=text, capture_output=True, text=True)
                if fmt.returncode != 0 or fmt.stdout.strip():
                    print(f"MUTANT {name} gofmt: {fmt.returncode} {fmt.stdout.strip()} {fmt.stderr.strip()}")
                    bad += 1
        raise SystemExit(1 if bad else 0)
    out, line = apply(read, sys.argv[2])
    print(line)
    if out is None:
        raise SystemExit(1)
    for file, text in out.items():
        with open(os.path.join(root, file), "w") as f:
            f.write(text)


main()
