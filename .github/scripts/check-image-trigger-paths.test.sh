#!/usr/bin/env bash
# Tests BuildKit instruction whitespace and continuations, and GitHub's case-insensitive
# input and result comparisons, through `check-image-trigger-paths.sh`.
#
# Each case builds a miniature repository and symlinks the live checker and its path model into
# it. A stand-in bazel answers image-target queries, so these cases need no build or network.
#
# Run from anywhere: .github/scripts/check-image-trigger-paths.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-image-trigger-paths.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# colon is the colon of a path:line that the check under test prints. It is built at run
# time so that this file's text holds no path followed by a colon and a line number, which
# ci_citations.py refuses wherever it stands under .github.
colon=':'

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/bazel" "$root/docker" \
    "$root/packages/app/src/deep" "$root/packages/app/dist" "$root/packages/other"
  ln -s "$check_script" "$root/.github/scripts/check-image-trigger-paths.sh"
  ln -s "$script_dir/workflow_paths.py" "$root/.github/scripts/workflow_paths.py"
  ln -s "$script_dir/../../bazel/bazel_patterns.py" "$root/bazel/bazel_patterns.py"
  echo '{}' > "$root/package.json"
  echo 'export {};' > "$root/packages/app/src/index.ts"
  echo 'export {};' > "$root/packages/app/src/deep/nested.ts"
  echo '{}' > "$root/packages/app/package.json"
  echo 'built' > "$root/packages/app/dist/out.js"
  echo 'unrelated' > "$root/packages/other/readme.md"
  printf '**/dist\n' > "$root/.dockerignore"
  cat > "$root/docker/Dockerfile" <<'DOCKERFILE'
FROM oven/bun:1.3.14 AS web
COPY package.json ./
COPY --chown=1000:1000 packages/app packages/app
ADD https://example.com/tool.tar.gz /tmp/
FROM debian:trixie-slim
COPY --from=web /repo/out /srv
DOCKERFILE
  cat > "$root/.github/workflows/image.yaml" <<'YAML'
name: Image
on:
  push:
    branches: [main]
    paths:
      - "package.json"
      - "packages/app/**"
      - "docker/**"
      - ".dockerignore"
      - ".github/workflows/image.yaml"
  workflow_dispatch:
jobs:
  docker:
    runs-on: ubuntu-24.04
    steps:
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: docker/Dockerfile
YAML
  # The stand-in bazel answers the check's queries from files under $STANDIN: `targets`, the image
  # targets (one label a line, or the word fail), and `data`, the source files of their data; it
  # keeps each query it was asked in `queries`.
  mkdir -p "$root/.standin"
  cat > "$root/bazel-standin" <<'SH'
#!/usr/bin/env bash
# A stand-in bazel: `bazel query --output=label --query_file=<file>`, answered from $STANDIN.
set -euo pipefail
expression=""
for arg in "$@"; do
  case "$arg" in
    --query_file=*) expression=$(cat "${arg#--query_file=}") ;;
  esac
done
printf '%s\n' "$expression" >> "$STANDIN/queries"
case $expression in
  attr\(args,*)
    if [ "$(cat "$STANDIN/targets")" = fail ]; then
      echo "ERROR: the stand-in's query of the targets fails" >&2
      exit 7
    fi
    cat "$STANDIN/targets" ;;
  *'deps(labels(data,'*) cat "$STANDIN/data" ;;
  *) echo "ERROR: the stand-in does not answer $expression" >&2; exit 2 ;;
esac
SH
  chmod +x "$root/bazel-standin"
  echo '//:image' > "$root/.standin/targets"
  printf '%s\n' //:package.json //:packages/app/package.json //:packages/app/src/index.ts \
    //:packages/app/src/deep/nested.ts //:docker/Dockerfile //:.dockerignore > "$root/.standin/data"
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$(BAZEL="$root/bazel-standin" STANDIN="$root/.standin" "$root/.github/scripts/check-image-trigger-paths.sh" 2>&1)
  status=$?
  set -e
}

# call_modes <root> <docker job if line> <calling job if line> [extra release.yaml on: line]:
# makes image.yaml a called workflow declaring one workflow_call input, mode, beside a
# pull_request trigger of its own, whose paths drop the dist the .dockerignore drops so they match
# only files the build reads, and adds a release.yaml whose push covers everything and calls it
# twice, the way release.yaml calls worker-image.yaml: build with mode unset, then attest with
# mode: attest. An empty line argument leaves that if: out.
call_modes() {
  local root=$1 docker_if=$2 caller_if=$3 caller_on=${4:-}
  cat > "$root/.github/workflows/image.yaml" <<YAML
name: Image
on:
  workflow_call:
    inputs:
      mode:
        type: string
        required: false
        default: ""
  pull_request:
    paths:
      - "package.json"
      - "packages/app/**"
      - "!packages/app/dist/**"
      - "docker/**"
      - ".dockerignore"
      - ".github/workflows/image.yaml"
jobs:
  docker:
    $docker_if
    runs-on: ubuntu-24.04
    steps:
      - uses: docker/build-push-action@v6
        with:
          context: .
          file: docker/Dockerfile
YAML
  cat > "$root/.github/workflows/release.yaml" <<YAML
name: Release
on:
  push:
    branches: [main]
    paths:
      - "**"
$caller_on
jobs:
  build:
    $caller_if
    uses: ./.github/workflows/image.yaml
  attest:
    needs: build
    uses: ./.github/workflows/image.yaml
    with:
      mode: attest
YAML
}

