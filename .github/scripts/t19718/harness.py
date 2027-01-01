"""Tester harness for cybermonklabs/legion #19718 (INFRA-10310), run by .github/workflows/t19718.yaml only.

It runs the daemon rollback plan command as the plan job of daemon-rollback.yaml runs it:
    python3 -I <script> plan BASE MERGE
from the repository root of a blob:none, sparse (.github/scripts) checkout with setup-go from go.work,
with GITHUB_OUTPUT set, and records the outputs, the printed reasons, the exit status and the wall time.

Usage:
  harness.py cases VARIANT OUT.jsonl     synthetic cases (cases.json) and real main commits (real.json)
  harness.py sample SHARD SHARDS OUT.jsonl   the cost sample (sample.json), with the pull request's script

VARIANT is pr (the pull request's .github/scripts/ci-daemon-rollback.py) or a mutant name (mutants/<name>.py).
A real main commit C is planned as overlay(C^1) against overlay(C): each overlay is the commit with the
pull request's ci-daemon-rollback.py, daemon-rollback.yaml and ci.yaml, and any other file the plan job's
list check names that the commit lacks, so that run_plan's list check passes; the changed paths are C's.
"""
import hashlib
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
PR_SCRIPT = ".github/scripts/ci-daemon-rollback.py"
ALWAYS = [PR_SCRIPT, ".github/workflows/daemon-rollback.yaml", ".github/workflows/ci.yaml"]
IF_MISSING = [".github/scripts/release-check-daemon-rollback.sh", ".github/scripts/release-plan.sh",
              ".github/scripts/release-rollback-target.sh", "bazel/images/images.MODULE.bazel"]
IDENT = {"GIT_AUTHOR_NAME": "tester19718", "GIT_AUTHOR_EMAIL": "tester19718@invalid",
         "GIT_COMMITTER_NAME": "tester19718", "GIT_COMMITTER_EMAIL": "tester19718@invalid",
         "GIT_AUTHOR_DATE": "@1798765200 +0000", "GIT_COMMITTER_DATE": "@1798765200 +0000"}
PR_HEAD = "77c87d9c6de8f5bd2c0137d73dc491d3131530ee"


def git(*args, data=None, env=None):
    return subprocess.run(["git", *args], check=True, stdout=subprocess.PIPE, input=data,
                          env=None if env is None else os.environ | env).stdout


def ls_tree(tree):
    entries = []
    for entry in git("ls-tree", "-z", tree).split(b"\0"):
        if entry:
            meta, name = entry.split(b"\t", 1)
            mode, kind, oid = meta.decode().split()
            entries.append([mode, kind, oid, os.fsdecode(name)])
    return entries


def mktree(entries):
    # --missing: the checkout is a blob:none partial clone, so most blobs of a tree are not local yet;
    # plan's own git reads fetch them from the promisor remote when it materializes the tree.
    return git("mktree", "-z", "--missing", data=b"".join(f"{m} {k} {o}\t{n}".encode() + b"\0" for m, k, o, n in entries)).decode().strip()


def replace(tree, path, oid, mode="100644", kind="blob"):
    head, _, rest = path.partition("/")
    entries = ls_tree(tree) if tree else []
    if not rest:
        entries = [e for e in entries if e[3] != head] + [[mode, kind, oid, head]]
    else:
        sub = [e for e in entries if e[3] == head and e[1] == "tree"]
        entries = [e for e in entries if e[3] != head] + [["040000", "tree", replace(sub[0][2] if sub else None, rest, oid, mode, kind), head]]
    entries.sort(key=lambda e: e[3] + ("/" if e[1] == "tree" else ""))
    return mktree(entries)


OVERLAYS = {}
# The checker's directory at the pull request's head: its replay.go names replayPackages, which main has only
# since #16768 (2026-12-30T17:08Z). With it on both sides, plan reads today's roots at every commit of the window.
CHECKER_DIR = "packages/daemon/cmd/migration-rollback-check"


