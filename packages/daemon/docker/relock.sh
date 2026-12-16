#!/bin/sh
# relock.sh <verb> <name>: recaptures one of the worker image's locks from upstream. It is how a
# person refreshes a lock that a gate or a repository rule refused as stale. Each verb owns one
# kind of lock and rewrites only that lock. Nothing here edits the Dockerfile: a checksum ARG is
# moved by the person who read what relock fetched, so a lock and its ARG never both come from one
# unread download.
#
#   pins <context>   packages/daemon/docker/pins/<context>.lock: downloads each template's first
#                    URL and writes its checksums and every expanded URL as the file's row.
#   apt <stem>       packages/daemon/docker/apt/<stem>.amd64.lock: runs scripts/apt-lock.sh on
#                    <stem>.request in the request's base image, as docker runs it on this host.
#
# Run from anywhere; it works in the repository root, three directories above this script.
set -eu

root=$(CDPATH='' cd -- "$(dirname -- "$0")/../../.." && pwd)
docker=packages/daemon/docker

usage() {
  printf '%s\n' 'usage: relock.sh <verb> <name>' 'verbs:' \
    '  pins <context>   rewrite packages/daemon/docker/pins/<context>.lock from its templates' \
    '  apt <stem>       rewrite packages/daemon/docker/apt/<stem>.amd64.lock from <stem>.request' >&2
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

# -- apt (Part A Task 3)

# relock_apt <stem>: rewrites packages/daemon/docker/apt/<stem>.amd64.lock. scripts/apt-lock.sh
# resolves <stem>.request in the linux/amd64 image of the request's base, which crane reads from
# the base's index, with this checkout mounted read-only; it downloads every row from its URL with
# its SHA-256 and installs them offline before it writes the lock. A request with `after:` installs
# those committed locks first, so relock them first. Debian rows come from the request's fixed
# snapshot; PGDG rows from the PGDG archive's newest version, so read those versions in the diff.
relock_apt() {
  [ "$#" -eq 1 ] || usage
  case $1 in
    '' | -* | *[!a-z0-9-]*)
      echo "relock.sh: $1 is no apt stem" >&2
      usage
      ;;
  esac
  request=$docker/apt/$1.request
  if [ ! -f "$request" ]; then
    echo "relock.sh: no apt request $request" >&2
    usage
  fi
  base=$(awk 'index($0, "base: ") == 1 { print substr($0, 7) }' "$request")
  case $base in
    *@sha256:*) ;;
    *)
      echo "relock.sh: $request names no base <image>@sha256:<index digest>" >&2
      exit 1
      ;;
  esac
  index=${base##*@}
  platform=$(crane manifest "$base" | jq -r '[.manifests[] | select(.platform.os == "linux" and .platform.architecture == "amd64")] | if length == 1 then .[0].digest else error("not one linux/amd64 manifest") end')
  scratch=$(mktemp -d)
  trap 'rm -rf -- "$scratch"' EXIT
  out=$scratch/out
  mkdir -m 0777 "$out"
  for earlier in $(awk 'index($0, "after: ") == 1 { print substr($0, 8) }' "$request"); do
    cp "$docker/apt/$earlier.amd64.lock" "$out/"
  done
  # apt-lock.sh runs as the image's root; the files it writes go back to this user before the
  # scratch directory is removed.
  docker run --rm -v "$root:/src:ro" -v "$out:/out" -e OWNER="$(id -u):$(id -g)" "${base%@*}@$platform" \
    sh -c 'status=0; sh /src/scripts/apt-lock.sh "$@" || status=$?; chown -R "$OWNER" /out; exit "$status"' sh \
    "/src/$request" amd64 "$index" "$platform" /out
  cp "$out/$1.amd64.lock" "$docker/apt/$1.amd64.lock"
  echo "relock: wrote $docker/apt/$1.amd64.lock from $request, in ${base%@*}@$platform"
  # The gate names each lock still stale, such as one whose after: lock this relock read.
  scripts/apt-lock-check.sh "$docker/worker.Dockerfile" "$docker/apt" 2>&1 || true
}

[ "$#" -ge 1 ] || usage
verb=$1
shift
cd "$root"
case $verb in
  pins) relock_pins "$@" ;;
  # apt (Part A Task 3)
  apt) relock_apt "$@" ;;
  # gomod (Part A Task 4)

  # bun, npm, corepack, playwright (Part A Task 7)

  # wheels (Part A Task 8)

  # notices (Part A Task 9)

  *)
    echo "relock.sh: unknown verb $verb" >&2
    usage
    ;;
esac
