#!/usr/bin/env bash
# The action of dispatch_checkout_builds (checkout_builds.bzl): builds the main package of this
# tree's <package> three times, for dispatch_checkout_builds_test and
# dispatch_merge_bot_runtime_test, into <output>:
#   envoy-dispatch-observations  stamped as the image build stamps a server,
#                                -ldflags "-X main.buildCommit=<COMMIT>"
#                                (legion_observations_process_test.go, and the merge bot runtime
#                                proof's server)
#   COMMIT                       the commit the declared files make as a git repository of one
#                                commit with the fixed author, committer, date and message of the
#                                source_tree_git tool's tree (bazel/tools/with-tools.sh), so it is a
#                                function of the files the builds read alone
#   envoy-dispatch-newer         unstamped, with a Go overlay that stands for <schema> a copy of it
#                                raised one schema version and declaring the typed block newer from
#                                that version, as the release introducing it would ship it
#                                (older_build_test.go)
#   newer-blocks.json            that copy, the bytes raisedManifest (older_build_test.go) writes for
#                                a go test run's overlay, which the test holds it to: jq -S -c -j
#                                writes them only while <schema> holds no <, >, &, U+2028 or U+2029
#                                (Go escapes those characters, jq does not) and only integer numbers
#   envoy-dispatch-runtime-inactive
#                                stamped as envoy-dispatch-observations is, with a Go overlay of
#                                the merge bot's bot.go that logs each step the bot completes: the
#                                server of the merge bot runtime proof's inactive cases
#                                (overlayFlags, merge_bot_runtime_harness_test.go)
#
# Usage (the rule writes it):
#   checkout-builds.sh <go> <proxy> <jq> <files> <package> <schema> <output>
# <go> is the rules_go SDK's go; <proxy> the declared module tree (@go_module_proxy); <jq> the
# pinned jq; <files> a file listing every declared input, one path from the execution root a line,
# each copied under that path; <package> the directory of the main package from the root; <schema>
# the manifest's path from the root, one of the listed files; <output> the declared directory.
#
# Go runs with a HOME, a build cache and a module cache of the action's own, and reads every module
# from the declared tree (GOPROXY=file://, GOSUMDB off: go.sum pins each): no step reaches the
# network. Each build takes -trimpath, since the copy is in a fresh mktemp directory, and
# -buildvcs=false, as cmdtest's builds do: the copy is a git repository, whose state go build would
# otherwise record in the binary. Each is a testhooks build (-tags testhooks), as a go test run's
# build of a test server is (serverTag): the tests set DISPATCH_TEST_* settings, which a build
# without the tag refuses at boot.
set -euo pipefail
# The commit's git steps run in a command substitution, which keeps set -e only with this.
shopt -s inherit_errexit

go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
jq=$(readlink -f "$3")
files=$4
package=$5
schema=$6
output=$PWD/$7

work=$(mktemp -d "$PWD/checkout-builds.XXXXXX")
# Go's module cache is read-only unless -modcacherw; rm needs the write bit throughout.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

commit=$(
  cd "$ws"
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=source-tree \
    GIT_AUTHOR_EMAIL=source-tree@example.invalid GIT_COMMITTER_NAME=source-tree \
    GIT_COMMITTER_EMAIL=source-tree@example.invalid GIT_AUTHOR_DATE='2000-01-01T00:00:00Z' \
    GIT_COMMITTER_DATE='2000-01-01T00:00:00Z'
  git init -q -b main .
  git add -A
  git commit -q --no-verify -m 'the declared files'
  git rev-parse --verify HEAD
)

export HOME=$work/home
export TMPDIR=$work/tmp
export GOROOT=${go%/bin/go}
# The image build compiles envoy-dispatch with cgo off (packages/envoy/docker/Dockerfile), and the
# action declares no C compiler: no undeclared host compiler or libc takes part in a build the cache
# keys only on its declared inputs.
export CGO_ENABLED=0
export GOCACHE=$work/go-build
export GOMODCACHE=$work/go-mod
export GOPATH=$work/go
export GOENV=off
export GOFLAGS=-modcacherw
export GOTOOLCHAIN=local
export GOPROXY=file://$proxy
export GOSUMDB=off
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''

# One build of the main package; go names each module it extracts from the tree, so its output is
# shown only where the build fails.
build() {
  if ! "$go" -C "$ws/$package" build -tags testhooks -buildvcs=false -trimpath "$@" >"$work/build.log" 2>&1; then
    cat "$work/build.log" >&2
    return 1
  fi
}

build -tags testhooks -ldflags "-X main.buildCommit=$commit" -o "$output/envoy-dispatch-observations" .
printf '%s\n' "$commit" >"$output/COMMIT"

# The overlay's manifest is encoded as raisedManifest's json.Marshal of a map encodes it: keys
# sorted (-S), compact (-c), no final newline (-j). The key order of a type's attributes is the
# order the server writes them in a typed block, so a manifest in the file's own order would be
# another build.
"$jq" -S -c -j '.version += 1 | .types += [{name: "newer", content: "paragraph+", render: "host",
  attributes: {}, since: .version, creatable_since: .version}]' "$ws/$schema" >"$output/newer-blocks.json"
printf '{"Replace":{"%s":"%s"}}\n' "$ws/$schema" "$output/newer-blocks.json" >"$work/overlay.json"
build -tags testhooks -overlay "$work/overlay.json" -o "$output/envoy-dispatch-newer" .

# The inactive cases' server: bot.go with the log line overlayFlags adds for a go test run after
# its one b.Step(ctx). The builds share this action's GOCACHE, so this one reuses each package the
# change to bot.go does not reach.
bot=$ws/packages/envoy/internal/dispatch/mergebot/bot.go
"$jq" -R -s -j 'split("b.Step(ctx)") |
  if length != 2 then error("expected one merge bot step") else
    .[0] + "b.Step(ctx)\n\t\tslog.Info(\"runtime inactive bot step completed\")" + .[1]
  end' "$bot" >"$work/inactive-bot.go"
printf '{"Replace":{"%s":"%s"}}\n' "$bot" "$work/inactive-bot.go" >"$work/inactive.json"
build -tags testhooks -overlay "$work/inactive.json" -ldflags "-X main.buildCommit=$commit" \
  -o "$output/envoy-dispatch-runtime-inactive" .
