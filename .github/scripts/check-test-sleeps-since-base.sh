#!/usr/bin/env bash
# Refuses new time.Sleep uses in in-scope Envoy test files and test files neither tag set loads.
# Its Bazel target, //.github/scripts:check_test_sleeps (families/tree_checks.bzl), runs it in a
# test leg of ci.yaml through with-legion-base.sh, which sets BASE to the run's change base: on a
# merge group main's commit under the group, on a dispatch its migration base or its merge base
# with main. A run with no base fails here, so missing history never narrows the diff.
# The shared testsleep analyzer's widening change removes matching coverage here in that change.
#
# Run in the checkout: BASE=<commit> .github/scripts/check-test-sleeps-since-base.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd -P)
cd "$root"
self=.github/scripts/check-test-sleeps-since-base.sh

refuse() {
  echo "::error file=$self::$*"
  exit 1
}

# A new Envoy package joins its list in the change that adds it.
envoy_packages=(
  awsbody
  cievidence
  cievidence/kvask
  cmd/natsprobe
  cmd/natstail
  consumernames
  consumernames/consumernamestest
  consumernames/pgstore
  envoybus
  fileerr
  httpoutage
  internal/buildversion
  internal/contracts
  internal/ctxlock
  internal/envconf
  internal/fold
  internal/id
  internal/kvwatch
  internal/legionclaim
  internal/listenertest
  internal/logging
  internal/metrics
  internal/nettimeout
  internal/oidc
  internal/oidc/oidctest
  internal/pglisten
  internal/principal
  internal/redact
  internal/redirects
  internal/serverwait
  internal/singlenodetest
  internal/store
  internal/testnats
  internal/testnats/cmd/calloutd
  internal/testnats/cmd/fixturebuckets
  internal/testnats/cmd/loopbackhost
  internal/testnats/cmd/natsd
  internal/topology
  internal/weborigin
  listenerwire
  listenfd
  mergegroupcancel
  natsconn
  natscred
  natsgrant
  natsurl
  natsversion
  natsversion/cmd/natsfloor
  oplimit
  programfile
  testnatsstream
  tlsalert
  tlsalert/tlsalerttest
  topology
)
infra_packages=(
  aws
  aws/rendering
  buckets
  cmd/envoy-infra
  cmd/pulumi-resource-envoy-infra
  core
  gcp
  internal/flagerr
  internal/natschart
  internal/providers
  internal/pulumitest
  nats
  provider
  render
  routes
  seed
  topology
  topology/realhub
)

