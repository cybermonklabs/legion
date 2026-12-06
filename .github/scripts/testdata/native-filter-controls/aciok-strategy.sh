#!/usr/bin/env bash
# a-ci-ok's last read alone: lines 48 to 55 of aciok-extra.sh, unchanged, which print which of the
# head's filters (the filters file F) select STRATEGY.md, read with the head's own
# workflow_paths.PathsFilter. Run it from a tree of the head, with PYTHONDONTWRITEBYTECODE=1.
# Usage: aciok-strategy.sh <filters file>
F=$1
python3 - "$F" <<'PY'
import sys, yaml
sys.path.insert(0, ".github/scripts")
from workflow_paths import PathsFilter
f = yaml.safe_load(open(sys.argv[1]))
hit = sorted(k for k, v in f.items() if isinstance(v, list) and PathsFilter([str(x) for x in v], "some-with-excludes").covers("STRATEGY.md"))
print("filters that select STRATEGY.md:", hit)
PY
