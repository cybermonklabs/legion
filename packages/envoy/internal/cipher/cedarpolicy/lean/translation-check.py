#!/usr/bin/env python3
"""Check that the theorems about the Go are about the Go that translation.lock records.

A theorem over `Envoy.Code...cedarpolicy.scopeCanMatch` is a theorem about whatever the generator
read. This answers four questions, and refuses rather than passes when it cannot answer one:

1. Is the package's file set the one the lock names?  An added file is a difference, not a detail:
   it is how a rebind to a later commit shows up.
2. Does each named file hash to the recorded digest?
3. Are the generators the recorded ones?  Their identity is passed in and checked, never printed
   and assumed.
4. Do those generators, run here, write the recorded Lean, with the recorded number of `sorry`
   declarations?

Exit 0 everything matched; 1 something differs; 2 unknown, which includes a missing input, a
generator that failed, and a table that names nothing.  An earlier shell version of this check
compared nothing and reported success, because its digest tables were parsed by a `sed` range that
ended on the line it began, and because `echo "$(rows ...)"` discards the exit code of the
substitution it prints.  Both are why this is a program with one exit path per verdict rather than
a script of guarded commands.
"""

from __future__ import annotations

import argparse
import hashlib
import os
import subprocess
import sys
import tomllib
from pathlib import Path

UNKNOWN, DIFFERS, OK = 2, 1, 0


class Unknown(Exception):
    """The check cannot be made, which is not the same as the check failing."""


