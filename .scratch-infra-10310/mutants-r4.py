"""Scratch only (INFRA-10310): mutants for #21073 round 2 and #20851 round 3.

Usage: python3 -I mutants-r4.py ROOT NAME           applies mutant NAME in place under the repository ROOT
       python3 -I mutants-r4.py ROOT --check NAME... checks that each mutant applies and stays gofmt-clean
       python3 -I mutants-r4.py --describe NAME
Each (file, old, new) triple must match exactly one place in its file, or the mutant is UNKNOWN (exit 1).
"""

import os
import subprocess
import sys

REPLAY = "packages/daemon/cmd/migration-rollback-check/replay.go"
EMBED = "packages/daemon/internal/store/migrations/embed.go"
LAUNCH = "packages/daemon/internal/store/task_launch_branch_test.go"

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

MUTANTS = {
    "mu_nosingular": ("reportUncovered has no singular form: one name gets the plural line", [
        (REPLAY,
         "\tif len(names) == 1 {\n"
         "\t\tline = \"1 previous daemon test, subtest or package output fails the same way on both schemas, so the replay does not cover it\"\n"
         "\t}\n",
         ""),
    ]),
    "load_skip": ("migrations.Load leaves out each migration whose name holds replay_previous_only", [
        (EMBED,
         "\tfor _, name := range names {\n\t\tversion, err := versionOf(name)\n",
         "\tfor _, name := range names {\n\t\tif strings.Contains(name, \"replay_previous_only\") {\n\t\t\tcontinue\n\t\t}\n\t\tversion, err := versionOf(name)\n"),
    ]),
    "l1_embedded": ("writeReplayMigrationBase archives the migrations that the checker embeds, not the previous commit's", [
        (REPLAY, "import (\n\t\"bufio\"\n", "import (\n\t\"archive/tar\"\n\t\"bufio\"\n"),
        (REPLAY, ARCHIVE, EMBEDDED),
    ]),
    "mu_launchcontrol": ("the previous store test records its new launch with today's ReserveTaskLaunch on the schema before sandbox_worktree, as legion-v51.0.0's did", [
        (LAUNCH,
         "\tif err := st.Pool().QueryRow(ctx, `insert into task_agent_launches\n"
         "\t\t(issue, task_key, team_run, attempt, launch, claim_token)\n"
         "\t\tvalues ($1, $2, $3, $4, 1, $5) returning binding_id::text`,\n"
         "\t\tafter.Issue, after.Task, after.TeamRun, after.Attempt, after.Claim).Scan(&after.BindingID); err != nil {\n"
         "\t\tt.Fatal(err)\n"
         "\t}\n",
         "\tif after, err = st.ReserveTaskLaunch(ctx, after.TaskLaunch, after.TeamRun, after.Claim); err != nil {\n"
         "\t\tt.Fatal(err)\n"
         "\t}\n"),
    ]),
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
    if sys.argv[2] not in MUTANTS:
        print(f"MUTANT {sys.argv[2]} UNKNOWN: no such mutant")
        raise SystemExit(1)
    out, line = apply(read, sys.argv[2])
    print(line)
    if out is None:
        raise SystemExit(1)
    for file, text in out.items():
        with open(os.path.join(root, file), "w") as f:
            f.write(text)


main()
