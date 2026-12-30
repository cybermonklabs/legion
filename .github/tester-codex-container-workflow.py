#!/usr/bin/env python3
"""Prepare one immutable Codex-only workflow; never fetch, push, build or run hosts locally."""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import fnmatch
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import stat
import subprocess
import sys
import tempfile

BOUNDARIES = ("idle", "before-line", "line-before-record", "record-before-answer", "after-answer")
KINDS = ("direct", "topic", "person", "side-question")
MUTATIONS = ("none", "hide-card-keep-record", "hide-card-drop-record")
FAILURES = (
    "Duplicate or missing conversation effect after replacement",
    "Volume lacked required completion record at deletion",
    "The relay was answered before the completion was in the file",
    "Replacement re-asked side question model",
)
OLD_PRODUCTS = {
    "dec5ec719e74cee2dbc16d58b82b62f3326f426a", "9b8f8ab8d255a1d9dadb06c56495328647d7953a",
    "d1d5492c11b52fb200b1bd7d100c5d04a46c37f2", "efafa944cb8d90c4b6383408c1a90fd0cd6e53ed",
    "24c5687e854abfcb4efca613e56efff6f5ac2b44",
}
CONTROLS = {
    "before-line-record-first": {
        "property": "conversation-effect-lost", "expectedFailure": FAILURES[0],
        "cases": [{"boundary": "before-line", "kind": "direct"}],
        "paths": ["packages/envoy-client/src/host/record-delivery.ts"],
    },
    "side-question-answer-reasked": {
        "property": "side-question-asked-again", "expectedFailure": FAILURES[3],
        "cases": [{"boundary": "line-before-record", "kind": "side-question"},
                  {"boundary": "record-before-answer", "kind": "side-question"}],
        "paths": ["packages/claude-envoy/src/claude-record-delivery.ts", "packages/envoy-client/src/host/identity.ts"],
    },
}
REQUIRED = (
    "codex-new-pod.sh", "codex-container.Dockerfile", "host-records-codex-container-stage.ts",
    "host-records-codex-container-orchestrator.ts", "host-records-codex-container-cuts.ts",
    "host-records-codex-layout.ts", "host-records-codex-host.ts", "host-records-stack.sh",
)
WORKFLOW_PATH = ".github/workflows/tester-schedules.yaml"
RUNTIME_PATH = ".github/tester-codex-container-workflow.py"
RECEIPT_PATH = ".github/tester-codex-container-receipt.json"
AGE_PACKAGE = "1.1.1-1ubuntu0.24.04.3"
SHA = re.compile(r"[0-9a-f]{40}\Z")
HASH = re.compile(r"[0-9a-f]{64}\Z")
RECIPIENT = re.compile(r"age1[qpzry9x8gf2tvdw0s3jn54khce6mua7l]{58}\Z")


def encoded(value):
    return (json.dumps(value, indent=2, sort_keys=True) + "\n").encode()


def digest(value):
    return hashlib.sha256(value).hexdigest()


def save(path, value):
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    path.write_bytes(encoded(value))
    path.chmod(0o600)


def regular(path):
    return stat.S_ISREG(path.lstat().st_mode)


def proof_path(path):
    return fnmatch.fnmatchcase(path, "scripts/e2e/*host-records*") or path in (
        "scripts/e2e/lib/codex-new-pod.sh", "scripts/e2e/lib/codex-container.Dockerfile"
    )


