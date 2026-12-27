#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
jq=$(readlink -f "$3")
files=$4
package=$5
schema=$6
output=$PWD/$7

work=$(mktemp -d "$PWD/checkout-builds.XXXXXX")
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

build() {
  if ! "$go" -C "$ws/$package" build -tags testhooks -buildvcs=false -trimpath "$@" >"$work/build.log" 2>&1; then
    cat "$work/build.log" >&2
    return 1
  fi
}

build -tags testhooks -ldflags "-X main.buildCommit=$commit" -o "$output/envoy-dispatch-observations" .
printf '%s\n' "$commit" >"$output/COMMIT"

"$jq" -S -c -j '.version += 1 | .types += [{name: "newer", content: "paragraph+", render: "host",
  attributes: {}, since: .version, creatable_since: .version}]' "$ws/$schema" >"$output/newer-blocks.json"
printf '{"Replace":{"%s":"%s"}}\n' "$ws/$schema" "$output/newer-blocks.json" >"$work/overlay.json"
build -tags testhooks -overlay "$work/overlay.json" -o "$output/envoy-dispatch-newer" .

bot=$ws/packages/envoy/internal/dispatch/mergebot/bot.go
"$jq" -R -s -j 'split("b.Step(ctx)") |
  if length != 2 then error("expected one merge bot step") else
    .[0] + "b.Step(ctx)\n\t\tslog.Info(\"runtime inactive bot step completed\")" + .[1]
  end' "$bot" >"$work/inactive-bot.go"
printf '{"Replace":{"%s":"%s"}}\n' "$bot" "$work/inactive-bot.go" >"$work/inactive.json"
build -tags testhooks -overlay "$work/inactive.json" -ldflags "-X main.buildCommit=$commit" \
  -o "$output/envoy-dispatch-runtime-inactive" .
