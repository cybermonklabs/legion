#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."
root=$(pwd -P)
fixtures="$root/.github/scripts/testdata/legion-cli"
stage="$root/.github/scripts/release-legion-cli-image-assets.sh"
install="$root/packages/daemon/docker/legion-cli.sh"
dockerfile="$root/packages/daemon/docker/worker.Dockerfile"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }

repo="$work/repo"
mkdir -p "$repo/.github/scripts" "$work/bin"
cp LICENSE "$repo"
cp .github/scripts/release-build-legion-cli.sh "$repo/.github/scripts/"
for fixture in first:alpha second:beta; do
  module="$repo/packages/${fixture%:*}"
  package="$module/cmd/${fixture#*:}"
  mkdir -p "$package"
  printf 'module example.com/%s\n\ngo 1.22\n' "${fixture%:*}" > "$module/go.mod"
  cp "$fixtures/main.go.txt" "$package/main.go"
done
cp "$fixtures/two.json" "$repo/.github/legion-cli.json"
cp -p "$fixtures/go" "$work/bin/go"
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$GH_LOG"
if [[ $1 == release && $2 == download ]]; then
  shift 2
  tag=$1
  shift
  dir= pattern=
  while (( $# > 0 )); do
    case $1 in
      --dir) dir=$2; shift 2 ;;
      --pattern) pattern=$2; shift 2 ;;
      *) echo "fake gh: unexpected $1" >&2; exit 2 ;;
    esac
  done
  [[ -d $GH_RELEASES/$tag ]] || { echo "release not found" >&2; exit 1; }
  for file in "$GH_RELEASES/$tag"/*; do
    case ${file##*/} in
      $pattern) cp -- "$file" "$dir/" ;;
    esac
  done
elif [[ $1 == attestation && $2 == verify ]]; then
  [[ ${GH_ATTEST:-pass} == pass ]] || { echo "no attestation matched" >&2; exit 1; }
else
  echo "fake gh: unexpected $*" >&2
  exit 2
fi
SH
chmod +x "$work/bin/gh"
export PATH="$work/bin:$PATH" GH_LOG="$work/gh.log" GH_RELEASES="$work/releases" GITHUB_REPOSITORY=example/legion

package_tgz() {
  local cpu=$1 version=$2 destination=$3 drop=${4:-}
  local scratch
  scratch=$(mktemp -d "$work/package.XXXXXX")
  mkdir -p "$scratch/package/bin"
  jq -n --arg name "@sjawhar/legion-cli-linux-$cpu" --arg version "$version" --arg cpu "$cpu" \
    '{$name, $version, os: ["linux"], cpu: [$cpu]}' > "$scratch/package/package.json"
  printf 'notices for %s\n' "$cpu" > "$scratch/package/THIRD_PARTY_NOTICES"
  for name in alpha beta; do
    [[ $name != "$drop" ]] || continue
    printf '#!/bin/sh\necho "%s %s %s"\n' "$name" "$version" "$cpu" > "$scratch/package/bin/$name"
    chmod 0755 "$scratch/package/bin/$name"
  done
  tar -czf "$destination" -C "$scratch" package
  rm -rf "$scratch"
}

released="$work/released"
mkdir "$released"
package_tgz x64 1.2.3 "$released/sjawhar-legion-cli-linux-x64-1.2.3.tgz"
package_tgz arm64 1.2.3 "$released/sjawhar-legion-cli-linux-arm64-1.2.3.tgz"
printf 'darwin\n' > "$released/sjawhar-legion-cli-darwin-arm64-1.2.3.tgz"
(cd "$released" && sha256sum -- *.tgz > SHA256SUMS)

run_install() {
  local assets=$1 out=$2 arch=$3 version=$4
  (cd "$repo" && TARGETARCH=$arch LEGION_CLI_VERSION=$version bash "$install" "$assets" "$out")
}

expect_install_failure() {
  local label=$1 message=$2 assets=$3 version=${4-1.2.3}
  local out="$work/out-$label" status=0
  run_install "$assets" "$out" amd64 "$version" > "$work/$label.log" 2>&1 || status=$?
  if [[ $status == 0 ]] || ! grep -Fq -- "$message" "$work/$label.log"; then
    cat "$work/$label.log" >&2
    fail "$label: the install should fail and say '$message' (exit $status)"
  fi
  [[ ! -e $out/node_modules && ! -e $out/bin ]] || fail "$label: a refused install left files in $out"
  echo "PASS $label"
}

