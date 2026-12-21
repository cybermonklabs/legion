#!/usr/bin/env bash
# Usage: check-frozen-base.sh <repo> <frozen base> <main> <head> <posted list file>
# Holds a frozen base to plan v61's path rule: it differs from <main> only under
# packages/dispatch/e2e/ and in the posted files, each byte-identical to <head>'s; and no file of
# the base outside packages/dispatch/e2e/ and the posted list imports a posted TS/JS module.
# Exits 0 when every rule holds, 1 when one fails.
R=${1:?repo} B=${2:?frozen base} M=${3:?main} H=${4:?head} L=${5:?posted list}
E=packages/dispatch/e2e/
mapfile -t POSTED < <(grep -v '^$' "$L")
fail=0
is_posted() { local f; for f in "${POSTED[@]}"; do [ "$f" = "$1" ] && return 0; done; return 1; }

echo "== base $B, main $M, head $H"
echo "== 1. every path that differs from main is under $E or posted"
mapfile -t CHANGED < <(git -C "$R" -c core.quotePath=false diff --no-renames --name-only "$M" "$B")
outside=0
for f in "${CHANGED[@]}"; do
  [[ "$f" == "$E"* ]] && continue
  is_posted "$f" && continue
  echo "   OUTSIDE: $f"; outside=1
done
n_e2e=$(printf '%s\n' "${CHANGED[@]}" | grep -c "^$E")
echo "   $((${#CHANGED[@]})) paths differ from main: $n_e2e under $E, $((${#CHANGED[@]} - n_e2e)) elsewhere"
[ $outside -eq 0 ] && echo "   ok" || fail=1

echo "== 2. $E and every posted file are byte-identical to the head's"
mapfile -t AGAINST_HEAD < <(git -C "$R" -c core.quotePath=false diff --no-renames --name-only "$H" "$B" -- "$E" "${POSTED[@]/#/:(literal)}")
if [ ${#AGAINST_HEAD[@]} -eq 0 ]; then
  echo "   ok: git diff $H $B -- $E <posted> is empty"
else
  printf '   DIFFERS FROM HEAD: %s\n' "${AGAINST_HEAD[@]}"; fail=1
fi
for f in "${POSTED[@]}"; do
  b=$(git -C "$R" rev-parse -q --verify "$B:$f") || { echo "   MISSING AT BASE: $f"; fail=1; continue; }
  m=$(git -C "$R" rev-parse -q --verify "$M:$f" || echo absent)
  echo "   posted $( [ "$m" = absent ] && echo new || echo modified) ${b:0:12} $f"
done

echo "== 3. no base file outside $E and the posted list imports a posted TS/JS module"
importers=0
for f in "${POSTED[@]}"; do
  [[ "$f" =~ \.(ts|tsx|js|mjs)$ ]] || continue
  stem=$(basename "${f%.*}")
  # Every line of the base that names the module in a string; each is resolved below.
  while IFS= read -r hit; do
    file=${hit#"$B":}; file=${file%%:*}
    [[ "$file" == "$E"* ]] && continue
    is_posted "$file" && continue
    echo "   names $stem: $file:${hit#*:*:}" | cut -c1-200
    spec=$(grep -oE "['\"]\.{1,2}/[^'\"]*$stem(\.[a-z]+)?['\"]" <<<"${hit#*:*:}" | head -1 | tr -d "'\"")
    [ -z "$spec" ] && continue
    target=$(realpath -m "/$(dirname "$file")/$spec"); target=${target#/}
    for g in "$target" "$target.ts" "$target.tsx" "${target%.js}.ts"; do
      [ "$g" = "$f" ] && { echo "   IMPORTS $f: $file"; importers=1; break; }
    done
  done < <(git -C "$R" grep -n -F "$stem" "$B" -- . 2>/dev/null)
done
[ $importers -eq 0 ] && echo "   ok: no such import" || fail=1

[ $fail -eq 0 ] && echo "PASS" || echo "FAIL"
exit $fail