def overlay(commit):
    if commit not in OVERLAYS:
        tree = git("rev-parse", f"{commit}^{{tree}}").decode().strip()
        added = [p for p in IF_MISSING if subprocess.run(["git", "cat-file", "-e", f"{commit}:{p}"]).returncode]
        for path in ALWAYS + added:
            tree = replace(tree, path, git("rev-parse", f"{PR_HEAD}:{path}").decode().strip())
        tree = replace(tree, CHECKER_DIR, git("rev-parse", f"{PR_HEAD}:{CHECKER_DIR}").decode().strip(), "040000", "tree")
        made = git("commit-tree", "--no-gpg-sign", tree, "-p", commit, "-m",
                   f"tester19718 overlay of {commit}: the #18617/#19718 daemon rollback files", env=IDENT).decode().strip()
        OVERLAYS[commit] = (made, added)
    return OVERLAYS[commit]


class Trickle:
    """An HTTP server that answers each request with a header and then one byte each 5 s, forever."""

    def __init__(self):
        self.sock = socket.socket()
        self.sock.bind(("127.0.0.1", 0))
        self.sock.listen(64)
        self.port = self.sock.getsockname()[1]
        self.requests = 0
        threading.Thread(target=self.serve, daemon=True).start()

    def serve(self):
        while True:
            conn, _ = self.sock.accept()
            threading.Thread(target=self.handle, args=(conn,), daemon=True).start()

    def handle(self, conn):
        try:
            conn.recv(65536)
            self.requests += 1
            conn.sendall(b"HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 100000000\r\n\r\n")
            while True:
                time.sleep(5)
                conn.sendall(b"x")
        except OSError:
            pass


def real_go():
    return shutil.which("go")


def env_for(kind, scratch):
    env = dict(os.environ)
    note = {}
    if kind == "proxy_off":
        env |= {"GOPROXY": "off", "GOMODCACHE": tempfile.mkdtemp(dir=scratch), "GOSUMDB": "off"}
    elif kind == "proxy_hang":
        server = Trickle()
        note["server"] = server
        env |= {"GOPROXY": f"http://127.0.0.1:{server.port}", "GOMODCACHE": tempfile.mkdtemp(dir=scratch), "GOSUMDB": "off"}
    elif kind == "fake_go_empty":
        tools = tempfile.mkdtemp(dir=scratch)
        with open(os.path.join(tools, "go"), "w") as fake:
            fake.write('#!/bin/sh\nif [ "$1" = list ]; then exit 0; fi\nexec "$REAL_GO" "$@"\n')
        os.chmod(os.path.join(tools, "go"), 0o755)
        env |= {"PATH": tools + os.pathsep + env["PATH"], "REAL_GO": real_go()}
    elif kind == "partial_proxy":
        warm = subprocess.run(["go", "env", "GOMODCACHE"], check=True, stdout=subprocess.PIPE, text=True).stdout.strip()
        proxy = os.path.join(tempfile.mkdtemp(dir=scratch), "proxy")
        subprocess.run(["cp", "-al", os.path.join(warm, "cache", "download"), proxy], check=True)
        module = os.path.join(proxy, "github.com", "jackc", "pgx", "v5", "@v")
        os.chmod(module, 0o755)
        removed = sorted(name for name in os.listdir(module) if name.endswith((".zip", ".ziphash")))
        for name in removed:
            os.remove(os.path.join(module, name))
        note["removed"] = removed
        env |= {"GOPROXY": "file://" + proxy, "GOMODCACHE": tempfile.mkdtemp(dir=scratch), "GOSUMDB": "off"}
    elif kind:
        raise SystemExit(f"unknown env kind {kind}")
    return env, note


PLAN_TIMEOUT = 600


def plan(script, base, merge, env):
    with tempfile.NamedTemporaryFile("r", suffix=".out") as output:
        started = time.monotonic()
        try:
            result = subprocess.run(["python3", "-I", script, "plan", base, merge], stdout=subprocess.PIPE,
                                    stderr=subprocess.PIPE, text=True, env=env | {"GITHUB_OUTPUT": output.name},
                                    timeout=PLAN_TIMEOUT)
        except subprocess.TimeoutExpired as expired:
            # Round 5: a plan that runs past PLAN_TIMEOUT (F20's backtracking gap) is a row, not a hung job.
            result = subprocess.CompletedProcess(expired.cmd, -9, (expired.stdout or b"").decode(errors="replace"),
                                                 f"harness: plan timed out after {PLAN_TIMEOUT} s")
        seconds = time.monotonic() - started
        outputs = dict(line.split("=", 1) for line in output.read().splitlines() if "=" in line)
    return dict(exit=result.returncode, seconds=round(seconds, 2), outputs=outputs,
                stdout=result.stdout.splitlines(), stderr=result.stderr[-3000:])


