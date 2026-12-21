#!/usr/bin/env bash
set -euo pipefail
umask 022
export LC_ALL=C TZ=UTC SOURCE_DATE_EPOCH=0
source packages/daemon/internal/core/goose/archive-inputs.sh

mode=${1:?choose publish or verify}
case $mode in publish | verify) ;; *) exit 2 ;; esac
case $(uname -m) in
  x86_64) arch=amd64 ;;
  aarch64) arch=arm64 ;;
  *) echo 'Goose archives require native amd64 or arm64 Linux' >&2; exit 1 ;;
esac
platform=linux/$arch
# Lean server artifacts include source paths. Use the same private path on each
# fresh hosted runner. Refuse to reuse a directory that already exists.
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]] || {
  echo 'Run the Goose archive producer on an isolated GitHub-hosted runner.' >&2
  exit 2
}
work=/tmp/legion-goose-archive
mkdir -m 700 -- "$work"
trap 'rm -rf "$work"' EXIT
bundle=$work/bundle
project=$bundle/project
packages=$project/.lake/packages
mkdir -p "$bundle/tools" "$packages" "$work/go"

input_digest=$(goose_input_digest)
lean_version=$(jq -er '.inputs.lean' "$goose_lock")
go_version=$(jq -er '.inputs.go' "$goose_lock")
[[ $(< "$goose_project/lean-toolchain") == "leanprover/lean4:v$lean_version" ]]
[[ $(.github/actions/setup-bazel/go-version.sh go.work) == "$go_version" ]]
cp "$goose_project"/{lakefile.toml,lake-manifest.json,lean-toolchain} "$project/"
goose_package_overrides > "$project/.lake/package-overrides.json"
printf '%s\n' "$input_digest" > "$bundle/inputs.sha256"

platform_input() { jq -er --arg p "$platform" --arg k "$1" '.inputs.platforms[$p][$k]' "$goose_lock"; }
fetch() {
  local url=$1 digest=$2 output=$3
  curl --fail --silent --show-error --location --retry 3 --max-time 180 "$url" -o "$output"
  printf '%s  %s\n' "$digest" "$output" | sha256sum --check
}
lean_asset=lean-$lean_version-$(platform_input lean_suffix).tar.zst
fetch "https://github.com/leanprover/lean4/releases/download/v$lean_version/$lean_asset" \
  "$(platform_input lean_sha256)" "$work/lean.tar.zst"
mkdir "$bundle/lean"
tar --zstd -xf "$work/lean.tar.zst" -C "$bundle/lean" --strip-components=1
rm "$work/lean.tar.zst"
fetch "https://go.dev/dl/go$go_version.linux-$arch.tar.gz" "$(platform_input go_sha256)" "$work/go.tar.gz"
tar -xzf "$work/go.tar.gz" -C "$work/go" --strip-components=1
rm "$work/go.tar.gz"

sources=$(jq -er '.inputs.sources | to_entries[] | [.key, .value.repository, .value.revision, .value.sha256] | @tsv' "$goose_lock")
while IFS=$'\t' read -r name repository revision digest; do
  fetch "https://codeload.github.com/$repository/tar.gz/$revision" "$digest" "$work/source.tar.gz"
  mkdir "$packages/$name"
  tar -xzf "$work/source.tar.gz" -C "$packages/$name" --strip-components=1
  rm "$work/source.tar.gz"
done <<< "$sources"
patch=$PWD/$goose_project/perennial.patch
git -C "$packages/perennial" apply "$patch"

# Perennial's private proof objects record generated binder names. Elaborate each
# of its source files serially so a rebuild can check the whole archive digest.
# Set this on the Perennial package: Lake does not inherit the root's Lean options.
python3 - "$packages/perennial/lakefile.toml" <<'PY'
from pathlib import Path
import sys
import tomllib

path = Path(sys.argv[1])
source = path.read_text()
config = tomllib.loads(source)
section = "\n[leanOptions]\n"
if "moreLeanArgs" in config or "Elab" in config.get("leanOptions", {}) or source.count(section) != 1:
    raise SystemExit("Perennial's Lean configuration changed; update the serial archive build")