# go list -e reads a package with no Go file as an empty package, so a listed package that a move
# or a deletion took away would leave the passes without a word.
for package in "${envoy_packages[@]}"; do
  [ -n "$(git ls-files -- ":(glob)packages/envoy/$package/*.go")" ] ||
    refuse "packages/envoy/$package, which envoy_packages lists, holds no tracked Go file at HEAD: list the package at its new path in the change that moves or deletes it"
done
for package in "${infra_packages[@]}"; do
  [ -n "$(git ls-files -- ":(glob)packages/envoy/infra/$package/*.go")" ] ||
    refuse "packages/envoy/infra/$package, which infra_packages lists, holds no tracked Go file at HEAD: list the package at its new path in the change that moves or deletes it"
done

[ -n "${BASE:-}" ] || refuse "BASE is empty: the run has no change base (with-legion-base.sh found CI_COMPARISON_KIND=none), so the change has no commit to be compared with"
[[ $BASE =~ ^[0-9a-f]{40}$ ]] || refuse "BASE is '$BASE', not the 40-hex id of a commit"

# The leg's history step leaves HEAD's and main's whole history in the checkout, and
# with-legion-base.sh has checked it holds BASE, so nothing is fetched here.
head=$(git rev-parse HEAD)
if git merge-base --is-ancestor "$BASE" "$head"; then ancestor=0; else ancestor=$?; fi
case $ancestor in
  0) ;;
  1) refuse "BASE $BASE is not an ancestor of HEAD $head" ;;
  *) refuse "git merge-base --is-ancestor $BASE $head exited $ancestor, so whether BASE is under HEAD is unknown" ;;
esac
echo "check-test-sleeps-since-base.sh: base $BASE, an ancestor of HEAD $head"

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

# golangci-lint is built into this run's own scratch directory from tools/pinned/golangci-lint, as
# dispatch-boundary.sh builds it, whose go.mod and go.sum hold its version and its modules; the
# check refuses that module where its release is not GolangciVersion.
version=$(sed -n 's/^const GolangciVersion = "\(v[0-9][0-9.]*\)"$/\1/p' tools/quality/internal/tools/golangci.go) || true
[ -n "$version" ] || refuse "this script reads golangci-lint's version from the line const GolangciVersion = \"v<version>\" of tools/quality/internal/tools/golangci.go, and found none"
pinned_module=tools/pinned/golangci-lint
pinned=$(GOWORK=off GOFLAGS='' go -C "$pinned_module" list -m -f '{{.Version}}' github.com/golangci/golangci-lint/v2) || true
[ "$pinned" = "$version" ] || refuse "$pinned_module builds golangci-lint ${pinned:-(none read)}, and tools/quality/internal/tools/golangci.go#GolangciVersion pins $version: move the two together"
golangci="$scratch/golangci-lint"
GOWORK=off GOFLAGS='' go -C "$pinned_module" build -o "$golangci" github.com/golangci/golangci-lint/v2/cmd/golangci-lint ||
  refuse "go build of golangci-lint from $pinned_module failed"

# List each tag set so a test loaded only by odatrace or by hubruletest is still checked without
# asking golangci-lint to load a package under tags that select no Go files.
list() {
  local tags=$1 module=$2
  shift 2
  # shellcheck disable=SC2016 # the template's $dir is go's, not the shell's
  (cd "$module" && go list -e -tags "$tags" -f '{{$dir := .Dir}}{{if or .GoFiles .CgoFiles .TestGoFiles .XTestGoFiles}}go{{else}}none{{end}} {{$dir}}{{"\n"}}{{range .TestGoFiles}}file {{$dir}}/{{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}file {{$dir}}/{{.}}{{"\n"}}{{end}}' "${@/#/./}")
}
list natslive,onemachine,race packages/envoy "${envoy_packages[@]}" >"$scratch/envoy-natslive" ||
  refuse "go list of packages/envoy's in-scope packages under natslive,onemachine,race failed"
list natslive,aws_scenario,race packages/envoy/infra "${infra_packages[@]}" >"$scratch/infra-natslive" ||
  refuse "go list of packages/envoy/infra's in-scope packages under natslive,aws_scenario,race failed"
list odatrace,race packages/envoy "${envoy_packages[@]}" >"$scratch/envoy-odatrace" ||
  refuse "go list of packages/envoy's in-scope packages under odatrace,race failed"
list hubruletest,race packages/envoy "${envoy_packages[@]}" >"$scratch/envoy-hubruletest" ||
  refuse "go list of packages/envoy's in-scope packages under hubruletest,race failed"

patterns() {
  local module=$1 listing=$2
  sed -n "s|^go $root/$module/|./|p" "$listing"
}
mapfile -t envoy_patterns < <(patterns packages/envoy "$scratch/envoy-natslive")
mapfile -t infra_patterns < <(patterns packages/envoy/infra "$scratch/infra-natslive")
# The odatrace pass reads each package with a test file only odatrace,race loads.
mapfile -t odatrace_patterns < <(
  comm -13 <(sed -n 's/^file //p' "$scratch/envoy-natslive" | sort) <(sed -n 's/^file //p' "$scratch/envoy-odatrace" | sort) |
    sed "s|^$root/packages/envoy/|./|; s|/[^/]*$||" | sort -u
)
# The hubruletest pass reads each package with a test file only hubruletest,race loads.
mapfile -t hubruletest_patterns < <(
  comm -13 <(sed -n 's/^file //p' "$scratch/envoy-natslive" "$scratch/envoy-odatrace" | sort -u) <(sed -n 's/^file //p' "$scratch/envoy-hubruletest" | sort) |
    sed "s|^$root/packages/envoy/|./|; s|/[^/]*$||" | sort -u
)

status=0

for package in "${envoy_packages[@]}"; do git ls-files -- ":(glob)packages/envoy/$package/*_test.go"; done >"$scratch/tracked"
for package in "${infra_packages[@]}"; do git ls-files -- ":(glob)packages/envoy/infra/$package/*_test.go"; done >>"$scratch/tracked"
sed -n "s|^file $root/||p" "$scratch/envoy-natslive" "$scratch/infra-natslive" "$scratch/envoy-odatrace" "$scratch/envoy-hubruletest" | sort -u >"$scratch/loaded"
while IFS= read -r file; do
  echo "::error file=$file::this in-scope test file is behind a build constraint that none of natslive,onemachine,race, odatrace,race and hubruletest,race in packages/envoy and natslive,aws_scenario,race in packages/envoy/infra satisfies on Linux, so the sleep pass cannot read it; give it a constraint one of them satisfies, or add a pass for its tags to $self"
  status=1
done < <(sort -u "$scratch/tracked" | comm -23 - "$scratch/loaded")

pass() {
  local tags=$1 module=$2 config=$3
  shift 3
  [ $# -gt 0 ] || refuse "the pass --build-tags $tags in $module has no package, and golangci-lint given none reads the whole module"
  echo "check-test-sleeps-since-base.sh: pass --build-tags $tags in $module${GOWORK:+ with GOWORK=$GOWORK}, $# packages: $*"
  (cd "$module" && "$golangci" run -c "$config" --build-tags "$tags" --new-from-merge-base="$BASE" "$@") ||
    { echo "::error file=$self::the $tags pass in $module failed; see its findings or package-loading error above (base $BASE)"; status=1; }
}
pass natslive,onemachine,race packages/envoy .golangci-test-sleep.yml "${envoy_patterns[@]}"
pass natslive,aws_scenario,race packages/envoy/infra ../.golangci-test-sleep.yml "${infra_patterns[@]}"
if [ "${#odatrace_patterns[@]}" -eq 0 ]; then
  echo "check-test-sleeps-since-base.sh: no in-scope package of packages/envoy has a test file only odatrace,race loads, so no odatrace pass runs"
else
  mkdir "$scratch/hooked"
  if prepared=$(packages/envoy/scripts/forced-order.sh -prepare "$scratch/hooked") && [[ $prepared == GOWORK=?* ]]; then
    GOWORK=${prepared#GOWORK=} pass odatrace,race packages/envoy .golangci-test-sleep.yml "${odatrace_patterns[@]}"
  else
    echo "::error file=$self::packages/envoy/scripts/forced-order.sh -prepare printed '${prepared:-}', not GOWORK=<file>, so the odatrace test files cannot be loaded"
    status=1
  fi
fi
if [ "${#hubruletest_patterns[@]}" -eq 0 ]; then
  echo "check-test-sleeps-since-base.sh: no in-scope package of packages/envoy has a test file only hubruletest,race loads, so no hubruletest pass runs"
else
  pass hubruletest,race packages/envoy .golangci-test-sleep.yml "${hubruletest_patterns[@]}"
fi

exit "$status"
