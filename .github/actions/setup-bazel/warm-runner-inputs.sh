#!/usr/bin/env bash
# Reads, in the background, the files that `runtime-inputs runner` reads for LEGION_RUNNER_TOOLS, so
# that on a fresh runner its first read of each comes from memory rather than the disk. setup-bazel
# starts it once it has decided the job uses the remote cache, before it installs Bazel and restores
# the caches, and does not wait for it: if the disk is slow it can still be reading when the
# identities are computed, or after setup-bazel ends, and it stops after its one pass. It is only a
# warm-up: runtime-inputs reads every byte itself, so this changes no key, and a file it misses is
# read from the disk.
# why: .github/ci-notes/ci-caches.md#test-result-inputs-and-execution-evidence
#
# warm-runner-inputs.sh LIST DONE [NAME...]
#   LIST  the runner's tool list (tools/bazelci/runtimeinputs/runner_tools.txt), one name a line
#   DONE  the file it creates when it ends, however it ends; setup-bazel reports from it whether
#         the warm-up had finished
#   NAME  a name of LIST that it leaves out
set -uo pipefail
list=$1 done=$2
shift 2
trap 'touch "$done"' EXIT
started=$(date +%s%N)
mapfile -t programs < <(grep -vxF -f <(printf '%s\n' "$@") "$list" | while read -r name; do type -P "$name"; done |
  xargs -r -d '\n' readlink -e | sort -u)
mapfile -t postgresql < <(find /usr/lib/postgresql /usr/share/postgresql /usr/lib/locale -type f 2> /dev/null)
# The libraries of the listed programs and of the PostgreSQL programs (libicudata alone is 29 MB).
mapfile -t libraries < <({ printf '%s\n' "${programs[@]}"; find /usr/lib/postgresql/*/bin -type f 2> /dev/null; } |
  xargs -r -d '\n' -n 16 -P 8 ldd 2> /dev/null |
  awk '$2 == "=>" && $3 ~ /^\// { print $3 } $1 ~ /^\// && NF == 2 { print $1 }' | xargs -r -d '\n' readlink -e | sort -u)
mapfile -t compiler < <(for name in cc1 lto1; do gcc -print-prog-name="$name" 2> /dev/null; done | xargs -r -d '\n' readlink -e)
printf '%s\n' "${programs[@]}" "${libraries[@]}" "${compiler[@]}" "${postgresql[@]}" | xargs -r -d '\n' -n 16 -P 32 cat > /dev/null 2>&1
echo "warm-runner-inputs: read ${#programs[@]} programs, ${#libraries[@]} libraries, ${#compiler[@]} compiler files and ${#postgresql[@]} PostgreSQL and locale files in $((($(date +%s%N) - started) / 1000000)) ms"
