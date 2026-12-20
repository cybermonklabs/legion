#!/usr/bin/env bash
# fetch-ci-tool.sh <tool> <out>: puts at <out> the executable of <tool> that .github/ci-tools.yaml
# pins for this Linux machine: the `<tool>` row on x86_64 and the `<tool>-aarch64` row on aarch64,
# each a Linux build. It refuses every other system, naming it and the machine, before any fetch:
# a macOS host, whose `uname -m` answers arm64 or x86_64, would otherwise get a Linux binary. It is
# how a script or a test outside .github/actions runs a pinned release of a tool rather than
# building one with `go install <package>@<version>`, which loads the newest release's go.mod and
# fails while a release is on the module proxy and not yet in the checksum database.
#
# .github/scripts/ci-tools.sh's ci_tools_fetch reads the row: its primary under the row's
# max_time, its second source after that, and a refusal of bytes whose sha256 is not the row's
# digest. The executable is then taken out of the row's archive at the member this file names
# for the tool (ci_tools_extract, which reads a .zip with python3 and anything else with tar), or
# is the fetched file itself for a tool released as a bare binary. It prints one line, to
# standard error, naming the tool, its version and the row. It fails, leaving nothing at <out>,
# for a system other than Linux, for a tool or a machine this file names no row for, and for every
# refusal of the fetch or of the extract.
#
# The tools and their readers:
#   bazelisk, bazel-remote     tools/bazelci/cmd/bazel-capture, where --bazel or --bazel-remote
#                              names no binary; bazelisk also
#                              packages/envoy/docker/merge-bot-runner.Dockerfile, the merge bot
#                              runner's image, whose `bazel` it is
#   bazel                      packages/envoy/docker/merge-bot-runner.Dockerfile, which seeds the
#                              Bazel .bazelversion pins in the image's bazelisk home, as
#                              .github/actions/setup-bazel seeds it on a runner, so bazelisk
#                              downloads no Bazel
#   bun, jq                    packages/envoy/docker/merge-bot-runner.Dockerfile, for the scripts
#                              the runner runs. A bun row names no primary (oven-sh/setup-bun
#                              fetches GitHub's zip for CI's jobs), so ci_tools_fetch reads the
#                              binary from npm, the row's second source. On x86_64 it is the
#                              bun-linux-x64 row, the build .github/actions/setup-bun takes on a
#                              CPU with AVX2; at 1.4.4 the -baseline row holds the same binary
#   changie                    README.md's changelog command
#   helm                       packages/envoy/loadtest/cluster/render-nats.sh, where no helm on PATH
#                              answers its HELM version, and the natslive tests of
#                              packages/envoy/infra/gcp, each outside Bazel: under Bazel the
#                              declared helm (bazel/tools/defs.bzl) is on PATH
#   nats-server                scripts/e2e/lib/daemon-go-job-run.sh (the daemon Job's runner),
#                              scripts/e2e/lib/nats-server.sh's fetch_nats_release, README.md and
#                              scripts/e2e/docs/hook-prompt-two-builds.md
#   natscli                    packages/daemon/internal/notify/testdata/publish/capture.sh
#   prometheus-nats-exporter   the natslive tests of packages/envoy/infra/gcp
#   shfmt                      scripts/e2e/lib/source-scan.ts, the source scan's parser
# .github/scripts/tool-fallback-row-call-sites.sh reads this file's `row=` lines as the reader of
# each row they name.
#
# The seams of ci-tools.sh (CI_TOOLS_MANIFEST, CI_TOOLS_GITHUB_BASE and the rest) reach the fetch,
# so .github/scripts/fetch-ci-tool.test.sh serves it from a directory of its own.
#
# Run from anywhere: .github/scripts/fetch-ci-tool.sh shfmt "$TMPDIR/bin/shfmt"
set -euo pipefail

