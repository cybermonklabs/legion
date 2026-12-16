#!/bin/sh
# relock.sh <verb> <name>: recaptures one of the worker image's locks from upstream. It is how a
# person refreshes a lock that a gate or a repository rule refused as stale. Each verb owns one
# kind of lock and rewrites only that lock. Nothing here edits the Dockerfile: a checksum ARG is
# moved by the person who read what relock fetched, so a lock and its ARG never both come from one
# unread download.
#
#   pins <context>   packages/daemon/docker/pins/<context>.lock: downloads each template's first
#                    URL and writes its checksums and every expanded URL as the file's row.
#
# Run from anywhere; it works in the repository root, three directories above this script.
set -eu

root=$(CDPATH='' cd -- "$(dirname -- "$0")/../../.." && pwd)
docker=packages/daemon/docker

usage() {
  printf '%s\n' 'usage: relock.sh <verb> <name>' 'verbs:' \
    '  pins <context>   rewrite packages/daemon/docker/pins/<context>.lock from its templates' >&2
  exit 2
}

# relock_pins <context>: rewrites the pins lock's rows from the bytes its first URLs serve now.
relock_pins() {
  [ "$#" -eq 1 ] || usage
  case $1 in
    '' | -* | *[!a-z0-9_-]*)
      echo "relock.sh: $1 is no context name" >&2
      usage
      ;;
  esac
  lock=$docker/pins/$1.lock
  if [ ! -f "$lock" ]; then
    echo "relock.sh: no pins lock $lock" >&2
    usage
  fi
  scratch=$(mktemp -d)
  trap 'rm -rf -- "$scratch"' EXIT
  # The gate's own expansion, so the rows hold exactly the URLs the gate then requires.
  scripts/check-pins-locks.sh --expand "$docker/worker.Dockerfile" "$lock" >"$scratch/expanded"
  # Every download finishes before the lock is touched, so a URL that fails leaves it whole.
  n=0
  while read -r file arg first rest; do
    n=$((n + 1))
    curl -fsSL -o "$scratch/$n" "$first" </dev/null
    sums=sha256:$(sha256sum <"$scratch/$n" | cut -d' ' -f1)
    case $arg in
      *_SHA512) sums=$sums,sha512:$(sha512sum <"$scratch/$n" | cut -d' ' -f1) ;;
    esac
    printf '%s %s %s\n' "$file" "$sums" "$first${rest:+ $rest}"
  done <"$scratch/expanded" >"$scratch/rows"
  # The header, the comments, the pins, the templates and blank lines stay where they are; the
  # rows follow them in template order, so a second relock of the same bytes writes the same lock.
  awk '$1 ~ /^#/ || NF == 0' "$lock" >"$scratch/lock"
  cat "$scratch/rows" >>"$scratch/lock"
  cat "$scratch/lock" >"$lock"
  echo "relock: wrote $lock:"
  sed 's/^/  /' "$scratch/rows"
  # The gate names each checksum ARG that differs from the checksum just fetched, and says to set
  # it. A difference is the expected state after a bump, so it does not fail the relock.
  scripts/check-pins-locks.sh "$docker/worker.Dockerfile" "$lock" 2>&1 || true
}

[ "$#" -ge 1 ] || usage
verb=$1
shift
cd "$root"
case $verb in
  pins) relock_pins "$@" ;;
  # apt (Part A Task 3)

  # gomod (Part A Task 4)

  # bun, npm, corepack, playwright (Part A Task 7)

  # wheels (Part A Task 8)

  # notices (Part A Task 9)

  *)
    echo "relock.sh: unknown verb $verb" >&2
    usage
    ;;
esac
