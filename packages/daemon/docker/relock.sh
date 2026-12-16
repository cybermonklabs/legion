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

# ------------------------------------------------------------------------------------------ gomod
# relock.sh gomod <set>: records one Go module download of worker.Dockerfile again, as the lock that
# the repository rule recorded_proxy fetches and the stage's proxy-replay serves:
#   workspace    packages/daemon/docker/gomod/workspace.lock.json, the go-modules stage's download
#                of the root workspace without packages/envoy/infra;
#   gopls        packages/daemon/docker/gopls/proxy.lock.json, the gopls stage's download;
#   go-licenses  scripts/go-licenses/proxy.lock.json, the go-licenses stage's download.
# It runs the download as its stage runs it, on the module files the stage copies, in the image the
# go-base stage's FROM names, under tools/proxyreplay's proxy-record against proxy.golang.org. Each
# row is a path go asked for and the sha256 of the answer. A go.mod, go.sum or go.work.sum change
# that asks for another file fails the stage, proxy-replay naming the path, until this runs again.
# Needs docker and the network.
gomod_lock() {
  case $1 in
    workspace) echo "$docker/gomod/workspace.lock.json" ;;
    gopls) echo "$docker/gopls/proxy.lock.json" ;;
    go-licenses) echo scripts/go-licenses/proxy.lock.json ;;
    *) return 1 ;;
  esac
}

# The download inside the go-base image, $1 the set. Each branch copies what its stage copies and
# runs the command its stage runs under proxy-replay, so the record holds the requests the stage
# makes. proxy-record is built as the proxy-replay stage builds proxy-replay: from tools/go.mod and
# the library's sources alone, which import the standard library only, with no module and no proxy.
# shellcheck disable=SC2016 # expanded by the container's shell
gomod_download='set -eu
mkdir -p /tmp/build/proxyreplay/cmd /tmp/bin
cp /repo/tools/go.mod /tmp/build/
cp /repo/tools/proxyreplay/*.go /tmp/build/proxyreplay/
cp -R /repo/tools/proxyreplay/cmd/proxy-record /tmp/build/proxyreplay/cmd/
(cd /tmp/build && CGO_ENABLED=0 GOWORK=off GOPROXY=off go build -trimpath -o /tmp/bin/proxy-record ./proxyreplay/cmd/proxy-record)
record="/tmp/bin/proxy-record --upstream https://proxy.golang.org --out /out/record --env"
case $1 in
  workspace)
    mkdir -p /tmp/src/packages/daemon /tmp/src/packages/envoy /tmp/src/tools
    cp /repo/go.work /repo/go.work.sum /tmp/src/
    for module in packages/daemon packages/envoy tools; do
      cp "/repo/$module/go.mod" "/repo/$module/go.sum" "/tmp/src/$module/"
    done
    cd /tmp/src
    go work edit -dropuse=./packages/envoy/infra
    GOMODCACHE=/tmp/gomodcache $record GOPROXY -- go mod download
    ;;
  gopls)
    mkdir -p /tmp/src/gopls
    cp /repo/packages/daemon/docker/gopls/go.mod /repo/packages/daemon/docker/gopls/go.sum /tmp/src/gopls/
    cd /tmp/src/gopls
    GOWORK=off GOFLAGS=-mod=readonly $record GOPROXY -- go mod download
    ;;
  go-licenses)
    mkdir -p /tmp/bin/go-licenses
    cp /repo/scripts/go-third-party-notices.sh /tmp/bin/
    cp /repo/scripts/go-licenses/go.mod /repo/scripts/go-licenses/go.sum /tmp/bin/go-licenses/
    $record GO_LICENSES_PROXY -- sh /tmp/bin/go-third-party-notices.sh --download
    ;;
esac'

relock_gomod() {
  [ "$#" -eq 1 ] || usage
  if ! lock=$(gomod_lock "$1"); then
    echo "relock.sh: $1 is no Go module set: workspace, gopls or go-licenses" >&2
    usage
  fi
  image=$(awk '$1 == "FROM" && $3 == "AS" && $4 == "go-base" { print $2 }' "$docker/worker.Dockerfile")
  case $image in
    *@sha256:*) ;;
    *)
      echo "relock.sh: $docker/worker.Dockerfile has no one line FROM <image>@sha256:<digest> AS go-base" >&2
      exit 1
      ;;
  esac
  scratch=$(mktemp -d)
  trap 'rm -rf -- "$scratch"' EXIT
  # The container runs as this user, so every file it writes under $scratch is this user's to
  # remove; HOME and GOPATH point into its own /tmp, since the image's GOPATH is root's.
  docker run --rm --init --name "relock-gomod-$$" --user "$(id -u):$(id -g)" \
    --env HOME=/tmp/home --env GOPATH=/tmp/go \
    --volume "$root:/repo:ro" --volume "$scratch:/out" \
    "$image" sh -c "$gomod_download" sh "$1"
  record=$scratch/record/record.json
  if [ ! -f "$record" ]; then
    echo "relock.sh: proxy-record wrote no $record" >&2
    exit 1
  fi
  # Every answer to a download that go.sum binds is a version-fixed .info, .mod or .zip, which
  # proxy-record leaves without a committed body. A row with one (a version list, a checksum
  # database lookup) means a go.sum or go.work.sum lacks a line, and its answer could change from
  # day to day. For workspace, the workspace is the stage's, without packages/envoy/infra, which
  # selects some versions the four-module workspace does not.
  if grep '"file": "responses/' "$record" >/dev/null; then
    echo "relock.sh: go asked proxy.golang.org for answers no go.sum binds: a go.sum or go.work.sum lacks a checksum this download needs. Add the lines go mod download writes there, in the stage's module files, and run this again:" >&2
    awk '/"file": "responses\// { bound = 1 } bound && /"path":/ { print "  " $2; bound = 0 }' "$record" >&2
    exit 1
  fi
  mkdir -p "$(dirname "$lock")"
  cat "$record" >"$lock"
  echo "relock: wrote $lock: $(grep -c '"path":' "$lock") rows"
}

# ---------------------------------------------------------------------------------------- notices
# relock.sh notices <file>: rewrites packages/daemon/docker/notices.lock with tools/notices-lock,
# from this checkout's pins. <file> is a copy of the /out/codegraph-node-version that a build of
# worker.Dockerfile's plugin-deps stage writes: no pin file holds the version of the Node.js inside
# the CodeGraph bundle, whose LICENSE the notices stage installs. The repository rule
# notices_lock_files downloads each row by its commit with its sha256, and the notices stage refuses
# a row whose tag is not the one its pins name. Needs go and the network.
relock_notices() {
  [ "$#" -eq 1 ] || usage
  # The verb runs in the root; a relative <file> is the caller's, from the directory it ran in.
  case $1 in
    /*) version=$1 ;;
    *) version=$OLDPWD/$1 ;;
  esac
  if [ ! -f "$version" ]; then
    echo "relock.sh: no file $1, the CodeGraph bundle's Node version a build of the plugin-deps stage writes" >&2
    usage
  fi
  go run ./tools/notices-lock "$root" "$version" "$docker/notices.lock"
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

  gomod) relock_gomod "$@" ;;

  # bun, npm, corepack, playwright (Part A Task 7)

  # wheels (Part A Task 8)
  wheels) relock_wheels "$@" ;;

  notices) relock_notices "$@" ;;

  *)
    echo "relock.sh: unknown verb $verb" >&2
    usage
    ;;
esac