def read_control(path, args, kinds, parser):
    if not regular(path):
        parser.error("--control-manifest must be a regular file, not a symlink")
    raw = path.read_bytes()
    manifest = json.loads(raw)
    name = manifest.get("control")
    if name not in CONTROLS or manifest.get("schema") != 1:
        parser.error("manifest must name one known generated control")
    known = CONTROLS[name]
    if any(manifest.get(key) != known[key] for key in ("property", "expectedFailure", "cases")):
        parser.error("manifest property, exact failure or cases differ from the known control")
    if sorted(row["path"] for row in manifest["sources"]) != known["paths"]:
        parser.error("manifest edited paths differ from the known control")
    if not SHA.fullmatch(manifest.get("product", "")) or manifest.get("requires_held_product") is not True:
        parser.error("manifest must bind one full held product SHA")
    if not HASH.fullmatch(manifest.get("generator_sha256", "")):
        parser.error("manifest lacks its generator SHA256")
    if args.expected_failure != manifest["expectedFailure"] or len(kinds) != 1:
        parser.error("manifest control requires its exact expected failure and one kind")
    if {"boundary": args.boundary, "kind": kinds[0]} not in known["cases"] or args.volume_mutation not in (None, "none"):
        parser.error("manifest does not cover this boundary/kind/mutation tuple")
    patch_info = manifest["patch"]
    if patch_info["file"] != f"{name}.patch":
        parser.error("manifest must name the adjacent control patch")
    patch_path = path.parent / patch_info["file"]
    if not regular(patch_path):
        parser.error("adjacent control patch must be a regular file, not a symlink")
    patch = patch_path.read_bytes()
    if digest(patch) != patch_info["sha256"] or len(patch) != patch_info["bytes"]:
        parser.error("adjacent patch differs from manifest hash or byte count")
    directory = f"scripts/e2e/controls/host-records/{name}"
    binding = {"name": name, "heldProduct": manifest["product"], "property": manifest["property"],
               "manifestPath": f"{directory}/{name}.manifest.json", "manifestSHA256": digest(raw),
               "patchPath": f"{directory}/{name}.patch", "patchSHA256": digest(patch),
               "generatorSHA256": manifest["generator_sha256"]}
    return binding, {binding["manifestPath"]: raw, binding["patchPath"]: patch}


