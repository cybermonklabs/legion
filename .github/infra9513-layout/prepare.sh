#!/usr/bin/env bash
set -euo pipefail
root=${1:?usage: prepare.sh CHECKOUT INPUT_DIRECTORY}
packet=${2:?usage: prepare.sh CHECKOUT INPUT_DIRECTORY}
[[ $(git -C "$root" rev-parse HEAD) == "$(cat "$packet/head")" ]]
(cd "$packet" && sha256sum --check SHA256SUMS)
python3 - "$root" "$packet/source-manifest.json" <<'PY'
import hashlib
import json
from pathlib import Path
import sys
root, manifest = Path(sys.argv[1]), Path(sys.argv[2])
for row in json.loads(manifest.read_text()):
    path = root / row['path']
    actual = hashlib.sha256(path.read_bytes()).hexdigest() if path.is_file() else None
    if actual != row['sha256']:
        raise ValueError(f'Composed source differs: {row["path"]}')
PY
