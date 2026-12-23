#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

fail() {
  echo "::error::go-release-notices.sh: $1" >&2
  exit 1
}

notices=${1:-}
[ -n "$notices" ] || fail "needs the directory to write the notices into"
shift
mkdir -p "$notices"
notices=$(cd "$notices" && pwd)
declare -A built=()
for record in "$@"; do
  [ -s "$record" ] || fail "no record of a built binary at $record"
  built[${record##*/}]=$(<"$record")
done
cd "$(dirname "$0")/../.."

legion=$(.github/scripts/release-push.sh legion-targets)
mapfile -t legion <<<"$legion"
arches=$(jq -r '.envoy[]' .github/go-release-targets.json) ||
  fail "could not read targets from .github/go-release-targets.json (.envoy)"
client_targets=$(jq -r '.["agent-secrets-client"][]' .github/agent-secrets-client-targets.json) ||
  fail "could not read targets from .github/agent-secrets-client-targets.json"
infra_targets=$(jq -r '.["envoy-infra"][]' .github/envoy-infra-targets.json) ||
  fail "could not read targets from .github/envoy-infra-targets.json"
infra_commands=
if [ -n "$infra_targets" ]; then
  infra_commands=$(go -C packages/envoy/infra list ./cmd/...)
fi

expected=()
for target in "${legion[@]}"; do expected+=("legion_${target/\//_}"); done
for target in $client_targets; do expected+=("cipher_${target/\//_}"); done
for command in $infra_commands; do
  for target in $infra_targets; do expected+=("${command##*/}_${target/\//_}"); done
done
listed=$(printf '%s\n' "${expected[@]}" | LC_ALL=C sort -u)
have=$(printf '%s\n' "${!built[@]}" | sed '/^$/d' | LC_ALL=C sort -u)
missing=$(LC_ALL=C comm -23 <(printf '%s\n' "$listed") <(printf '%s\n' "$have") | sed '/^$/d')
unlisted=$(LC_ALL=C comm -13 <(printf '%s\n' "$listed") <(printf '%s\n' "$have") | sed '/^$/d')
if [ -n "$missing$unlisted" ]; then
  {
    echo "::error::go-release-notices.sh: the release binaries the target lists name and the ones built differ;" \
      "each needs its entry in .github/scripts/families/release.bzl (_LEGION_RELEASE_TARGETS," \
      "_AGENT_SECRETS_CLIENT_TARGETS, _ENVOY_INFRA_TARGETS and _RELEASE_BINARIES)"
    if [ -n "$missing" ]; then
      echo "listed, not built:"
      sed 's/^/  /' <<<"$missing"
    fi
    if [ -n "$unlisted" ]; then
      echo "built, listed nowhere:"
      sed 's/^/  /' <<<"$unlisted"
    fi
  } >&2
  exit 1
fi

[ -n "${LEGION_RELEASE_LDFLAGS:-}" ] ||
  fail "LEGION_RELEASE_LDFLAGS is unset or empty: set it to the -X list legion's release binaries are linked with"
recorder=$(mktemp -d)
trap 'rm -rf "$recorder"' EXIT
cat > "$recorder/go" <<'GO'
#!/usr/bin/env bash
printf '%s\n' "CGO_ENABLED=${CGO_ENABLED-}" "GOOS=${GOOS-}" "GOARCH=${GOARCH-}" go "$@" > "$GO_RECORD"
GO
chmod +x "$recorder/go"
for target in "${legion[@]}"; do
  GO_RECORD=$recorder/command PATH="$recorder:$PATH" .github/scripts/release-build-legion.sh link "$target"
  runs=$(<"$recorder/command")
  built_as=$(printf '%s\n' CGO_ENABLED=0 "GOOS=${target%/*}" "GOARCH=${target#*/}" go -C packages/daemon build \
    -buildvcs=false -ldflags "$LEGION_RELEASE_LDFLAGS" -o /dev/null ./cmd/legion)
  if [ "$runs" != "$built_as" ]; then
    {
      echo "::error::go-release-notices.sh: release-build-legion.sh link $target runs a go command that" \
        "legion_${target/\//_} is not built as; change legion_release, _LEGION_RELEASE_X_DEFS or the" \
        "release targets in .github/scripts/families/release.bzl to build what the release builds"
      echo "release-build-legion.sh link $target runs, one word a line:"
      sed 's/^/  /' <<<"$runs"
      echo "legion_${target/\//_} is built as:"
      sed 's/^/  /' <<<"$built_as"
    } >&2
    exit 1
  fi
done

for target in "${legion[@]}"; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    cd packages/daemon
    ../../scripts/go-third-party-notices.sh "$notices/legion-${target%/*}-${target#*/}" ./cmd/legion
  )
done
for arch in $arches; do
  (
    export GOOS=linux GOARCH="$arch"
    cd packages/envoy
    ../../scripts/go-third-party-notices.sh "$notices/legion-envoy-$arch" ./cmd/listener
    export CGO_ENABLED=0
    ../../scripts/go-third-party-notices.sh "$notices/agent-secrets-$arch" ./cmd/cipher ./cmd/cipher-helper
  )
done
for target in $client_targets; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    cd packages/envoy
    ../../scripts/go-third-party-notices.sh "$notices/agent-secrets-${target%/*}-${target#*/}" ./cmd/cipher
  )
done
for target in $infra_targets; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    cd packages/envoy/infra
    ../../../scripts/go-third-party-notices.sh "$notices/pulumi-resource-envoy-infra-${target%/*}-${target#*/}" ./cmd/pulumi-resource-envoy-infra
    ../../../scripts/go-third-party-notices.sh "$notices/envoy-infra-${target%/*}-${target#*/}" ./cmd/envoy-infra
  )
done
for name in $have; do echo "$name sha256:${built[$name]}"; done
wc -l "$notices"/*
