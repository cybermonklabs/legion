#!/usr/bin/env bash
# Refuses new time.Sleep uses in in-scope Envoy test files and test files neither tag set loads.
# BASE must be the commit this run lands onto; unreadable history must not narrow the diff.
# The shared testsleep analyzer's widening change removes matching coverage here in that change.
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
  internal/store
  internal/testnats
  internal/testnats/cmd/calloutd
  internal/testnats/cmd/fixturebuckets
  internal/testnats/cmd/loopbackhost
  internal/testnats/cmd/natsd
  internal/testnats/hooktest
  internal/testnats/hooktest/skiponly
  internal/topology
  internal/topology/realhub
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
  internal/textcheck
  nats
  provider
  render
  routes
  seed
  topology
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

[ -n "${BASE:-}" ] || refuse "BASE is empty: on a merge group lint's step \"Find main's commit under this merge group\" found no commit, and on a dispatch the changes job found none, so the change has no commit to be compared with"
[[ $BASE =~ ^[0-9a-f]{40}$ ]] || refuse "BASE is '$BASE', not the 40-hex id of a commit"
[ -n "${RUNNER_TEMP:-}" ] || refuse "RUNNER_TEMP is empty: the script keeps golangci-lint and the hooked nats-server there"

head=$(git rev-parse HEAD)
if ! git cat-file -e "$BASE^{commit}" 2>/dev/null; then
  "$script_dir/fetch-depth-if-shallow.sh" --depth=1 --no-tags --filter=blob:none origin "$BASE" ||
    refuse "BASE $BASE is no commit the checkout holds, and git fetch of it from origin failed"
fi
depth=""
while :; do
  if git merge-base --is-ancestor "$BASE" "$head"; then break; else ancestor=$?; fi
  [ "$ancestor" = 1 ] ||
    refuse "git merge-base --is-ancestor $BASE $head exited $ancestor, so whether BASE is under HEAD is unknown"
  [ "$(git rev-parse --is-shallow-repository)" = true ] ||
    refuse "BASE $BASE is not an ancestor of HEAD $head, whose whole history the checkout holds"
  case $depth in
    "") depth=64 ;;
    4096) refuse "BASE $BASE is not an ancestor of HEAD $head within depth $depth, the deepest this script fetches" ;;
    *) depth=$((depth * 4)) ;;
  esac
  "$script_dir/fetch-depth-if-shallow.sh" --depth="$depth" --no-tags origin "$head" ||
    refuse "git fetch of HEAD $head to depth $depth from origin failed, so the checkout cannot show BASE $BASE under it"
done
echo "check-test-sleeps-since-base.sh: base $BASE, an ancestor of HEAD $head${depth:+ once HEAD was fetched to depth $depth}"

scratch=$(mktemp -d "$RUNNER_TEMP/test-sleeps-XXXXXX")
golangci_staging=""
trap 'rm -rf "$scratch" ${golangci_staging:+"$golangci_staging"}' EXIT

# Keep the install path and toolchain identical to the boundary step's.
version=$(sed -n 's/^const GolangciVersion = "\(v[0-9][0-9.]*\)"$/\1/p' tools/quality/internal/tools/golangci.go) || true
[ -n "$version" ] || refuse "this script reads golangci-lint's version from the line const GolangciVersion = \"v<version>\" of tools/quality/internal/tools/golangci.go, and found none"
quality_cache="$RUNNER_TEMP/quality-cache"
mkdir -p "$quality_cache"
golangci_staging=$(mktemp -d "$quality_cache/golangci-lint-install-XXXXXX")
go_version=$(cd "$golangci_staging" && GOBIN="$golangci_staging" GOWORK=off GOFLAGS='' go env GOVERSION) || true
[ -n "$go_version" ] || refuse "go env GOVERSION printed nothing"
golangci_dir="$quality_cache/golangci-lint-$version-$go_version"
if [ ! -x "$golangci_dir/golangci-lint" ]; then
  (cd "$golangci_staging" && GOBIN="$golangci_staging" GOWORK=off GOFLAGS='' go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$version")
  rm -rf "$golangci_dir"
  mv "$golangci_staging" "$golangci_dir"
fi
golangci="$golangci_dir/golangci-lint"

# A package such as hooktest/skiponly has no Go file without odatrace. Giving it to golangci-lint
# under natslive would fail before analysis; the unread-file check requires another pass to load it.
list() {
  local tags=$1 module=$2
  shift 2
  # shellcheck disable=SC2016 # the template's $dir is go's, not the shell's
  (cd "$module" && go list -e -tags "$tags" -f '{{$dir := .Dir}}{{if or .GoFiles .CgoFiles .TestGoFiles .XTestGoFiles}}go{{else}}none{{end}} {{$dir}}{{"\n"}}{{range .TestGoFiles}}file {{$dir}}/{{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}file {{$dir}}/{{.}}{{"\n"}}{{end}}' "${@/#/./}")
}
list natslive,race packages/envoy "${envoy_packages[@]}" >"$scratch/envoy-natslive" ||
  refuse "go list of packages/envoy's in-scope packages under natslive,race failed"
list natslive,race packages/envoy/infra "${infra_packages[@]}" >"$scratch/infra-natslive" ||
  refuse "go list of packages/envoy/infra's in-scope packages under natslive,race failed"
list odatrace,race packages/envoy "${envoy_packages[@]}" >"$scratch/envoy-odatrace" ||
  refuse "go list of packages/envoy's in-scope packages under odatrace,race failed"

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

status=0

for package in "${envoy_packages[@]}"; do git ls-files -- ":(glob)packages/envoy/$package/*_test.go"; done >"$scratch/tracked"
for package in "${infra_packages[@]}"; do git ls-files -- ":(glob)packages/envoy/infra/$package/*_test.go"; done >>"$scratch/tracked"
sed -n "s|^file $root/||p" "$scratch/envoy-natslive" "$scratch/infra-natslive" "$scratch/envoy-odatrace" | sort -u >"$scratch/loaded"
while IFS= read -r file; do
  echo "::error file=$file::this in-scope test file is behind a build constraint that neither natslive,race nor odatrace,race satisfies on Linux, so the sleep pass cannot read it; give it a constraint one of them satisfies, or add a pass for its tags to $self"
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
pass natslive,race packages/envoy .golangci-test-sleep.yml "${envoy_patterns[@]}"
pass natslive,race packages/envoy/infra ../.golangci-test-sleep.yml "${infra_patterns[@]}"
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

exit "$status"
