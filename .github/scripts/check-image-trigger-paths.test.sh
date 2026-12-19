#!/usr/bin/env bash
# Tests BuildKit instruction whitespace and continuations, and GitHub's case-insensitive
# input and result comparisons, through `check-image-trigger-paths.sh`.
#
# Each case builds a miniature repository and symlinks the live checker and its path model into
# it. A stand-in bazel answers image-target queries, so these cases need no build or network.
#
# Run from anywhere: .github/scripts/check-image-trigger-paths.test.sh
# CI runs it as //.github/scripts:check_image_trigger_paths_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-image-trigger-paths.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/bazel/go" "$root/docker" \
    "$root/packages/app/src/deep" "$root/packages/app/dist" "$root/packages/other"
  ln -s "$check_script" "$root/.github/scripts/check-image-trigger-paths.sh"
  ln -s "$script_dir/workflow_paths.py" "$root/.github/scripts/workflow_paths.py"
  ln -s "$script_dir/../../bazel/bazel_patterns.py" "$root/bazel/bazel_patterns.py"
  # The two files the check reads its context trees from: CONTEXT_TREES of tree-aggregates.sh and
  # CONTEXT_EXCLUDED of defs.bzl, linked as they stand.
  ln -s "$script_dir/../../bazel/tree-aggregates.sh" "$root/bazel/tree-aggregates.sh"
  ln -s "$script_dir/../../bazel/go/defs.bzl" "$root/bazel/go/defs.bzl"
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
  # The stand-in bazel answers the check's queries from files under $STANDIN: `rules.jsonl`, the
  # image targets as streamed_jsonproto prints them (or the word fail), and `data/<label>`, the
  # source files of a target's data, the label's / and : as _; it keeps each query in `queries`.
  mkdir -p "$root/.standin/data" "$root/image"
  printf 'FROM debian:trixie-slim\nCOPY tool.sh /tool.sh\n' > "$root/image/Dockerfile"
  echo 'echo tool' > "$root/image/tool.sh"
  cat > "$root/bazel-standin" <<'SH'
#!/usr/bin/env bash
# A stand-in bazel: `bazel query --output=<output> --query_file=<file>`, answered from $STANDIN.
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
    if [ "$(cat "$STANDIN/rules.jsonl")" = fail ]; then
      echo "ERROR: the stand-in's query of the targets fails" >&2
      exit 7
    fi
    cat "$STANDIN/rules.jsonl" ;;
  *'deps(labels(data, '*)
    label=${expression#*labels(data, }
    label=${label%%[ )]*}
    cat "$STANDIN/data/${label//[\/:]/_}" ;;
  *) echo "ERROR: the stand-in does not answer $expression" >&2; exit 2 ;;
esac
SH
  chmod +x "$root/bazel-standin"
  image_rule //image:image image/Dockerfile image > "$root/.standin/rules.jsonl"
  printf '%s\n' //image:Dockerfile //image:tool.sh > "$root/.standin/data/__image_image"
  echo "$root"
}

# image_rule <label> <Dockerfile> <context> [<directory>]: the line streamed_jsonproto prints for
# an image target, a step_test of `docker buildx build --file <Dockerfile> <context>` run in
# <directory> (the root by default), each word of the command quoted as the macro quotes it.
image_rule() {
  printf '{"type":"RULE","rule":{"name":"%s","attribute":[{"name":"args","stringListValue":["--in","%s","--","'"'"'docker'"'"'","'"'"'buildx'"'"'","'"'"'build'"'"'","'"'"'--file'"'"'","'"'"'%s'"'"'","'"'"'%s'"'"'"]}]}}\n' \
    "$1" "${4:-.}" "$2" "$3"
}

run_check() {
  local root=$1
  set +e
  out=$(BAZEL="$root/bazel-standin" STANDIN="$root/.standin" "$root/.github/scripts/check-image-trigger-paths.sh" 2>&1)
  status=$?
  set -e
}

drop_path() {
  local root=$1 pattern=$2 file="$1/.github/workflows/${3:-image.yaml}"
  grep -vF -- "- \"$pattern\"" "$file" > "$root/tmp.yaml"
  mv "$root/tmp.yaml" "$file"
}

# call_modes <root> <docker job if line>:
# makes image.yaml a called workflow declaring one workflow_call input, mode, beside a
# pull_request trigger of its own, whose paths drop the dist the .dockerignore drops so they match
# only files the build reads, and adds a release.yaml whose push covers everything and calls it
# twice, the way release.yaml calls worker-image.yaml: build with mode unset, then attest with
# mode: attest.
call_modes() {
  local root=$1 docker_if=$2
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
jobs:
  build:
    uses: ./.github/workflows/image.yaml
  attest:
    needs: build
    uses: ./.github/workflows/image.yaml
    with:
      mode: attest
YAML
}

