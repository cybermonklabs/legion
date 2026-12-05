#!/usr/bin/env python3
"""The Go tests each `go test` step of one tree runs, one line per (step, row, package, function,
mode), read with that tree's own .github/scripts/go-test-step-expansion.py.

    go_driver.py <tree> [--legs-only]

<tree> is a checkout of cybermonklabs/legion. The script imports <tree>'s
go-test-step-expansion.py by path (its name has a hyphen), with <tree>/.github/scripts first on
sys.path so that its own imports (ci_filter_coverage at ef2b614da328, go_test_steps later) are the
tree's, and uses that module's own steps_of(documents()), commands_of, resolve and list_tests,
exactly as its expansion() does. It adds what the expansion keeps no record of: the mode of each
run (its -tags, -race, -short, GOOS and GOARCH), the matrix row, and the committed package lists of
each legs job (.github/go-legs.yaml).

Lines, tab-separated, on standard output:

  GO       workflow job step row package function tags race short goos goarch
  GOCMD    workflow job step row workdir tags race short goos goarch run skip packages resolved
  GOERR    workflow job step row message          (a step the expansion refused, or a go failure)
  LEGLIST  module legs-job leg package group      (.github/go-legs.yaml, as committed)
  LEGSTEP  workflow job step row module legs-job leg legs packages-as-printed

GOARCH and GOOS are those of the step's runner (`runs-on`: arm64 where it names arm, darwin on
macos), overridden by an env: GOOS/GOARCH of the workflow, job or step or a `GOOS=`/`GOARCH=` on
the line. `go test -list` runs on the machine this driver runs on, so a file whose name or
constraint names an architecture is listed for this machine's GOARCH, not the runner's.
It exits 0 when it read every step, 1 when it wrote a GOERR line.

--legs-only reads only the steps whose run: calls .github/scripts/go_legs.py (the LEGSTEP steps),
each as above, and every LEGLIST line: the negative control of check a-tests-same puts a copy of
.github/go-legs.yaml in place of the tree's own and reads the steps that file decides.
"""

from __future__ import annotations

import importlib.util
import inspect
import re
import shlex
import sys
from pathlib import Path

import yaml

ENV_GO = re.compile(r"(?<![A-Za-z0-9_])(GOOS|GOARCH)=([A-Za-z0-9_]+)")
LEGS_LISTER = re.compile(r"go_legs\.py\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)")


def load_expansion(tree: Path):
    scripts = tree / ".github" / "scripts"
    sys.path.insert(0, str(scripts))
    spec = importlib.util.spec_from_file_location("go_test_step_expansion", scripts / "go-test-step-expansion.py")
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    if module.ROOT.resolve() != tree.resolve():
        raise SystemExit(f"go-test-step-expansion.py roots itself at {module.ROOT}, not {tree}")
    return module


def yaml_step(found: dict, step) -> tuple[dict, dict, dict]:
    """The workflow document, the job body and the step mapping a Step was read from."""
    document = found.get(step.workflow) or {}
    body = (document.get("jobs") or {}).get(step.job) or {}
    for index, raw in enumerate(body.get("steps") or []):
        if (raw.get("name") or f"step {index + 1}") == step.name:
            return document, body, raw
    return document, body, {}


def platform(document: dict, body: dict, raw: dict, script: str) -> tuple[str, str]:
    runs_on = str(body.get("runs-on") or "")
    goos = "darwin" if "macos" in runs_on else "windows" if "windows" in runs_on else "linux"
    goarch = "arm64" if "arm" in runs_on else "amd64"
    for block in (document.get("env"), body.get("env"), raw.get("env")):
        if isinstance(block, dict):
            goos = str(block.get("GOOS", goos))
            goarch = str(block.get("GOARCH", goarch))
    for name, value in ENV_GO.findall(script):
        if name == "GOOS":
            goos = value
        else:
            goarch = value
    return goos, goarch


def norm_tags(tags: str) -> str:
    return ",".join(sorted({t for t in re.split(r"[,\s]+", tags or "") if t}))