gate_probe() {
  local root=$1 header=$2 extra=${3:-}
  python3 - "$root" "$header" "$extra" <<'PY'
import sys
root, header, extra = sys.argv[1], sys.argv[2], sys.argv[3]
path = f"{root}/.github/workflows/image.yaml"
text = open(path).read()
head, marker, tail = text.partition("jobs:\n")
changes = (
    "  changes:\n"
    "    runs-on: ubuntu-24.04\n"
    "    outputs:\n"
    "      img: ${{ steps.filter.outputs.img }}\n"
    "      other: ${{ steps.filter.outputs.other }}\n"
    "    steps:\n"
    "      - id: filter\n"
    "        run: bazel/bazel-select.sh\n"
)
tail = tail.replace("  docker:\n    runs-on: ubuntu-24.04\n", header)
open(path, "w").write(head + marker + changes + (extra + "\n" if extra else "") + tail)
PY
}
gatekeeper="  gatekeeper:
    needs: changes
    if: needs.changes.outputs.other == 'true'
    runs-on: ubuntu-24.04
    steps:
      - run: echo gate"

echo "case: an instruction word ends at any white space, and a continued line is one instruction, as BuildKit reads them"
# BuildKit's splitCommand splits an instruction at the first run of [\t\v\f\r ] after its word, so a
# tab after COPY or RUN makes the same instruction as a space, and the check reads its source.
root=$(fixture tab-copy)
printf 'COPY\tpackages/other /other\n' >> "$root/docker/Dockerfile"
run_check "$root"
check "a COPY with a tab after its word fails" "$(is "$status" 1)"
check "  and names its source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile${colon}7)")"
root=$(fixture tab-mount)
printf 'RUN\t--mount=type=bind,source=packages/other,target=/o cat /o/readme.md\n' >> "$root/docker/Dockerfile"
run_check "$root"
check "a RUN with a tab before its mount fails" "$(is "$status" 1)"
check "  and names the mounted source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile${colon}7)")"
# BuildKit ends a line at a line feed alone (bufio.ScanLines), so a vertical tab, a form feed or a
# lone carriage return after COPY is white space inside the instruction, not the end of its line.
for space in 'vertical tab:\v' 'form feed:\f' 'carriage return:\r'; do
  name=${space%%:*}
  root=$(fixture "copy-${name// /-}")
  # shellcheck disable=SC2059 # the format holds the escape of the character under test
  printf "COPY${space#*:}packages/other /other\n" >> "$root/docker/Dockerfile"
  run_check "$root"
  check "a COPY with a $name after its word fails" "$(is "$status" 1)"
  check "  and names its source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile${colon}7)")"
done
root=$(fixture continued)
printf 'COPY \\\n    packages/other /other\n' >> "$root/docker/Dockerfile"
run_check "$root"
check "a COPY continued on the next line fails" "$(is "$status" 1)"
check "  and names its source at the line it starts on" "$(contains "$out" "does not cover packages/other (docker/Dockerfile${colon}7)")"

echo "case: a workflow_call input is read case-insensitively, as GitHub compares"
root=$(fixture call-mode-case)
call_modes "$root" "if: \"!cancelled() && Inputs.MODE == ''\"" ""
run_check "$root"
check "any letter case reads the same, as GitHub compares" "$(is "$status" 0)"

echo "case: a result comparison is compared case-insensitively, as GitHub does"
root=$(fixture gate-result-capital-success)
gate_probe "$root" "  docker:
    needs: [changes, gatekeeper]
    if: always() && needs.gatekeeper.result == 'Success' && needs.changes.outputs.img == 'true'
    runs-on: ubuntu-24.04
" "$gatekeeper"
run_check "$root"
check "result == 'Success' is read like 'success'" "$(contains "$out" 'jobs.gatekeeper.if (jobs.changes filter other)')"

root=$(fixture gate-result-capital-skipped)
gate_probe "$root" "  docker:
    needs: [changes, gatekeeper]
    if: always() && needs.gatekeeper.result != 'FAILURE' && needs.changes.outputs.img == 'true'
    runs-on: ubuntu-24.04
" "$gatekeeper"
run_check "$root"
check "result != 'FAILURE' still admits skipped" "$(is "$status" 0)"
check "  so the named job's gate is not pulled in" "$(is "$(contains "$out" 'jobs.gatekeeper.if')" false)"

summary "check-image-trigger-paths.sh's BuildKit and GitHub syntax"