def write(out, row):
    with open(out, "a") as file:
        file.write(json.dumps(row) + "\n")
    short = {k: row[k] for k in ("case", "variant", "exit", "seconds", "outputs") if k in row}
    print(json.dumps(short), flush=True)
    for line in row.get("stdout", []):
        print("    " + line[:600], flush=True)
    if row.get("exit"):
        print("    stderr: " + row.get("stderr", "")[-600:], flush=True)


def main(argv):
    scratch = os.environ.get("RUNNER_TEMP") or tempfile.gettempdir()
    print("go:", subprocess.run(["go", "version"], stdout=subprocess.PIPE, text=True).stdout.strip(), shutil.which("go"))
    for name in ("GOMODCACHE", "GOPROXY", "GOTOOLCHAIN", "GOFLAGS", "GOSUMDB", "GOWORK"):
        print(f"  go env {name}:", subprocess.run(["go", "env", name], stdout=subprocess.PIPE, text=True).stdout.strip())
    print("pr script sha256:", hashlib.sha256(open(PR_SCRIPT, "rb").read()).hexdigest())
    if argv[0] in ("cases", "real"):
        variant, out = argv[1], argv[2]
        script = PR_SCRIPT if variant == "pr" else os.path.join(HERE, "mutants", f"{variant}.py")
        print("script:", script, hashlib.sha256(open(script, "rb").read()).hexdigest())
        cases = json.load(open(os.path.join(HERE, "cases.json"))) if argv[0] == "cases" else {}
        real = json.load(open(os.path.join(HERE, "real.json")))
        # Cases in the default environment first, so the partial proxy copies a warm cache.
        ordered = [(n, c) for n, c in cases.items() if not c.get("env")] + [(n, c) for n, c in cases.items() if c.get("env")]
        for name, case in ordered:
            row = dict(case=name, variant=variant, base=case["base"], merge=case["merge"], env=case.get("env", ""))
            try:
                env, note = env_for(case.get("env"), scratch)
            except (OSError, subprocess.SubprocessError) as error:
                write(out, row | dict(exit=-2, seconds=0, outputs={}, stdout=[], stderr=f"harness: {error}"))
                continue
            row |= plan(script, case["base"], case["merge"], env)
            if "server" in note:
                row["proxy_requests"] = note["server"].requests
            if "removed" in note:
                row["removed"] = note["removed"]
            write(out, row)
        for name, commit in real.items():
            parent = git("rev-parse", f"{commit}^1").decode().strip()
            (base, base_added), (merge, merge_added) = overlay(parent), overlay(commit)
            changed = [p for p in git("diff", "--name-only", "--no-renames", "-z", parent, commit).decode().split("\0") if p]
            row = dict(case=name, variant=variant, commit=commit, parent=parent, base=base, merge=merge,
                       overlay_added=[base_added, merge_added], changed=len(changed),
                       masked=[p for p in changed if p in ALWAYS or p.startswith(CHECKER_DIR + "/")])
            row |= plan(script, base, merge, dict(os.environ))
            write(out, row)
    elif argv[0] == "sample":
        shard, shards, out = int(argv[1]), int(argv[2]), argv[3]
        commits = json.load(open(os.path.join(HERE, "sample.json")))
        for index, commit in enumerate(commits):
            if index % shards != shard:
                continue
            parent = git("rev-parse", f"{commit}^1").decode().strip()
            (base, base_added), (merge, merge_added) = overlay(parent), overlay(commit)
            changed = [p for p in git("diff", "--name-only", "--no-renames", "-z", parent, commit).decode().split("\0") if p]
            row = dict(case=f"sample-{index}", variant="pr", commit=commit, parent=parent, base=base, merge=merge,
                       overlay_added=[base_added, merge_added], changed=len(changed),
                       masked=[p for p in changed if p in ALWAYS or p.startswith(CHECKER_DIR + "/")])
            row |= plan(PR_SCRIPT, base, merge, dict(os.environ))
            write(out, row)
    else:
        raise SystemExit(__doc__)


if __name__ == "__main__":
    main(sys.argv[1:])
