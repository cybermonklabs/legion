"""run_v12a.py <worktree> <controls dir> [control names]: apply each control of v12a.tsv to the
worktree, run its tests through the build lock, keep the log as <name>.log, revert, and append the
control's exit status and first failing lines to v12a-runs.txt."""
import os
import pathlib
import re
import subprocess
import sys

worktree, controls = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
wanted = set(sys.argv[3:])
subtests = {
    "TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead": "^TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead$/^the_names_a_reader_may_not_read$",
}
env = dict(os.environ, DISPATCH_TEST_DATABASE_URL=os.environ["LEGION_TEST_PG_DSN"],
           BROKER_TEST_DATABASE_URL=os.environ["LEGION_TEST_PG_DSN"], GOFLAGS="-p=2")
for line in (controls / "v12a.tsv").read_text().splitlines():
    name, package, tests, _ = line.split("\t")
    if wanted and name not in wanted:
        continue
    patch = controls / f"{name}.patch"
    subprocess.run(["git", "apply", str(patch)], cwd=worktree, check=True)
    try:
        patterns = [subtests.get(test, f"^{test}$") for test in tests.split("|")]
        command = ["flock", "/legion/scratch/tmp/i7284/build.lock", "go", "test", "-p", "1", package, "-count=1"]
        logs = []
        status = 0
        for pattern in patterns:
            run = subprocess.run(command + ["-run", pattern], cwd=worktree / "packages/envoy", env=env,
                                 stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            logs.append(f"$ go test -run '{pattern}'\n{run.stdout}")
            status = status or run.returncode
    finally:
        subprocess.run(["git", "apply", "-R", str(patch)], cwd=worktree, check=True)
    log = "\n".join(logs)
    (controls / f"{name}.log").write_text(log)
    failing = [l.strip() for l in log.splitlines() if re.search(r"_test\.go:\d+:", l)][:3]
    with open(controls / "v12a-runs.txt", "a") as runs:
        runs.write(f"{name}\texit {status}\t" + " || ".join(f[:300] for f in failing) + "\n")
    print(name, "exit", status, flush=True)
dirty = subprocess.run(["git", "diff", "--stat"], cwd=worktree, stdout=subprocess.PIPE, text=True).stdout
print(dirty)
