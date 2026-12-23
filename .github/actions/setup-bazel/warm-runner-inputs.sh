#!/usr/bin/env bash
set -uo pipefail
list=$1 done=$2
trap 'touch "$done"' EXIT
started=$(date +%s%N)
mapfile -t programs < <(while read -r name; do type -P "$name"; done < "$list" | xargs -r -d '\n' readlink -e | sort -u)
mapfile -t postgresql < <(find /usr/lib/postgresql /usr/share/postgresql /usr/lib/locale -type f 2> /dev/null)
mapfile -t libraries < <({ printf '%s\n' "${programs[@]}"; find /usr/lib/postgresql/*/bin -type f 2> /dev/null; } |
  xargs -r -d '\n' -n 16 -P 8 ldd 2> /dev/null |
  awk '$2 == "=>" && $3 ~ /^\// { print $3 } $1 ~ /^\// && NF == 2 { print $1 }' | xargs -r -d '\n' readlink -e | sort -u)
mapfile -t compiler < <(for name in cc1 lto1; do gcc -print-prog-name="$name" 2> /dev/null; done | xargs -r -d '\n' readlink -e)
printf '%s\n' "${programs[@]}" "${libraries[@]}" "${compiler[@]}" "${postgresql[@]}" | xargs -r -d '\n' -n 16 -P 32 cat > /dev/null 2>&1
echo "warm-runner-inputs: read ${#programs[@]} programs, ${#libraries[@]} libraries, ${#compiler[@]} compiler files and ${#postgresql[@]} PostgreSQL and locale files in $((($(date +%s%N) - started) / 1000000)) ms"
