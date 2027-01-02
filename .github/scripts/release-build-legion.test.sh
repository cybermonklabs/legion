#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
build_script="$script_dir/release-build-legion.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

fixture() {
  local root="$work/$1" companion
  mkdir -p "$root/.github/scripts" "$root/scripts" "$root/packages/daemon/cmd/"{legion,legiond,legion-harness,legion-toolwrap,legion-toolreap} "$root/packages/daemon/internal/app"
  ln -s "$build_script" "$root/.github/scripts/release-build-legion.sh"
  ln -s "$script_dir/release-push.sh" "$root/.github/scripts/release-push.sh"
  printf 'module example.com/daemon\n\ngo 1.22\n' > "$root/packages/daemon/go.mod"
  cat > "$root/packages/daemon/cmd/legion/main.go" <<'GO'
package main

var revision, release, piLegionVersion, piEnvoyVersion string

func main() { println(revision, release, piLegionVersion, piEnvoyVersion) }
GO
  for companion in legion-harness legion-toolwrap; do
    printf 'package main\n\nvar revision, release string\n\nfunc main() { println(revision, release) }\n' \
      > "$root/packages/daemon/cmd/$companion/main.go"
  done
  # As in the repository, every file of legion-toolreap is for Linux alone, so a build of it for
  # another target fails.
  printf '//go:build linux\n\npackage main\n\nvar revision, release string\n\nfunc main() { println(revision, release) }\n' \
    > "$root/packages/daemon/cmd/legion-toolreap/main.go"
  cat > "$root/packages/daemon/internal/app/app.go" <<'GO'
package app
var revision, release, piLegionVersion, piEnvoyVersion string
func Run() { println(revision, release, piLegionVersion, piEnvoyVersion) }
GO
  cat > "$root/packages/daemon/cmd/legiond/main.go" <<'GO'
package main
import "example.com/daemon/internal/app"
func main() { app.Run() }
GO
  printf '{\n  "legion": ["linux/amd64", "darwin/arm64"],\n  "envoy": ["amd64"]\n}\n' > "$root/.github/go-release-targets.json"
  cat > "$root/scripts/go-third-party-notices.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
out=$1
shift
printf 'dir=%s CGO_ENABLED=%s GOOS=%s GOARCH=%s args=%s\n' \
  "${PWD##*/}" "${CGO_ENABLED-unset}" "${GOOS-unset}" "${GOARCH-unset}" "$*" > "$out"
SH
  chmod +x "$root/scripts/go-third-party-notices.sh"
  echo "$root"
}

# The stamp the build cases give, in the form scripts/daemon-contract-order.sh --stamp prints.
stamp='v1:entry-one,entry-two'

