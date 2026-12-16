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

# -- wheels: relock_wheels and the base it reads.

# relock_wheels: rewrites azure-cli/wheels.lock from the wheels pip downloads for requirements.txt,
# with the image's own CPython, on the image's own trixie base, so pip chooses each wheel by the tags
# the image's interpreter and glibc accept.
relock_wheels() {
  [ "$#" -eq 0 ] || usage
  azure=$docker/azure-cli
  base=$(awk '$1 == "FROM" && $3 == "AS" && $4 == "toolchain" { print $2 }' "$docker/worker.Dockerfile")
  case $base in
    ghcr.io/*@sha256:*) ;;
    *)
      echo "relock.sh: worker.Dockerfile has no one FROM <digest> AS toolchain line (read '$base')" >&2
      exit 1
      ;;
  esac
  # The CPython the image installs: the row of pins/fetch-cpython.lock, checked by its sha256.
  row=$(awk '$1 == "cpython.tar.gz" { print $2, $3 }' "$docker/pins/fetch-cpython.lock")
  sum=${row%% *}
  sum=${sum#sha256:}
  url=${row#* }
  case $sum in
    '' | *[!0-9a-f]*)
      echo "relock.sh: $docker/pins/fetch-cpython.lock holds no cpython.tar.gz row with a sha256" >&2
      exit 1
      ;;
  esac
  scratch=$(mktemp -d)
  trap 'rm -rf -- "$scratch"' EXIT
  curl -fsSL -o "$scratch/cpython.tar.gz" "$url" </dev/null
  printf '%s  %s\n' "$sum" "$scratch/cpython.tar.gz" | sha256sum --check --strict -
  tar -xzf "$scratch/cpython.tar.gz" -C "$scratch"
  mkdir -p "$scratch/wheels" "$scratch/home"
  # trixie-slim holds no CA bundle: pip and wheel-lock.py both read pip's own certifi bundle.
  # shellcheck disable=SC2016 # the container's shell expands these
  docker run --rm --user "$(id -u):$(id -g)" -e HOME=/work/home \
    -v "$root:/repo:ro" -v "$scratch:/work" -w /repo "$base" sh -euc '
      py=/work/python/bin/python3
      export SSL_CERT_FILE="$("$py" -c "import pip._vendor.certifi as c; print(c.where())")"
      "$py" -m pip download --disable-pip-version-check --no-deps --only-binary=:all: --require-hashes \
        -r '"$azure"'/requirements.txt -d /work/wheels
      "$py" '"$azure"'/wheel-lock.py '"$azure"'/requirements.txt /work/wheels > /work/wheels.lock
    ' </dev/null
  cat "$scratch/wheels.lock" >"$azure/wheels.lock"
  echo "relock: wrote $azure/wheels.lock: $(grep -vc '^#' "$azure/wheels.lock") wheels for $(grep -c '^[A-Za-z0-9]' "$azure/requirements.txt") requirements"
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
  wheels) relock_wheels "$@" ;;

  # notices (Part A Task 9)

  *)
    echo "relock.sh: unknown verb $verb" >&2
    usage
    ;;
esac
