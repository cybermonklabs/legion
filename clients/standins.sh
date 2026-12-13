#!/usr/bin/env bash
# Group client builds by the code that reads asks, carries text and marks, and encodes edits, so
# that one build of a group can stand in a test for the others (LINUX-3830 c-clients).
#
# Usage: standins.sh <repo> <package>@<version>...
#   <repo>     a clone of cybermonklabs/legion (partial is enough: it fetches each tag's commit
#              without blobs)
#   <package>  pi-envoy or claude-envoy (published as @sjawhar/<package>)
#
# For each build it prints one tab-separated line:
#   build, tag commit, SHA-256 of the published dist/dispatch.js (the `dispatch` command, which
#   both hosts bundle from packages/envoy-client/bin/dispatch.ts), and the git tree ids at the tag
#   of packages/contracts/src, packages/envoy-client/src and packages/pi-envoy/extensions (the
#   sources AskGate's ask reading and its rules check are bundled from; "-" for claude-envoy, which
#   runs no AskGate).
# Two builds with the same dispatch.js hash run the same `dispatch` command byte for byte; two with
# the same three tree ids bundle AskGate from the same source. The two hosts bundle the command with
# different builds, which keep different unused exports, so a pi-envoy and a claude-envoy build of
# one commit differ by bundle hash: with STANDINS_MODULES=<dir> the script also writes, for each
# build, <dir>/<build>.tsv with the SHA-256 of each module of contracts/src and envoy-client/src in
# its dispatch.js (the text between Bun's `// ../<path>` header lines), so the modules that read
# asks, carry text and encode edits can be compared module by module.
set -euo pipefail
repo=$1
shift
modules=${STANDINS_MODULES:-}
work=$(mktemp -d "${TMPDIR:-/tmp}/standins.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
printf 'build\tcommit\tdispatch.js\tcontracts/src\tenvoy-client/src\tpi-envoy/extensions\n'
for build in "$@"; do
  package=${build%@*}
  version=${build##*@}
  tag="$package-v$version"
  commit=$(git -C "$repo" ls-remote origin "refs/tags/$tag^{}" | cut -f1)
  [ -n "$commit" ] || commit=$(git -C "$repo" ls-remote origin "refs/tags/$tag" | cut -f1)
  [ -n "$commit" ] || { printf '%s\tno tag %s\n' "$build" "$tag"; continue; }
  git -C "$repo" cat-file -e "$commit^{tree}" 2>/dev/null ||
    git -C "$repo" fetch -q --filter=blob:none --depth 1 origin "$commit"
  tarball="$work/$package-$version.tgz"
  curl -sSfL -o "$tarball" "https://registry.npmjs.org/@sjawhar/$package/-/$package-$version.tgz"
  dispatch=$(tar -xOzf "$tarball" package/dist/dispatch.js 2>/dev/null | sha256sum | cut -d' ' -f1)
  if [ -n "$modules" ]; then
    mkdir -p "$modules"
    tar -xOzf "$tarball" package/dist/dispatch.js 2>/dev/null | python3 -c '
import hashlib, re, sys
current, lines = None, []
def flush():
    if current and current.startswith(("../contracts/src/", "../envoy-client/src/")):
        print(current[3:] + "\t" + hashlib.sha256("".join(lines).encode()).hexdigest())
for line in sys.stdin:
    header = re.match(r"^// (\.\./\S+\.(?:ts|tsx|js|json))$", line.rstrip("\n"))
    if header:
        flush()
        current, lines = header.group(1), []
    elif current:
        lines.append(line)
flush()
' | LC_ALL=C sort > "$modules/$build.tsv"
  fi
  [ "$dispatch" != "$(printf '' | sha256sum | cut -d' ' -f1)" ] || dispatch="no dist/dispatch.js"
  tree() { git -C "$repo" rev-parse --verify -q "$commit:$1" || echo "absent"; }
  askgate=-
  [ "$package" = pi-envoy ] && askgate=$(tree packages/pi-envoy/extensions)
  printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$build" "$commit" "$dispatch" \
    "$(tree packages/contracts/src)" "$(tree packages/envoy-client/src)" "$askgate"
done
