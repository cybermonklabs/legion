#!/usr/bin/env bash
# r4-candidate.sh <candidate, 40 hex>: at the candidate commit, makes the six control base commits,
# generates W4's mutation rows and the claim plants' rows, rebuilds the control manifest, and makes
# the controls commit (the candidate plus i8446-controls/ alone). It writes no ref and pushes nothing;
# it prints the tags to push.
set -euo pipefail
T=/legion/scratch/tmp/i8446
W=/legion/workspaces/cybermonklabs/legion/infra-8446
MB=c2d5629723e750109bab17842fb8af5263079aa8
C=$1
[[ $C =~ ^[0-9a-f]{40}$ ]] || { echo "usage: r4-candidate.sh <candidate, 40 hex>" >&2; exit 64; }
c12=${C:0:12}
CTL=$T/r4ctl/i8446-controls
O=$T/r4/cand-$c12
mkdir -p "$O"
[ "$(jj -R "$W" log -r @- --no-graph -T commit_id)" = "$C" ] || { echo "the workspace's @- is not $C" >&2; exit 2; }
[ "$(jj -R "$W" log -r @ --no-graph -T empty)" = true ] || { echo "the workspace's @ is not empty" >&2; exit 2; }

python3 "$T/r4-bases.py" "$C" >"$O/bases.txt"

(cd "$CTL/tools" && flock "$T/compile.lock" env GOWORK=off GOGC=20 GOMAXPROCS=2 go build -p=1 -o "$T/r4-w4mut" ./w4mut)
"$T/r4-w4mut" -repo "$W" -head "$C" -out "$CTL" -tree "$W" >"$O/w4mut-1.txt"
python3 "$T/r4/fill-mutation-tests.py" "$CTL" >"$O/fill.txt"
"$T/r4-w4mut" -repo "$W" -head "$C" -out "$CTL" -tree "$W" >"$O/w4mut-2.txt"
python3 "$T/r4/claim-mutations.py" "$C" --repo "$W" --controls "$CTL" >"$O/claims.txt" 2>&1

{
	echo "final_head $C"
	echo "merge_base $MB"
	echo "join_old 74a34f89692e2a9581320efed9597b15ef2b4957"
	awk '$1 ~ /^(c413_api_base|c413_keep_base|b1755_base|b1755_head_base|c217_late_base|c5701_request_base)$/ { print $1, $2, $3 }' "$O/bases.txt"
} >"$O/params.txt"
python3 "$T/r4/rebuild-controls.py" --repo "$W" --head "$C" --merge-base "$MB" --params "$O/params.txt" --out "$O/ctl-rebuilt" >"$O/rebuild.txt" 2>&1

rm -rf "$O/tree"
mkdir -p "$O/tree/i8446-controls"
cp -a "$O/ctl-rebuilt/." "$O/tree/i8446-controls/"
for f in tools data mutations gvisor-skips.txt job.sh; do
	cp -a "$CTL/$f" "$O/tree/i8446-controls/"
done
find "$O/tree" -name '*.test' -delete
idx=$(mktemp "$TMPDIR/i8446-ctl-index.XXXXXX")
rm -f "$idx"
GIT_INDEX_FILE=$idx git -C "$W" read-tree "$C"
GIT_INDEX_FILE=$idx git -C "$W" --work-tree="$O/tree" add -f i8446-controls
tree=$(GIT_INDEX_FILE=$idx git -C "$W" write-tree)
rm -f "$idx"
date=$(git -C "$W" log -1 --format=%cI "$C")
controls=$(GIT_AUTHOR_DATE=$date GIT_COMMITTER_DATE=$date git -C "$W" commit-tree "$tree" -p "$C" \
	-m "INFRA-8446: controls at $c12, the candidate plus i8446-controls/ alone" \
	-m $'Omp-Session: 01a28b67-6ed9-753f-9bec-508f5c4f8fb4\nLegion-Role: implementer')
outside=$(git -C "$W" diff --name-only "$C" "$controls" | grep -v '^i8446-controls/' || true)
[ -z "$outside" ] || { echo "the controls commit changes $outside" >&2; exit 2; }
{
	echo "$C candidate-$c12"
	echo "$controls controls-$c12"
	awk '$1 ~ /_base$/ { print $2, $3 }' "$O/bases.txt" | sort -u
} >"$O/tags.txt"
cat "$O/tags.txt"