[ "$#" -eq 2 ] || { echo "usage: fetch-ci-tool.sh <tool> <out>" >&2; exit 2; }
tool=$1 out=$2
system=$(uname -s)
machine=$(uname -m)
if [ "$system" != Linux ]; then
  echo "fetch-ci-tool.sh: .github/ci-tools.yaml pins Linux builds alone, and this is a $system $machine machine; install $tool on it yourself" >&2
  exit 1
fi
case "$tool:$machine" in
  bazelisk:x86_64) row=bazelisk arch=amd64 ;;
  bazel:x86_64) row=bazel arch=amd64 ;;
  bazel:aarch64) row=bazel-aarch64 arch=arm64 ;;
  bazelisk:aarch64) row=bazelisk-aarch64 arch=arm64 ;;
  bazel-remote:x86_64) row=bazel-remote arch=amd64 ;;
  bazel-remote:aarch64) row=bazel-remote-aarch64 arch=arm64 ;;
  bun:x86_64) row=bun-linux-x64 arch=amd64 ;;
  bun:aarch64) row=bun-linux-aarch64 arch=arm64 ;;
  changie:x86_64) row=changie arch=amd64 ;;
  changie:aarch64) row=changie-aarch64 arch=arm64 ;;
  helm:x86_64) row=helm arch=amd64 ;;
  helm:aarch64) row=helm-aarch64 arch=arm64 ;;
  jq:x86_64) row=jq arch=amd64 ;;
  jq:aarch64) row=jq-aarch64 arch=arm64 ;;
  nats-server:x86_64) row=nats-server arch=amd64 ;;
  nats-server:aarch64) row=nats-server-aarch64 arch=arm64 ;;
  natscli:x86_64) row=natscli arch=amd64 ;;
  natscli:aarch64) row=natscli-aarch64 arch=arm64 ;;
  prometheus-nats-exporter:x86_64) row=prometheus-nats-exporter arch=x86_64 ;;
  prometheus-nats-exporter:aarch64) row=prometheus-nats-exporter-aarch64 arch=arm64 ;;
  shfmt:x86_64) row=shfmt arch=amd64 ;;
  shfmt:aarch64) row=shfmt-aarch64 arch=arm64 ;;
  *)
    echo "fetch-ci-tool.sh: this file names no row of .github/ci-tools.yaml for $tool on a $system $machine machine" >&2
    exit 1
    ;;
esac

# shellcheck source=.github/scripts/ci-tools.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-tools.sh"
version=$(ci_tools_field "$row" version)
[ -n "$version" ] || { echo "fetch-ci-tool.sh: the $row row of .github/ci-tools.yaml names no version" >&2; exit 1; }
# Where each release keeps its executable: the archive member, or nothing for a bare binary.
case $tool in
  bazel | bazelisk | bazel-remote | bun | jq | shfmt) member='' ;;
  changie | prometheus-nats-exporter) member=$tool ;;
  helm) member=linux-$arch/helm ;;
  nats-server) member=nats-server-v$version-linux-$arch/nats-server ;;
  natscli) member=nats-$version-linux-$arch/nats ;;
esac

# The scratch directory sits beside <out>, so the last step is a rename and <out> never holds a
# part of a file. What ci-tools.sh says goes to standard error with this file's own line.
mkdir -p -- "$(dirname -- "$out")"
scratch=$(mktemp -d "$(dirname -- "$out")/.fetch-ci-tool.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
ci_tools_fetch "$row" "$scratch/asset" >&2 ||
  { echo "fetch-ci-tool.sh: $tool $version, the $row row of .github/ci-tools.yaml, could not be fetched (above)" >&2; exit 1; }
if [ -z "$member" ]; then
  mv -- "$scratch/asset" "$scratch/tool"
else
  ci_tools_extract "$scratch/asset" "$member" "$scratch/tool" "$(ci_tools_field "$row" primary)" >&2 ||
    { echo "fetch-ci-tool.sh: the $row row's archive gave up no $member (above)" >&2; exit 1; }
fi
chmod +x -- "$scratch/tool"
mv -f -- "$scratch/tool" "$out"
echo "fetch-ci-tool.sh: $tool $version, the $row row of .github/ci-tools.yaml, at $out" >&2
