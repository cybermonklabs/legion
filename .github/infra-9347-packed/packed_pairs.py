#!/usr/bin/env python3
"""INFRA-9347: three alternating packed pairs on rocq/legion-ci, main before the split against the
split with the settled Dispatch memory fixture.

Brief: CULLLG's Envoy brief of 2026-12-31 (INFRA-9347), on the protocol of Dispatch artifact
`full-margin-larger-packed-md` v1 with the common snapshot of v2. Arm "parent" is arm A, main before
the split; arm "head" is arm B, the split plus the settled fixture. The two label lists are the
Dispatch artifacts `full-margin-larger-labels-txt` v2 (arm A) and `full-margin-15272-coverage-txt` v2
(arm B), held here byte for byte and checked by SHA-256.

Order: pair 1 parent then head, pair 2 head then parent, pair 3 parent then head. Each arm gets a
fresh output base and a fresh repository cache. The comparison clock starts immediately before the
`bazel test` child is spawned and stops when the child is reaped. The Bazel server launch, the
build-service sign-in, the receipt copy, the server shutdown and the cleanup are each timed apart.

Subcommands: checkout, preflight, stage, selftest, arm, summarize. Standard library only.
"""

import argparse
import datetime
import glob
import hashlib
import hmac
import json
import os
import re
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import time
import uuid
import urllib.parse
from pathlib import Path

REPO_URL = "https://github.com/cybermonklabs/legion"
# Arm A: main before the split. Arm B: the split plus the settled fixture, whose first parent is
# #15272's update-branch merge, whose second parent is arm A. LEGION_BASE_SNAPSHOTS is staged from
# arm A's first parent.
PARENT = "92451087c514bb92c0cb676206800bc73ef78b21"
HEAD = "b096d691eaab4e279d2f3de953123b3163ed6510"
SPLIT_MERGE = "6860244cccc19184164fbbfff6ed2bd24e942148"
BASE = "12fcc0b488b065c2243fc3776135201f7dfc75d0"
SHAS = {"parent": PARENT, "head": HEAD}
LABEL_FILES = {"parent": "parent-labels.txt", "head": "head-labels.txt"}
LABEL_SHA256 = {
    "parent": "3e7206e7b256dafc594a305050456bedd9bcf69c6fc78ee4261f1548677f6457",
    "head": "c001ccbe56240b6a1a0ec8e1bcd3585048dd3f7e9c53e35a665c803061ce54e5",
}
LABEL_COUNT = {"parent": 40, "head": 69}
ORDER = [(1, 1, "parent"), (1, 2, "head"), (2, 1, "head"), (2, 2, "parent"), (3, 1, "parent"), (3, 2, "head")]
# The protocol's flags. They come last, so each is the effective value.
MEASURED = [
    "--jobs=256",
    "--nocache_test_results",
    "--remote_accept_cached=false",
    "--build_tests_only",
    "--test_tag_filters=-manual",
    "--keep_going",
]
MARGIN = "dispatch_full_margin_memory"
LEDGER_REGEX = "--remote_download_regex=.*testlogs/.*/test[.]outputs/casecap/go-[^/]*[.]jsonl$"
HERE = Path(__file__).resolve().parent


def now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="microseconds").replace("+00:00", "Z")