def prepare(argv):
    parser = argparse.ArgumentParser(description=__doc__)
    for flag in ("product", "driver", "boundary", "suffix", "raw-recipient"):
        parser.add_argument(f"--{flag}", required=True, choices=BOUNDARIES if flag == "boundary" else None)
    parser.add_argument("--kinds")
    parser.add_argument("--volume-mutation", choices=MUTATIONS)
    parser.add_argument("--expected-failure", choices=FAILURES)
    parser.add_argument("--control-manifest", type=Path)
    parser.add_argument("--qualification-only", action="store_true", help="Allow old inputs, disable the entire job, and print no push command")
    parser.add_argument("--prepare-only", action="store_true", default=True, help="Always enabled; never pushes")
    parser.add_argument("--repo", type=Path, default=Path.cwd())
    parser.add_argument("--output-dir", type=Path)
    args = parser.parse_args(argv)
    for name in ("product", "driver"):
        if not SHA.fullmatch(getattr(args, name)):
            parser.error(f"--{name} requires a full lowercase 40-character commit SHA")
    if args.product in OLD_PRODUCTS and not args.qualification_only:
        parser.error("withdrawn/superseded product is qualification-only; no real host workflow may use it")
    if not re.fullmatch(r"[a-z0-9][a-z0-9-]{5,63}", args.suffix):
        parser.error("--suffix requires 6–64 lowercase letters, digits or hyphens and must be new")
    if not RECIPIENT.fullmatch(args.raw_recipient):
        parser.error("--raw-recipient requires one public age1 X25519 recipient, never a private identity")
    kinds = args.kinds.split(",") if args.kinds is not None else list(KINDS)
    if not kinds or len(set(kinds)) != len(kinds) or any(kind not in KINDS for kind in kinds):
        parser.error("--kinds requires distinct direct,topic,person,side-question values")
    if args.boundary == "idle" and any(value is not None for value in (args.kinds, args.volume_mutation, args.expected_failure, args.control_manifest)):
        parser.error("idle refuses all cut-only options")
    control, extra_files = (None, {}) if args.control_manifest is None else read_control(args.control_manifest, args, kinds, parser)
    mutation = args.volume_mutation or "none"
    if mutation != "none" and (args.boundary != "record-before-answer" or len(kinds) != 1 or kinds[0] not in ("direct", "topic")):
        parser.error("card/record controls require record-before-answer and one direct/topic kind")
    if args.expected_failure is None:
        if control is not None or mutation == "hide-card-drop-record":
            parser.error("negative control requires its exact expected failure")
    elif control is None:
        repeated = args.expected_failure == FAILURES[0] and len(kinds) == 1 and (
            (args.boundary == "line-before-record" and mutation == "none" and kinds[0] != "side-question") or
            (args.boundary == "record-before-answer" and mutation == "hide-card-drop-record" and kinds[0] in ("direct", "topic")))
        after = args.boundary == "after-answer" and len(kinds) == 1 and mutation == "none" and args.expected_failure in FAILURES[1:3]
        if not (repeated or after):
            parser.error("expected failure does not match boundary/kind/mutation; record-first and re-ask require their matching manifest")
    repo = args.repo.resolve()
    environment = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
    environment.update(GIT_NO_LAZY_FETCH="1", GIT_TERMINAL_PROMPT="0", GIT_OPTIONAL_LOCKS="0")

    def git(*command, data=None, index=None):
        env = environment.copy()
        if index is not None:
            env["GIT_INDEX_FILE"] = str(index)
        return subprocess.run(["git", "--no-replace-objects", "-C", str(repo), *command], input=data,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env, check=True).stdout

    def tree(commit, *paths):
        rows = {}
        for row in git("ls-tree", "-rz", commit, "--", *paths).split(b"\0"):
            if row:
                metadata, path = row.split(b"\t", 1)
                mode, kind, blob = metadata.decode().split()
                rows[path.decode()] = {"mode": mode, "type": kind, "blob": blob}
        return rows

    for value in (args.product, args.driver):
        if git("cat-file", "-t", value).strip() != b"commit":
            parser.error("input is not an available commit; no network fallback")
    if control is not None:
        if control["heldProduct"] in OLD_PRODUCTS and not args.qualification_only:
            parser.error("manifest binds an old held product; no real host workflow may use it")
        git("merge-base", "--is-ancestor", control["heldProduct"], args.product)
    driver_files = {path: entry for path, entry in tree(args.driver, "scripts/e2e").items() if proof_path(path)}
    for name in REQUIRED:
        if f"scripts/e2e/lib/{name}" not in driver_files:
            parser.error(f"qualified driver lacks {name}; integrate and qualify it first")
    for path, entry in driver_files.items():
        if entry["type"] != "blob" or entry["mode"] not in ("100644", "100755"):
            parser.error(f"proof overlay needs a regular committed file: {path}")
    branch = f"scratch/INFRA-8612-tester-codex-container-{args.suffix}"
    if git("for-each-ref", "--format=%(refname)", f"refs/heads/{branch}", f"refs/remotes/origin/{branch}").strip():
        parser.error("suffix already names a locally known branch")
    out = (args.output_dir or Path(__file__).resolve().parent / f"codex-container-run-{args.suffix}").resolve()
    out.mkdir(parents=True, exist_ok=False, mode=0o700)
    source = Path(__file__).resolve().read_bytes()
    created = datetime.now(timezone.utc).isoformat()
    receipt = {
        "schema": 2, "preparedAt": created, "prepareOnly": True, "networkUsed": False,
        "qualificationOnly": args.qualification_only, "product": args.product, "driver": args.driver,
        "boundary": args.boundary, "kinds": None if args.boundary == "idle" else kinds,
        "volumeMutation": mutation, "expectedFailure": args.expected_failure, "control": control,
        "suffix": args.suffix, "branch": branch, "rawRecipient": args.raw_recipient,
        "launcherSHA256": digest(source), "agePackage": AGE_PACKAGE, "workflowPath": WORKFLOW_PATH,
        "productTree": git("rev-parse", f"{args.product}^{{tree}}").decode().strip(),
        "productPackagesTree": git("rev-parse", f"{args.product}:packages").decode().strip(),
        "productInputs": [], "overlay": [], "qualification": "not-run; decrypt and review raw evidence before qualification",
    }
    bindings = tree(args.product, ".codex-pin", ".bun-version", "bun.lock", "package.json", ".github/actions/setup-bun", "packages")
    for path, entry in sorted(bindings.items()):
        if not path.startswith("packages/") or path.endswith(("/package.json", "/go.mod")):
            receipt["productInputs"].append({"path": path, **entry, "sha256": digest(git("cat-file", "blob", entry["blob"]))})
    for path, entry in sorted(driver_files.items()):
        receipt["overlay"].append({"path": path, **entry, "sha256": digest(git("cat-file", "blob", entry["blob"]))})
    environment.update(GIT_AUTHOR_NAME="Legion tester", GIT_AUTHOR_EMAIL="legion-tester@example.invalid",
                       GIT_COMMITTER_NAME="Legion tester", GIT_COMMITTER_EMAIL="legion-tester@example.invalid",
                       GIT_AUTHOR_DATE=created, GIT_COMMITTER_DATE=created)
    with tempfile.TemporaryDirectory(prefix="private-index-", dir=out) as temporary:
        index = Path(temporary) / "index"
        git("read-tree", args.product, index=index)
        for path in tree(args.product, "scripts/e2e"):
            if proof_path(path) and path not in driver_files:
                git("update-index", "--force-remove", "--", path, index=index)
        for path, entry in sorted(driver_files.items()):
            git("update-index", "--add", "--cacheinfo", f"{entry['mode']},{entry['blob']},{path}", index=index)
        for path, content in {**extra_files, RUNTIME_PATH: source, RECEIPT_PATH: encoded(receipt)}.items():
            blob = git("hash-object", "-w", "--stdin", data=content).decode().strip()
            git("update-index", "--add", "--cacheinfo", f"100644,{blob},{path}", index=index)
        fixture_tree = git("write-tree", index=index).decode().strip()
        fixture = git("commit-tree", fixture_tree, "-p", args.product, "-m",
                      f"scratch: compose Codex-only container proof {args.suffix}\n\nLegion-Role: tester").decode().strip()
        command = ["bun", "scripts/e2e/lib/host-records-codex-container-orchestrator.ts", "--product-sha", args.product, "--boundary", args.boundary]
        for key in ("kinds", "volume_mutation", "expected_failure"):
            if getattr(args, key) is not None:
                command += [f"--{key.replace('_', '-')}", getattr(args, key)]
        if control is not None:
            command += ["--control-manifest", control["manifestPath"]]
        workflow = render_workflow(receipt, fixture, shlex.join(command))
        workflow_blob = git("hash-object", "-w", "--stdin", data=workflow.encode()).decode().strip()
        git("update-index", "--add", "--cacheinfo", f"100644,{workflow_blob},{WORKFLOW_PATH}", index=index)
        workflow_tree = git("write-tree", index=index).decode().strip()
        workflow_commit = git("commit-tree", workflow_tree, "-p", fixture, "-m",
                             f"scratch: schedule one Codex container chain {args.suffix}\n\nLegion-Role: tester").decode().strip()
    push = None if args.qualification_only else shlex.join([
        "git", "-C", str(repo), "push", f"--force-with-lease=refs/heads/{branch}:", "origin", f"{workflow_commit}:refs/heads/{branch}"])
    receipt.update(fixture=fixture, fixtureTree=fixture_tree, workflow=workflow_commit, workflowTree=workflow_tree,
                   workflowBlob=workflow_blob, workflowSHA256=digest(workflow.encode()), pushCommand=push)
    save(out / "receipt.json", receipt)
    (out / "workflow.yaml").write_text(workflow)
    print(json.dumps({key: receipt[key] for key in ("product", "driver", "fixture", "workflow", "branch")}, indent=2))
    print(f"receipt={out / 'receipt.json'}")
    print("Prepared only; no push, build, test or host run performed.")
    print(push if push is not None else "Qualification only: job disabled; no push command is supplied.")
    return 0


