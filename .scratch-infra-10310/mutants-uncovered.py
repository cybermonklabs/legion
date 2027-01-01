"""Scratch only (INFRA-10310): mutants of the rollback check's count of tests it does not cover, and
the control of the previous test that ran today's launch code on an older schema.

Usage: python3 -I mutants-uncovered.py ROOT NAME      applies mutant NAME in place under the repository ROOT
       python3 -I mutants-uncovered.py ROOT --check   checks that each mutant applies, without writing
       python3 -I mutants-uncovered.py --describe NAME
Each (file, old, new) triple must match exactly one place in its file, or the mutant is UNKNOWN (exit 1).
"""

import os
import sys

CHECK = "packages/daemon/cmd/migration-rollback-check/replay.go"
LAUNCH = "packages/daemon/internal/store/task_launch_branch_test.go"
MUTANTS = {
    "mu_nocall": ("compareReplay does not print the count line", [
        (CHECK, "\treportUncovered(out, uncovered)\n", ""),
    ]),
    "mu_nopackage": ("a package output that fails the same way on both schemas is left out of the count", [
        (CHECK, '\t\t\t\tuncovered = append(uncovered, pkg+" package")\n', ""),
    ]),
    "mu_nowarning": ("no warning annotation on GitHub Actions", [
        (CHECK, '\tif len(names) > 0 && os.Getenv("GITHUB_ACTIONS") == "true" {\n', '\tif len(names) > 0 && os.Getenv("GITHUB_ACTIONS") == "never" {\n'),
    ]),
    "mu_noescape": ("the annotation does not escape %, CR and LF", [
        (CHECK, 'strings.NewReplacer("%", "%25", "\\r", "%0D", "\\n", "%0A").Replace(line)', "line"),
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
    root, name = sys.argv[1], sys.argv[2]
    read = lambda file: open(os.path.join(root, file)).read()
    if name == "--check":
        bad = 0
        for each in MUTANTS:
            out, message = apply(read, each)
            print(message)
            bad += out is None
        sys.exit(1 if bad else 0)
    if name not in MUTANTS:
        print(f"MUTANT {name} UNKNOWN: no such mutant")
        sys.exit(1)
    out, message = apply(read, name)
    print(message)
    if out is None:
        sys.exit(1)
    for file, text in out.items():
        open(os.path.join(root, file), "w").write(text)


main()