def digest(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def table(lock: dict, *keys: str) -> dict:
    node = lock
    for key in keys:
        if key not in node:
            raise Unknown(f"translation.lock has no [{'.'.join(keys)}]")
        node = node[key]
    if not isinstance(node, dict) or not node:
        raise Unknown(f"[{'.'.join(keys)}] names nothing, so comparing against it would pass over nothing")
    return node


def run(argv: list[str], cwd: Path, env: dict, log: Path) -> None:
    result = subprocess.run(argv, cwd=cwd, env=env, capture_output=True, text=True)
    log.write_text(result.stdout + result.stderr)
    if result.returncode != 0:
        raise Unknown(f"{argv[0]} exited {result.returncode}; see {log}")


def check_generators(lock: dict, go: str, perennial: str, differs: list[str]) -> None:
    """The recorded generator identity against the identity this run was given."""
    recorded = lock.get("generators", {})
    for name, found in (("go", go), ("perennial", perennial)):
        want = recorded.get(name)
        if want is None:
            raise Unknown(f"translation.lock records no generators.{name}")
        if not found:
            raise Unknown(f"this run was not told its {name}; pass --{name}")
        if found != want:
            differs.append(f"generators.{name}: recorded {want}, this run used {found}")


def check_source(lock: dict, package: Path, differs: list[str]) -> None:
    recorded = table(lock, "source", "sha256")
    if not package.is_dir():
        raise Unknown(f"no package directory at {package}")
    present = {
        str(p.relative_to(package))
        for p in package.rglob("*")
        if p.is_file()
        and (p.suffix in {".go", ".cedarschema"})
        and not p.name.endswith("_test.go")
        and "testdata" not in p.parts
    }
    for extra in sorted(present - recorded.keys()):
        differs.append(f"{extra}: in the package and not in translation.lock")
    for missing in sorted(recorded.keys() - present):
        differs.append(f"{missing}: in translation.lock and not in the package")
    for name in sorted(recorded.keys() & present):
        found = digest(package / name)
        if found != recorded[name]:
            differs.append(f"{name}: recorded {recorded[name]}, found {found}")


def generate(out: Path, module: Path, cedargo: Path, lock: dict, logs: Path) -> None:
    filters = lock.get("generators", {}).get("cedar_go", {})
    for name in ("types_filter", "ast_filter", "envoy_filter"):
        if not isinstance(filters.get(name), dict) or not filters[name]:
            raise Unknown(f"translation.lock records no generators.cedar_go.{name} table")

    def write_filter(path: Path, spec: dict) -> None:
        path.parent.mkdir(parents=True, exist_ok=True)
        lines = []
        for key, value in spec.items():
            if isinstance(value, bool):
                lines.append(f"{key} = {str(value).lower()}")
            elif isinstance(value, list):
                lines.append(f"{key} = [" + ", ".join(f'"{v}"' for v in value) + "]")
            else:
                raise Unknown(f"{path.name}: {key} is neither a flag nor a list")
        path.write_text("\n".join(lines) + "\n")

    cfg, cfg_envoy = out / "cfg", out / "cfgenvoy"
    write_filter(cfg / "github_com/cedar_policy/cedar_go/types.toml", filters["types_filter"])
    write_filter(cfg / "github_com/cedar_policy/cedar_go/x/exp/ast.toml", filters["ast_filter"])
    write_filter(cfg_envoy / "github_com/sjawhar/envoy/internal/cipher/cedarpolicy.toml", filters["envoy_filter"])

    env = dict(os.environ, GOTOOLCHAIN="local", GOFLAGS="", GOWORK="off", GOOS="linux", GOARCH="amd64", CGO_ENABLED="0")
    for tool, where in (("goose", "Code"), ("proofgen", "GeneratedProof")):
        run([tool, "-out", str(out / "Perennial" / where), "-configdir", str(cfg), "-dir", str(cedargo),
             "./types", "./x/exp/ast"], cedargo, env, logs / f"{tool}-cedargo.log")
        run([tool, "-out", str(out / "Envoy" / where), "-configdir", str(cfg_envoy), "-dir", str(module),
             "-lean-root", "github.com/sjawhar/envoy=Envoy", "./internal/cipher/cedarpolicy"],
            module, env, logs / f"{tool}-envoy.log")


def check_generated(lock: dict, out: Path, differs: list[str]) -> None:
    for name, want in sorted(table(lock, "generated", "sha256").items()):
        path = out / name
        if not path.is_file():
            differs.append(f"{name}: the generators did not write it")
            continue
        found = digest(path)
        if found != want:
            differs.append(f"{name}: recorded {want}, found {found}")
    for name, want in sorted(table(lock, "generated", "sorry_declarations").items()):
        path = out / name
        if not path.is_file():
            differs.append(f"{name}: the generators did not write it")
            continue
        found = path.read_text().count("sorry")
        if found != want:
            differs.append(f"{name}: recorded {want} sorry declarations, found {found}")


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--lock", type=Path, default=Path(__file__).resolve().parent / "translation.lock")
    ap.add_argument("--package", type=Path, required=True, help="the Go package the lock describes")
    ap.add_argument("--module", type=Path, required=True)
    ap.add_argument("--cedargo", type=Path, required=True)
    ap.add_argument("--work", type=Path, required=True)
    ap.add_argument("--go", default="", help="the Go version this run's generators were built with")
    ap.add_argument("--perennial", default="", help="the Perennial revision they were built from")
    args = ap.parse_args()

    try:
        if not args.lock.is_file():
            raise Unknown(f"no lock at {args.lock}")
        lock = tomllib.loads(args.lock.read_text())
        logs = args.work / "logs"
        logs.mkdir(parents=True, exist_ok=True)
        differs: list[str] = []
        # Every table is read before anything is generated, so a table that names nothing is
        # unknown rather than a pass, and it costs no generator run to find out.
        for keys in (("source", "sha256"), ("generated", "sha256"), ("generated", "sorry_declarations")):
            table(lock, *keys)
        check_generators(lock, args.go, args.perennial, differs)
        check_source(lock, args.package, differs)
        if differs:
            # Regenerating from source that already differs would answer a question nobody asked.
            print("DIFFERS: the source or the generators are not the ones translation.lock records",
                  file=sys.stderr)
            for line in differs:
                print(f"  {line}", file=sys.stderr)
            return DIFFERS
        out = args.work / "out"
        generate(out, args.module, args.cedargo, lock, logs)
        check_generated(lock, out, differs)
    except Unknown as why:
        print(f"UNKNOWN: {why}", file=sys.stderr)
        return UNKNOWN

    if differs:
        print("DIFFERS: the translation is not the one translation.lock records", file=sys.stderr)
        for line in differs:
            print(f"  {line}", file=sys.stderr)
        return DIFFERS
    print("the package, the generators and the generated Lean are the ones translation.lock records")
    return OK


if __name__ == "__main__":
    sys.exit(main())