def render_workflow(receipt, fixture, command):
    template = r'''name: Tester schedules
run-name: 'INFRA-8612 Codex container @@BOUNDARY@@ · @@PRODUCT@@ · @@SUFFIX@@'
on:
  push:
    branches: ['@@BRANCH@@']
permissions:
  contents: read
cache-mode: read
concurrency:
  group: ${{ github.workflow }}-${{ github.event_name }}-${{ github.sha }}
  cancel-in-progress: false
defaults:
  run:
    shell: bash
jobs:
  codex-container:
    if: @@ENABLED@@
    name: Codex container @@BOUNDARY@@
    runs-on: ubuntu-24.04
    cache-mode: read
    timeout-minutes: 90
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          ref: '@@FIXTURE@@'
          fetch-depth: 0
          filter: blob:none
          persist-credentials: false
      - uses: ./.github/actions/setup-bun
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e
        with:
          go-version-file: packages/daemon/go.mod
          go-download-base-url: https://go.dev/dl
          token: ''
          cache: false
      - name: Install existing prerequisites and pinned standard encryption
        run: |
          mkdir -m 700 "$RUNNER_TEMP/codex-raw"
          sudo apt-get update >/dev/null
          sudo apt-get install -y --no-install-recommends tmux socat postgresql-client jq age=@@AGE_PACKAGE@@ >/dev/null
          python3 -c 'import sys; assert sys.version_info >= (3, 11)'
          if [ '@@BOUNDARY@@' = idle ]; then
            test "$(git grep -l -F LEGION_HOST_RECORDS_PROOF_DIR -- packages/claude-envoy | wc -l)" -eq 0 || {
              echo 'Idle baseline requires plain product without proof hooks.' >&2; exit 2;
            }
          fi
          age --encrypt --recipient '@@RECIPIENT@@' --output "$RUNNER_TEMP/age-recipient-check.age" /dev/null
          dpkg-query -W age > "$RUNNER_TEMP/codex-raw/encryption-tool.txt"
          sha256sum "$(command -v age)" >> "$RUNNER_TEMP/codex-raw/encryption-tool.txt"
          docker version
      - run: bun install --frozen-lockfile --ignore-scripts
      - run: bun packages/contracts/scripts/gen-api.ts
      - name: Prepare isolated PostgreSQL and exact fixture binaries
        run: |
          docker run -d --name replacement-pg --cpus 2 --memory 2g --shm-size 1g -p 127.0.0.1::5432 -e POSTGRES_PASSWORD=host-records-private \
            ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 postgres -c max_connections=400
          for _ in $(seq 180); do
            docker exec replacement-pg pg_isready -h 127.0.0.1 -U postgres && break
            sleep 0.5
          done
          docker exec replacement-pg pg_isready -h 127.0.0.1 -U postgres
          port=$(docker port replacement-pg 5432/tcp)
          echo "LEGION_TEST_PG_DSN=postgres://postgres:host-records-private@127.0.0.1:${port##*:}/postgres?sslmode=disable" >> "$GITHUB_ENV"
          b=$RUNNER_TEMP/bins; mkdir -p "$b"
          go -C packages/envoy build -o "$b/natsd" ./internal/testnats/cmd/natsd
          go -C packages/envoy build -o "$b/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
          go -C packages/envoy build -o "$b/calloutd" ./internal/testnats/cmd/calloutd
          go -C packages/envoy build -ldflags '-X main.presenceIntervalBuild=2s' -o "$b/envoy-listener" ./cmd/listener
          go -C packages/envoy build -tags testhooks -o "$b/envoy-dispatch" ./cmd/dispatch
          go -C packages/envoy build -o "$b/dev-oidc-issuer" ./cmd/dev-oidc-issuer
          go -C packages/daemon build -o "$b/legion" ./cmd/legion
          sha256sum "$b"/* > "$RUNNER_TEMP/codex-raw/runner-binaries.sha256"
          cat "$RUNNER_TEMP/codex-raw/runner-binaries.sha256"
      - name: Build one immutable image for the container chain
        run: |
          mkdir -p "$RUNNER_TEMP/codex-image-context"
          docker build --build-arg PROOF_UID="$(id -u)" --build-arg PROOF_GID="$(id -g)" \
            --iidfile "$RUNNER_TEMP/codex-image-id" -f scripts/e2e/lib/codex-container.Dockerfile "$RUNNER_TEMP/codex-image-context"
      - name: Drive only the selected Codex container chain
        env:
          HOST_RECORDS_PREBUILT_DIR: ${{ runner.temp }}/bins
          TMPDIR: ${{ runner.temp }}/container-cache
        run: |
          test "$(git rev-parse HEAD)" = '@@FIXTURE@@'
          mkdir -p "$TMPDIR"
          out=$RUNNER_TEMP/codex-raw
          status=0
          @@COMMAND@@ \
            --image "$(cat "$RUNNER_TEMP/codex-image-id")" \
            --helper "$GITHUB_WORKSPACE/scripts/e2e/lib/codex-new-pod.sh" \
            --evidence-dir "$out/run" --cpus 2 --memory 2g \
            > "$out/controller.stdout" 2> "$out/controller.stderr" || status=$?
          printf '{"exit":%s}\n' "$status" > "$out/controller-exit.json"
          echo "Controller exit: $status; raw logs are encrypted, not printed."
          exit "$status"
      - name: Bind required witnesses and encrypt sensitive raw evidence
        if: always()
        run: |
          umask 077
          python3 .github/tester-codex-container-workflow.py _collect \
            --raw-root "$RUNNER_TEMP/codex-raw" --output-dir "$RUNNER_TEMP/codex-container-upload" \
            --receipt .github/tester-codex-container-receipt.json \
            --fixture '@@FIXTURE@@' --workflow "$GITHUB_SHA" --recipient '@@RECIPIENT@@'
      - name: Upload ciphertext and input/transport records only
        if: always()
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: tester-codex-container-@@BOUNDARY@@-@@SUFFIX@@
          path: |
            ${{ runner.temp }}/codex-container-upload/source-binding.json
            ${{ runner.temp }}/codex-container-upload/transport.json
            ${{ runner.temp }}/codex-container-upload/raw-evidence.tar.gz.age
          if-no-files-found: error
          retention-days: 7
'''
    values = {"BOUNDARY": receipt["boundary"], "PRODUCT": receipt["product"], "SUFFIX": receipt["suffix"],
              "BRANCH": receipt["branch"], "FIXTURE": fixture, "COMMAND": command,
              "AGE_PACKAGE": AGE_PACKAGE, "RECIPIENT": receipt["rawRecipient"],
              "ENABLED": "${{ false }}" if receipt["qualificationOnly"] else "${{ true }}"}
    for key, value in values.items():
        template = template.replace(f"@@{key}@@", value)
    return template