source = 'moreLeanArgs = ["-j1"]\n' + source.replace(section, section + "Elab.async = false\n")
path.write_text(source)
PY

export GOENV=off GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=0
export GOROOT="$work/go" GOCACHE="$work/go-cache" GOMODCACHE="$work/go-modules"
export GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org
(
  cd "$packages/perennial"
  for tool in goose proofgen; do
    "$GOROOT/bin/go" build -mod=readonly -modcacherw -trimpath -buildvcs=false -ldflags=-buildid= \
      -o "$bundle/tools/$tool" "./goose/cmd/$tool"
  done
)

# No Legion proof or generated code is compiled into the archive. Only the dependency
# facets can be replayed on restore; the edited proof sources must build at each gate.
modules=$(jq -er '.inputs.modules[]' "$goose_lock")
mapfile -t targets <<< "$modules"
export LEAN_NUM_THREADS=4 PATH="$bundle/lean/bin:$PATH"
(
  cd "$project"
  lake --no-cache build "${targets[@]}"
)

# Lake's compile request and linker response files hold absolute paths and are
# regenerated on a rebuild. Keep the trace hashes and outputs, but make their
# diagnostic paths relative to the archive, so another runner can replay them.
python3 - "$bundle" <<'PY'
from pathlib import Path
import sys

root = Path(sys.argv[1])
prefix = (str(root) + "/").encode()
for trace in (root / "project/.lake/packages").rglob("*.trace"):
    if ".lake/build/" in trace.relative_to(root).as_posix():
        original = trace.read_bytes()
        portable = original.replace(prefix, b"./")
        if portable != original:
            trace.write_bytes(portable)
PY

archive=$work/goose.tar.zst
tar --sort=name --format=gnu --mtime=@0 --owner=0 --group=0 --numeric-owner \
  --exclude='*.setup.json' --exclude='*.irsetup.json' --exclude='*.rsp' \
  -C "$bundle" -cf - . | zstd -q -T1 -3 -o "$archive"
sha=$(sha256sum "$archive" | cut -d ' ' -f 1)
registry=ghcr.io/cybermonklabs/legion/ci
printf '%s archive sha256=%s inputs_sha256=%s\n' "$platform" "$sha" "$input_digest"

if [[ $mode == verify ]]; then
  expected=$(jq -er --arg p "$platform" '.archives[$p].sha256' "$goose_lock")
  expected_inputs=$(jq -er --arg p "$platform" '.archives[$p].inputs_sha256' "$goose_lock")
  if [[ $input_digest != "$expected_inputs" ]]; then
    echo "$platform archive inputs changed: publish and pin a rebuild before merging" >&2
    exit 1
  fi
  if [[ $sha == "$expected" ]]; then exit 0; fi
  # Do not accept the input hash alone: it cannot detect changed archive members.
  echo "$platform rebuild digest differs from archive.lock: expected $expected, got $sha" >&2
  exit 1
fi

oras_version=$(jq -er '.inputs.oras' "$goose_lock")
fetch "https://github.com/oras-project/oras/releases/download/v$oras_version/oras_${oras_version}_linux_$arch.tar.gz" \
  "$(platform_input oras_sha256)" "$work/oras.tar.gz"
tar -xzf "$work/oras.tar.gz" -C "$work" oras
# ORAS uploads the layer as-is. A digest-named manifest keeps the blob reachable.
printf '%s' "${GITHUB_TOKEN:?}" | "$work/oras" login ghcr.io --username "${GITHUB_ACTOR:?}" --password-stdin \
  --registry-config "$work/registry.json"
(
  cd "$work"
  "$work/oras" push --registry-config "$work/registry.json" --artifact-type application/vnd.legion.goose-archive.v1 \
    "$registry:goose-$arch-$sha" 'goose.tar.zst:application/vnd.oci.image.layer.v1.tar+zstd'
)
"$work/oras" blob fetch --descriptor "$registry@sha256:$sha" | jq -e --arg sha "sha256:$sha" '.digest == $sha'
printf '| %s | %s | %s |\n' "$platform" "$sha" "$input_digest" >> "${GITHUB_STEP_SUMMARY:?}"
