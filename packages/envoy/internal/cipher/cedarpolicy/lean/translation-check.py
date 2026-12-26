#!/usr/bin/env python3
"""Check that the theorems about the Go are about the Go that translation.lock records.

generate  Check the inputs, run the lock's generators into a new directory, and compare every file
          they write. --install then copies those files into a Lake project.
consumed  Compare the generated files in a Lake project, and its Lean and Perennial, with the lock.
          Run it after the build: it is what ties the files Lean read to the lock.

Exit 0: everything matches. Exit 1: a difference, one line for each. Exit 2: unknown, because an
input is missing, a generator failed, or the lock lacks a table.

cedar-go is resolved by the Go toolchain, in the module, under the one environment every call here
uses: a replacement, a version other than the lock's, a checksum other than the lock's, or a
directory whose bytes hash to something else is a difference. Nothing here searches a cache by
name, so the directory read is the directory the build resolves.

The lock's `commit` is provenance and is not checked: the file digests identify the source.
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import tomllib
from pathlib import Path

KINDS = {"goose": "Code", "proofgen": "GeneratedProof"}

# One environment for `go`, for `go list`, and for the generators, so the module a tool resolves is
# the module another tool reads. GOMODCACHE and GOPATH are the caller's; everything else is fixed.
GO_ENV = {"GOTOOLCHAIN": "local", "GOFLAGS": "", "GOWORK": "off", "GOOS": "linux", "GOARCH": "amd64",
          "CGO_ENABLED": "0"}


class Unknown(Exception):
    pass


def sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def get(lock: dict, *keys: str):
    node = lock
    for key in keys:
        node = node.get(key) if isinstance(node, dict) else None
        if not node:
            raise Unknown(f"translation.lock has no {'.'.join(keys)}")
    return node


def output(argv: list[str], cwd: Path | None = None) -> str:
    done = subprocess.run(argv, cwd=cwd, capture_output=True, text=True)
    if done.returncode != 0:
        raise Unknown(f"{' '.join(argv)} exited {done.returncode}: {done.stderr.strip()[-300:]}")
    return done.stdout


def compare(what: str, recorded: str, found: str) -> list[str]:
    return [] if recorded == found else [f"{what}: recorded {recorded}, found {found}"]


def module_hash(root: Path, prefix: str) -> str:
    """Go's h1 hash of a module directory (golang.org/x/mod/sumdb/dirhash, Hash1)."""
    names = sorted(f"{prefix}/{p.relative_to(root).as_posix()}" for p in root.rglob("*") if p.is_file())
    lines = "".join(f"{sha256(root / n[len(prefix) + 1:])}  {n}\n" for n in names)
    return "h1:" + base64.b64encode(hashlib.sha256(lines.encode()).digest()).decode()


def check_tools(lock: dict) -> list[str]:
    go, perennial = get(lock, "generators", "go"), get(lock, "generators", "perennial")
    found = compare("go", f"go{go}", output(["go", "env", "GOVERSION"]).strip())
    for tool in KINDS:
        path = shutil.which(tool)
        if not path:
            raise Unknown(f"{tool} is not on PATH")
        stamp = output(["go", "version", "-m", path])
        settings = dict(re.findall(r"^\tbuild\t([\w.-]+)=(.*)$", stamp, re.M))
        if "vcs.revision" not in settings:
            raise Unknown(f"{tool} carries no revision")
        found += compare(f"{tool} revision", perennial, settings["vcs.revision"])
        found += compare(f"{tool} modified", "false", settings.get("vcs.modified", "unstamped"))
        found += compare(f"{tool} go", f"go{go}", stamp.splitlines()[0].rsplit(": ", 1)[1])
    return found


def resolve_cedar_go(lock: dict, module: Path) -> tuple[Path, list[str]]:
    """Ask the toolchain, in the module, where cedar-go is and what it is."""
    name = get(lock, "inputs", "cedar_go", "module")
    version, want = get(lock, "inputs", "cedar_go", "version"), get(lock, "inputs", "cedar_go", "h1")
    info = json.loads(output(["go", "list", "-m", "-json", "--", name], cwd=module))
    found = []
    if info.get("Replace"):
        replacement = info["Replace"]
        found.append(f"cedar-go: replaced by {replacement.get('Path')} {replacement.get('Version', 'a directory')}")
    found += compare("cedar-go version", version, info.get("Version", "none"))
    found += compare("cedar-go checksum", want, info.get("Sum", "no checksum"))
    directory = (info.get("Replace") or info).get("Dir")
    if not directory:
        raise Unknown(f"{name} {info.get('Version')} is not unpacked: run `go mod download` first")
    found += compare("cedar-go directory", want, module_hash(Path(directory), f"{name}@{info.get('Version')}"))
    return Path(directory), found


def check_inputs(lock: dict, module: Path) -> tuple[Path, list[str]]:
    source = get(lock, "source")
    recorded = get(lock, "source", "sha256")
    package = module / Path(source["package"]).relative_to(source["module"])
    if not package.is_dir():
        raise Unknown(f"no package at {package}")
    present = {
        p.relative_to(package).as_posix(): sha256(p)
        for p in package.rglob("*")
        if p.suffix in {".go", ".cedarschema"} and not p.name.endswith("_test.go") and "testdata" not in p.parts
    }
    cedargo, found = resolve_cedar_go(lock, module)
    return cedargo, census("source", recorded, present) + found


