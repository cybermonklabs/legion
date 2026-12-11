#!/usr/bin/env python3
"""Declare prepared browser bytes for the shared service-input writer; run at repo root."""

import argparse
import os
from pathlib import Path
import shutil
import stat
import sys

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "actions/setup-bazel"))
from runtime_inputs import canonical, executable_inputs, file_digest, identity, tree_bytes


def required_tree(path):
    value = tree_bytes(path)
    if not value:
        raise ValueError(f"browser runtime input is missing or empty: {path}")
    return value


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("lane", choices=("full", "pull-request", "references"))
    args = parser.parse_args()

    binaries = Path("packages/envoy/out/dispatch-e2e-broker")
    modes = {}
    for name in ("dispatch", "dev-oidc-issuer", "broker", "requestseed", "natsd"):
        path = binaries / name
        if not path.is_file() or not os.access(path, os.X_OK):
            raise ValueError(f"browser executable is missing or not executable: {path}")
        modes[name] = stat.S_IMODE(path.stat().st_mode)
    artifacts = {
        "binaries": required_tree(binaries),
        "binary_modes": modes,
        "dashboard": required_tree("packages/dispatch/web/dist"),
        "contracts": required_tree("packages/contracts/dist"),
        "generated_api": file_digest("packages/contracts/src/dispatch-api.generated.ts"),
        "openapi": file_digest("packages/contracts/schemas/dispatch-openapi.json"),
    }
    if args.lane == "full":
        legacy = Path(os.environ["DISPATCH_E2E_LEGACY_WEB_DIST"])
        artifacts["legacy_dashboard"] = required_tree(legacy)
        artifacts["legacy_commit"] = file_digest(legacy.parent / "COMMIT")

    # Supplement, rather than replace, the shared runner's executable and library inputs.
    tools = {}
    for name in ("node", "openssl", "weed", "wget", "timeout", "setsid", "env",
                 "tee", "mkfifo", "awk", "tail", "cat", "tr", "cut", "basename",
                 "date", "ls", "ps", "sleep"):
        found = shutil.which(name)
        if found is None:
            raise ValueError(f"browser runtime tool is missing: {name}")
        tools[name] = executable_inputs(Path(found))
    workflow = yaml.safe_load(Path(".github/workflows/dispatch-browser.yaml").read_text())
    container = workflow["jobs"]["shard"]["container"]
    images = {"dispatch-browser": container["image"]}
    settings = {"dispatch-browser": {
        "artifacts": identity(artifacts),
        "tools": tools,
        "container_options": container["options"],
        "postgresql": {
            "connections": int(os.environ["CONNECTIONS"]),
            "server_binaries": identity(required_tree("/usr/lib/postgresql/18/bin")),
        },
    }}
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        output.write("images=" + canonical(images).decode() + "\n")
        output.write("settings=" + canonical(settings).decode() + "\n")


if __name__ == "__main__":
    main()
