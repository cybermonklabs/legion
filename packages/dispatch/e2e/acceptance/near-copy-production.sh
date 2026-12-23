#!/usr/bin/env bash



set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: FROM=<time> TO=<time> [READ_P95=<ms>] [MIN_N=<checks>] near-copy-production.sh
       (each time UTC to the second, YYYY-MM-DDTHH:MM:SSZ)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env FROM TO
require_commands awk dispatch jq sort
readonly from="${FROM:-}" to="${TO:-}"
epoch from
from_s="$epoch_s"
epoch to
to_s="$epoch_s"
((from_s < to_s)) || cannot_measure "the window from $from to $to is empty"
readonly from_s to_s
readonly read_p95="${READ_P95:-100}"
[[ "$read_p95" =~ ^[0-9]+$ ]] || cannot_measure "READ_P95 is $read_p95, not a whole number of ms"
readonly min_n="${MIN_N:-200}"
[[ "$min_n" =~ ^[1-9][0-9]*$ ]] || cannot_measure "MIN_N is $min_n, not a whole number above 0"
if (($(now) < to_s)); then
  printf 'the window from %s to %s has not ended: read again at or after %s\n' "$from" "$to" "$to"
  exit 3
fi

work_dir
trap 'rm -rf "$work"' EXIT

dispatch projects >"$work/projects" 2>"$work/err" ||
  cannot_measure "dispatch projects failed: $(head -c 600 "$work/err" | tr '\n' ' ')"
mapfile -t projects < <(awk 'NF { print $1 }' "$work/projects")
((${#projects[@]})) || cannot_measure "dispatch projects listed no project"
for project in "${projects[@]}"; do
  [[ "$project" =~ ^[A-Z][A-Z0-9]*$ ]] ||
    cannot_measure "dispatch projects wrote a line that starts with $project, not a project key"
done

: >"$work/checks"
for project in "${projects[@]}"; do
  after=''
  while :; do
    path="/api/v1/near-copy-checks?project=$(q "$project")&from=$(q "$from")&to=$(q "$to")&limit=500"
    [[ -z "$after" ]] || path+="&after=$(q "$after")"
    dispatch api --path "$path" >"$work/page" 2>"$work/err" ||
      cannot_measure "dispatch api --path '$path' failed: $(head -c 600 "$work/err" | tr '\n' ' ')"
    jq -ce --arg p "$project" '.checks | arrays | .[] | {project: $p, read_ms, reason}' \
      "$work/page" >>"$work/checks" 2>"$work/err" ||
      jq -e '.checks | arrays | length == 0' "$work/page" >/dev/null 2>&1 ||
      cannot_measure "the page of $path holds no list of checks: $(head -c 600 "$work/page")"
    after="$(jq -r '.next_after // empty' "$work/page")"
    [[ -n "$after" ]] || break
  done
done

summary() {
  local n timed bound p50='-' p95='-'
  read -r n timed bound < <(awk '
    { n++; if ($1 != "null") timed++; if ($2 == "bound") bound++ }
    END { printf "%d %d %d\n", n, timed, bound }
  ' "$1")
  if ((timed)); then
    awk '$1 != "null" { print $1 }' "$1" | sort -n >"$work/sorted"
    p50="$(awk -v r=$(((timed + 1) / 2)) 'NR == r' "$work/sorted")"
    p95="$(awk -v r=$(((95 * timed + 99) / 100)) 'NR == r' "$work/sorted")"
  fi
  printf '%s %s %s %s %s\n' "$n" "$timed" "$p50" "$p95" "$bound"
}

share() { awk -v b="$1" -v n="$2" 'BEGIN { if (n) printf "%.1f%%", 100 * b / n; else printf "-" }'; }

for project in "${projects[@]}"; do
  jq -r --arg p "$project" 'select(.project == $p) | "\(.read_ms) \(.reason)"' "$work/checks" >"$work/one"
  read -r n timed p50 p95 bound < <(summary "$work/one")
  printf 'project=%s n=%s timed=%s read_ms_p50=%s read_ms_p95=%s bound=%s\n' \
    "$project" "$n" "$timed" "$p50" "$p95" "$(share "$bound" "$n")"
done

jq -r '"\(.read_ms) \(.reason)"' "$work/checks" >"$work/all"
read -r n timed p50 p95 bound < <(summary "$work/all")
line="all from=$from to=$to projects=${#projects[@]} n=$n timed=$timed read_ms_p50=$p50 read_ms_p95=$p95 bound=$(share "$bound" "$n")"
if ((n < min_n)); then
  printf '%s verdict=UNKNOWN: %s checks, fewer than %s\n' "$line" "$n" "$min_n"
  exit 2
fi
if ((timed == 0)); then
  printf '%s verdict=UNKNOWN: no check records its read_ms\n' "$line"
  exit 2
fi
if ((p95 <= read_p95 && 1000 * bound <= 5 * n)); then
  printf '%s verdict=PASS\n' "$line"
  exit 0
fi
printf '%s verdict=OVER\n' "$line"
exit 1