run_build() {
  local root=$1 target=$2
  local -a order=("LEGION_CONTRACT_ORDER=$stamp")
  if [ $# -ge 3 ]; then
    if [ "$3" = unset ]; then
      order=(-u LEGION_CONTRACT_ORDER)
    else
      order=("LEGION_CONTRACT_ORDER=$3")
    fi
  fi
  set +e
  out=$(cd "$root" && env "${order[@]}" VERSION=1.2.3 PI_LEGION_VERSION=0.4.0 PI_ENVOY_VERSION=0.5.0 \
    GITHUB_SHA=0123456789abcdef0123456789abcdef01234567 GITHUB_WORKSPACE="$root" \
    .github/scripts/release-build-legion.sh build "$target" 2>&1)
  status=$?
  set -e
}

run_mode() {
  local root=$1
  shift
  set +e
  out=$(cd "$root" && env -u VERSION -u PI_LEGION_VERSION -u PI_ENVOY_VERSION -u GITHUB_SHA -u GITHUB_WORKSPACE \
    -u LEGION_CONTRACT_ORDER .github/scripts/release-build-legion.sh "$@" 2>"$work/err")
  status=$?
  set -e
  err=$(<"$work/err")
}

echo "case: build packs the one archive of its target, for every target the repository's .github/go-release-targets.json lists"
targets_file="$script_dir/../go-release-targets.json"
mapfile -t targets < <(jq -r '.legion[]' "$targets_file")
check "the list names at least one legion target" "$([ "${#targets[@]}" -gt 0 ] && echo true || echo false)"
for target in "${targets[@]}"; do
  root=$(fixture "build-${target/\//-}")
  cp "$targets_file" "$root/.github/go-release-targets.json"
  run_build "$root" "$target"
  check "$target: exits 0 (got $status: $out)" "$(is "$status" 0)"
  os=${target%/*} arch=${target#*/} dir="legion-${target%/*}-${target#*/}"
  companions=(legion-harness legion-toolwrap) commands='./cmd/legion ./cmd/legiond ./cmd/legion-harness ./cmd/legion-toolwrap'
  binaries="$dir/legion $dir/legion-harness $dir/legion-toolwrap $dir/legiond "
  if [ "$os" = linux ]; then
    companions+=(legion-toolreap) commands+=' ./cmd/legion-toolreap'
    binaries="$dir/legion $dir/legion-harness $dir/legion-toolreap $dir/legion-toolwrap $dir/legiond "
  fi
  check "$target: assets/ holds that archive alone" "$(is "$(ls "$root/assets")" "$dir.tar.gz")"
  listing=$( (tar tzf "$root/assets/$dir.tar.gz" 2>&1 || true) | LC_ALL=C sort | tr '\n' ' ')
  check "$target: the archive holds the target's binaries (legion-toolreap on Linux alone) and their notices" \
    "$(is "$listing" "$dir/ $dir/THIRD_PARTY_NOTICES $binaries")"
  info=$(go version -m "$root/out/$dir/legion" 2>&1)
  check "$target: the binary is built for $os/$arch without cgo" \
    "$(is "$(contains "$info" "GOOS=$os$")|$(contains "$info" "GOARCH=$arch$")|$(contains "$info" 'CGO_ENABLED=0$')" 'true|true|true')"
  check "$target: the binary carries the release's version, its plugin pair and the contract-order stamp" \
    "$(contains "$info" "-X main.revision=0123456789abcdef0123456789abcdef01234567 -X main.release=v1.2.3 -X main.piLegionVersion=0.4.0 -X main.piEnvoyVersion=0.5.0 -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$stamp")"
  for companion in "${companions[@]}"; do
    info=$(go version -m "$root/out/$dir/$companion" 2>&1)
    check "$target: $companion is built for $os/$arch without cgo" \
      "$(is "$(contains "$info" "GOOS=$os$")|$(contains "$info" "GOARCH=$arch$")|$(contains "$info" 'CGO_ENABLED=0$')" 'true|true|true')"
    check "$target: $companion carries the revision and release" \
      "$(contains "$info" '-X main.revision=0123456789abcdef0123456789abcdef01234567 -X main.release=v1.2.3')"
  done
  check "$target: the notices cover the target's commands in the same environment" \
    "$(is "$(cat "$root/out/$dir/THIRD_PARTY_NOTICES")" "dir=daemon CGO_ENABLED=0 GOOS=$os GOARCH=$arch args=$commands")"
  check "$target: the archive also holds legiond" "$(contains "$listing" "$dir/legiond ")"
  daemon_info=missing
  if [ -f "$root/out/$dir/legiond" ]; then
    daemon_info=$(go version -m "$root/out/$dir/legiond" 2>&1)
  fi
  check "$target: legiond carries its release, revision and plugin pair" \
    "$(contains "$daemon_info" '-X github.com/sjawhar/legion/daemon/internal/app.revision=0123456789abcdef0123456789abcdef01234567 -X github.com/sjawhar/legion/daemon/internal/app.release=v1.2.3 -X github.com/sjawhar/legion/daemon/internal/app.piLegionVersion=0.4.0 -X github.com/sjawhar/legion/daemon/internal/app.piEnvoyVersion=0.5.0')"
done

# The stamp numbers the daemon's contract entries; an unstamped binary numbers them by id instead,
# so the build must not start without one, and must not pack the archives before it says so.
for order in unset ''; do
  echo "case: the build refuses to start when the contract-order stamp is ${order:-empty}"
  root=$(fixture "build-no-stamp-${order:-empty}")
  run_build "$root" linux/amd64 "$order"
  check "exits non-zero" "$([ "$status" -ne 0 ] && echo true || echo false)"
  check "names the variable and the command that prints it" \
    "$(contains "$out" 'LEGION_CONTRACT_ORDER: is unset or empty: set it to the stamp scripts/daemon-contract-order.sh --stamp prints for this commit')"
  check "writes neither out/ nor assets/" "$([ ! -e "$root/out" ] && [ ! -e "$root/assets" ] && echo true || echo false)"
done

echo "case: the build stops when it cannot read the targets"
root=$(fixture build-no-list)
printf '{\n  "envoy": ["amd64"]\n}\n' > "$root/.github/go-release-targets.json"
run_build "$root" linux/amd64
check "exits non-zero" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "packs no archive" "$(is "$(find "$root/assets" -type f 2>/dev/null | wc -l)" 0)"

echo "case: the build stops at an empty legion list"
root=$(fixture build-empty-list)
printf '{\n  "legion": [],\n  "envoy": ["amd64"]\n}\n' > "$root/.github/go-release-targets.json"
run_build "$root" linux/amd64
check "exits non-zero" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "says so, as release-push.sh legion-targets does" \
  "$(contains "$out" 'release-push.sh legion-targets: .github/go-release-targets.json lists no legion target')"
check "packs no archive" "$(is "$(find "$root/assets" -type f 2>/dev/null | wc -l)" 0)"

echo "case: the build stops at a target that is not <os>/<arch>"
# go builds an empty GOOS or GOARCH for the host's own, so a list that holds an empty target is
# refused whole, for its good targets too.
root=$(fixture build-bad-target)
printf '{\n  "legion": ["linux/amd64", ""],\n  "envoy": ["amd64"]\n}\n' > "$root/.github/go-release-targets.json"
run_build "$root" linux/amd64
check "exits non-zero" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "names the target" "$(contains "$out" 'release-push.sh legion-targets: the legion target "" is not <os>/<arch>')"
check "packs no archive" "$(is "$(find "$root/assets" -type f 2>/dev/null | wc -l)" 0)"

echo "case: the build refuses a target the list does not hold"
for target in linux/arm64 $'linux/amd64\ndarwin/arm64'; do
  root=$(fixture "build-unlisted-${#target}")
  run_build "$root" "$target"
  check "${target@Q}: exits 2 naming the target and the list" \
    "$(is "$status|$([[ $out == "::error::release-build-legion.sh: .github/go-release-targets.json does not list the legion target ${target@Q}; usage: "* ]] && echo true)" '2|true')"
  check "${target@Q}: writes neither out/ nor assets/" "$([ ! -e "$root/out" ] && [ ! -e "$root/assets" ] && echo true || echo false)"
done

echo "case: list runs go list over the target's commands in packages/daemon with the target's environment"
root=$(fixture list)
printf '//go:build darwin\n\npackage main\n' > "$root/packages/daemon/cmd/legion/darwin.go"
format='{{context.GOOS}}/{{context.GOARCH}} cgo={{context.CgoEnabled}} {{.ImportPath}} {{.GoFiles}}'
run_mode "$root" list darwin/arm64 -f "$format"
check "darwin/arm64: exits 0" "$(is "$status" 0)"
check "darwin/arm64: lists the command for darwin/arm64 without cgo, with its darwin file" \
  "$(is "$out" $'darwin/arm64 cgo=false example.com/daemon/cmd/legion [darwin.go main.go]\ndarwin/arm64 cgo=false example.com/daemon/cmd/legion-harness [main.go]\ndarwin/arm64 cgo=false example.com/daemon/cmd/legion-toolwrap [main.go]')"
run_mode "$root" list linux/amd64 -f "$format"
check "linux/amd64: lists the commands for linux/amd64 without cgo, without the darwin file, with legion-toolreap" \
  "$(is "$status|$out" $'0|linux/amd64 cgo=false example.com/daemon/cmd/legion [main.go]\nlinux/amd64 cgo=false example.com/daemon/cmd/legion-harness [main.go]\nlinux/amd64 cgo=false example.com/daemon/cmd/legion-toolwrap [main.go]\nlinux/amd64 cgo=false example.com/daemon/cmd/legion-toolreap [main.go]')"
run_mode "$root" list linux/amd64 -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}'
check "passes every flag on: -deps lists the four linux commands among their dependencies" \
  "$(is "$status|$(grep -v '^$' <<<"$out")" $'0|example.com/daemon/cmd/legion\nexample.com/daemon/cmd/legion-harness\nexample.com/daemon/cmd/legion-toolwrap\nexample.com/daemon/cmd/legion-toolreap')"

echo "case: listd lists legiond with the target environment"
run_mode "$root" listd linux/amd64 -f "$format"
check "lists legiond for linux/amd64" "$(is "$status|$out" '0|linux/amd64 cgo=false example.com/daemon/cmd/legiond [main.go]')"

echo "case: env runs go env in packages/daemon with the target's environment"
root=$(fixture env)
run_mode "$root" env darwin/arm64 GOOS GOARCH CGO_ENABLED
check "prints the target's GOOS, GOARCH and CGO_ENABLED" "$(is "$status|$out" $'0|darwin\narm64\n0')"
run_mode "$root" env linux/amd64 GOWORK
check "no go.work: GOWORK is empty" "$(is "$status|$out" '0|')"
printf 'go 1.22\n\nuse ./packages/daemon\n' > "$root/go.work"
run_mode "$root" env linux/amd64 GOWORK
check "a go.work at the root: GOWORK names it" "$(is "$status|$out" "0|$(cd "$root" && pwd -P)/go.work")"

echo "case: modules prints the go.mod of each module the build's go.work uses"
root=$(fixture modules)
run_mode "$root" modules linux/amd64
check "no go.work: the daemon's go.mod alone" "$(is "$status|$out" "0|$(cd "$root" && pwd -P)/packages/daemon/go.mod")"
mkdir -p "$root/packages/other"
printf 'module example.com/other\n\ngo 1.22\n' > "$root/packages/other/go.mod"
printf 'go 1.22\n\nuse (\n\t./packages/daemon\n\t./packages/other\n)\n' > "$root/go.work"
run_mode "$root" modules linux/amd64
check "a go.work: the go.mod of each module it uses" \
  "$(is "$status|$out" "0|$(cd "$root" && pwd -P)/packages/daemon/go.mod"$'\n'"$(cd "$root" && pwd -P)/packages/other/go.mod")"
run_mode "$root" modules
check "modules without a target: exits 2 with the usage" "$(is "$status|$(contains "$err" 'usage: release-build-legion.sh ')" '2|true')"
run_mode "$root" modules linux/amd64 extra
check "modules with more than its target: exits 2 printing nothing, with the usage" \
  "$(is "$status|$out|$(contains "$err" '^::error::release-build-legion.sh: modules takes a target alone; usage: release-build-legion.sh ')" '2||true')"

echo "case: link builds ./cmd/legion for the target as the build does, with placeholder -X values"
root=$(fixture link)
mkdir -p "$root/bin"
cat > "$root/bin/go" <<'SH'
#!/usr/bin/env bash
{
  printf 'dir=%s CGO_ENABLED=%s GOOS=%s GOARCH=%s args=' "$(pwd -P)" "${CGO_ENABLED-unset}" "${GOOS-unset}" "${GOARCH-unset}"
  printf '[%s]' "$@"
  echo
} >> "${0%/*}/go.calls"
SH
chmod +x "$root/bin/go"
CGO_ENABLED=1 GOOS=plan9 GOARCH=386 PATH="$root/bin:$PATH" run_mode "$root" link linux/amd64
link_call=$(cat "$root/bin/go.calls" 2>/dev/null || true)
placeholders='-X main.revision=0000000000000000000000000000000000000000 -X main.release=v0.0.0 -X main.piLegionVersion=0.0.0 -X main.piEnvoyVersion=0.0.0 -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=v1:'
check "exits 0" "$(is "$status" 0)"
check "one go call, from the root: the build of ./cmd/legion in packages/daemon for linux/amd64 without cgo, with the placeholders, into /dev/null (got: $link_call)" \
  "$(is "$link_call" "dir=$(cd "$root" && pwd -P) CGO_ENABLED=0 GOOS=linux GOARCH=amd64 args=[-C][packages/daemon][build][-buildvcs=false][-ldflags][$placeholders][-o][/dev/null][./cmd/legion]")"
check "writes neither out/ nor assets/" "$([ ! -e "$root/out" ] && [ ! -e "$root/assets" ] && echo true || echo false)"

echo "case: link runs the build's go call for the target, but for the -X values and the output"
root=$(fixture link-as-build)
mkdir -p "$root/bin"
cp "$work/link/bin/go" "$root/bin/go"
PATH="$root/bin:$PATH" run_build "$root" linux/amd64
check "the build with the logging go: exits 0 (got $status: $out)" "$(is "$status" 0)"
build_call=$(grep -F ' GOOS=linux GOARCH=amd64 ' "$root/bin/go.calls" | grep -F '[./cmd/legion]' || true)
buildd_call=$(grep -F ' GOOS=linux GOARCH=amd64 ' "$root/bin/go.calls" | grep -F '[./cmd/legiond]' || true)
: > "$root/bin/go.calls"
PATH="$root/bin:$PATH" run_mode "$root" link linux/amd64
link_call=$(cat "$root/bin/go.calls")
normalise() { sed -E 's/-X ([^ =]+)=[^] ]*/-X \1/g; s/\[-o]\[[^]]*]/[-o][OUT]/' <<<"$1"; }
build_call=$(normalise "$build_call")
link_call=$(normalise "$link_call")
check "link's linux/amd64 call is the build's, -X values and output aside (build: $build_call; link: $link_call)" \
  "$(is "$link_call" "$build_call")"
check "its -ldflags argument opens with an -X name" "$(contains "$link_call" '\[-ldflags]\[-X [^] ]')"
: > "$root/bin/go.calls"
PATH="$root/bin:$PATH" run_mode "$root" linkd linux/amd64
linkd_call=$(normalise "$(cat "$root/bin/go.calls")")
buildd_call=$(normalise "$buildd_call")
check "linkd's linux/amd64 call is the daemon build's, -X values and output aside" "$(is "$linkd_call" "$buildd_call")"

echo "case: linkd builds legiond with its own linker variables"
root=$(fixture linkd)
mkdir -p "$root/bin"
cp "$work/link/bin/go" "$root/bin/go"
PATH="$root/bin:$PATH" run_mode "$root" linkd linux/amd64
daemon_call=$(cat "$root/bin/go.calls" 2>/dev/null || true)
check "linkd exits 0" "$(is "$status" 0)"
check "linkd builds legiond with the app release and revision" \
  "$(contains "$daemon_call" 'app.revision=0000000000000000000000000000000000000000.*app.release=v0.0.0.*app.piLegionVersion=0.0.0.*app.piEnvoyVersion=0.0.0.*api.contractOrder=v1:.*\[./cmd/legiond\]')"

echo "case: link with the real go links the command, and fails where the linker refuses an -X"
root=$(fixture link-go)
run_mode "$root" link linux/amd64
check "the fixture as written: exits 0 (got $status: $err)" "$(is "$status" 0)"
check "writes neither out/ nor assets/" "$([ ! -e "$root/out" ] && [ ! -e "$root/assets" ] && echo true || echo false)"
root=$(fixture link-not-string)
cat > "$root/packages/daemon/cmd/legion/main.go" <<'GO'
package main

var revision, release, piLegionVersion string

var piEnvoyVersion any

func main() { println(revision, release, piLegionVersion, piEnvoyVersion) }
GO
run_mode "$root" link linux/amd64
check "piEnvoyVersion declared any, which compiles: exits non-zero with the linker's refusal (got $status)" \
  "$(is "$([ "$status" -ne 0 ] && echo failed)|$(contains "$err" 'cannot set with -X: not a var of type string')" 'failed|true')"

echo "case: release-smoke-legion.sh checks both binaries' versions and contract ordering"
root=$(fixture smoke)
ln -s "$script_dir/release-smoke-legion.sh" "$root/.github/scripts/release-smoke-legion.sh"
mkdir -p "$root/out/legion-linux-amd64" "$root/packages/contracts/fixtures/daemon-api"
printf '[1]\n' > "$root/packages/contracts/fixtures/daemon-api/released-contracts.json"
cat > "$root/out/legion-linux-amd64/legion" <<'SH'
#!/usr/bin/env bash
name=${0##*/}
if [ "${2-}" = --contracts ]; then
  if [ "$name" = legiond ] && [ "${BROKEN_DAEMON_CONTRACT-}" = 1 ]; then
    printf 'contract 3\norder id\n10 2 first\n11 3 second\n'
  else
    printf 'contract 3\norder stamped\n10 2 first\n11 3 second\n'
  fi
else
  printf '%s v1.2.3 commit abc\nplugins @sjawhar/pi-legion 0.4.0 @sjawhar/pi-envoy 0.5.0\n' "$name"
fi
SH
chmod +x "$root/out/legion-linux-amd64/legion"
cp "$root/out/legion-linux-amd64/legion" "$root/out/legion-linux-amd64/legiond"
set +e
out=$(cd "$root" && env VERSION=1.2.3 PI_LEGION_VERSION=0.4.0 PI_ENVOY_VERSION=0.5.0 \
  GITHUB_SHA=abc LEGION_CONTRACT_ORDER=v1:10,11 .github/scripts/release-smoke-legion.sh 2>&1)
status=$?
set -e
check "matching versions and contracts pass" "$(is "$status" 0)"
set +e
out=$(cd "$root" && env VERSION=1.2.3 PI_LEGION_VERSION=0.4.0 PI_ENVOY_VERSION=0.5.0 \
  GITHUB_SHA=abc LEGION_CONTRACT_ORDER=v1:10,11 BROKEN_DAEMON_CONTRACT=1 .github/scripts/release-smoke-legion.sh 2>&1)
status=$?
set -e
check "a mismatched daemon contract fails" "$([ "$status" -ne 0 ] && echo true || echo false)"

echo "case: no mode, a mode it does not know, one without its target, or build or link given more than its target"
root=$(fixture usage)
run_mode "$root"
check "no mode: exits 2 printing nothing, with the usage" \
  "$(is "$status|$out|$(contains "$err" '^::error::release-build-legion.sh: it needs a mode; usage: release-build-legion.sh ')" '2||true')"
run_mode "$root" bogus
check "an unknown mode: exits 2 printing nothing, with the usage" \
  "$(is "$status|$out|$(contains "$err" '^::error::release-build-legion.sh: unknown mode bogus; usage: release-build-legion.sh ')" '2||true')"
for mode in build list env link; do
  run_mode "$root" "$mode"
  check "$mode without a target: exits 2 with the usage" "$(is "$status|$(contains "$err" 'usage: release-build-legion.sh ')" '2|true')"
done
run_mode "$root" build linux/amd64 extra
check "build with more than its target: exits 2 printing nothing, with the usage" \
  "$(is "$status|$out|$(contains "$err" '^::error::release-build-legion.sh: build takes a target alone; usage: release-build-legion.sh ')" '2||true')"
run_mode "$root" link linux/amd64 extra
check "link with more than its target: exits 2 printing nothing, with the usage, which names link" \
  "$(is "$status|$out|$(contains "$err" '^::error::release-build-legion.sh: link takes a target alone; usage: release-build-legion.sh .* | link <os>/<arch>]$')" '2||true')"
check "builds nothing" "$(is "$([ -e "$root/out" ] || [ -e "$root/assets" ] && echo built || echo none)" none)"

summary "release-build-legion.sh"
