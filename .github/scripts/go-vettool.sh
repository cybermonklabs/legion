#!/usr/bin/env bash
# Only the tool handshake differs from native vet; analysis execs the native tool untouched.
set -euo pipefail

native=${GO_VET_NATIVE_TOOL:?go-vet.sh must set GO_VET_NATIVE_TOOL}
if [ "$#" -eq 1 ] && [ "$1" = -flags ]; then
  "$native" -flags | python3 -c '
import json
import sys
try:
    entries = json.load(sys.stdin)
    if not isinstance(entries, list) or any(
        not isinstance(entry, dict)
        or not isinstance(entry.get("Name"), str)
        or type(entry.get("Bool")) is not bool
        or not isinstance(entry.get("Usage"), str)
        for entry in entries
    ):
        raise ValueError("expected an array of Name/string, Bool/bool, Usage/string objects")
except (ValueError, TypeError) as error:
    print("::error::go-vettool: malformed -flags protocol: " + str(error), file=sys.stderr)
    sys.exit(1)
json.dump([entry for entry in entries if not (
    entry["Name"] == "tags" and entry["Bool"] is False
    and entry["Usage"] == "no effect (deprecated)"
)], sys.stdout)
print()
'
  exit
fi

if [ "$#" -eq 1 ] && [ "$1" = -V=full ]; then
  version=$("$native" -V=full)
  python3 - "$version" "$native" "${BASH_SOURCE[0]}" "${GO_VET_ENTRY_POINT:?go-vet.sh must set GO_VET_ENTRY_POINT}" <<'PY'
import hashlib
import sys

version, *paths = sys.argv[1:]
fields = version.split()
devel = len(fields) >= 3 and "devel" in fields[2]
if (len(version.splitlines()) != 1 or len(fields) < 3 or fields[:2] != ["vet", "version"]
        or (devel and not fields[-1].startswith("buildID="))):
    print("::error::go-vettool: unexpected native -V=full identity: " + repr(version), file=sys.stderr)
    sys.exit(1)

# Hash file contents, not paths or timestamps: moving identical tools preserves their identity.
hashes = []
for path in paths:
    digest = hashlib.sha256()
    with open(path, "rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(chunk)
    hashes.append(digest.digest())
combined = hashlib.sha256(b"".join(hashes)).hexdigest()
if devel:
    # Builder.toolID uses only the content ID after the last slash for development tools.
    fields[-1] = "buildID=go-vet/" + combined
else:
    # Builder.toolID uses the whole line for a release tool.
    fields.append(combined)
print(" ".join(fields))
PY
  exit
fi

exec "$native" "$@"
