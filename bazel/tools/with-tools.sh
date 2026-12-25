#!/usr/bin/env bash
set -euo pipefail

runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
resolve() {
  if [ -z "$runfiles" ] || [ ! -e "$runfiles/$1" ]; then
    echo "with-tools.sh: no runfile $1 under ${runfiles:-an unset runfiles directory}" >&2
    exit 2
  fi
  printf '%s/%s' "$runfiles" "$1"
}

# goquote prints $1 as one field of cmd/internal/quoted.Split, which go uses to split GOCACHEPROG:
# fields part at spaces, tabs and line ends, a field that starts with ' or " runs to the same quote,
# and nothing is escaped. It fails for a path that would need both quote characters.
goquote() {
  case $1 in
    *[$' \t\n\r']* | \'* | \"*) ;;
    *)
      printf '%s' "$1"
      return 0
      ;;
  esac
  case $1 in
    *\'*\"* | *\"*\'*) return 1 ;;
    *\'*) printf '"%s"' "$1" ;;
    *) printf "'%s'" "$1" ;;
  esac
}

if [ -n "${LEGION_TOOL_PATH:-}" ]; then
  read -ra tools <<<"$LEGION_TOOL_PATH"
  first=
  for tool in "${tools[@]}"; do
    file=$(resolve "$tool")
    first+="${file%/*}:"
    if [ "${file##*/}" = go ]; then
      real=$(readlink -f "$file")
      export GOROOT=${real%/bin/go}
    fi
  done
  export PATH="$first$PATH"
fi
for variable in ${LEGION_TOOL_FILES:-}; do
  file=$(resolve "${!variable}")
  export "$variable=$file"
done
for variable in ${LEGION_TOOL_DIRS:-}; do
  file=$(resolve "${!variable}")
  export "$variable=${file%/*}"
done

if [ -n "${LEGION_GO_PROXY:-}${LEGION_GO_STDLIB:-}" ]; then
  proxy=off
  if [ -n "${LEGION_GO_PROXY:-}" ]; then
    proxy="file://$LEGION_GO_PROXY"
  else
    export CGO_ENABLED=0
  fi
  tmp=${TEST_TMPDIR:?the go tool runs under bazel test, which sets TEST_TMPDIR}/go
  export GOPROXY="$proxy" GOSUMDB=off GONOSUMDB='' GONOPROXY='' GOPRIVATE='' \
    GOINSECURE='' GOENV=off GOWORK='' GOTOOLCHAIN=local GOFLAGS=-modcacherw \
    GOMODCACHE="$tmp/modcache" GOCACHE="$tmp/cache" GOPATH="$tmp/path"
  mkdir -p "$GOMODCACHE" "$GOCACHE" "$GOPATH"
  if [ -n "${LEGION_GO_STDLIB:-}" ]; then
    # go reads the seed where Bazel left it, through seedcache (bazel/go/internal/seedcache), a
    # GOCACHEPROG that writes go's new entries under $GOCACHE/seedcache. A copy would cost each run
    # the seed's size (the go_stdlib one is about 215 MB), and links into GOCACHE would let go set
    # the mtime of Bazel's own output files (markUsed in go's cmd/go/internal/cache).
    if [ ! -f "${LEGION_GO_SEEDCACHE:-}" ] || [ ! -x "$LEGION_GO_SEEDCACHE" ] || [ ! -d "$LEGION_GO_STDLIB" ]; then
      echo "with-tools.sh: the go_stdlib tools need seedcache (${LEGION_GO_SEEDCACHE:-unset}) and a seed directory ($LEGION_GO_STDLIB)" >&2
      exit 2
    fi
    if ! seedcache=$(goquote "$LEGION_GO_SEEDCACHE") || ! seed=$(goquote "$LEGION_GO_STDLIB"); then
      echo "with-tools.sh: GOCACHEPROG cannot name a path holding both quote characters: $LEGION_GO_SEEDCACHE $LEGION_GO_STDLIB" >&2
      exit 2
    fi
    # SEEDCACHE_GOCACHEPROG names this helper: tools/moves' standard-library listing keeps a
    # GOCACHEPROG only when it equals that and strips any other it inherits. It has no LEGION_
    # prefix because legion-carry's tests remove those variables from go's environment.
    export GOCACHEPROG="$seedcache $seed" SEEDCACHE_GOCACHEPROG="$seedcache $seed"
  fi