def collect(argv):
    parser = argparse.ArgumentParser()
    for flag in ("raw-root", "output-dir", "receipt", "fixture", "workflow", "recipient"):
        parser.add_argument(f"--{flag}", required=True)
    args = parser.parse_args(argv)
    if not SHA.fullmatch(args.fixture) or not SHA.fullmatch(args.workflow) or not RECIPIENT.fullmatch(args.recipient):
        parser.error("invalid immutable commit or public recipient")
    raw_input = Path(args.raw_root)
    if raw_input.is_symlink():
        parser.error("raw root must not be a symlink")
    raw = raw_input.resolve()
    out = Path(args.output_dir).resolve()
    if raw == out or raw in out.parents:
        parser.error("upload staging must be outside raw evidence")
    raw.mkdir(parents=True, exist_ok=True, mode=0o700)
    out.mkdir(parents=True, exist_ok=False, mode=0o700)
    receipt = json.loads(Path(args.receipt).read_bytes())
    save(raw / "preparation-receipt.json", receipt)
    issues = []

    def witness(relative):
        path = raw / relative
        try:
            at = path
            while at != raw:
                if at.is_symlink():
                    raise ValueError("symlink witness")
                at = at.parent
            if not regular(path):
                raise ValueError("nonregular witness")
            value = json.loads(path.read_bytes())
            if not value or not isinstance(value, (dict, list)):
                raise ValueError("empty or invalid witness")
            return value
        except (OSError, ValueError):
            issues.append(relative)
            return {}

    controller = witness("controller-exit.json")
    source = witness("run/source.json")
    main = witness("run/main.json")
    if not isinstance(controller, dict) or type(controller.get("exit")) is not int:
        issues.append("controller-exit-shape")
        controller = {}
    if not isinstance(source, dict):
        source = {}
        issues.append("source-shape")
    if not isinstance(main, dict):
        main = {}
        issues.append("main-shape")
    if source.get("commit") != args.fixture or source.get("productSHA") != receipt["product"]:
        issues.append("source-commit-binding")
    overlay = {row["path"]: row["sha256"] for row in receipt["overlay"]}
    for field, name in (("helperSHA256", "codex-new-pod.sh"), ("stageSHA256", "host-records-codex-container-stage.ts"),
                        ("cutsSHA256", "host-records-codex-container-cuts.ts"), ("orchestratorSHA256", "host-records-codex-container-orchestrator.ts")):
        if source.get(field) != overlay.get(f"scripts/e2e/lib/{name}"):
            issues.append(field)
    control = receipt["control"]
    if control is not None:
        expected_source_control = {key: control[key] for key in ("name", "heldProduct", "manifestSHA256", "patchSHA256", "generatorSHA256")}
        if source.get("control") != expected_source_control:
            issues.append("source-control-binding")
        for field in ("manifestPath", "patchPath"):
            path = raw / "run" / Path(control[field]).name
            try:
                if not regular(path) or path.is_symlink() or digest(path.read_bytes()) != control[field.replace("Path", "SHA256")]:
                    issues.append(f"control-{field}")
            except OSError:
                issues.append(f"control-{field}")
    elif source.get("control") is not None:
        issues.append("unexpected-source-control")
    boundary = receipt["boundary"]
    if main.get("boundary") != boundary:
        issues.append("main-boundary")
    cuts = witness("run/cut-results.json") if boundary != "idle" else {}
    if controller.get("exit") != 0:
        issues.append("controller-failed-or-incomplete")
        if main.get("complete") is True or main.get("verdict") == "pass":
            issues.append("controller-main-disagreement")
    if controller.get("exit") == 0:
        install = witness("run/codex-install.json")
        if not isinstance(install, dict) or not isinstance(install.get("head"), dict):
            issues.append("install-shape")
        elif install["head"].get("namesProofVariable") is not (boundary not in ("idle", "after-answer")):
            issues.append("packed-proof-hook-boundary")
        if main.get("complete") is not True or main.get("verdict") != "pass":
            issues.append("controller-main-disagreement")
        if boundary == "idle":
            for relative in ("run/A/issue/container-proof/evidence/A/ready.json", "run/B/transfer.json",
                             "run/B/replacement-isolation.json", "run/absent/replacement-isolation.json",
                             "run/B/issue/container-proof/evidence/B/resume-probe.json",
                             "run/absent/issue/container-proof/evidence/absent/resume-probe.json", "run/offline-unfollowed.json"):
                witness(relative)
            for arm in ("A", "B", "absent"):
                for relative in (f"run/{arm}/removed.json", f"run/{arm}/fresh-before-mkdir.json",
                                 f"run/{arm}/issue/container-proof/evidence/{arm}/result.json"):
                    witness(relative)
        elif not isinstance(cuts, dict) or cuts.get("complete") is not True:
            issues.append("cut-result-incomplete")
        else:
            expected_status = "negative-control-observed" if receipt["expectedFailure"] else "observed-pass"
            if cuts.get("status") != expected_status:
                issues.append("cut-result-status")
            kinds = receipt["kinds"]
            for index, kind in enumerate(kinds):
                observation = witness(f"run/cut-{index}-manifest.json")
                if not isinstance(observation, dict) or observation.get("kind") != kind:
                    issues.append(f"cut-{index}-kind")
                for relative in (f"run/cut-{index}/removed.json", f"run/cut-{index}/fresh-before-mkdir.json",
                                 f"run/cut-{index}/issue/container-proof/evidence/cut-{index}/live.json"):
                    witness(relative)
                if boundary != "after-answer":
                    witness(f"run/cut-{index}-at-hold.json")
                    witness(f"run/cut-{index}/before-removal-processes.json")
                if not (boundary == "after-answer" and receipt["expectedFailure"]):
                    for relative in (f"run/cut-{index}-copied-before-resume.json", f"run/cut-{index + 1}/transfer.json",
                                     f"run/cut-{index + 1}/replacement-isolation.json",
                                     f"run/cut-{index + 1}/issue/container-proof/evidence/cut-{index + 1}/before-resume.json",
                                     f"run/cut-{index + 1}/issue/container-proof/evidence/cut-{index + 1}/live.json"):
                        witness(relative)
            if receipt["expectedFailure"] is None:
                witness("run/after-final-model-barrier.json")
                witness(f"run/cut-{len(kinds)}/issue/container-proof/evidence/cut-{len(kinds)}/result.json")
    issues = sorted(set(issues))
    save(raw / "required-witness-check.json", {"issues": issues, "qualification": "raw review required"})
    actual_source = {key: source[key] for key in ("commit", "productSHA", "helperSHA256", "stageSHA256", "cutsSHA256", "orchestratorSHA256")
                     if isinstance(source.get(key), str) and (SHA.fullmatch(source[key]) or HASH.fullmatch(source[key]))}
    save(out / "source-binding.json", {"schema": 2, "fixture": args.fixture, "workflow": args.workflow,
                                       "preparation": receipt, "actualSourceHashes": actual_source})
    ciphertext = out / "raw-evidence.tar.gz.age"
    exclusions = ["run/stack/bin", "run/stack/codex-artifacts/cli/codex", "run/stack/codex-artifacts/cli/npm-home", "run/*/issue/scratch/cache"]
    packed, encrypted_exit = None, None
    try:
        with (raw.parent / "codex-container-archive.stderr").open("wb") as tar_errors, (raw.parent / "codex-container-encryption.stderr").open("wb") as age_errors:
            packing = subprocess.Popen(["tar", *[f"--exclude={raw.name}/{path}" for path in exclusions], "-czf", "-", raw.name],
                                       cwd=raw.parent, stdout=subprocess.PIPE, stderr=tar_errors)
            try:
                encrypted_exit = subprocess.run(["age", "--encrypt", "--recipient", args.recipient, "--output", str(ciphertext)],
                                                stdin=packing.stdout, stdout=subprocess.DEVNULL, stderr=age_errors).returncode
            finally:
                packing.stdout.close()
                packed = packing.wait()
    except OSError:
        encrypted_exit = 127
    encrypted = encrypted_exit == 0 and packed in (0, 1) and ciphertext.is_file()
    transport = {"schema": 2, "rawEncrypted": encrypted, "rawRecipient": args.recipient,
                 "tarExit": packed, "ageExit": encrypted_exit, "archiveExclusions": exclusions,
                 "controllerExit": controller.get("exit") if isinstance(controller, dict) else None,
                 "requiredWitnessesPresentAndBound": not issues, "missingOrInvalidWitnesses": issues,
                 "qualification": "not-completed; decrypt and review all raw cut/control/isolation evidence",
                 "decryptionChecked": False}
    if encrypted:
        with ciphertext.open("rb") as stream:
            transport.update(ciphertextSHA256=hashlib.file_digest(stream, "sha256").hexdigest(), ciphertextBytes=ciphertext.stat().st_size)
    else:
        ciphertext.unlink(missing_ok=True)
    save(out / "transport.json", transport)
    print(json.dumps(transport))
    return 0 if encrypted and packed == 0 and not issues else 1


if __name__ == "__main__":
    try:
        raise SystemExit(collect(sys.argv[2:]) if sys.argv[1:2] == ["_collect"] else prepare(sys.argv[1:]))
    except subprocess.CalledProcessError as error:
        print(f"codex-container-workflow: git operation refused (exit {error.returncode}); no network fallback", file=sys.stderr)
        raise SystemExit(2)
    except (OSError, ValueError, KeyError, TypeError) as error:
        print(f"codex-container-workflow: {type(error).__name__}; operation refused", file=sys.stderr)
        raise SystemExit(2)
