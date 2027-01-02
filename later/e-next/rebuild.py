"""The tester's helpers of INFRA-8612, for a new pod or a new kernel.

Restore the scratch files:  git clone -q --depth 1 -b scratch/INFRA-8612-tester-files <repository> "$TESTER_HOME"
Then fetch the two commits that everything is built from, into the workspace:
  git fetch origin scratch/INFRA-8612-tester-driver scratch/INFRA-8612-tester-services
The driver is every file scripts/e2e/**/host-records* of the first. The rig is the five files of RIG in the second.

  import rebuild as r
  r.compose(base, {path: text}, message)      a commit on base with these files
  r.joins(a, b, message)                      a true merge; a conflict in a guide (.md) leaves the guide as it was, any other is refused
  r.rigged(base, message, n)                  base with the rig: a server set, written to native/services-<n>.commit
  r.driver(base_commit, n, message, {name: text})   the next driver, written to ../d-next/driver-<n>.commit
Launch:  sched.sh <suffix> <server set> <driver> <matrix file>, from the folder later/, with
  TESTER_RUNNER_QUALIFIER="$PWD/remote-qualify.sh" TESTER_LISTENER_LINES=1
Read:    later/verdict.sh <run>
"""
import os, shutil, subprocess, tempfile

W = os.environ.get("LEGION_WORKSPACE", "/legion/workspaces/cybermonklabs/legion/infra-8612")
HERE = os.path.dirname(os.path.abspath(__file__)) + "/"
LB = "scripts/e2e/lib/"
TRAILERS = "\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d"
RIG = ["packages/envoy/infra/cmd/topologyrun/main.go", "packages/envoy/internal/testnats/cmd/nativestores/main.go",
       "scripts/e2e/lib/native-mail-probe.ts", "scripts/e2e/native-services-one-set.sh", "scripts/e2e/native-services.sh"]


def git(*args, env=None, inp=None, ok=(0,)):
    done = subprocess.run(["git", "-C", W, *args], capture_output=True, text=True, env=env, input=inp)
    assert done.returncode in ok, (args[:3], done.stderr[-500:])
    return done.stdout


def text(path, commit):
    return git("show", f"{commit}:{path}")


def once(whole, old, new):
    assert whole.count(old) == 1, (whole.count(old), old[:80])
    return whole.replace(old, new)


def compose(base, changes, message):
    folder = tempfile.mkdtemp(dir=os.environ.get("TMPDIR", "/legion/scratch/tmp"))
    env = {**os.environ, "GIT_INDEX_FILE": folder + "/i"}
    try:
        git("read-tree", base, env=env)
        for path, new in changes.items():
            listed = git("ls-files", "-s", "--", path, env=env).split()
            mode = "100755" if path.endswith(".sh") else (listed[0] if listed else "100644")
            blob = git("hash-object", "-w", "--stdin", inp=new).strip()
            git("update-index", "--add", "--cacheinfo", f"{mode},{blob},{path}", env=env)
        tree = git("write-tree", env=env).strip()
    finally:
        shutil.rmtree(folder)
    return git("commit-tree", tree, "-p", base, "-m", message + TRAILERS).strip()


def joins(a, b, message):
    done = subprocess.run(["git", "-C", W, "merge-tree", "--write-tree", "--name-only", a, b], capture_output=True, text=True)
    if done.returncode == 0:
        return git("commit-tree", done.stdout.split()[0], "-p", a, "-p", b, "-m", message + TRAILERS).strip()
    bad = done.stdout.split("\n\n")[0].splitlines()[1:]
    assert bad and all(path.endswith(".md") for path in bad), done.stdout[-600:]
    fork = git("merge-base", a, b).strip()
    print("guides left out", bad)
    return joins(a, compose(b, {path: text(path, fork) for path in bad}, "scratch: a guide left as it was"), message)


def rig(commit):
    return {path: text(path, commit) for path in RIG}


def rigged(base, message, n, files=None):
    made = compose(base, files or rig("origin/scratch/INFRA-8612-tester-services"), message)
    open(f"{HERE}native/services-{n}.commit", "w").write(made + "\n")
    return made


def driver(base, n, message, files):
    made = compose(base, {(name if "/" in name else LB + name): new for name, new in files.items()}, message)
    open(f"{os.path.dirname(HERE.rstrip('/'))}/d-next/driver-{n}.commit", "w").write(made + "\n")
    return made
