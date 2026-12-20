#!/usr/bin/env bash
# Tests for `fetch-ci-tool.sh`: for this machine's row of a tool released as a bare binary
# (shfmt), as a tarball (prometheus-nats-exporter) and as a zip (natscli), it puts the executable at <out> and
# names the tool, the version and the row; a release whose bytes are not the row's digest, and an
# archive that holds nothing at the member path the file names, are refused, and neither leaves
# anything at <out> or beside it; a tool the file names no row for is refused before any fetch;
# and a system other than Linux (a uname stand-in answering Darwin and arm64) is refused before
# any fetch, naming the system and the machine. A last case holds each row the file names to the
# repository's own .github/ci-tools.yaml, so a row renamed or removed there fails here rather than
# at the first script that fetches it.
#
# NO CASE REACHES THE NETWORK. A fixture manifest (CI_TOOLS_MANIFEST) names each release at its
# github.com address, and CI_TOOLS_GITHUB_BASE=file://<dir> serves those addresses from a
# directory this file builds. The copies' registry (CI_TOOLS_GHCR_BASE) is a port of 127.0.0.1
# that nothing listens on: no case here reads a second source, and one that did would fail.
#
# Run from anywhere: .github/scripts/fetch-ci-tool.test.sh
# CI runs it in ci.yaml's test job (//.github/scripts:fetch_ci_tool_test).
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../.." && pwd)
helper="$script_dir/fetch-ci-tool.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

case $(uname -m) in
  x86_64) suffix='' arch=amd64 ;;
  aarch64 | arm64) suffix=-aarch64 arch=arm64 ;;
  *) echo "fetch-ci-tool.test.sh: no row of fetch-ci-tool.sh is for a $(uname -m) machine" >&2; exit 1 ;;
esac

release=$work/release
# stand_in <path> <name>: an executable at <path> that prints "<name> stand-in" and its arguments.
stand_in() {
  mkdir -p "$(dirname "$1")"
  printf '#!/bin/sh\necho "%s stand-in $*"\n' "$2" >"$1"
  chmod +x "$1"
}

