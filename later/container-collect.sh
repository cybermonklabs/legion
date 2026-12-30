#!/usr/bin/env bash
# container-collect.sh <run id>: downloads one Codex container run, checks the ciphertext and unpacks its small raw files in the private directory
set -euo pipefail
umask 077
P=/legion/scratch/tmp/infra8612-private-raw.CDPjHu0Y
L=/legion/scratch/tmp/tester/later
run=$1
d=$P/container-$run
[ ! -e "$d" ] || { echo "exists: $d"; exit 0; }
mkdir -m 700 "$d" "$d/public" "$d/raw"
id=$(gh api "repos/cybermonklabs/legion/actions/runs/$run/artifacts" --jq '.artifacts[]|select(.name|startswith("tester-codex-container-"))|.id')
gh api "repos/cybermonklabs/legion/actions/artifacts/$id/zip" > "$d/a.zip"
unzip -qo "$d/a.zip" -d "$d/public"
rm -f "$d/a.zip"
c=$(find "$d/public" -name raw-evidence.tar.gz.age)
echo "ciphertext $(sha256sum "$c" | cut -c1-64)"
grep -rhoE "$(sha256sum "$c" | cut -c1-64)" "$d/public" --include=transport.json | sort -u
uvx --quiet --from pyrage python -I "$L/container-decrypt.py" "$P/identity.txt" "$c" "$d/raw.tar.gz"
rm -f "$c"
tar -tzvf "$d/raw.tar.gz" > "$d/list.txt"
tar -xzf "$d/raw.tar.gz" -C "$d/raw" --no-same-owner --no-same-permissions --wildcards '*.json' '*.jsonl' '*.log' --exclude='*/node_modules/*' --exclude='*/bin/*' || true
rm -f "$d/raw.tar.gz"
chmod -R u+rwX,go-rwx "$d"
du -sh "$d"