def clean(text: str) -> str:
    return " ".join(str(text).split())


def legs_entries(tree: Path):
    path = tree / ".github" / "go-legs.yaml"
    if not path.is_file():
        return
    document = yaml.safe_load(path.read_text()) or {}
    for module, entry in document.items():
        if not isinstance(entry, dict):
            continue
        for job, legs in entry.items():
            if job in ("elsewhere", "twice", "unlisted") or not isinstance(legs, dict):
                continue
            for leg, packages in legs.items():
                for listed in packages or []:
                    if isinstance(listed, str):
                        yield module, job, leg, listed, ""
                    elif isinstance(listed, dict) and len(listed) == 1:
                        (package, group), = listed.items()
                        yield module, job, leg, package, str(group)


def main() -> int:
    arguments = sys.argv[1:]
    legs_only = "--legs-only" in arguments
    arguments = [a for a in arguments if a != "--legs-only"]
    if len(arguments) != 1:
        print("usage: go_driver.py <tree> [--legs-only]", file=sys.stderr)
        return 2
    tree = Path(arguments[0]).resolve()
    expansion = load_expansion(tree)
    # The head refactored the reader: commands_of(step) became commands_of(step, answer) and
    # list_tests(command) became list_tests(command, resolved) (go_test_steps, carried into the
    # expansion), while the base keeps the one-argument forms and resolve() still sets
    # command.resolved there. Read whichever the tree presents, by the function's own signature.
    commands_new = len(inspect.signature(expansion.commands_of).parameters) >= 2
    list_tests_new = len(inspect.signature(expansion.list_tests).parameters) >= 2
    out = sys.stdout
    failed = False

    for module, job, leg, package, group in legs_entries(tree):
        out.write("\t".join(["LEGLIST", module, job, str(leg), package.strip("/").removeprefix("./"), group]) + "\n")

    found = expansion.documents()
    steps = expansion.steps_of(found)
    if legs_only:
        steps = [step for step in steps if LEGS_LISTER.search(step.script)]
    print(f"go_driver: {len(steps)} step(s) under {tree}" + (" that call go_legs.py" if legs_only else ""),
          file=sys.stderr)
    for number, step in enumerate(steps, start=1):
        head = [step.workflow, step.job, step.name, step.row]
        document, body, raw = yaml_step(found, step)
        goos, goarch = platform(document, body, raw, step.script)
        lister = LEGS_LISTER.search(step.script)
        if lister:
            out.write("\t".join(["LEGSTEP", *head, *lister.groups()]) + "\n")
        try:
            commands = expansion.commands_of(step, expansion.answer) if commands_new else expansion.commands_of(step)
            for command in commands:
                resolved = expansion.resolve(command)
                if list_tests_new:
                    run, _compiled = expansion.list_tests(command, resolved)
                else:
                    run, _compiled = expansion.list_tests(command)
                    resolved = command.resolved
                words = shlex.split(command.text)
                short = "1" if any(w in ("-short", "-short=true", "--short") for w in words) else "0"
                mode = [norm_tags(command.tags), "1" if command.race else "0", short, goos, goarch]
                out.write("\t".join(["GOCMD", *head, step.workdir, *mode, clean(command.run), clean(command.skip),
                                     " ".join(command.packages), " ".join(resolved)]) + "\n")
                for package, names in sorted(run.items()):
                    for name in names:
                        if name.startswith("Benchmark"):
                            continue  # no step passes -bench, so no step runs one (the expansion's rule)
                        out.write("\t".join(["GO", *head, package, name, *mode]) + "\n")
        except expansion.Refused as refusal:
            failed = True
            first = clean(str(refusal))[:2000]
            out.write("\t".join(["GOERR", *head, first]) + "\n")
            print(f"go_driver: refused {step.label}: {refusal}", file=sys.stderr)
        out.flush()
        print(f"go_driver: [{number}/{len(steps)}] {step.label}", file=sys.stderr, flush=True)
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