# The three releases, each at the path under $release that its github.com address names.
shfmt_url=https://github.com/mvdan/sh/releases/download/v3.14.1/shfmt_v3.14.1_linux_$arch
stand_in "$release/${shfmt_url#https://github.com/}" shfmt
exporter_url=https://github.com/nats-io/prometheus-nats-exporter/releases/download/v0.17.3/prometheus-nats-exporter-v0.17.3-linux-$arch.tar.gz
stand_in "$work/tar/prometheus-nats-exporter" prometheus-nats-exporter
mkdir -p "$(dirname "$release/${exporter_url#https://github.com/}")"
tar -czf "$release/${exporter_url#https://github.com/}" -C "$work/tar" prometheus-nats-exporter
natscli_url=https://github.com/nats-io/natscli/releases/download/v0.5.2/nats-0.5.2-linux-$arch.zip
stand_in "$work/zip/nats" natscli
mkdir -p "$(dirname "$release/${natscli_url#https://github.com/}")"
python3 - "$release/${natscli_url#https://github.com/}" "$work/zip/nats" "nats-0.5.2-linux-$arch/nats" <<'PY'
import sys
import zipfile

with zipfile.ZipFile(sys.argv[1], "w") as archive:
    archive.write(sys.argv[2], sys.argv[3])
PY
# A tarball that holds the binary at a path other than the one fetch-ci-tool.sh names.
misplaced_url=https://github.com/nats-io/prometheus-nats-exporter/releases/download/v0.17.3/misplaced-linux-$arch.tar.gz
mkdir -p "$work/misplaced/bin"
cp "$work/tar/prometheus-nats-exporter" "$work/misplaced/bin/"
tar -czf "$release/${misplaced_url#https://github.com/}" -C "$work/misplaced" bin/prometheus-nats-exporter

digest_of() { sha256sum "$release/${1#https://github.com/}" | cut -d' ' -f1; }
# row <name> <version> <url> <digest>: one manifest row whose primary is <url>.
row() {
  cat <<EOF
  - name: $1
    version: $2
    digest: $4
    digest_of: the stand-in release at $3
    primary_source: github-release
    primary: $3
    primary_digest: ""
    primary_digest_of: ""
    primary_member: ""
    second_source: ghcr-mirror
    max_time: 5
    mirror_from: $3
    mirror_member: ""
EOF
}
# manifest <file> <exporter url> <exporter digest>: the fixture manifest, whose
# prometheus-nats-exporter row the caller names, for the cases that serve it other bytes or another
# archive.
manifest() {
  {
    printf 'registry: ghcr.io/cybermonklabs/legion/ci\ntools:\n'
    row "shfmt$suffix" 3.14.1 "$shfmt_url" "$(digest_of "$shfmt_url")"
    row "prometheus-nats-exporter$suffix" 0.17.3 "$2" "$3"
    row "natscli$suffix" 0.5.2 "$natscli_url" "$(digest_of "$natscli_url")"
  } >"$1"
}
manifest "$work/manifest.yaml" "$exporter_url" "$(digest_of "$exporter_url")"
manifest "$work/wrong-digest.yaml" "$exporter_url" "$(digest_of "$shfmt_url")"
manifest "$work/misplaced.yaml" "$misplaced_url" "$(digest_of "$misplaced_url")"

# fetch <manifest> <tool> <out>: runs the helper over the fixture, with its status in $status and
# what it printed in $out_text.
fetch() {
  status=0
  out_text=$(env CI_TOOLS_MANIFEST="$1" CI_TOOLS_GITHUB_BASE="file://$release" \
    CI_TOOLS_GHCR_BASE=http://127.0.0.1:9 RUNNER_TEMP="$work/runner-temp" \
    "$helper" "$2" "$3" 2>&1) || status=$?
}
mkdir -p "$work/runner-temp"
# left_in <directory>: every entry of <directory>, so a case can say nothing was left there.
left_in() { find "$1" -mindepth 1 2>/dev/null | sort | tr '\n' ' '; }

echo "a bare release binary"
fetch "$work/manifest.yaml" shfmt "$work/out/bare/shfmt"
check "it succeeds" "$(is "$status" 0)"
check "it puts the binary at <out>, executable" "$(contains "$("$work/out/bare/shfmt" --to-json 2>&1)" '^shfmt stand-in --to-json$')"
check "it names the tool, the version and the row" \
  "$(contains "$out_text" "^fetch-ci-tool.sh: shfmt 3.14.1, the shfmt$suffix row of .github/ci-tools.yaml, at $work/out/bare/shfmt$")"
check "it leaves nothing beside <out>" "$(is "$(left_in "$work/out/bare")" "$work/out/bare/shfmt ")"

echo "a tarball's member"
fetch "$work/manifest.yaml" prometheus-nats-exporter "$work/out/tar/prometheus-nats-exporter"
check "it succeeds" "$(is "$status" 0)"
check "it puts the member at <out>, executable" "$(contains "$("$work/out/tar/prometheus-nats-exporter" --version 2>&1)" '^prometheus-nats-exporter stand-in --version$')"
check "it leaves nothing beside <out>" "$(is "$(left_in "$work/out/tar")" "$work/out/tar/prometheus-nats-exporter ")"

echo "a zip's member"
fetch "$work/manifest.yaml" natscli "$work/out/zip/nats"
check "it succeeds" "$(is "$status" 0)"
check "it puts the member at <out>, executable" "$(contains "$("$work/out/zip/nats" --version 2>&1)" '^natscli stand-in --version$')"

echo "bytes that are not the row's digest"
fetch "$work/wrong-digest.yaml" prometheus-nats-exporter "$work/out/wrong/prometheus-nats-exporter"
check "it fails" "$(is "$status" 1)"
check "it says the row could not be fetched" \
  "$(contains "$out_text" "prometheus-nats-exporter 0.17.3, the prometheus-nats-exporter$suffix row of .github/ci-tools.yaml, could not be fetched")"
check "it leaves nothing at <out> or beside it" "$(is "$(left_in "$work/out/wrong")" "")"

echo "an archive with nothing at the member path"
fetch "$work/misplaced.yaml" prometheus-nats-exporter "$work/out/misplaced/prometheus-nats-exporter"
check "it fails" "$(is "$status" 1)"
check "it names the member" "$(contains "$out_text" "archive gave up no prometheus-nats-exporter")"
check "it leaves nothing at <out> or beside it" "$(is "$(left_in "$work/out/misplaced")" "")"

echo "a tool the file names no row for"
fetch "$work/manifest.yaml" no-such-tool "$work/out/none/tool"
check "it fails" "$(is "$status" 1)"
check "it names the tool, the system and the machine" \
  "$(contains "$out_text" "names no row of .github/ci-tools.yaml for no-such-tool on a $(uname -s) $(uname -m) machine")"
check "it makes no directory for <out>" "$(is "$(left_in "$work/out/none")" "")"

# A macOS host answers `uname -m` with arm64 (or x86_64), and every row is a Linux build. Here a
# uname stand-in first on PATH answers Darwin and arm64, and the manifest serves both shfmt rows,
# so a helper that read the machine alone would fetch a Linux binary and succeed.
echo "a system other than Linux"
{
  printf 'registry: ghcr.io/cybermonklabs/legion/ci\ntools:\n'
  row shfmt 3.14.1 "$shfmt_url" "$(digest_of "$shfmt_url")"
  row shfmt-aarch64 3.14.1 "$shfmt_url" "$(digest_of "$shfmt_url")"
} >"$work/both-machines.yaml"
mkdir -p "$work/darwin-bin"
# shellcheck disable=SC2016 # the stand-in's own "$1", which it reads when it runs
printf '#!/bin/sh\ncase "$1" in -s) echo Darwin ;; -m) echo arm64 ;; *) echo Darwin ;; esac\n' >"$work/darwin-bin/uname"
chmod +x "$work/darwin-bin/uname"
PATH="$work/darwin-bin:$PATH" fetch "$work/both-machines.yaml" shfmt "$work/out/darwin/shfmt"
check "it fails" "$(is "$status" 1)"
check "it names the system and the machine" "$(contains "$out_text" "this is a Darwin arm64 machine")"
check "it fetches nothing" "$(is "$(contains "$out_text" "served the bytes")" false)"
check "it leaves nothing at <out>" "$(is "$(left_in "$work/out/darwin")" "")"

echo "the repository's own manifest"
missing='' rows=0
while IFS= read -r name; do
  rows=$((rows + 1))
  version=$(bash -c 'source "$1/.github/scripts/ci-tools.sh" && ci_tools_field "$2" version' _ "$repository" "$name" 2>/dev/null) || version=''
  [ -n "$version" ] || missing="$missing $name"
done < <(sed -n 's/.*) row=\([a-z0-9-]*\) arch=.*/\1/p' "$helper")
check "fetch-ci-tool.sh names rows at all" "$(is "$((rows > 0))" 1)"
check "every row fetch-ci-tool.sh names is a row of .github/ci-tools.yaml" "$(is "$missing" "")"

summary "fetch-ci-tool.sh"
