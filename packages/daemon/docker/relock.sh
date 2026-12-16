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

# --------------------------------------------------------- bun, npm, corepack, playwright (Task 7)
# The package-install verbs. Each records one install the image runs, through tools/proxyreplay's
# proxy-record, in the base image of the stage that runs it (pulled by the digest of that stage's
# FROM line), with a fresh package cache, and writes the record as the install's lock:
#
#   bun <workspace|omp-plugins|codegraph>
#                    packages/daemon/docker/bun/<name>.lock.json from https://registry.npmjs.org
#                    (BUN_CONFIG_REGISTRY), and for workspace and omp-plugins, whose bun.lock names
#                    github: dependencies, bun/<name>-github.lock.json from https://api.github.com
#                    (GITHUB_API_URL). The install reads the files the plugin-deps stage copies
#                    under its WORKDIR before that install.
#   npm language-servers
#                    packages/daemon/docker/language-servers/proxy.lock.json: the toolchain stage's
#                    `npm ci` of that directory's lockfile on the pinned Node (npm_config_registry)
#   corepack         packages/daemon/docker/corepack/proxy.lock.json: the runtime stage's Corepack
#                    commands on the pinned Node (COREPACK_NPM_REGISTRY)
#   playwright       packages/daemon/docker/playwright/proxy.lock.json: the webkit-check stage's
#                    `install webkit` of the playwright-core packages/dispatch locks, on the pinned
#                    Node, from Playwright's CDN (PLAYWRIGHT_DOWNLOAD_HOST)
#
# Before it writes a lock, each verb replays the same command over the new record through
# proxy-replay in a container with no network, so a record that misses a request fails the relock,
# naming the request, and every lock stays as it was. A body at a version-fixed path
# (tools/proxyreplay/record.go, versionFixed: an npm tarball, a Playwright build, a GitHub tarball of
# a commit) is fetched again by its sha256 by the lock's repository rule; every other body, such as
# a registry's metadata answer, is committed under responses/ beside the lock. Needs docker, go and
# curl, and the host's CA bundle (SSL_CERT_FILE, else /etc/ssl/certs/ca-certificates.crt), which the
# slim base images lack and proxy-record's requests to the upstream need.

js_usage() {
  printf '%s\n' 'usage: relock.sh bun <workspace|omp-plugins|codegraph>' \
    '       relock.sh npm language-servers' '       relock.sh corepack' '       relock.sh playwright' >&2
  exit 2
}

# js_from <stage>: the reference of worker.Dockerfile's one `FROM <reference>@sha256:<hex> AS <stage>`.
js_from() {
  awk -v stage="$1" '$1 == "FROM" && NF == 4 && $3 == "AS" && $4 == stage && $2 ~ /@sha256:[0-9a-f]+$/ { n++; ref = $2 }
    END { if (n != 1) exit 1; print ref }' "$docker/worker.Dockerfile" || {
    echo "relock.sh: worker.Dockerfile has no one FROM <reference>@sha256:<digest> AS $1 line" >&2
    exit 1
  }
}

# js_arg <NAME>: the value of worker.Dockerfile's one `ARG <NAME>=<value>` line.
js_arg() {
  awk -v name="$1" 'index($0, "ARG " name "=") == 1 { n++; value = substr($0, length(name) + 6) }
    END { if (n != 1 || value == "") exit 1; print value }' "$docker/worker.Dockerfile" || {
    echo "relock.sh: worker.Dockerfile has no one ARG $1=<value> line" >&2
    exit 1
  }
}

# js_setup: the scratch directory, with proxy-record and proxy-replay built static, as the
# proxy-replay stage builds proxy-replay, so they run in any base image.
js_setup() {
  ca=${SSL_CERT_FILE:-/etc/ssl/certs/ca-certificates.crt}
  if [ ! -f "$ca" ]; then
    echo "relock.sh: no CA bundle at $ca: set SSL_CERT_FILE to the host's" >&2
    exit 1
  fi
  scratch=$(mktemp -d)
  trap 'rm -rf -- "$scratch"' EXIT
  mkdir -p "$scratch/bin" "$scratch/out"
  CGO_ENABLED=0 GOWORK=off go -C tools build -trimpath -o "$scratch/bin/" \
    ./proxyreplay/cmd/proxy-record ./proxyreplay/cmd/proxy-replay
}

