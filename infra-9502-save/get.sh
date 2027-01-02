#!/usr/bin/env bash
# get.sh TARGET: the way back. TARGET is a directory that is empty or not there; in a new pod it is /legion/scratch/tmp/9502,
# because our scripts name that path. It reads every part of the claim i9502-pod-files in the order of its time, compares the
# SHA-256, unpacks them over each other, and then says which files of the last list are missing. get.sh and pod.sh are all it needs.
set -euo pipefail
T=${1:?get.sh TARGET: where to}
[ ! -e "$T" ] || [ -z "$(ls -A "$T")" ] || { echo "get.sh: $T is not empty" >&2; exit 2; }
source "$(dirname "$(readlink -f "$0")")/pod.sh"
say() { echo "$(date -u +%H:%M:%S) $*"; }
mkdir -p "$T"
tmp=$(mktemp -d "$T/.get.XXXXXX")
pod_up
in_pod 'cat /keep/parts/SHA256SUMS' </dev/null | sort -k2 >"$tmp/sums"
cat "$tmp/sums"
while read -r sum name <&3; do
  size=$(in_pod 'stat -c %s /keep/parts/$1' "$name" </dev/null) piece=$((48 * 1024 * 1024)) i=0
  : >"$tmp/$name"
  while ((i * piece < size)); do
    for try in 1 2 3 4; do
      timeout 300 kubectl --context dispatch -n "$NS" exec "$POD" -- bash -c 'dd if=/keep/parts/$1 bs=$2 skip=$3 count=1 status=none' files "$name" $piece $i >"$tmp/piece" </dev/null || true
      want=$((size - i * piece)); ((want <= piece)) || want=$piece
      [ "$(stat -c %s "$tmp/piece")" = "$want" ] && break
      say "piece $i of $name is not whole (try $try)"
    done
    cat "$tmp/piece" >>"$tmp/$name"
    i=$((i + 1))
  done
  [ "$(sha256sum "$tmp/$name" | cut -d' ' -f1)" = "$sum" ] || { say "$name: SHA-256 differs; run get.sh again into an empty directory"; exit 1; }
  nice zstd -q -dc "$tmp/$name" | nice tar -C "$T" -xpf -
  say "unpacked $name ($((size / 1000000)) MB)"
  rm -f "$tmp/$name" "$tmp/piece"
done 3<"$tmp/sums"
pod_down
rm -rf "$tmp"
python3 -I - "$T" <<'PY'
import os, sys
T = sys.argv[1]
n, missing, other = 0, [], []
for l in open(T + '/run/save/list.tsv'):
    size, _, path = l.rstrip('\n').split('\t', 2)
    n += 1
    try:
        st = os.lstat(T + '/' + path)
    except FileNotFoundError:
        missing.append(path)
        continue
    if not os.path.islink(T + '/' + path) and st.st_size != int(size):
        other.append(path)
for word, x in (('missing', missing), ('other size', other)):
    for p in x[:20]:
        print(f'{word}: {p}')
print(f'BACK in {T}: {n} files in the last list, {len(missing)} missing, {len(other)} with another size (files that went or changed while tar read them)')
PY
