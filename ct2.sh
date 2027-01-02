#!/usr/bin/env bash
# ct2.sh tree <base tree-ish> <dir> [deleted paths file]: as ct.sh, with one hash-object for all files.
set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-7364
export GIT_INDEX_FILE=$(mktemp -u /legion/scratch/tmp/bc/index.XXXXXX)
W=$(mktemp -d /legion/scratch/tmp/bc/ct.XXXXXX)
trap 'rm -f "$GIT_INDEX_FILE" "$W"/{paths,abs,oids,have}; rmdir "$W"' EXIT
git -C $R read-tree "$2"
D=$(cd "$3" && pwd)
(cd "$D" && find . -type f | sed 's|^\./||' | sort) > "$W/paths"
sed "s|^|$D/|" "$W/paths" > "$W/abs"
git -C $R hash-object -w --no-filters --stdin-paths < "$W/abs" > "$W/oids"
git -C $R ls-files -s > "$W/have"
python3 -I - "$W" <<'PY' | git -C $R update-index --add --index-info
import sys
w=sys.argv[1]; mode={}
for l in open(w+'/have'):
    meta,p=l.rstrip('\n').split('\t',1); mode[p]=meta.split()[0]
for p,o in zip(open(w+'/paths').read().split('\n'),open(w+'/oids').read().split('\n')):
    if p: print(f"{mode.get(p,'100644')} {o}\t{p}")
PY
if [[ -n ${4:-} ]]; then git -C $R update-index --force-remove --stdin <"$4"; fi
git -C $R write-tree --missing-ok