# js_docker <network> <docker run argument>... <image> <command>...: runs the command as the
# calling user with HOME and TMPDIR in the container's /tmp, the two tools at /b, the captures at
# /out and the CA bundle, on the network bridge (a recording) or none (a replay).
js_docker() {
  network=$1
  shift
  docker run --rm --network "$network" --user "$(id -u):$(id -g)" \
    -e HOME=/tmp/home -e TMPDIR=/tmp -e SSL_CERT_FILE=/tmp/ca.crt \
    -v "$ca:/tmp/ca.crt:ro" -v "$scratch/bin:/b:ro" -v "$scratch/out:/out" "$@"
}

# js_node: the Node the toolchain stage installs, ARG NODE_VERSION held to ARG NODE_SHA256, at
# $scratch/node.
js_node() {
  version=$(js_arg NODE_VERSION)
  sum=$(js_arg NODE_SHA256)
  curl -fsSL -o "$scratch/node.tar.xz" "https://nodejs.org/dist/v$version/node-v$version-linux-x64.tar.xz" </dev/null
  printf '%s  %s\n' "$sum" "$scratch/node.tar.xz" | sha256sum --check --strict --quiet
  mkdir -p "$scratch/node"
  tar -xJf "$scratch/node.tar.xz" -C "$scratch/node" --strip-components=1 --no-same-owner
}

# js_bun_inputs <workdir> <dir>: copies into dir what worker.Dockerfile's plugin-deps stage COPYs
# under WORKDIR <workdir> before its `bun install --frozen-lockfile` there, with COPY's rules: a
# directory's contents, a file into a destination ending in / or else as the destination.
js_bun_inputs() {
  awk -v workdir="$1" '
    /^[[:space:]]*#/ { next }
    $1 == "FROM" { stage = ($NF == "plugin-deps"); next }
    !stage { next }
    $1 == "WORKDIR" { here = ($2 == workdir); next }
    here && $1 == "COPY" { $1 = ""; print; next }
    here && /bun install --frozen-lockfile/ { found = 1; exit }
    END { if (!found) exit 1 }' "$docker/worker.Dockerfile" >"$scratch/copies" || {
    echo "relock.sh: worker.Dockerfile's plugin-deps stage has no bun install --frozen-lockfile under WORKDIR $1" >&2
    exit 1
  }
  while IFS= read -r line; do
    dest=${line##* }
    case $dest in
      /*)
        echo "relock.sh: worker.Dockerfile COPYs to $dest, outside WORKDIR $1" >&2
        exit 1
        ;;
    esac
    # shellcheck disable=SC2086 # the COPY's sources: split into words, each glob expanded at the root
    for source in ${line% *}; do
      case $source in --*) continue ;; esac
      if [ ! -e "$source" ]; then
        echo "relock.sh: worker.Dockerfile COPYs $source, which the checkout does not hold" >&2
        exit 1
      fi
      if [ -d "$source" ]; then
        mkdir -p "$2/$dest"
        cp -R "$source/." "$2/$dest/"
      elif [ "${dest%/}" != "$dest" ]; then
        mkdir -p "$2/$dest"
        cp "$source" "$2/$dest"
      else
        mkdir -p "$(dirname "$2/$dest")"
        cp "$source" "$2/$dest"
      fi
    done
  done <"$scratch/copies"
}

# js_committed <record>...: the responses/<sha256> files the records name.
js_committed() { sed -n 's/^ *"file": "\(responses\/[0-9a-f]*\)",$/\1/p' "$@"; }

# js_write <capture> <lock> [<capture> <lock>]...: writes each capture's record.json as its lock,
# with the bodies the record commits under responses/ beside it, then removes each file of such a
# responses/ that no lock of its directory names any more.
js_write() {
  dirs=
  while [ "$#" -ge 2 ]; do
    dir=$(dirname "$2")
    mkdir -p "$dir"
    for file in $(js_committed "$1/record.json"); do
      mkdir -p "$dir/responses"
      cp "$1/$file" "$dir/$file"
    done
    cp "$1/record.json" "$2"
    echo "relock: wrote $2: $(grep -c '"path": ' "$2") responses from $(sed -n 's/^  "upstream": "\(.*\)"$/\1/p' "$2"), $(js_committed "$2" | wc -l) of them committed under responses/"
    case " $dirs " in *" $dir "*) ;; *) dirs="$dirs $dir" ;; esac
    shift 2
  done
  for dir in $dirs; do
    js_committed "$dir"/*.lock.json >"$scratch/named"
    for file in "$dir"/responses/*; do
      [ -e "$file" ] || continue
      if ! grep -qxF "responses/${file##*/}" "$scratch/named"; then
        rm -f "$file"
        echo "relock: removed $file, which no lock of $dir names"
      fi
    done
    if [ -d "$dir/responses" ]; then rmdir "$dir/responses" 2>/dev/null || true; fi
  done
}