def census(kind: str, recorded: dict[str, str], present: dict[str, str]) -> list[str]:
    found = [f"{kind} {n}: present and not recorded, {present[n]}" for n in sorted(present.keys() - recorded)]
    found += [f"{kind} {n}: recorded and not present" for n in sorted(recorded.keys() - present)]
    for n in sorted(recorded.keys() & present):
        found += compare(f"{kind} {n}", recorded[n], present[n])
    return found


def describe(sha: str, sorries: int) -> str:
    return f'sha256 = "{sha}", sorry = {sorries}'


def check_generated(kind: str, lock: dict, root: Path) -> list[str]:
    """`root` holds Perennial/Code and Perennial/GeneratedProof. Only the lock's modules are read:
    a Lake project also holds Perennial's own generated files there."""
    recorded = {}
    for name, row in get(lock, "generated").items():
        if not isinstance(row, dict) or row.keys() != {"sha256", "sorry"}:
            raise Unknown(f"generated {name}: a row is a sha256 and a sorry count")
        recorded[name] = describe(row["sha256"], row["sorry"])
    present = {}
    for packages in get(lock, "generators", "packages").values():
        for spec in packages.values():
            base = lean_path(spec["module"])
            for directory in KINDS.values():
                at = root / "Perennial" / directory / base
                for p in [at.with_name(at.name + ".lean"), *at.rglob("*.lean")]:
                    if p.is_file():
                        count = len(re.findall(r"\bsorry\b", p.read_text()))
                        present[p.relative_to(root).as_posix()] = describe(sha256(p), count)
    return census(kind, recorded, present)


def lean_path(go_path: str) -> str:
    return go_path.replace(".", "_").replace("-", "_")


def generate(lock: dict, trees: dict[str, Path], work: Path) -> Path:
    out = Path(tempfile.mkdtemp(prefix="generated-", dir=work))
    for tree, packages in get(lock, "generators", "packages").items():
        config = out / f"config-{tree}"
        for path, spec in packages.items():
            target = config / (lean_path(spec["module"] + path.removeprefix(".")) + ".toml")
            target.parent.mkdir(parents=True, exist_ok=True)
            # TOML and JSON write a list of strings and a boolean the same way.
            target.write_text("".join(f"{k} = {json.dumps(v)}\n" for k, v in spec.items() if k != "module"))
        for tool, directory in KINDS.items():
            argv = [tool, "-out", str(out / "Perennial" / directory), "-configdir", str(config), "-dir", str(trees[tree])]
            done = subprocess.run([*argv, *packages], cwd=trees[tree], capture_output=True, text=True)
            if done.returncode != 0:
                raise Unknown(f"{tool} on {tree} exited {done.returncode}: {(done.stdout + done.stderr).strip()[-600:]}")
    return out


def check_project(lock: dict, project: Path) -> list[str]:
    found = compare("lean", get(lock, "generators", "lean"), (project / "lean-toolchain").read_text().strip())
    manifest = json.loads((project / "lake-manifest.json").read_text())
    revisions = {p["name"]: p.get("rev", "no revision") for p in manifest["packages"]}
    found += compare("perennial", get(lock, "generators", "perennial"), revisions.get("perennial", "not required"))
    return found


def run(args: argparse.Namespace) -> list[str]:
    lock = tomllib.loads(args.lock.read_text())
    get(lock, "generated")
    if args.mode == "consumed":
        return check_project(lock, args.project) + check_generated("consumed", lock, args.project / ".lake/packages/perennial")
    found = check_tools(lock)
    cedargo, inputs = check_inputs(lock, args.module)
    found += inputs
    if found:
        return found
    args.work.mkdir(parents=True, exist_ok=True)
    out = generate(lock, {"cedargo": cedargo, "envoy": args.module}, args.work)
    found = check_generated("generated", lock, out)
    if not found and args.install:
        shutil.copytree(out / "Perennial", args.install / ".lake/packages/perennial/Perennial", dirs_exist_ok=True)
    return found


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--lock", type=Path, default=Path(__file__).resolve().with_name("translation.lock"))
    modes = parser.add_subparsers(dest="mode", required=True)
    g = modes.add_parser("generate")
    g.add_argument("--module", type=Path, required=True, help="the Go module that holds the package")
    g.add_argument("--work", type=Path, required=True)
    g.add_argument("--install", type=Path, help="a Lake project to copy the checked files into")
    c = modes.add_parser("consumed")
    c.add_argument("--project", type=Path, required=True)
    args = parser.parse_args()
    os.environ.update(GO_ENV)
    try:
        found = run(args)
    except (Unknown, OSError, KeyError, ValueError) as why:
        print(f"UNKNOWN {type(why).__name__}: {why}")
        return 2
    for line in found:
        print(f"DIFFERS {line}")
    if not found:
        print(f"MATCHES {args.mode}")
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main())
