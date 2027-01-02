#!/usr/bin/env bash
# join.sh NEWREF REF HEAD MAIN: REF joined with HEAD (the last state of a pull request that main has squashed) and then with MAIN, whose base is HEAD's content.
# The three conflicts with HEAD are part 2's own lines against the lines that they replace, so REF's side stands. A conflict with MAIN stops it.
set -uo pipefail; cd /legion/scratch/tmp/impl
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
new=$1 ref=$2 head=$3 main=$4; g() { git -C w-lossj "$@"; }; d=$(mktemp -d "$TMPDIR/join.XXXX")
ours() { # TREE FILE...: a tree with REF's side of each conflict
  local t=$1 f; shift; GIT_INDEX_FILE=$d/ix g read-tree "$t"
  for f; do g show "$t:$f" | python3 -I -c 'import re,sys; s=sys.stdin.read(); print(re.sub(r"^<<<<<<< .*?\n(.*?)^=======\n.*?^>>>>>>> .*?\n", r"\1", s, flags=re.S|re.M), end="")' >"$d/f"
    printf '100644 %s\t%s\n' "$(g hash-object -w --path="$f" "$d/f")" "$f"; done | GIT_INDEX_FILE=$d/ix g update-index --index-info
  GIT_INDEX_FILE=$d/ix g write-tree --missing-ok; }
out=$(g merge-tree --write-tree --name-only "$ref" "$head"); s=$?; printf '%s\n' "with the pull request's head: exit $s" "$out"; t=${out%%$'\n'*}
if [ $s != 0 ]; then
  mapfile -t f < <(printf '%s\n' "$out" | sed -n '2,/^$/{/./p}')
  [ "${f[*]}" = "packages/envoy/ARCHITECTURE.md packages/envoy/infra/docs/nats-hub.md packages/envoy/internal/cipher/logindb/logindb_test.go" ] || { echo "other conflicts"; exit 1; }
  t=$(ours "$t" "${f[@]}")
fi
c=$(printf 'merge: the last state of #21699 into %s\n' "${ref##*/}" | g commit-tree "$t" -p "$ref" -p "$head"); g update-ref "refs/keep/$new-pr" "$c"; echo "$new-pr $c"
out=$(g merge-tree --write-tree --name-only --merge-base="$head" "$c" "$main"); s=$?; printf '%s\n' "with main: exit $s" "$out"; t=${out%%$'\n'*}
[ $s = 0 ] || { echo "tree with conflicts $t"; exit 1; }
c=$(printf 'merge: main into %s\n' "${ref##*/}" | g commit-tree "$t" -p "$c" -p "$main"); g update-ref "refs/keep/$new" "$c"; echo "$new $c"
rm -f "$d/ix" "$d/f"; rmdir "$d"
