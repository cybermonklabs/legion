#!/usr/bin/env bash
# `legion gh` reads every command from the real gh's own help, and its tests hold its tables to the
# help of the gh the worker image ships, saved under `packages/daemon/cmd/legion/testdata/gh-help`
# with that gh's version in its `VERSION` file. The image's gh is the release the `gh` row of
# .github/ci-tools.yaml pins (MODULE.bazel's @gh_linux_amd64). If the row moves and the saved help
# does not, the tests keep passing on the old help, and a command the new gh's help spells
# otherwise is first refused in a pane. So this check fails until the two name one gh: raising gh
# is the row's edit and `testdata/regenerate-gh-help.sh`, run with the new gh, together.
#
# Run from anywhere: .github/scripts/check-gh-version.sh
# CI runs it as //.github/scripts:check_gh_version, and its tests as
# //.github/scripts:check_gh_version_test, each in a test leg of ci.yaml.
set -euo pipefail

cd "$(dirname "$0")/../.."

PYTHONDONTWRITEBYTECODE=1 python3 <<'PY'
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


try:
    document = yaml.safe_load(read(CI_TOOLS)) or {}
except yaml.YAMLError as error:
    fatal(CI_TOOLS, f"{CI_TOOLS} is not valid YAML: {' '.join(str(error).split())}")
rows = [row for row in document.get("tools") or [] if isinstance(row, dict) and row.get("name") == "gh"]
if len(rows) != 1:
    fatal(CI_TOOLS, f"{CI_TOOLS} must hold one gh row; it holds {len(rows)}")
pin = str(rows[0].get("version") or "")
if not re.fullmatch(r"\d+\.\d+\.\d+", pin):
    fatal(CI_TOOLS, f"{CI_TOOLS}'s gh row is at version {pin!r}, which is no exact gh release X.Y.Z")

text = read(VERSION).strip()
saved = re.fullmatch(r"gh version (\d+\.\d+\.\d+)( \(\d{4}-\d{2}-\d{2}\))?", text)
if not saved:
    fatal(VERSION, f"{VERSION} holds {text!r}, not the first line of `gh --version`")
if saved.group(1) != pin:
    fatal(
        VERSION,
        f"{VERSION} saves gh {saved.group(1)}'s help, and {CI_TOOLS}'s gh row pins gh {pin}: run "
        f"packages/daemon/cmd/legion/testdata/regenerate-gh-help.sh with gh {pin}",
    )
print(f"the saved gh help is gh {saved.group(1)}'s, the gh row's")
PY