# relock_bun <workspace|omp-plugins|codegraph>: the plugin-deps stage's bun install.
relock_bun() {
  [ "$#" -eq 1 ] || js_usage
  case $1 in
    workspace) workdir=/repo github=true ;;
    omp-plugins) workdir=/opt/omp-plugins github=true ;;
    codegraph) workdir=/opt/codegraph-cli github=false ;;
    *) js_usage ;;
  esac
  js_setup
  image=$(js_from bun)
  js_bun_inputs "$workdir" "$scratch/record"
  js_bun_inputs "$workdir" "$scratch/replay"
  if [ "$github" = true ]; then
    js_docker bridge -v "$scratch/record:/w" -w /w "$image" \
      /b/proxy-record --upstream https://registry.npmjs.org --env BUN_CONFIG_REGISTRY --out /out/registry -- \
      /b/proxy-record --upstream https://api.github.com --env GITHUB_API_URL --out /out/github -- \
      bun install --frozen-lockfile --ignore-scripts
    js_docker none -v "$scratch/replay:/w" -w /w "$image" \
      /b/proxy-replay --record /out/registry/record.json --bodies /out/registry/bodies --env BUN_CONFIG_REGISTRY -- \
      /b/proxy-replay --record /out/github/record.json --bodies /out/github/bodies --env GITHUB_API_URL -- \
      bun install --frozen-lockfile --ignore-scripts
    js_write "$scratch/out/registry" "$docker/bun/$1.lock.json" "$scratch/out/github" "$docker/bun/$1-github.lock.json"
  else
    js_docker bridge -v "$scratch/record:/w" -w /w "$image" \
      /b/proxy-record --upstream https://registry.npmjs.org --env BUN_CONFIG_REGISTRY --out /out/registry -- \
      bun install --frozen-lockfile --ignore-scripts
    js_docker none -v "$scratch/replay:/w" -w /w "$image" \
      /b/proxy-replay --record /out/registry/record.json --bodies /out/registry/bodies --env BUN_CONFIG_REGISTRY -- \
      bun install --frozen-lockfile --ignore-scripts
    js_write "$scratch/out/registry" "$docker/bun/$1.lock.json"
  fi
}

# relock_npm language-servers: the toolchain stage's npm ci. --no-update-notifier, as the stage
# passes it, since npm otherwise asks the registry for its own newest version.
relock_npm() {
  [ "$#" -eq 1 ] || js_usage
  [ "$1" = language-servers ] || js_usage
  js_setup
  js_node
  image=$(js_from toolchain)
  for run in record replay; do
    mkdir -p "$scratch/$run"
    cp "$docker/$1/package.json" "$docker/$1/package-lock.json" "$scratch/$run/"
  done
  js_docker bridge -v "$scratch/node:/opt/node:ro" -v "$scratch/record:/w" -w /w -e PATH=/opt/node/bin:/usr/bin:/bin "$image" \
    /b/proxy-record --upstream https://registry.npmjs.org --env npm_config_registry --out /out/registry -- \
    npm ci --ignore-scripts --omit=dev --no-audit --no-fund --no-update-notifier
  js_docker none -v "$scratch/node:/opt/node:ro" -v "$scratch/replay:/w" -w /w -e PATH=/opt/node/bin:/usr/bin:/bin "$image" \
    /b/proxy-replay --record /out/registry/record.json --bodies /out/registry/bodies --env npm_config_registry -- \
    npm ci --ignore-scripts --omit=dev --no-audit --no-fund --no-update-notifier
  js_write "$scratch/out/registry" "$docker/$1/proxy.lock.json"
}

