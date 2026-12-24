#!/usr/bin/env bash
# Tests for `check-image-trigger-paths.sh`: every trigger that builds an image must cover every
# file the build reads, and the check must fail loud on a build it cannot read.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script and the path model it imports (workflow_paths.py) into it, so the code under test is the
# file CI runs.
#
# The cases are in the files beside this one, check-image-trigger-paths-cases-<part>.sh, one a
# part, which it sources after the fixture helpers below. `parts` lists them in reading order, and
# the test stops when that list and the case files on disk differ. With a part's name it runs that
# part; with --parts it prints the parts, one a line; with no argument it runs every part, each in
# a process of its own, and fails naming each part that failed. More than one argument, or a part
# it does not list, exits 2 naming the parts.
#
# Run from anywhere: .github/scripts/check-image-trigger-paths.test.sh [--parts | <part>]
# CI runs each part as one shard of //.github/scripts:check_image_trigger_paths_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-image-trigger-paths.sh"

readonly parts=(triggers call-modes gates build-steps not-a-build entries remedies-actions events-pull-requests)
on_disk=("$script_dir"/check-image-trigger-paths-cases-*.sh)
on_disk=("${on_disk[@]##*/check-image-trigger-paths-cases-}")
on_disk=("${on_disk[@]%.sh}")
if [ "$(printf '%s\n' "${parts[@]}" | sort)" != "$(printf '%s\n' "${on_disk[@]}" | sort)" ]; then
  echo "FAIL: the parts listed (${parts[*]}) and the case files on disk (${on_disk[*]}) differ" >&2
  exit 1
fi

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
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/docker" \
    "$root/packages/app/src/deep" "$root/packages/app/dist" "$root/packages/other"
  ln -s "$check_script" "$root/.github/scripts/check-image-trigger-paths.sh"
  ln -s "$script_dir/workflow_paths.py" "$root/.github/scripts/workflow_paths.py"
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
  echo "$root"
}

# shellcheck disable=SC2034 # out and status are read by the case files
run_check() {
  local root=$1
  set +e
  out=$("$root/.github/scripts/check-image-trigger-paths.sh" 2>&1)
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

# Use a synthetic path so these generic caller cases do not claim a production workflow's pinned gates.
callers() {
  local root=$1
  sed -i 's|^  workflow_dispatch:$|  workflow_call:|; /^  push:$/,/^  workflow_call:$/{/^  workflow_call:$/!d}' \
    "$root/.github/workflows/image.yaml"
  cat > "$root/.github/workflows/caller.yaml" <<YAML
name: Caller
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

# call_modes <root> <docker job if line> <calling job if line> [extra caller.yaml on: line]:
# makes image.yaml a called workflow declaring one workflow_call input, mode, beside a
# pull_request trigger of its own, whose paths drop the dist the .dockerignore drops so they match
# only files the build reads, and adds a caller.yaml whose push covers everything and calls it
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
  cat > "$root/.github/workflows/caller.yaml" <<YAML
name: Caller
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

# shellcheck source=/dev/null
source "$script_dir/check-image-trigger-paths-cases-$part.sh"

if [ "$((PASS + FAIL))" -eq 0 ]; then
  echo "FAIL: part $part ran no check" >&2
  exit 1
fi
summary "check-image-trigger-paths.sh ($part)"
