#!/usr/bin/env bash
set -euo pipefail
PYTHONDONTWRITEBYTECODE=1 python3 <<'PY'
import os
import urllib.request

request = urllib.request.Request(os.environ["MANIFEST_URL"], method="HEAD")
with urllib.request.urlopen(request, timeout=30) as answer:
    print(answer.status)
PY
