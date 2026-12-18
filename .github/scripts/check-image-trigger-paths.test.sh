#!/usr/bin/env bash
# Tests for `check-image-trigger-paths.sh`: every trigger that builds an image must cover every
# file the build reads, and the check must fail loud on a build it cannot read.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script and the path model it imports (workflow_paths.py) into it, so the code under test is the
# file CI runs. Every fixture holds a stand-in bazel, which answers the check's queries of the image
# targets: by default one, //image:image, whose build of image/Dockerfile reads image/tool.sh and
# whose data hold both.
#
# The cases are in files beside this harness, check-image-trigger-paths-cases-<part>.sh, one a part,
# which it sources after the fixture helpers below. With a part's name it runs that part; with
# --parts it prints the parts, one a line; with no argument it runs every part, each in a process
# of its own as CI runs them, and fails naming each part that failed. Any other argument, or more
# than one, exits 2 naming the parts.
#
# Run from anywhere: .github/scripts/check-image-trigger-paths.test.sh [--parts | PART]
# CI runs each part as one shard of //.github/scripts:check_image_trigger_paths_test
# (bazel/sh/harness.sh). As one process the test took 143 to 184 s on a free arm64 runner, against
# Bazel's 300 s for a test of its size, and was stopped at 302 s with 755 of its 1,104 checks done,
# about three times slower than the attempt that passed in 144 s (run 50334728723, test-arm64
# (12)).
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-image-trigger-paths.sh"

# The parts, in the cases' reading order. harness.sh runs part i on shard i mod the target's
# shard_count, which is the number of parts, so each part has a shard of its own; the cuts fall
# where the parts take about the same time: in one `bazel test` on a dev box at a load of about
# 1,300 (2026-12-18), triggers took 47 s, gates 45, build-shapes-1 46, build-shapes-2 49,
# not-a-build 41, entries 34, actions-events 36 and image-targets 32, where the whole test as one
# process took 165 to 292 s and once ran out of its 300 s.
readonly parts=(triggers gates build-shapes-1 build-shapes-2 not-a-build entries actions-events image-targets)
# The list and the case files on disk must hold the same names, so that a case file on disk is a
# part and every part is listed; the test stops before anything else when they do not.
on_disk=("$script_dir"/check-image-trigger-paths-cases-*.sh)
on_disk=("${on_disk[@]##*/check-image-trigger-paths-cases-}")
on_disk=("${on_disk[@]%.sh}")
if [ "$(printf '%s\n' "${parts[@]}" | sort)" != "$(printf '%s\n' "${on_disk[@]}" | sort)" ]; then
  echo "FAIL: the parts listed (${parts[*]}) and the case files on disk (${on_disk[*]}) differ" >&2
  exit 1
fi
# The command line, read before the setup, so that --parts, a refused argument and a run of every
# part make nothing here. A run of every part runs each in a process of its own, so a part that
# reads what only another part sets fails here as it does in its shard.
if [ "$#" -gt 1 ]; then
  echo "check-image-trigger-paths.test.sh: $# arguments, where it takes one at most; the parts are: ${parts[*]}" >&2
  exit 2
elif [ "${1-}" = --parts ]; then
  printf '%s\n' "${parts[@]}"
  exit 0
elif [ "$#" -eq 0 ]; then
  failed=()
  for part in "${parts[@]}"; do
    bash "${BASH_SOURCE[0]}" "$part" || failed+=("$part")
  done
  if [ "${#failed[@]}" -gt 0 ]; then
    echo "FAIL: ${#failed[@]} of ${#parts[@]} parts failed: ${failed[*]}" >&2
    exit 1
  fi
  echo "PASS: check-image-trigger-paths.sh, every part"
  exit 0
fi
part=$1
known=false
for name in "${parts[@]}"; do
  [ "$part" != "$name" ] || known=true
done
"$known" || {
  echo "check-image-trigger-paths.test.sh: no part $part; the parts are: ${parts[*]}" >&2
  exit 2
}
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
  # source files of a target's data, the label's / and : as _, less each label the query's
  # `deps(set(...))` leaves out, as Bazel's `except` does; it keeps each query in `queries`.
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
    excluded=""
    case $expression in
      *'deps(set('*) excluded=${expression##*deps(set(} && excluded=${excluded%%)*} ;;
    esac
    grep -vxF -f <(tr ' ' '\n' <<<"$excluded" | sed '/^$/d') "$STANDIN/data/${label//[\/:]/_}" || true ;;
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

# image_rule_words <label> <directory> <word>...: the line streamed_jsonproto prints for an image
# target whose command is `docker buildx build` and then the words, run in <directory>, each word
# quoted as the macro quotes it.
image_rule_words() {
  local label=$1 directory=$2 words='' word
  shift 2
  for word in docker buildx build "$@"; do words+=",\"'$word'\""; done
  printf '{"type":"RULE","rule":{"name":"%s","attribute":[{"name":"args","stringListValue":["--in","%s","--"%s]}]}}\n' \
    "$label" "$directory" "$words"
}

# shellcheck disable=SC2034 # out and status are read by the case files
run_check() {
  local root=$1
  set +e
  out=$(BAZEL="$root/bazel-standin" STANDIN="$root/.standin" "$root/.github/scripts/check-image-trigger-paths.sh" 2>&1)
  status=$?
  set -e
}

# has_line <text> <line>: true/false for check; whether one line of the text is exactly <line>.
has_line() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }

drop_path() {
  local root=$1 pattern=$2 file="$1/.github/workflows/${3:-image.yaml}"
  grep -vF -- "- \"$pattern\"" "$file" > "$root/tmp.yaml"
  mv "$root/tmp.yaml" "$file"
}

