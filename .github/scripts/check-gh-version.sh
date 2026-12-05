#!/usr/bin/env bash
# `legion gh` reads every command from the real gh's own help, and its tests hold its tables to the
# help of the gh the worker image ships, saved under `packages/daemon/cmd/legion/testdata/gh-help`
# with that gh's version in its `VERSION` file. The image's gh is the `gh` row of
# .github/ci-tools.yaml, whose version every build of the image passes as GH_TOOL (bazel-pins
# build-args). If the pin moves and the saved help does not, the tests keep passing on the old help,
# and a command the new gh's help spells otherwise is first refused in a pane. So this check fails
# until the two name one gh: raising gh is the row's edit and `testdata/regenerate-gh-help.sh`, run
# with the new gh, together.
#
# Run from anywhere: .github/scripts/check-gh-version.sh
# CI runs it in ci.yaml's lint job, and its tests in ci.yaml's test job.
set -euo pipefail

cd "$(dirname "$0")/../.."

python3 <<'PY'
import re
import sys
from pathlib import Path

import yaml

CI_TOOLS = Path(".github/ci-tools.yaml")
VERSION = Path("packages/daemon/cmd/legion/testdata/gh-help/VERSION")


def fatal(path: Path, message: str) -> None:
    print(f"::error file={path}::{message}", file=sys.stderr)
    raise SystemExit(1)


def read(path: Path) -> str:
    try:
        return path.read_bytes().decode("utf-8")
    except FileNotFoundError:
        fatal(path, f"{path} is missing")
    except UnicodeDecodeError as error:
        fatal(path, f"{path} is not readable as text: {error.reason}")


text = read(CI_TOOLS)
try:
    document = yaml.safe_load(text) or {}
except yaml.YAMLError as error:
    fatal(CI_TOOLS, f"{CI_TOOLS} is not valid YAML: {' '.join(str(error).split())}")
rows = [row for row in (document.get("pins") or []) if isinstance(row, dict) and row.get("name") == "gh"]
if len(rows) != 1:
    fatal(CI_TOOLS, f"{CI_TOOLS} must hold one gh row under pins:, whose version is the gh the worker image ships; it holds {len(rows)}")
pin = str(rows[0].get("version") or "")
lines = [number for number, line in enumerate(text.splitlines(), start=1) if line.rstrip() == "  - name: gh"]
where = f"{CI_TOOLS}:{lines[0]}" if lines else str(CI_TOOLS)
if not re.fullmatch(r"\d+\.\d+\.\d+", pin):
    fatal(CI_TOOLS, f"{where}: the gh row's version is {pin!r}, no exact gh release; write X.Y.Z")

saved_text = read(VERSION).strip()
saved = re.fullmatch(r"gh version (\d+\.\d+\.\d+)( \(\d{4}-\d{2}-\d{2}\))?", saved_text)
if not saved:
    fatal(VERSION, f"{VERSION} holds {saved_text!r}, not the first line of `gh --version`")
if saved.group(1) != pin:
    fatal(
        VERSION,
        f"{VERSION} saves gh {saved.group(1)}'s help, and the gh row at {where} pins gh {pin}: run "
        f"packages/daemon/cmd/legion/testdata/regenerate-gh-help.sh with gh {pin}",
    )
print(f"the saved gh help is gh {saved.group(1)}'s, the worker image's pin")
PY