copy_assets() {
  rm -rf "${work:?}/${1:?}"
  cp -R "$released" "$work/$1"
  printf '%s\n' "$work/$1"
}

empty_assets="$work/no-assets"
mkdir "$empty_assets"

jq '.binaries = {}' "$fixtures/two.json" > "$repo/.github/legion-cli.json"
run_install "$empty_assets" "$work/out-empty" amd64 ''
[[ -d $work/out-empty && -z $(ls -A "$work/out-empty") ]] || fail 'an empty list installs nothing'
echo 'PASS empty list installs nothing'
cp "$fixtures/two.json" "$repo/.github/legion-cli.json"

for platform in amd64:x64 arm64:arm64; do
  arch=${platform%:*} cpu=${platform#*:}
  out="$work/out-released-$arch"
  run_install "$released" "$out" "$arch" 1.2.3
  platform_dir="$out/node_modules/@sjawhar/legion-cli-linux-$cpu"
  mkdir "$work/expected-$cpu"
  tar -xzf "$released/sjawhar-legion-cli-linux-$cpu-1.2.3.tgz" -C "$work/expected-$cpu"
  diff -r "$work/expected-$cpu/package" "$platform_dir" || fail "$arch: the platform package is not the released package"
  [[ -x $platform_dir/bin/alpha && -x $platform_dir/bin/beta ]] || fail "$arch: the platform package binaries are not executable"
  cmp "$out/bin/alpha" "$platform_dir/bin/alpha" || fail "$arch: /opt/legion/bin/alpha is not the package's alpha"
  [[ ! -e $out/bin/beta ]] || fail "$arch: beta has \"image\": false and must not reach /opt/legion/bin"
  [[ $(ls "$out/node_modules/@sjawhar") == "legion-cli-linux-$cpu" ]] || fail "$arch: only this architecture's package is installed"
  echo "PASS released assets install for $arch"
done

tampered=$(copy_assets tampered)
printf 'x' >> "$tampered/sjawhar-legion-cli-linux-x64-1.2.3.tgz"
expect_install_failure tampered 'sjawhar-legion-cli-linux-x64-1.2.3.tgz has sha256' "$tampered"

unlisted=$(copy_assets unlisted)
awk '$2 != "sjawhar-legion-cli-linux-x64-1.2.3.tgz"' "$released/SHA256SUMS" > "$unlisted/SHA256SUMS"
expect_install_failure unlisted 'gives no single sha256 for sjawhar-legion-cli-linux-x64-1.2.3.tgz' "$unlisted"

doubled=$(copy_assets doubled)
awk '$2 == "sjawhar-legion-cli-linux-x64-1.2.3.tgz"' "$released/SHA256SUMS" >> "$doubled/SHA256SUMS"
expect_install_failure doubled 'gives no single sha256 for sjawhar-legion-cli-linux-x64-1.2.3.tgz' "$doubled"

absent=$(copy_assets absent)
rm "$absent/sjawhar-legion-cli-linux-x64-1.2.3.tgz"
expect_install_failure absent 'holds no sjawhar-legion-cli-linux-x64-1.2.3.tgz' "$absent"

wrong_version=$(copy_assets wrong-version)
package_tgz x64 9.9.9 "$wrong_version/sjawhar-legion-cli-linux-x64-1.2.3.tgz"
(cd "$wrong_version" && sha256sum -- *.tgz > SHA256SUMS)
expect_install_failure wrong-version 'not @sjawhar/legion-cli-linux-x64 1.2.3' "$wrong_version"

wrong_platform=$(copy_assets wrong-platform)
cp "$released/sjawhar-legion-cli-linux-arm64-1.2.3.tgz" "$wrong_platform/sjawhar-legion-cli-linux-x64-1.2.3.tgz"
(cd "$wrong_platform" && sha256sum -- *.tgz > SHA256SUMS)
expect_install_failure wrong-platform 'not @sjawhar/legion-cli-linux-x64 1.2.3' "$wrong_platform"

short=$(copy_assets short)
package_tgz x64 1.2.3 "$short/sjawhar-legion-cli-linux-x64-1.2.3.tgz" beta
(cd "$short" && sha256sum -- *.tgz > SHA256SUMS)
expect_install_failure short 'holds no executable bin/beta' "$short"

expect_install_failure versionless 'so LEGION_CLI_VERSION must name their version' "$released" ''

expect_install_failure stamped-source 'builds the Legion CLI from source only unstamped' "$empty_assets"

out="$work/out-source"
run_install "$empty_assets" "$out" amd64 ''
platform_dir="$out/node_modules/@sjawhar/legion-cli-linux-x64"
jq -e '.name == "@sjawhar/legion-cli-linux-x64" and .version == "0.0.0-dev"' "$platform_dir/package.json" > /dev/null ||
  fail 'a build without assets installs the unstamped package'
[[ $(<"$platform_dir/bin/alpha") == '0 linux/amd64 first ./cmd/alpha ' ]] || fail 'the source build is unstamped'
cmp "$out/bin/alpha" "$platform_dir/bin/alpha" || fail 'the source build puts alpha on PATH'
[[ ! -e $out/bin/beta ]] || fail 'the source build keeps beta off PATH'
echo 'PASS a build without assets builds the listed binaries unstamped'

reserved_plan=$(jq -cn '{legion_cli: {state: "reserved", resolved_version: "1.2.3"}}')
skipped_plan=$(jq -cn --rawfile sums "$released/SHA256SUMS" '{legion_cli: {state: "skipped", resolved_version: "1.2.3", sums: $sums}}')
sums_json=$(jq -Rsc . "$released/SHA256SUMS")

run_stage() {
  local directory=$1
  shift
  (cd "$repo" && env GITHUB_OUTPUT="$work/output" "$@" bash "$stage" "$directory")
}

expect_stage_failure() {
  local label=$1 message=$2 directory=$3 status=0
  shift 3
  : > "$work/output"
  run_stage "$directory" "$@" > "$work/$label.log" 2>&1 || status=$?
  if [[ $status == 0 ]] || ! grep -Fq -- "$message" "$work/$label.log"; then
    cat "$work/$label.log" >&2
    fail "$label: staging should fail and say '$message' (exit $status)"
  fi
  [[ ! -s $work/output ]] || fail "$label: a refused staging named a build context"
  echo "PASS $label"
}

jq '.binaries = {}' "$fixtures/two.json" > "$repo/.github/legion-cli.json"
: > "$work/output"
: > "$GH_LOG"
run_stage "$work/stage-empty" RELEASE_PLAN='{"legion_cli":{"state":"skipped","resolved_version":""}}' > "$work/stage-empty.log"
[[ ! -s $work/output && ! -e $work/stage-empty && ! -s $GH_LOG ]] || fail 'an empty list stages no context and calls no gh'
echo 'PASS an empty list stages no context'
cp "$fixtures/two.json" "$repo/.github/legion-cli.json"

artifact=$(copy_assets artifact)
printf 'stale\n' > "$artifact/SHA256SUMS"
: > "$work/output"
run_stage "$artifact" RELEASE_PLAN="$reserved_plan" LEGION_CLI_SUMS="$sums_json" LEGION_CLI_BUILD=success
cmp "$artifact/SHA256SUMS" "$released/SHA256SUMS" || fail 'a reserved CLI takes SHA256SUMS from the build job, not the artifact'
[[ $(<"$work/output") == "build-contexts=legion-cli-assets=$artifact" ]] || fail 'a reserved CLI names its context'
[[ ! -s $GH_LOG ]] || fail 'a reserved CLI downloads nothing'
echo 'PASS a reserved CLI stages the artifact with the build job SHA256SUMS'

expect_stage_failure reserved-failed "ended in 'failure'" "$(copy_assets artifact-failed)" \
  RELEASE_PLAN="$reserved_plan" LEGION_CLI_SUMS="$sums_json" LEGION_CLI_BUILD=failure
expect_stage_failure reserved-nosums 'this run has no SHA256SUMS of the Legion CLI 1.2.3' "$(copy_assets artifact-nosums)" \
  RELEASE_PLAN="$reserved_plan" LEGION_CLI_SUMS= LEGION_CLI_BUILD=success
expect_stage_failure unresolved 'resolves no Legion CLI version' "$work/stage-unresolved" \
  RELEASE_PLAN='{"legion_cli":{"state":"skipped","resolved_version":""}}'
expect_stage_failure superseded 'neither releases nor resolves the Legion CLI 1.2.3' "$work/stage-superseded" \
  RELEASE_PLAN='{"legion_cli":{"state":"superseded","resolved_version":"1.2.3"}}'

mkdir -p "$GH_RELEASES"
cp -R "$released" "$GH_RELEASES/legion-cli-v1.2.3"
: > "$work/output"
: > "$GH_LOG"
run_stage "$work/stage-skipped" RELEASE_PLAN="$skipped_plan"
[[ $(ls "$work/stage-skipped") == $'SHA256SUMS\nsjawhar-legion-cli-linux-arm64-1.2.3.tgz\nsjawhar-legion-cli-linux-x64-1.2.3.tgz' ]] ||
  fail 'a skipped CLI downloads only the linux packages'
cmp "$work/stage-skipped/SHA256SUMS" "$released/SHA256SUMS" || fail 'a skipped CLI takes SHA256SUMS from the plan'
expected_log="release download legion-cli-v1.2.3 --pattern sjawhar-legion-cli-linux-*-1.2.3.tgz --dir $work/stage-skipped"
for cpu in arm64 x64; do
  expected_log+=$'\n'"attestation verify $work/stage-skipped/sjawhar-legion-cli-linux-$cpu-1.2.3.tgz --repo example/legion --signer-workflow example/legion/.github/workflows/worker-image.yaml"
done
[[ $(<"$GH_LOG") == "$expected_log" ]] || { cat "$GH_LOG" >&2; fail 'a skipped CLI verifies each download against its attestation'; }
[[ $(<"$work/output") == "build-contexts=legion-cli-assets=$work/stage-skipped" ]] || fail 'a skipped CLI names its context'
echo 'PASS a skipped CLI downloads and attests the released linux packages'

out="$work/out-staged"
run_install "$work/stage-skipped" "$out" amd64 1.2.3
cmp "$out/bin/alpha" "$work/expected-x64/package/bin/alpha" || fail 'the staged release installs'
echo 'PASS the staged release installs'

expect_stage_failure unattested 'no attestation matched' "$work/stage-unattested" RELEASE_PLAN="$skipped_plan" GH_ATTEST=fail
expect_stage_failure unreleased 'release not found' "$work/stage-unreleased" \
  RELEASE_PLAN="$(jq -c '.legion_cli.resolved_version = "4.5.6"' <<< "$skipped_plan")"

stage_block=$(awk '/^FROM go-cli-tools AS legion-cli$/ { on = 1; print; next } on && /^FROM / { exit } on' "$dockerfile")
[[ -n $stage_block ]] || fail 'worker.Dockerfile has no stage legion-cli'
grep -Fxq 'FROM scratch AS legion-cli-assets' "$dockerfile" || fail 'worker.Dockerfile has no empty default for the context legion-cli-assets'
grep -Fq -- '--mount=type=bind,from=legion-cli-assets,target=/legion-cli-assets' <<< "$stage_block" ||
  fail 'the stage legion-cli does not mount the context legion-cli-assets'
grep -Fq 'bash /tmp/legion-cli.sh /legion-cli-assets /out' <<< "$stage_block" || fail 'the stage legion-cli does not run legion-cli.sh'
grep -Fxq 'COPY --from=legion-cli /out/ /opt/legion/' "$dockerfile" || fail 'the worker image does not take the stage legion-cli'
grep -Fxq 'COPY --from=legion-cli /out/ /rootfs/opt/legion/' "$dockerfile" || fail 'the distribution image does not take the stage legion-cli'
! grep -Eq 'go-legion-cli' "$dockerfile" || fail 'worker.Dockerfile still names the stage go-legion-cli'
echo 'PASS worker.Dockerfile installs the CLI through legion-cli.sh'
