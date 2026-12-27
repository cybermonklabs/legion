#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

usage() {
  echo "::error::dispatch-browser-samples.sh takes a mode and its arguments:" \
    "packages/dispatch/e2e/tools/dispatch-browser-samples.sh sample <dir>, which samples until it is" \
    "killed, or packages/dispatch/e2e/tools/dispatch-browser-samples.sh report <dir> <title>, which prints" \
    "the two readings. It was given: $*"
  exit 1
}

[ "$#" -ge 2 ] || usage "$@"
mode=$1
dir=$2
memory="$dir/memory-samples.txt"
cpu="$dir/cpu-samples.txt"

case "$mode" in
  sample)
    [ "$#" -eq 2 ] || usage "$@"
    [ -d "$dir" ] || { echo "::error::dispatch-browser-samples.sh sample: $dir is not a directory"; exit 1; }
    : > "$memory"
    : > "$cpu"
    while :; do
      awk '/^MemAvailable:/ { print $2 }' /proc/meminfo >> "$memory"
      # cat goes on after a stat that opens and cannot be read, as a process that ends in between leaves it; mawk would end there.
      { cat /proc/[0-9]*/stat 2>/dev/null || :; echo; ps -eo pid=,args=; } | awk '
        function group(args, program) {
          if (args ~ /ms-playwright/)     return "browser"
          if (args ~ /(^|\/)bun( |$)/)    return "bun"
          if (args ~ /playwright/)        return "runner"
          if (program ~ /(^|\/)dispatch(-e2e)?$/) return "dispatch"
          if (args ~ /postgres|psql/)     return "postgres"
          return ""
        }
        BEGIN { while ((getline l < "/proc/stat") > 0) if (l ~ /^cpu /) { split(l, c); print "machine", c[2]+c[3]+c[4]+c[7]+c[8]+c[9]; break } }
        !listed && !NF { listed = 1; next }
        !listed { pid = $1; sub(/^[^ ]+ \(.*\) /, ""); split($0, s); ticks[pid] = s[12] + s[13]; next }
        { g = group($0, $2); if (g != "" && ($1 in ticks)) print $1, ticks[$1], g }' >> "$cpu"
      sleep 5
    done
    ;;
  report)
    [ "$#" -eq 3 ] || usage "$@"
    title=$3
    title=${title//%/%25}
    title=${title//,/%2C}
    title=${title//:/%3A}
    [ -f "$memory" ] || memory=/dev/null
    [ -f "$cpu" ] || cpu=/dev/null
    awk -v title="$title" '$1 ~ /^[0-9]+$/ { if (++n == 1 || $1 + 0 < low) low = $1 + 0 } END { if (n) printf "::notice title=%s MemAvailable::the lowest MemAvailable during the browser step was %d kB, over %d samples\n", title, low, n; else print "::warning::the browser step took no MemAvailable sample" }' "$memory"
    awk -v title="$title" '
      $1 == "machine" { if (samples++) busy += $2 - was; was = $2; next }
      ($1, $3) in seen { if ($2 >= seen[$1, $3]) group[$3] += $2 - seen[$1, $3]; seen[$1, $3] = $2; next }
      { if (samples > 1) group[$3] += $2; seen[$1, $3] = $2 }
      END {
        if (!samples) { print "::warning::the browser step took no CPU sample"; exit }
        split("browser runner dispatch postgres bun", names, " ")
        for (i = 1; i <= 5; i++) {
          named += group[names[i]]
          split_up = split_up sprintf("%s %.0f (%.0f%%), ", names[i], group[names[i]] / 100, busy ? 100 * group[names[i]] / busy : 0)
        }
        printf "::notice title=%s CPU::the browser step used %.0f CPU-seconds over %d samples: %severything else %.0f (%.0f%%)\n", title, busy / 100, samples, split_up, (busy - named) / 100, busy ? 100 * (busy - named) / busy : 0
      }' "$cpu"
    ;;
  *)
    usage "$@"
    ;;
esac