def sha256_file(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def git(repo, *args, check=True):
    out = subprocess.run(["git", "-C", str(repo), *args], check=check, capture_output=True, text=True)
    return out.stdout.strip()


def labels(arm):
    path = HERE / LABEL_FILES[arm]
    digest = sha256_file(path)
    names = path.read_text().splitlines()
    problems = []
    if digest != LABEL_SHA256[arm]:
        problems.append(f"{path.name} sha256 {digest}, want {LABEL_SHA256[arm]}")
    if len(names) != LABEL_COUNT[arm]:
        problems.append(f"{path.name} holds {len(names)} labels, want {LABEL_COUNT[arm]}")
    if len(set(names)) != len(names):
        problems.append(f"{path.name} repeats a label")
    bad = [n for n in names if not re.fullmatch(r"//packages/envoy/cmd/dispatch:[a-z0-9_]+", n)]
    if bad:
        problems.append(f"{path.name} has labels outside the expected form: {bad}")
    if f"//packages/envoy/cmd/dispatch:{MARGIN}_test" not in names:
        problems.append(f"{path.name} lacks the {MARGIN}_test target")
    if problems:
        raise SystemExit("labels: " + "; ".join(problems))
    return names, digest


def timed(argv, *, cwd, env, log):
    """The one clock: monotonic time from just before the child is spawned until it is reaped."""
    with open(log, "ab") as out:
        started = now()
        before = time.monotonic_ns()
        child = subprocess.Popen(argv, cwd=cwd, env=env, stdout=out, stderr=subprocess.STDOUT)
        status = child.wait()
        after = time.monotonic_ns()
        finished = now()
    return {"status": status, "started": started, "finished": finished, "seconds": round((after - before) / 1e9, 6)}


def remove_tree(path):
    def writable(func, name, _):
        os.chmod(name, stat.S_IRWXU)
        func(name)

    if os.path.lexists(path):
        for root, dirs, _ in os.walk(path):
            for d in dirs:
                try:
                    os.chmod(os.path.join(root, d), stat.S_IRWXU)
                except OSError:
                    pass
        shutil.rmtree(path, onerror=writable)


# ---------------------------------------------------------------- checkout / preflight / stage


def cmd_checkout(args):
    root = Path(args.root)
    repo = root / "repo"
    repo.mkdir(parents=True)
    git(repo, "init", "-q")
    git(repo, "remote", "add", "origin", REPO_URL + ".git")
    git(repo, "config", "remote.origin.promisor", "true")
    git(repo, "config", "remote.origin.partialclonefilter", "blob:none")
    # Depth 3 holds arm B, the split merge and the merge's parents, so preflight can read the lineage.
    git(repo, "-c", "protocol.version=2", "fetch", "--quiet", "--no-tags", "--filter=blob:none", "--depth=3",
        "origin", PARENT, HEAD)
    for arm, sha in SHAS.items():
        git(repo, "-c", "core.hooksPath=/dev/null", "worktree", "add", "--quiet", "--detach", str(root / "arms" / arm), sha)
    print(json.dumps({arm: git(root / "arms" / arm, "rev-parse", "HEAD") for arm in SHAS}))


def base_of(root):
    base = git(Path(root) / "arms" / "parent", "rev-parse", "--verify", f"{PARENT}^1")
    if base != BASE:
        raise SystemExit(f"{PARENT}^1 is {base}, but the brief stages the comparison base from {BASE}")
    return base


def cmd_preflight(args):
    root = Path(args.root)
    report = {"checked_at": now(), "problems": []}
    p = report["problems"]
    for arm, sha in SHAS.items():
        tree = root / "arms" / arm
        got = git(tree, "rev-parse", "HEAD")
        dirty = git(tree, "status", "--porcelain", "--untracked-files=no")
        report[f"{arm}_head"] = got
        if got != sha:
            p.append(f"{arm} checkout is at {got}, want {sha}")
        if dirty:
            p.append(f"{arm} checkout has changes: {dirty[:200]}")
        names, digest = labels(arm)
        report[f"{arm}_labels"] = {"count": len(names), "sha256": digest}
    parents = git(root / "arms" / "head", "show", "-s", "--format=%P", HEAD).split()
    report["head_parents"] = parents
    if parents != [SPLIT_MERGE]:
        p.append(f"{HEAD}'s parents are {parents}, want [{SPLIT_MERGE}]")
    merge_parents = git(root / "arms" / "head", "show", "-s", "--format=%P", SPLIT_MERGE).split()
    report["split_merge_parents"] = merge_parents
    if PARENT not in merge_parents:
        p.append(f"{PARENT} is not a parent of {SPLIT_MERGE}: {merge_parents}")
    report["comparison_base"] = base_of(root)
    pins = {arm: (root / "arms" / arm / ".bazelversion").read_text().strip() for arm in SHAS}
    report["bazel_pins"] = pins
    if len(set(pins.values())) != 1:
        p.append(f"Bazel pins differ: {pins}")
    tools = {arm: sha256_file(root / "arms" / arm / ".github" / "ci-tools.yaml") for arm in SHAS}
    report["ci_tools_sha256"] = tools
    if len(set(tools.values())) != 1:
        p.append(f".github/ci-tools.yaml differs between the arms: {tools}")
    report["order"] = [{"pair": a, "position": b, "arm": c, "commit": SHAS[c]} for a, b, c in ORDER]
    print(json.dumps(report, indent=2))
    if args.out:
        Path(args.out).write_text(json.dumps(report, indent=2) + "\n")
    if p:
        raise SystemExit("preflight: " + "; ".join(p))


def cmd_stage(args):
    root = Path(args.root)
    base = base_of(root)
    dest = root / "change-base"
    t = timed(["python3", "-I", "bazel/stage-change-base.py", "--fetch-missing-blobs", base, str(dest)],
              cwd=root / "arms" / "head", env=dict(os.environ), log=root / "stage.log")
    print(json.dumps({"comparison_base": base, "snapshots": str(dest), **t}))
    if t["status"]:
        raise SystemExit(f"stage-change-base exited {t['status']}; see {root / 'stage.log'}")


# ---------------------------------------------------------------- the command of one arm


def remote_flags(path):
    if not path:
        return []
    flags = [line for line in Path(path).read_text().splitlines() if line]
    if "--remote_instance_name=rocq/legion-ci" not in flags or "--config=remote" not in flags:
        raise SystemExit("the sign-in flags do not name --config=remote and rocq/legion-ci")
    return flags


def startup_args(bazel, output_base):
    # CI's Build and test puts -Xmx8g on each command line when it signs in (ci-build-and-test.sh).
    return [bazel, f"--output_base={output_base}", "--host_jvm_args=-Xmx8g"]


def test_args(*, sha, base, snapshots, repo_cache, invocation, bep, exec_log, remote, names, dry_run):
    args = [
        "test",
        # CI's Build and test options (.github/workflows/ci.yaml), less the package-part receipt.
        "--config=ci",
        "--remote_download_minimal",
        "--flaky_test_attempts=1",
        "--package_path=%workspace%",
        "--nobuild_runfile_links",
        "--skip_incompatible_explicit_targets",
        f"--repo_env=LEGION_BASE_SHA={base}",
        "--repo_env=LEGION_BASE_KIND=merged-range",
        f"--repo_env=LEGION_BASE_SNAPSHOTS={snapshots}",
        "--repo_env=REGISTRY_MODE=merged-range",
        f"--repo_env=REGISTRY_BASE_SHA={base}",
        f"--repo_env=REGISTRY_HEAD_SHA={sha}",
        f"--build_metadata=COMMIT_SHA={sha}",
        f"--build_metadata=REPO_URL={REPO_URL}",
        # A fresh, empty repository cache for this arm: no download carries over from another arm.
        f"--repository_cache={repo_cache}",
        f"--repo_contents_cache={repo_cache}/contents",
        # CI's test step.
        "--test_timeout=60,300,900,4200",
        f"--build_event_json_file={bep}",
        f"--execution_log_compact_file={exec_log}",
        f"--invocation_id={invocation}",
        # The build service's sign-in (build-service.sh), as CI appends it.
        *remote,
        # The Go case ledgers, as the merge runner's uncached mode downloads them.
        LEDGER_REGEX,
        *MEASURED,
    ]
    if dry_run:
        args.append("--nobuild")
    return [*args, "--", *names]


# ---------------------------------------------------------------- reading what Bazel wrote


def read_bep(path, sha, names, dry_run):
    found = {"commit_sha": [], "tests": [], "problems": [], "configured": set(), "completed": {}, "elapsed": None,
             "options": None, "exit": None, "summaries": {}}
    if not Path(path).exists():
        found["problems"].append("no Build Event Protocol file")
        return found
    with open(path) as stream:
        for line in stream:
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                found["problems"].append("a line of the event file is not JSON (cut off?)")
                continue
            ident = event.get("id", {})
            if "buildMetadata" in event:
                found["commit_sha"].append(event["buildMetadata"].get("metadata", {}).get("COMMIT_SHA"))
            if "optionsParsed" in event:
                found["options"] = event["optionsParsed"].get("explicitCmdLine")
            if "targetConfigured" in ident:
                found["configured"].add(ident["targetConfigured"]["label"])
            if "targetCompleted" in ident:
                found["completed"][ident["targetCompleted"]["label"]] = bool(event.get("completed", {}).get("success"))
            if "buildFinished" in ident:
                found["exit"] = event.get("finished", {}).get("exitCode", {})
            if "buildMetrics" in event:
                found["elapsed"] = event["buildMetrics"].get("timingMetrics", {}).get("wallTimeInMs")
            if "testSummary" in ident:
                found["summaries"][ident["testSummary"]["label"]] = event.get("testSummary", {})
            if "testResult" in event:
                test, rid = event["testResult"], ident["testResult"]
                info = test.get("executionInfo", {})
                found["tests"].append({
                    "label": rid["label"], "run": rid.get("run"), "shard": rid.get("shard"), "attempt": rid.get("attempt"),
                    "status": test.get("status"), "cached_locally": bool(test.get("cachedLocally")),
                    "cached_remotely": bool(info.get("cachedRemotely")), "strategy": info.get("strategy"),
                    "hostname": info.get("hostname"),
                    "start_ms": int(test.get("testAttemptStartMillisEpoch", 0) or 0),
                    "duration_ms": int(test.get("testAttemptDurationMillis", 0) or 0),
                    "outputs": [o.get("name") for o in test.get("testActionOutput", [])],
                })
    p = found["problems"]
    if found["commit_sha"] != [sha]:
        p.append(f"COMMIT_SHA metadata {found['commit_sha']}, want [{sha}]")
    if found["exit"] is None:
        p.append("UNKNOWN: the event file has no buildFinished event (cut off?)")
    missing = sorted(set(names) - found["configured"])
    if missing:
        p.append(f"labels not configured: {missing}")
    if not dry_run:
        seen = {t["label"] for t in found["tests"]}
        if set(names) - seen:
            p.append(f"UNKNOWN: no test attempt for {sorted(set(names) - seen)}")
        if seen - set(names):
            p.append(f"test attempts outside the list: {sorted(seen - set(names))}")
        cached = [t["label"] for t in found["tests"] if t["cached_locally"] or t["cached_remotely"]]
        if cached:
            p.append(f"cached results: {sorted(set(cached))}")
        unstarted = [t["label"] for t in found["tests"] if t["start_ms"] <= 0]
        if unstarted:
            p.append(f"attempts with no start time: {sorted(set(unstarted))}")
        local = sorted({f"{t['label']} ({t['strategy']})" for t in found["tests"] if t["strategy"] != "remote"})
        if local:
            p.append(f"attempts not executed by the remote executor: {local}")
        keys = [(t["label"], t["run"], t["shard"], t["attempt"]) for t in found["tests"]]
        if len(keys) != len(set(keys)):
            p.append("duplicated test attempts")
        for label in names:
            summary = found["summaries"].get(label)
            if summary is None:
                continue
            if not summary:
                p.append(f"UNKNOWN: {label}'s test summary was aborted")
                continue
            want = int(summary.get("shardCount", 1) or 1) * int(summary.get("runCount", 1) or 1)
            got = len({(t["run"], t["shard"]) for t in found["tests"] if t["label"] == label})
            if got != want:
                p.append(f"UNKNOWN: {label} reported {got} of {want} shard runs")
        if set(names) - set(found["summaries"]):
            p.append(f"UNKNOWN: no test summary for {sorted(set(names) - set(found['summaries']))}")
    elif found["tests"]:
        p.append("a --nobuild dry run reported test attempts")
    found["configured"] = sorted(found["configured"])
    return found


def copy_reports(output_base, dest, names):
    """Copies each label's test.xml, test.log and Go case ledgers, shard by shard, and reads the ledgers."""
    copied, ledgers = {}, {}
    for label in names:
        target = label.split(":", 1)[1]
        pattern = os.path.join(output_base, "execroot", "_main", "bazel-out", "*", "testlogs", "packages", "envoy",
                               "cmd", "dispatch", target)
        roots = sorted(glob.glob(pattern))
        files = []
        for root in roots:
            for path in sorted(glob.glob(os.path.join(root, "**", "*"), recursive=True)):
                rel = os.path.relpath(path, root)
                keep = os.path.basename(path) in ("test.xml", "test.log") or re.fullmatch(
                    r"(.*/)?test\.outputs/casecap/go-[^/]*\.jsonl", rel)
                if not keep or not os.path.isfile(path):
                    continue
                out = dest / target / rel
                out.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(path, out)
                files.append(rel)
                if rel.endswith(".jsonl"):
                    rows = []
                    for line in Path(path).read_text(errors="replace").splitlines():
                        try:
                            rows.append(json.loads(line))
                        except json.JSONDecodeError:
                            rows.append({"unparsed": line[:200]})
                    ledgers.setdefault(target, []).append({"file": rel, "rows": rows})
        copied[target] = files
    return copied, ledgers


# ---------------------------------------------------------------- one arm


def cmd_arm(args):
    pair, position = args.pair, args.position
    matches = [arm for a, b, arm in ORDER if (a, b) == (pair, position)]
    if len(matches) != 1:
        raise SystemExit(f"no arm at pair {pair} position {position}")
    arm = matches[0]
    sha, names = SHAS[arm], labels(arm)[0]
    root = Path(args.root)
    source = root / "arms" / arm
    if git(source, "rev-parse", "HEAD") != sha or git(source, "status", "--porcelain", "--untracked-files=no"):
        raise SystemExit(f"{source} is not a clean checkout of {sha}")
    base = base_of(root)
    snapshots = root / "change-base"
    if not snapshots.is_dir():
        raise SystemExit(f"no staged comparison base at {snapshots}")
    ident = f"{pair}-{position}-{arm}-{sha[:12]}"
    private = Path(args.private) / ident
    private.mkdir(parents=True)
    output_base = root / "ob" / ident
    repo_cache = root / "rc" / ident
    for path in (output_base, repo_cache):
        if path.exists():
            raise SystemExit(f"{path} exists: an arm's output base and repository cache must be fresh")
    output_base.mkdir(parents=True)
    repo_cache.mkdir(parents=True)
    remote = remote_flags(args.remote_flags)
    if args.mode == "measure" and not remote:
        raise SystemExit("a measured arm needs the build service's sign-in flags")
    invocation = str(uuid.uuid4())
    bep, exec_log, log = private / "bep.json", private / "exec.binpb.zst", private / "bazel.log"
    env = {k: v for k, v in os.environ.items() if not k.startswith(("ACTIONS_ID_TOKEN", "BUILD_SERVICE"))
           and k not in ("GITHUB_TOKEN", "GH_TOKEN")}
    env.update(GITHUB_SHA=sha, GITHUB_WORKSPACE=str(source), LEGION_BASE_SHA=base, LEGION_BASE_SNAPSHOTS=str(snapshots),
               CI="true", GITHUB_ACTIONS="true")
    startup = startup_args(args.bazel, output_base)
    command = test_args(sha=sha, base=base, snapshots=snapshots, repo_cache=repo_cache, invocation=invocation, bep=bep,
                        exec_log=exec_log, remote=remote, names=names, dry_run=args.mode == "dryrun")
    receipt = {
        "issue": "INFRA-9347", "pull_request": "cybermonklabs/legion#15272", "mode": args.mode,
        "pair": pair, "position": position, "arm": arm, "commit": sha, "comparison_base": base,
        "order": [f"{a}-{b}-{c}" for a, b, c in ORDER],
        "labels": names, "labels_sha256": LABEL_SHA256[arm],
        "invocation_id": invocation, "argv": [*startup, *command],
        "route": "remote execution, Buildbarn instance rocq/legion-ci, signed in as Legion GitHub CI (build-service.sh)"
                 if remote else "local analysis only (no sign-in)",
        "worker_image_digest": next((f.split("@", 1)[1] for f in remote
                                     if f.startswith("--remote_default_exec_properties=container-image=") and "@" in f), None),
        "runner": {k: os.environ.get(k) for k in ("GITHUB_REPOSITORY", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB",
                                                   "GITHUB_REF", "GITHUB_SHA_DRIVER", "RUNNER_NAME", "RUNNER_ENVIRONMENT",
                                                   "ImageOS", "ImageVersion")},
        "host": {"hostname": socket.gethostname(), "cpus": os.cpu_count(), "affinity": sorted(os.sched_getaffinity(0)),
                 "mem_total_kb": next((int(l.split()[1]) for l in open("/proc/meminfo") if l.startswith("MemTotal:")), None)},
        "phase_seconds": {"sign_in": args.signin_seconds},
    }
    receipt["client"] = client_identity(remote, root)
    (private / "receipt.json").write_text(json.dumps(receipt, indent=2) + "\n")
    version = subprocess.run([args.bazel, "--version"], capture_output=True, text=True, cwd=source, env=env)
    receipt["bazel_version"] = version.stdout.strip()
    # Launch: the server for the fresh output base starts here, off the comparison clock.
    launch = timed([*startup, "info", "release"], cwd=source, env=env, log=private / "launch.log")
    receipt["launch"] = launch
    receipt["phase_seconds"]["launch"] = launch["seconds"]
    if launch["status"]:
        receipt["finished"] = False
        receipt["problems"] = [f"bazel info exited {launch['status']} before the measured command"]
        (private / "receipt.json").write_text(json.dumps(receipt, indent=2) + "\n")
        raise SystemExit(receipt["problems"][0])
    # The comparison clock.
    clock = timed([*startup, *command], cwd=source, env=env, log=log)
    receipt["build_and_test"] = clock
    receipt["build_and_test_wall_s"] = clock["seconds"]
    receipt["bazel_exit"] = clock["status"]
    # Receipt transfer, off the clock.
    collect_started = time.monotonic_ns()
    bep_read = read_bep(bep, sha, names, args.mode == "dryrun")
    receipt["bazel_reported_wall_ms"] = bep_read["elapsed"]
    receipt["bazel_build_finished_exit"] = bep_read["exit"]
    receipt["explicit_options"] = bep_read["options"]
    receipt["test_attempts"] = bep_read["tests"]
    receipt["test_summaries"] = bep_read["summaries"]
    copied, ledgers = copy_reports(output_base, private / "testlogs", names)
    receipt["reports_copied"] = copied
    receipt["margin_ledgers"] = {t: v for t, v in ledgers.items() if MARGIN in t}
    (private / "ledgers.json").write_text(json.dumps(ledgers, indent=1) + "\n")
    receipt["phase_seconds"]["receipt_copy"] = round((time.monotonic_ns() - collect_started) / 1e9, 6)
    shutdown = timed([*startup, "shutdown"], cwd=source, env=env, log=private / "shutdown.log")
    receipt["phase_seconds"]["shutdown"] = shutdown["seconds"]
    cleanup_started = time.monotonic_ns()
    remove_tree(output_base)
    remove_tree(repo_cache)
    receipt["phase_seconds"]["cleanup"] = round((time.monotonic_ns() - cleanup_started) / 1e9, 6)
    problems = list(bep_read["problems"])
    if args.mode == "dryrun":
        # `bazel test --nobuild` analyzes, then exits 1 with "Unable to run tests"; it executes nothing.
        text = Path(log).read_text(errors="replace")
        analyzed = f"INFO: Found {len(names)} test targets" in text and "Unable to run tests" in text \
            and re.search(r"INFO: Build completed successfully, 0 total actions", text) is not None
        if clock["status"] != 1 or not analyzed:
            problems.append(f"dry run: bazel test --nobuild exited {clock['status']} without analyzing all {len(names)} tests")
    elif clock["status"] not in (0, 3):
        problems.append(f"bazel test exited {clock['status']}")
    if args.mode == "measure":
        for label in names:
            if MARGIN in label and not ledgers.get(label.split(":", 1)[1]):
                problems.append(f"UNKNOWN: no Go case ledger for {label}")
    receipt["finished"] = clock["status"] in (0, 3) if args.mode == "measure" else not problems
    receipt["problems"] = problems
    receipt["completed_at"] = now()
    (private / "receipt.json").write_text(json.dumps(receipt, indent=2) + "\n")
    print(f"{ident}: bazel exit {clock['status']}, build-and-test {clock['seconds']:.3f} s, launch {launch['seconds']:.3f} s, "
          f"{len(bep_read['tests'])} test attempts, {len(problems)} problem(s)", flush=True)
    for line in problems:
        print(f"  problem: {line}", flush=True)
    if problems:
        raise SystemExit(1)


# ---------------------------------------------------------------- the clock's own check


FAKE_BAZEL = r"""#!/usr/bin/env python3
import os, sys, time, json
args = sys.argv[1:]
name = os.path.basename(sys.argv[0])
# startup options come before the command
cmd = next(a for a in args if not a.startswith("--"))
if cmd == "info":
    time.sleep(float(name.split("-")[-2]))  # launch seconds encoded in the file name
    print("release 8.9.0")
elif cmd == "test":
    time.sleep(float(name.split("-")[-1]))  # test seconds encoded in the file name
    bep = next(a.split("=", 1)[1] for a in args if a.startswith("--build_event_json_file="))
    open(bep, "w").write(json.dumps({"id": {}, "buildMetadata": {"metadata": {"COMMIT_SHA": "x"}}}) + "\n")
elif cmd == "shutdown":
    pass
"""


def cmd_selftest(args):
    """Proves the clock reads the interval of the test command alone, and that the check can fail."""
    launch_s, test_s, tolerance = 2.0, 5.0, 0.25
    with tempfile.TemporaryDirectory(prefix="packed-selftest-") as scratch:
        scratch = Path(scratch)
        fake = scratch / f"fake-bazel-{launch_s}-{test_s}"
        fake.write_text(FAKE_BAZEL)
        fake.chmod(0o755)
        startup = startup_args(str(fake), scratch / "ob")
        command = test_args(sha="x", base="y", snapshots=scratch, repo_cache=scratch / "rc", invocation="i",
                            bep=scratch / "bep.json", exec_log=scratch / "exec", remote=[], names=["//a:b"], dry_run=False)
        env = dict(os.environ)
        launch = timed([*startup, "info", "release"], cwd=scratch, env=env, log=scratch / "launch.log")
        clock = timed([*startup, *command], cwd=scratch, env=env, log=scratch / "test.log")
        # The control: the same instrument around launch and test together must read about 7 s, and
        # the 5 s check must refuse it. A clock that started at launch would show here.
        control_start = time.monotonic_ns()
        timed([*startup, "info", "release"], cwd=scratch, env=env, log=scratch / "c1.log")
        timed([*startup, *command], cwd=scratch, env=env, log=scratch / "c2.log")
        control = (time.monotonic_ns() - control_start) / 1e9
        wall = (datetime.datetime.fromisoformat(clock["finished"].rstrip("Z")) -
                datetime.datetime.fromisoformat(clock["started"].rstrip("Z"))).total_seconds()
    result = {
        "expected": {"launch_s": launch_s, "test_s": test_s, "tolerance_s": tolerance},
        "launch_s": launch["seconds"], "clock_s": clock["seconds"], "clock_wall_iso_s": round(wall, 6),
        "control_launch_plus_test_s": round(control, 6),
        "clock_within_tolerance": abs(clock["seconds"] - test_s) <= tolerance,
        "launch_within_tolerance": abs(launch["seconds"] - launch_s) <= tolerance,
        "control_refused_by_check": abs(control - test_s) > tolerance,
        "measured_command_starts_with": [Path(a).name if i == 0 else a for i, a in enumerate((*startup, *command)[:4])],
    }
    print(json.dumps(result, indent=2))
    if args.out:
        Path(args.out).write_text(json.dumps(result, indent=2) + "\n")
    if not (result["clock_within_tolerance"] and result["launch_within_tolerance"] and result["control_refused_by_check"]):
        raise SystemExit("selftest: the clock does not read the stated interval")


# ---------------------------------------------------------------- summary


def client_identity(remote, root):
    """The client host, its CPU and memory, and its path to the executor, for the pair check.

    The executor's endpoint and address are private, so the receipt holds only an HMAC of each, keyed
    with a salt that stays in this job's private root: equal values give equal HMACs within the job."""
    salt_file = Path(root) / "client-salt"
    if not salt_file.exists():
        salt_file.write_bytes(os.urandom(32))
        salt_file.chmod(0o600)
    salt = salt_file.read_bytes()

    def keyed(text):
        return hmac.new(salt, text.encode(), hashlib.sha256).hexdigest()

    cpuinfo = Path("/proc/cpuinfo").read_text(errors="replace").splitlines()
    client = {
        "hostname": socket.gethostname(), "runner_name": os.environ.get("RUNNER_NAME"),
        "boot_id": Path("/proc/sys/kernel/random/boot_id").read_text().strip(),
        "cpus": os.cpu_count(), "affinity": sorted(os.sched_getaffinity(0)),
        "cpu_model": next((l.split(":", 1)[1].strip() for l in cpuinfo if l.startswith("model name")), None),
        "mem_total_kb": next((int(l.split()[1]) for l in open("/proc/meminfo") if l.startswith("MemTotal:")), None),
    }
    executor = next((f.split("=", 1)[1] for f in remote if f.startswith("--remote_executor=")), None)
    if executor is None:
        client["executor"] = "none (local analysis only)"
        return client
    parts = urllib.parse.urlsplit(executor)
    try:
        addresses = sorted({a[4][0] for a in socket.getaddrinfo(parts.hostname, parts.port or 443, proto=socket.IPPROTO_TCP)})
    except OSError as error:
        addresses = [f"unresolved: {error.__class__.__name__}"]
    route = subprocess.run(["ip", "-o", "route", "get", addresses[0]], capture_output=True, text=True)
    words = route.stdout.split()
    client.update(
        executor_endpoint_hmac=keyed(executor), executor_addresses_hmac=keyed(",".join(addresses)),
        executor_address_count=len(addresses),
        executor_route_device=words[words.index("dev") + 1] if "dev" in words else f"UNKNOWN: ip route get exited {route.returncode}",
    )
    return client


def cmd_summarize(args):
    rows = []
    for path in sorted(Path(args.published).glob("*/receipt.json")):
        r = json.loads(path.read_text())
        leaves = {}
        for target, files in (r.get("margin_ledgers") or {}).items():
            for f in files:
                for row in f["rows"]:
                    if "case" in row:
                        leaves.setdefault(target, []).append({k: row.get(k) for k in ("case", "status", "seconds", "wait")})
        rows.append({
            "arm": path.parent.name, "mode": r.get("mode"), "commit": r.get("commit"), "bazel_exit": r.get("bazel_exit"),
            "build_and_test_wall_s": r.get("build_and_test_wall_s"), "bazel_reported_wall_ms": r.get("bazel_reported_wall_ms"),
            "phase_seconds": r.get("phase_seconds"), "test_attempts": len(r.get("test_attempts") or []),
            "invocation_id": r.get("invocation_id"), "problems": r.get("problems"), "margin_cases": leaves,
            "pair": r.get("pair"), "position": r.get("position"), "client": r.get("client"),
        })
    # INFRA-9347's architect: every arm must run from the same client host, CPU, memory and path to the
    # executor. A pair whose two arms differ in any of these, or lack the record, is UNKNOWN.
    pairs = {}
    for row in rows:
        pairs.setdefault(row["pair"], []).append(row)
    verdicts = {}
    for pair, arms in sorted(pairs.items(), key=lambda x: str(x[0])):
        clients = [a.get("client") for a in arms]
        if len(arms) != 2:
            verdicts[pair] = f"UNKNOWN: {len(arms)} arm receipt(s), want 2"
        elif not all(clients):
            verdicts[pair] = "UNKNOWN: an arm has no client record"
        else:
            differ = sorted(k for k in set(clients[0]) | set(clients[1]) if clients[0].get(k) != clients[1].get(k))
            verdicts[pair] = f"UNKNOWN: the arms' clients differ in {differ}" if differ else "same client"
    every = [a.get("client") for a in rows]
    across = sorted({k for c in every if c for k in c if any((d or {}).get(k) != c.get(k) for d in every)})
    summary = {"written_at": now(), "pair_client_check": verdicts, "client_fields_differing_across_all_arms": across,
               "arms": rows}
    text = json.dumps(summary, indent=2)
    print(text)
    if args.out:
        Path(args.out).write_text(text + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    s = sub.add_parser("checkout")
    s.add_argument("--root", required=True)
    s.set_defaults(func=cmd_checkout)
    s = sub.add_parser("preflight")
    s.add_argument("--root", required=True)
    s.add_argument("--out")
    s.set_defaults(func=cmd_preflight)
    s = sub.add_parser("stage")
    s.add_argument("--root", required=True)
    s.set_defaults(func=cmd_stage)
    s = sub.add_parser("selftest")
    s.add_argument("--out")
    s.set_defaults(func=cmd_selftest)
    s = sub.add_parser("arm")
    s.add_argument("--root", required=True)
    s.add_argument("--private", required=True, help="directory for Bazel's files before redaction")
    s.add_argument("--pair", type=int, required=True)
    s.add_argument("--position", type=int, required=True)
    s.add_argument("--mode", choices=("measure", "dryrun"), required=True)
    s.add_argument("--bazel", required=True)
    s.add_argument("--remote-flags", help="file with build-service.sh sign-in's options, one per line")
    s.add_argument("--signin-seconds", type=float)
    s.set_defaults(func=cmd_arm)
    s = sub.add_parser("summarize")
    s.add_argument("--published", required=True)
    s.add_argument("--out")
    s.set_defaults(func=cmd_summarize)
    args = parser.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