fi

if [ -n "${LEGION_ZIG_CACHE:-}" ]; then
  # zig-cc.sh's global cache, a private copy: Zig creates and rewrites manifests there.
  zig_cache=${TEST_TMPDIR:?the cc tool runs under bazel test, which sets TEST_TMPDIR}/zig-cache/global
  mkdir -p "$zig_cache"
  cp -RL --reflink=auto "$LEGION_ZIG_CACHE/." "$zig_cache/"
  chmod -R u+w "$zig_cache"
fi

if [ -n "${LEGION_MOVES_TYPESCRIPT_KEY:-}" ]; then
  export XDG_CACHE_HOME=${TEST_TMPDIR:?the bridge uses a private user cache}/cache
  export DO_NOT_TRACK=1
  key=$(<"$LEGION_MOVES_TYPESCRIPT_KEY")
  mkdir -p "$XDG_CACHE_HOME/legion-carry"
  ln -s "${LEGION_MOVES_TYPESCRIPT_KEY%/*}" "$XDG_CACHE_HOME/legion-carry/typescript-$key"
fi

if [ -n "${LEGION_SOURCE_TREE:-}" ]; then
  tree=${TEST_TMPDIR:?the source tree is copied under bazel test, which sets TEST_TMPDIR}/checkout
  mkdir -p "$tree"
  cp -RL "$runfiles/_main/." "$tree/"
  export LEGION_TEST_CHECKOUT=$tree
  if [ "$LEGION_SOURCE_TREE" = git ]; then
    (
      cd "$tree"
      export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=source-tree \
        GIT_AUTHOR_EMAIL=source-tree@example.invalid GIT_COMMITTER_NAME=source-tree \
        GIT_COMMITTER_EMAIL=source-tree@example.invalid GIT_AUTHOR_DATE='2000-01-01T00:00:00Z' \
        GIT_COMMITTER_DATE='2000-01-01T00:00:00Z'
      git init -q -b main .
      mkdir -p .git/info
      printf 'node_modules/\n' >> .git/info/exclude
      git add -A
      git commit -q --no-verify -m 'the declared files'
    ) || { echo "with-tools.sh: could not make the source tree a git repository" >&2; exit 2; }
  fi
fi

if [ -n "${LEGION_BUN_CHECKOUT_INSTALL:-}" ]; then
  if [ -n "${LEGION_TEST_CHECKOUT:-}" ]; then
    root=$LEGION_TEST_CHECKOUT
  else
    pins=$(readlink -e "$runfiles/_main/.bazelversion") || { echo "with-tools.sh: no .bazelversion runfile; the target holds //:bazel_pins" >&2; exit 2; }
    root=$(dirname "$pins")
  fi
  bash "${LEGION_BUN_CHECKOUT_TOOL:?bun_checkout names its publisher in LEGION_BUN_CHECKOUT_TOOL}" \
    publish "$LEGION_BUN_CHECKOUT_INSTALL" "$root"
fi

if [ -n "${LEGION_TEST_IMAGES:-}" ]; then
  if [ -n "${LEGION_TEST_DOCKER_HOST:-}" ]; then
    export DOCKER_HOST=$LEGION_TEST_DOCKER_HOST
    procs="/sys/fs/cgroup${LEGION_TEST_NET_CGROUP:?the setup of the test Docker names the closed cgroup in LEGION_TEST_NET_CGROUP}/cgroup.procs"
    if ! echo $$ > "$procs"; then
      echo "with-tools.sh: this test could not join $procs, so its network is not closed" >&2
      exit 2
    fi
  elif [ "${CI:-}" = true ]; then
    echo "with-tools.sh: a requires-docker test in CI runs on the test Docker setup-bazel starts, and this job names none (LEGION_TEST_DOCKER_HOST)" >&2
    exit 2
  fi
  export RUNFILES_DIR=$runfiles
  for image in $LEGION_TEST_IMAGES; do
    "$(resolve "$image")" >&2
  done
fi

wrapped=$(resolve "${LEGION_WRAPPED_TEST:?with_tools_test names the wrapped test in LEGION_WRAPPED_TEST}")
if [ -n "${LEGION_RACE_MEMORY:-}" ]; then
  exec python3 -I -S -B "$(resolve "$LEGION_RACE_MEMORY")" "$wrapped" "$@"
fi
exec "$wrapped" "$@"