# relock_corepack: the runtime stage's Corepack commands, in its order, through the pnpm, pnpx,
# yarn and yarnpkg links the toolchain stage writes, with its COREPACK_DEFAULT_TO_LATEST=0.
relock_corepack() {
  [ "$#" -eq 0 ] || js_usage
  js_setup
  js_node
  image=$(js_from runtime-base)
  mkdir -p "$scratch/links"
  for link in pnpm pnpx yarn yarnpkg; do
    ln -s "/opt/node/lib/node_modules/corepack/dist/$link.js" "$scratch/links/$link"
  done
  commands='pnpm --version; yarn --version; yarnpkg --version; pnpx --help >/tmp/pnpx-help; sed -n 1p /tmp/pnpx-help'
  js_docker bridge -v "$scratch/node:/opt/node:ro" -v "$scratch/links:/opt/links:ro" \
    -e PATH=/opt/links:/opt/node/bin:/usr/bin:/bin -e COREPACK_HOME=/tmp/corepack -e COREPACK_DEFAULT_TO_LATEST=0 "$image" \
    /b/proxy-record --upstream https://registry.npmjs.org --env COREPACK_NPM_REGISTRY --out /out/registry -- \
    sh -ec "$commands"
  js_docker none -v "$scratch/node:/opt/node:ro" -v "$scratch/links:/opt/links:ro" \
    -e PATH=/opt/links:/opt/node/bin:/usr/bin:/bin -e COREPACK_HOME=/tmp/corepack -e COREPACK_DEFAULT_TO_LATEST=0 "$image" \
    /b/proxy-replay --record /out/registry/record.json --bodies /out/registry/bodies --env COREPACK_NPM_REGISTRY -- \
    sh -ec "$commands"
  js_write "$scratch/out/registry" "$docker/corepack/proxy.lock.json"
}

# relock_playwright: the webkit-check stage's install, of the playwright-core the plugin-deps stage
# finds: the workspace's frozen install, then resolve-playwright-core.mjs.
relock_playwright() {
  [ "$#" -eq 0 ] || js_usage
  js_setup
  js_node
  bun=$(js_from bun)
  image=$(js_from runtime-base)
  js_bun_inputs /repo "$scratch/workspace"
  cp "$docker/resolve-playwright-core.mjs" "$scratch/workspace/"
  # shellcheck disable=SC2016 # the container's shell expands the command substitution
  js_docker bridge -v "$scratch/workspace:/w" -w /w "$bun" sh -ec \
    'bun install --frozen-lockfile --ignore-scripts; cp -R "$(bun resolve-playwright-core.mjs packages/dispatch/package.json)" /out/playwright-core'
  js_docker bridge -v "$scratch/node:/opt/node:ro" -e PLAYWRIGHT_BROWSERS_PATH=/tmp/browsers "$image" \
    /b/proxy-record --upstream https://cdn.playwright.dev/dbazure/download/playwright --env PLAYWRIGHT_DOWNLOAD_HOST --out /out/registry -- \
    /opt/node/bin/node /out/playwright-core/cli.js install webkit
  js_docker none -v "$scratch/node:/opt/node:ro" -e PLAYWRIGHT_BROWSERS_PATH=/tmp/browsers "$image" \
    /b/proxy-replay --record /out/registry/record.json --bodies /out/registry/bodies --env PLAYWRIGHT_DOWNLOAD_HOST -- \
    /opt/node/bin/node /out/playwright-core/cli.js install webkit
  js_write "$scratch/out/registry" "$docker/playwright/proxy.lock.json"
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
  gomod) relock_gomod "$@" ;;

  # bun, npm, corepack, playwright (Part A Task 7)
  bun) relock_bun "$@" ;;
  npm) relock_npm "$@" ;;
  corepack) relock_corepack "$@" ;;
  playwright) relock_playwright "$@" ;;

  # wheels (Part A Task 8)
  wheels) relock_wheels "$@" ;;

  notices) relock_notices "$@" ;;

  *)
    echo "relock.sh: unknown verb $verb" >&2
    usage
    ;;
esac