# gate_probe <root> <docker job header> [<job before it>]: replaces the first two lines of
# image.yaml's docker job with <docker job header>, and puts <job before it> ahead of that job.
gate_probe() {
  python3 - "$1/.github/workflows/image.yaml" "$2" "${3:-}" <<'PY'
import sys
path, header, extra = sys.argv[1:4]
text = open(path).read()
head, marker, tail = text.partition("jobs:\n")
plain = "  docker:\n    runs-on: ubuntu-24.04\n"
assert plain in tail, "the fixture's docker job is not the plain shape"
tail = tail.replace(plain, header, 1)
open(path, "w").write(head + marker + (extra + "\n" if extra else "") + tail)
PY
}
# gatekeeper: a job that runs only on a dispatch, so a build that inherits its gate owes push
# nothing, and the output says so.
gatekeeper="  gatekeeper:
    if: github.event_name == 'workflow_dispatch'
    runs-on: ubuntu-24.04
    steps:
      - run: echo gate"
# result_gate <fixture> <docker job's if:>: the docker job needs the gatekeeper under that if:. The
# push trigger leaves .dockerignore out, so a build the gatekeeper's gate reaches owes push nothing
# and passes, and one it does not reach fails on that file.
result_gate() {
  root=$(fixture "$1")
  gate_probe "$root" "  docker:
    needs: gatekeeper
    if: $2
    runs-on: ubuntu-24.04
" "$gatekeeper"
  drop_path "$root" .dockerignore
  run_check "$root"
}
inherited="image.yaml on.push.paths: not checked, since jobs.gatekeeper.if admits no push run"

echo "case: an instruction word ends at any white space, and a continued line is one instruction, as BuildKit reads them"
# BuildKit's splitCommand splits an instruction at the first run of [\t\v\f\r ] after its word, so a
# tab after COPY or RUN makes the same instruction as a space, and the check reads its source.
root=$(fixture tab-copy)
printf 'COPY\tpackages/other /other\n' >> "$root/docker/Dockerfile"
run_check "$root"
check "a COPY with a tab after its word fails" "$(is "$status" 1)"
check "  and names its source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7)")"
root=$(fixture tab-mount)
printf 'RUN\t--mount=type=bind,source=packages/other,target=/o cat /o/readme.md\n' >> "$root/docker/Dockerfile"
run_check "$root"
check "a RUN with a tab before its mount fails" "$(is "$status" 1)"
check "  and names the mounted source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7)")"
# BuildKit ends a line at a line feed alone (bufio.ScanLines), so a vertical tab, a form feed or a
# lone carriage return after COPY is white space inside the instruction, not the end of its line.
for space in 'vertical tab:\v' 'form feed:\f' 'carriage return:\r'; do
  name=${space%%:*}
  root=$(fixture "copy-${name// /-}")
  # shellcheck disable=SC2059 # the format holds the escape of the character under test
  printf "COPY${space#*:}packages/other /other\n" >> "$root/docker/Dockerfile"
  run_check "$root"
  check "a COPY with a $name after its word fails" "$(is "$status" 1)"
  check "  and names its source" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7)")"
done
root=$(fixture continued)
printf 'COPY \\\n    packages/other /other\n' >> "$root/docker/Dockerfile"
run_check "$root"
check "a COPY continued on the next line fails" "$(is "$status" 1)"
check "  and names its source at the line it starts on" "$(contains "$out" "does not cover packages/other (docker/Dockerfile:7)")"

echo "case: a workflow_call input is read case-insensitively, as GitHub compares"
root=$(fixture call-mode-case)
call_modes "$root" "if: \"!cancelled() && Inputs.MODE == ''\""
run_check "$root"
check "any letter case reads the same, as GitHub compares" "$(is "$status" 0)"

echo "case: a result comparison is compared case-insensitively, as GitHub does"
result_gate gate-result-capital-success "always() && needs.gatekeeper.result == 'Success'"
check "result == 'Success' is read like 'success'" "$(contains "$out" "$inherited")"

result_gate gate-result-capital-skipped "always() && needs.gatekeeper.result != 'FAILURE'"
check "result != 'FAILURE' still admits skipped" "$(is "$status" 1)"
check "  so the named job's gate is not pulled in" "$(is "$(contains "$out" 'jobs.gatekeeper.if')" false)"

summary "check-image-trigger-paths.sh's BuildKit and GitHub syntax"
