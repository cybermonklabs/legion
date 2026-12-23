#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: $0 begin <state-dir> | end <state-dir> | zips" >&2
  exit 2
}

fail() {
  echo "go-cache-working-set: $*" >&2
  exit 1
}

entries() {
  local cache=$1
  shift
  (cd "$cache" && find . -mindepth 2 -maxdepth 2 -path './[0-9a-f][0-9a-f]/*' \( -name '*-a' -o -name '*-d' \) \
    "$@" -printf '%P\n') | LC_ALL=C sort
}

size() {
  local cache=$1 list=$2
  if [[ ! -s $list ]]; then
    echo 0
    return
  fi
  (cd "$cache" && tr '\n' '\0' <"$list" | du -cb --files0-from=- | tail -n1 | cut -f1)
}

mb() {
  echo $((($1 + 524288) / 1048576))
}

zips() {
  local modcache download deleted
  modcache=$(go env GOMODCACHE)
  [[ -n $modcache ]] || fail "go env GOMODCACHE names no directory."
  download=$modcache/cache/download
  if [[ ! -d $download ]]; then
    echo "go module cache $modcache: no $download, so no module zip to delete"
    return
  fi
  deleted=$(find "$download" -type f -name '*.zip' -printf '%s\n' -delete)
  echo "go module cache $modcache: deleted $(grep -c . <<<"$deleted" || true) module zips" \
    "($(mb "$(awk '{ s += $1 } END { print s + 0 }' <<<"$deleted")") MB), which no build reads"
}

(($# >= 1)) || usage
command=$1
case $command in
begin | end)
  (($# == 2)) || usage
  state=$(realpath -ms -- "$2")
  ;;
zips)
  (($# == 1)) || usage
  ;;
esac

case $command in
begin)
  [[ ! -e $state ]] || fail "$state exists already; give each begin/end pair a directory of its own."
  cache=$(go env GOCACHE)
  [[ -n $cache ]] || fail "go env GOCACHE names no directory."
  mkdir -p -- "$cache" "$state"
  printf '%s\n' "$cache" >"$state/cache"
  entries "$cache" >"$state/before"
  now=$(date +%s)
  (cd "$cache" && tr '\n' '\0' <"$state/before" | xargs -0 -r touch -m -d "@$((now - 7200))" --)
  touch -m -d "@$((now - 60))" -- "$state/mark"
  echo "go build cache $cache: $(wc -l <"$state/before") entries, $(mb "$(size "$cache" "$state/before")") MB, marked unused until the build uses them"
  ;;
end)
  [[ -f $state/mark && -f $state/cache ]] || fail "$state holds no mark; run begin with it first."
  cache=$(<"$state/cache")
  [[ $cache == "$(go env GOCACHE)" ]] ||
    fail "go env GOCACHE is $(go env GOCACHE), but begin marked $cache; run both with the build's GOCACHE."
  entries "$cache" >"$state/now"
  entries "$cache" -newer "$state/mark" >"$state/used"
  awk '/-a$/' "$state/used" | (cd "$cache" && tr '\n' '\0' | xargs -0 -r cat --) |
    awk '$1 == "v1" && $3 ~ /^[0-9a-f]+$/ { print substr($3, 1, 2) "/" $3 "-d" }' |
    LC_ALL=C sort -u >"$state/named"
  LC_ALL=C comm -12 "$state/now" "$state/named" | LC_ALL=C sort -u -m - "$state/used" >"$state/kept"
  LC_ALL=C comm -23 "$state/now" "$state/kept" >"$state/unused"
  LC_ALL=C comm -23 "$state/kept" "$state/before" >"$state/new"
  kept_bytes=$(size "$cache" "$state/kept")
  unused_bytes=$(size "$cache" "$state/unused")
  new_bytes=$(size "$cache" "$state/new")
  (cd "$cache" && tr '\n' '\0' <"$state/unused" | xargs -0 -r rm -rf --)
  echo "go build cache $cache: kept $(wc -l <"$state/kept") entries ($(mb "$kept_bytes") MB) this build used," \
    "$(wc -l <"$state/new") of them new ($(mb "$new_bytes") MB); deleted $(wc -l <"$state/unused") entries ($(mb "$unused_bytes") MB) it did not use"
  reused=$(LC_ALL=C comm -12 "$state/kept" "$state/before" | wc -l)
  if [[ -s $state/before && $reused -eq 0 ]]; then
    echo "::warning::go-cache-working-set: the build marked none of the $(wc -l <"$state/before") entries the restore" \
      "held, so the saved entry holds only what it compiled. A restore of another Go version does this; so would a Go" \
      "that no longer marks the cache entries it reads (cmd/go/internal/cache's markUsed), which go-cache-working-set.test.sh checks."
  fi
  zips
  ;;
zips)
  zips
  ;;
*)
  usage
  ;;
esac
