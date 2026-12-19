#!/usr/bin/env python3
"""A stand-in gh for the pull-request gate's scripts (pr-state.sh, cancel-runs.sh, gate.sh and
start-approved-tests.sh), shared by gate.test.sh and ci-route.test.sh, which copy it to bin/gh.

It logs each call to FAKE_CALLS and answers from the files under FAKE_DIR: state.json (the GraphQL
answer), runs.json (the list of ci.yaml runs), checks.json (the head's ci-ok check runs),
jobs-<run>-<attempt>.json (an attempt's jobs), artifacts/<run>/<artifact name>/ (what `gh run
download` copies: with --name, into --dir; with --pattern, each artifact whose name matches into
--dir/<artifact name>/, as gh does), status-<run> (the statuses a run reads as, one each read, the
last kept), post-<run>-<verb>.txt (a write that fails, with that error) and fail-<name> (a read of
<name> that fails; fail-download-<run> for a download of that run's artifacts). Any other call
fails, naming it.
"""
import fnmatch
import json
import os
import shutil
import subprocess
import sys

args = sys.argv[1:]
base = os.environ["FAKE_DIR"]
with open(os.environ["FAKE_CALLS"], "a") as log:
    log.write(" ".join(args).replace("\n", " ") + "\n")


def answer(name, filter_=None):
    failing = os.path.join(base, f"fail-{name}")
    if os.path.exists(failing):
        sys.stderr.write(open(failing).read())
        sys.exit(1)
    text = open(os.path.join(base, name)).read()
    if filter_:
        text = subprocess.run(["jq", "-r", filter_], input=text, capture_output=True, text=True, check=True).stdout
    sys.stdout.write(text)
    sys.exit(0)


jq = args[args.index("--jq") + 1] if "--jq" in args else None
if args[:2] == ["api", "rate_limit"]:
    print(json.dumps({"resources": {"core": {"remaining": 5000, "reset": 0}, "graphql": {"remaining": 5000, "reset": 0}}}))
elif args[:2] == ["api", "graphql"]:
    answer("state.json")
elif args[0] == "api" and "/actions/workflows/ci.yaml/runs?" in args[1]:
    answer("runs.json", jq)
elif args[0] == "api" and "/check-runs?check_name=ci-ok" in args[1]:
    answer("checks.json", jq)
elif args[0] == "api" and "/attempts/" in args[1] and "/jobs?" in args[1]:
    run, _, attempt = args[1].split("/actions/runs/")[1].split("/")[:3]
    answer(f"jobs-{run}-{attempt}.json", jq)
elif args[0] == "api" and args[1].rsplit("/", 1)[-1].isdigit() and "/actions/runs/" in args[1]:
    run = args[1].rsplit("/", 1)[-1]
    path = os.path.join(base, f"status-{run}")
    statuses = open(path).read().split() if os.path.exists(path) else ["completed"]
    if len(statuses) > 1:
        open(path, "w").write(" ".join(statuses[1:]))
    print(json.dumps({"status": statuses[0]}) if not jq else statuses[0])
elif args[:2] == ["run", "download"]:
    failing = os.path.join(base, f"fail-download-{args[2]}")
    if os.path.exists(failing):
        sys.stderr.write(open(failing).read())
        sys.exit(1)
    root = os.path.join(base, "artifacts", args[2])
    into = args[args.index("--dir") + 1]
    if "--pattern" in args:
        pattern = args[args.index("--pattern") + 1]
        names = sorted(name for name in (os.listdir(root) if os.path.isdir(root) else []) if fnmatch.fnmatch(name, pattern))
        sources = [(os.path.join(root, name), os.path.join(into, name)) for name in names]
    else:
        source = os.path.join(root, args[args.index("--name") + 1])
        sources = [(source, into)] if os.path.isdir(source) else []
    if not sources:
        # As gh 2.106.0 says it: one line for a run with no artifact, another for a run with others.
        held = os.listdir(root) if os.path.isdir(root) else []
        sys.stderr.write("no artifact matches any of the names or patterns provided\n" if held
                         else "no valid artifacts found to download\n")
        sys.exit(1)
    for source, target in sources:
        shutil.copytree(source, target, dirs_exist_ok=True)
elif args[:3] == ["api", "-X", "POST"]:
    run, verb = args[3].split("/")[-2:]
    failing = os.path.join(base, f"post-{run}-{verb}.txt")
    if os.path.exists(failing):
        sys.stderr.write(open(failing).read())
        sys.exit(1)
else:
    sys.exit(f"fake gh: unexpected call {args}")