# image_data <root> <label> <path>...: the source files of the data of the stand-in's image target
# <label>, each a path of the fixture.
image_data() {
  local root=$1 label=$2
  shift 2
  printf '//:%s\n' "$@" > "$root/.standin/data/${label//[\/:]/_}"
}

# callers <root>: makes the fixture's image.yaml a called workflow (workflow_call takes the place of
# its push and dispatch triggers) and adds release.yaml, whose push of every path calls it.
callers() {
  local root=$1
  sed -i 's|^  workflow_dispatch:$|  workflow_call:|; /^  push:$/,/^  workflow_call:$/{/^  workflow_call:$/!d}' \
    "$root/.github/workflows/image.yaml"
  cat > "$root/.github/workflows/release.yaml" <<YAML
name: Release
on:
  push:
    branches: [main]
    paths:
      - "**"
  workflow_dispatch:
jobs:
  image:
    uses: ./.github/workflows/image.yaml
YAML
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
# needed_if <root> <expression>: the docker job needs a job whose if: is <expression>.
needed_if() {
  gate_probe "$1" "  docker:
    needs: gatekeeper
    runs-on: ubuntu-24.04
" "  gatekeeper:
    if: $2
    runs-on: ubuntu-24.04
    steps:
      - run: echo gate"
}

# run_step <root> <body>: replaces the docker job's build-push-action step with a run step named
# Build that runs <body>, where `\n` is a newline.
run_step() {
  local root=$1 body=$2
  python3 - "$root/.github/workflows/image.yaml" "$body" <<'PYEOF'
import sys
path, body = sys.argv[1], sys.argv[2]
indented = "\n".join("          " + line for line in body.replace("\\n", "\n").splitlines())
text = open(path).read()
head, _, _ = text.partition("      - uses: docker/build-push-action@v6")
open(path, "w").write(f"{head}      - name: Build\n        run: |\n{indented}\n")
PYEOF
}

# extra_step <root> <body>: adds a run step named Extra that runs <body> after the docker job's
# other steps, where `\n` is a newline.
extra_step() {
  local root=$1 body=$2
  python3 - "$root/.github/workflows/image.yaml" "$body" <<'PYEOF'
import sys
path, body = sys.argv[1], sys.argv[2]
indented = "\n".join("          " + line for line in body.replace("\\n", "\n").splitlines())
text = open(path).read()
open(path, "w").write(text + f"      - name: Extra\n        run: |\n{indented}\n")
PYEOF
}

# step_id <root> <step name> <id>: gives a named step an `id:`, which is how an entry addresses
# it - a name is neither required nor unique, so it is not a key.
step_id() {
  python3 - "$1/.github/workflows/image.yaml" "$2" "$3" <<'PYEOF'
import sys
path, name, identifier = sys.argv[1], sys.argv[2], sys.argv[3]
text = open(path).read()
marker = f"      - name: {name}\n"
assert marker in text
open(path, "w").write(text.replace(marker, marker + f"        id: {identifier}\n", 1))
PYEOF
}

# list_step <root> <table> <step id> <texts> <reason>: replaces the symlinked checker with a copy
# whose <table> - NOT_A_BUILD_STEPS or BUILD_PLUMBING_STEPS, which carry the same five fields -
# names one step of the fixture's docker job, pinned to <texts> and carrying <reason>. Editing the
# script is the point: each list is data in a reviewed file, not something a step can claim for
# itself.
list_step() {
  local root=$1
  rm -f "$root/.github/scripts/check-image-trigger-paths.sh"
  python3 - "$check_script" "$root/.github/scripts/check-image-trigger-paths.sh" "$2" "$3" "$4" "$5" <<'PYEOF'
import sys
source, destination, table, identifier, texts, reason = sys.argv[1:7]
text = open(source).read()
anchor = f"{table}: list[tuple[str, str, str, tuple[str, ...], str]] = [\n"
entry = (
    f"    ('.github/workflows/image.yaml', 'docker', {identifier!r}, ({texts},), {reason!r}),\n"
)
assert anchor in text
open(destination, "w").write(text.replace(anchor, anchor + entry, 1))
PYEOF
  chmod +x "$root/.github/scripts/check-image-trigger-paths.sh"
}

allowlist() {
  list_step "$1" NOT_A_BUILD_STEPS "$2" "$3" "$4"
}

# refuse_build_shapes: for each row label|body on its input, a fixture whose docker job runs body
# (`\n` a newline) as a step named Build, which the check must refuse, name and print whole,
# without offering NOT_A_BUILD_STEPS: every row is a build the check is certain of.
refuse_build_shapes() {
  while IFS='|' read -r label body; do
    [ -n "$label" ] || continue
    root=$(fixture "build-$label")
    run_step "$root" "$body"
    run_check "$root"
    check "build shape $label is refused" "$(is "$status" 1)"
    check "  and names the step" "$(contains "$out" "Build builds an image in a run step")"
    check "  and prints the whole command" "$(contains "$out" "builds an image in a run step ('")"
    check "  and the list is not offered for a certain build" "$(contains "$out" "This shape cannot be listed in NOT_A_BUILD_STEPS")"
  done
}

# shellcheck source=/dev/null # the part's case file, beside this harness
source "$script_dir/check-image-trigger-paths-cases-$part.sh"

# A case file an edit emptied would pass its shard with no check; a part that ran none fails.
if [ "$((PASS + FAIL))" -eq 0 ]; then
  echo "FAIL: part $part ran no check" >&2
  exit 1
fi
summary "check-image-trigger-paths.sh ($part)"
