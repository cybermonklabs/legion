#!/usr/bin/env bash
# Tests for check-go-work-sum.sh over fixture workspaces. A file proxy serves their requirements,
# so no case reaches the network. Each check uses GOTOOLCHAIN=local and a cold module cache.
#
# Each workspace uses ./packages/envoy/infra and holds packages/daemon/docker/worker.Dockerfile, a
# fixture of the worker image's go-modules stage in the real stage's shape: built FROM a go-base
# stage whose WORKDIR is /src, a `go work edit -dropuse` that drops that module, then a RUN with a
# bind mount that runs go mod download through /tmp/retry-fetch.sh; its comments name another
# module to drop, which the check must not read.
# A second `-dropuse` of b drops b too, and the check names b and the content hash the smaller
# workspace needs: on a continued RUN, past a blank line inside the continuation, with -print or
# -json given false, with the stage's go.work named as the file (resolved against the WORKDIR),
# and in an exec-form RUN, also inside its `sh -c`. The same text drops nothing in a `go work
# edit` that writes no go.work (-print or -json true). It fails, naming the line, on a boolean
# value Go refuses and on two files.
# Each case checks that the checkout's sum files stay unchanged.
#
# Run from anywhere: .github/scripts/check-go-work-sum.test.sh
# CI runs it as //.github/scripts:check_go_work_sum_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+w "$work" 2> /dev/null; rm -rf -- "$work"' EXIT

export GOPROXY="file://$work/proxy" GOTOOLCHAIN=local GOFLAGS=-modcacherw GOWORK='' GOENV=off GONOSUMDB='' GOPRIVATE=''

# The proxy serves two dep versions. The older go line in other makes Go read the go.mod of
# dep v1.0.0 even though the workspace selects v1.1.0.
python3 - "$work/proxy" <<'PY'
import json, pathlib, sys, zipfile

proxy = pathlib.Path(sys.argv[1])
for name, version, directives in (
    ("dep", "v1.0.0", "go 1.16\n"),
    ("dep", "v1.1.0", "go 1.21\n"),
    ("other", "v1.0.0", "go 1.16\n\nrequire example.com/dep v1.0.0\n"),
):
    module = f"example.com/{name}"
    at = proxy / module / "@v"
    at.mkdir(parents=True, exist_ok=True)
    mod = f"module {module}\n\n{directives}"
    with (at / "list").open("a") as versions:
        versions.write(f"{version}\n")
    (at / f"{version}.info").write_text(json.dumps({"Version": version, "Time": "2026-01-01T00:00:00Z"}))
    (at / f"{version}.mod").write_text(mod)
    with zipfile.ZipFile(at / f"{version}.zip", "w") as z:
        z.writestr(f"{module}@{version}/go.mod", mod)
        z.writestr(f"{module}@{version}/{name}.go", f"package {name}\n")
PY

# The real stage's drop, and its download: a bind mount and a shell script handed the command, as
# packages/daemon/docker/worker.Dockerfile runs it, with a comment inside the continuation.
DROP_RUN='RUN go work edit -dropuse=./packages/envoy/infra'
DOWNLOAD_RUN='RUN --mount=type=bind,source=retry-fetch.sh,target=/tmp/retry-fetch.sh \
    sh /tmp/retry-fetch.sh go mod download \
# Docker skips a comment inside a continued instruction: go work edit -dropuse=./a
    && echo downloaded'

# write_dockerfile <root> <drop> <between> <download>: write <root>'s fixture of the worker
# image's Dockerfile: a comment, a go-base stage whose WORKDIR is /src, and the go-modules stage
# built FROM it, as the real one is, with its COPY (the drop starts on line 7); then each of
# <drop>, <between> and <download> that is not empty, one after another.
DROP_LINE=7
write_dockerfile() {
  local part
  {
    printf '%s\n' "# A fixture of the worker image's go-modules stage. A comment is no instruction, so the check" \
      '# reads no flag here: RUN go work edit -dropuse=./a' 'FROM golang:1.21 AS go-base' 'WORKDIR /src' \
      'FROM go-base AS go-modules' 'COPY go.work go.work.sum ./'
    for part in "$2" "$3" "$4"; do
      [[ -z "$part" ]] || printf '%s\n' "$part"
    done
  } > "$1/packages/daemon/docker/worker.Dockerfile"
}

# tree <name>: create a workspace using ./a and ./packages/envoy/infra, a module that requires
# nothing, with a fixture of the worker image's Dockerfile that drops infra, and echo its root. It
# keeps a Git index, as a checkout does.
tree() {
  local root="$work/$1"
  mkdir -p "$root/.github/scripts" "$root/a" "$root/packages/envoy/infra" "$root/packages/daemon/docker"
  cp "$script_dir/check-go-work-sum.sh" "$script_dir/shell_commands.py" "$script_dir/workflow_paths.py" \
    "$root/.github/scripts/"
  printf 'go 1.21\n\nuse (\n\t./a\n\t./packages/envoy/infra\n)\n' > "$root/go.work"
  cat > "$root/a/go.mod" <<'MOD'
module example.com/a

go 1.21

require (
	example.com/dep v1.1.0
	example.com/other v1.0.0
)
MOD
  printf 'package a\n\nimport (\n\t_ "example.com/dep"\n\t_ "example.com/other"\n)\n' > "$root/a/a.go"
  printf 'module example.com/infra\n\ngo 1.21\n' > "$root/packages/envoy/infra/go.mod"
  printf 'package infra\n' > "$root/packages/envoy/infra/infra.go"
  write_dockerfile "$root" "$DROP_RUN" '' "$DOWNLOAD_RUN"
  : > "$root/go.work.sum"
  git -C "$root" init -q && git -C "$root" add -A
  echo "$root"
}

# image_tree <name>: a workspace in which only packages/envoy/infra raises dep to v1.1.0: a
# requires and imports other v1.0.0 alone, whose go.mod requires dep v1.0.0, and infra requires
# and imports dep v1.1.0. Its go.work.sum holds what a download in that workspace writes. Echoes
# its root.
image_tree() {
  local root
  root=$(tree "$1")
  printf 'module example.com/a\n\ngo 1.21\n\nrequire example.com/other v1.0.0\n' > "$root/a/go.mod"
  printf 'package a\n\nimport _ "example.com/other"\n' > "$root/a/a.go"
  printf 'module example.com/infra\n\ngo 1.21\n\nrequire example.com/dep v1.1.0\n' > "$root/packages/envoy/infra/go.mod"
  printf 'package infra\n\nimport _ "example.com/dep"\n' > "$root/packages/envoy/infra/infra.go"
  (cd "$root" && GOMODCACHE="$work/seed-cache" GOSUMDB=off go mod download all >&2)
  echo "$root"
}

# The image seed: the same download again with infra dropped from go.work, as the worker image's
# go-modules stage drops it, adds dep v1.0.0's content hash.
image_seed=$(image_tree image-seed)
image_only=$(grep '^example\.com/dep v1\.0\.0 h1:' "$image_seed/go.work.sum" || true)
check "the image seed's root workspace download writes no dep v1.0.0 content hash" "$(is "${image_only:-absent}" absent)"
(cd "$image_seed" && go work edit -dropuse=./packages/envoy/infra &&
  GOMODCACHE="$work/seed-cache" GOSUMDB=off go mod download all)
image_only=$(grep '^example\.com/dep v1\.0\.0 h1:' "$image_seed/go.work.sum" || true)
check "the image seed's download without infra writes dep v1.0.0's content hash" "$(is "${image_only:+present}" present)"
if ((FAIL > 0)); then
  summary "fixture seed"
fi

# stage_fixture <root>: track what the case wrote, as a checkout tracks it, and keep a copy of
# its go.work.sum to compare with after the check.
stage_fixture() {
  git -C "$1" add -A
  cp -- "$1/go.work.sum" "$1.committed"
}

# run_check <root>: stage the tree and run the check on a cold cache, recording output and status.
run_check() {
  stage_fixture "$1"
  status=0
  out=$(cd "$1" && TMPDIR="$work" GOMODCACHE="$1.cache" timeout 120 .github/scripts/check-go-work-sum.sh 2>&1) || status=$?
}

assert_unchanged() {
  check "go.work.sum is still the committed file, byte for byte" \
    "$(cmp -s "$1/go.work.sum" "$1.committed" && echo true || echo false)"
  check "no a/go.sum was created" "$([[ ! -e "$1/a/go.sum" ]] && echo true || echo false)"
}

# dropuse_tree <name>: a workspace using ./a, ./b and ./packages/envoy/infra, in which b raises dep
# to v1.1.0 and a alone selects v1.0.0: a requires and imports other v1.0.0, whose go.mod requires
# dep v1.0.0, and b requires and imports dep v1.1.0. Its go.work.sum holds what a download in that
# workspace writes, which is all a download without infra needs. Echoes its root.
dropuse_tree() {
  local root
  root=$(tree "$1")
  printf 'go 1.21\n\nuse (\n\t./a\n\t./b\n\t./packages/envoy/infra\n)\n' > "$root/go.work"
  printf 'module example.com/a\n\ngo 1.21\n\nrequire example.com/other v1.0.0\n' > "$root/a/go.mod"
  printf 'package a\n\nimport _ "example.com/other"\n' > "$root/a/a.go"
  mkdir "$root/b"
  printf 'module example.com/b\n\ngo 1.21\n\nrequire example.com/dep v1.1.0\n' > "$root/b/go.mod"
  printf 'package b\n\nimport _ "example.com/dep"\n' > "$root/b/b.go"
  (cd "$root" && GOMODCACHE="$work/seed-cache" GOSUMDB=off go mod download all >&2)
  echo "$root"
}

# A dropuse_tree drops infra alone; were b dropped too, the image's workspace would select dep
# v1.0.0 and need its content hash, which go.work.sum lacks.
# passes_dropping_infra_alone <root>: run the check on a dropuse_tree whose Dockerfile holds text
# that must drop nothing more, and check that it passes, dropping infra alone.
passes_dropping_infra_alone() {
  run_check "$1"
  check "exits 0 (got $status)" "$(is "$status" 0)"
  check "drops infra alone" \
    "$(contains "$out" '^no checksum is missing for the worker image: go mod download all in a copy of go\.work without packages/envoy/infra, as')"
  assert_unchanged "$1"
}

# fails_dropping_b <root>: run the check on a dropuse_tree whose Dockerfile drops b too, and check
# that it names the workspace without b and infra and the content hash that workspace needs.
fails_dropping_b() {
  run_check "$1"
  check "exits 1 (got $status)" "$(is "$status" 1)"
  check "counts one checksum missing for the worker image's workspace" \
    "$(contains "$out" '^::error file=go\.work\.sum::no committed file holds 1 of the checksums a download in the worker image'"'"'s workspace needs')"
  check "names the workspace without b and infra" \
    "$(contains "$out" 'That workspace is go\.work without b and packages/envoy/infra, as the go-modules stage of packages/daemon/docker/worker\.Dockerfile edits it\.')"
  check "says how to write the line, with both flags" \
    "$(contains "$out" 'run `go work edit -dropuse=\./packages/envoy/infra -dropuse=\./b`, then `go mod download all`')"
  check "names dep v1.0.0's content hash verbatim" "$(grep -Fxq -- "  $image_only" <<< "$out" && echo true || echo false)"
  check "finds no checksum missing for the root workspace" \
    "$(is "$(contains "$out" '^::error file=go\.work\.sum::no committed file holds [0-9]* of the checksums a download in the root workspace needs')" false)"
  assert_unchanged "$1"
}

echo "case 14: a second -dropuse, on a continued RUN before the download, drops b too"
root=$(dropuse_tree second-drop)
# The flag is on a line of its own, below `go work edit`, so only a reading that joins the
# instruction's continued lines finds it.
write_dockerfile "$root" "$DROP_RUN" $'RUN echo the second edit \\\n    && go work edit \\\n    -dropuse=./b' "$DOWNLOAD_RUN"
fails_dropping_b "$root"

echo "case 20: a blank line inside the drop's continuation does not end it, as in Docker"
root=$(dropuse_tree blank-continuation)
write_dockerfile "$root" $'RUN go work edit -dropuse=./packages/envoy/infra \\\n\n    -dropuse=./b' '' "$DOWNLOAD_RUN"
fails_dropping_b "$root"

echo "case 22: a go work edit -dropuse=./b that writes no go.work drops nothing"
n=0
for form in '-print -dropuse=./b' '-json -dropuse=./b' '-print=true -dropuse=./b' '--json -dropuse=./b' \
  '-dropuse=./b -json=T'; do
  n=$((n + 1))
  root=$(dropuse_tree "no-write-$n")
  write_dockerfile "$root" "$DROP_RUN" "RUN go work edit $form" "$DOWNLOAD_RUN"
  echo "  go work edit $form"
  passes_dropping_infra_alone "$root"
done

# refused_at <root> <line> <message>: run the check on <root> and check that it fails, naming the
# Dockerfile's <line> and <message>, a basic regular expression.
refused_at() {
  run_check "$1"
  check "exits 1 (got $status)" "$(is "$status" 1)"
  check "names the Dockerfile's line $2" \
    "$(contains "$out" "^::error file=packages/daemon/docker/worker\.Dockerfile,line=$2::$3")"
  assert_unchanged "$1"
}

echo "case 30: -print or -json given false writes go.work, so its -dropuse=./b drops b"
n=0
for form in '-dropuse=./b -print=false' '-dropuse=./b -json=false' '--print=0 -dropuse=./b'; do
  n=$((n + 1))
  root=$(dropuse_tree "false-output-$n")
  write_dockerfile "$root" "$DROP_RUN" "RUN go work edit $form" "$DOWNLOAD_RUN"
  echo "  go work edit $form"
  fails_dropping_b "$root"
done

echo "case 31: a boolean flag given a value strconv.ParseBool does not read is refused"
root=$(dropuse_tree bad-bool)
write_dockerfile "$root" "$DROP_RUN" 'RUN go work edit -dropuse=./b -print=maybe' "$DOWNLOAD_RUN"
refused_at "$root" $((DROP_LINE + 1)) 'go work edit -print=maybe, in this RUN of stage go-modules, gives -print a value'

echo "case 32: the stage's go.work named as the file, against its WORKDIR /src, drops b"
n=0
for file in ./go.work /src/go.work ../src/go.work; do
  n=$((n + 1))
  root=$(dropuse_tree "workspace-file-$n")
  write_dockerfile "$root" "$DROP_RUN" "RUN go work edit -dropuse=./b $file" "$DOWNLOAD_RUN"
  echo "  go work edit -dropuse=./b $file"
  fails_dropping_b "$root"
done

echo "case 33: any other file is refused"
echo "  go work edit -dropuse=./b go.work extra"
root=$(dropuse_tree two-files)
write_dockerfile "$root" "$DROP_RUN" 'RUN go work edit -dropuse=./b go.work extra' "$DOWNLOAD_RUN"
refused_at "$root" $((DROP_LINE + 1)) 'go work edit, in this RUN of stage go-modules, is given 2 files (go\.work extra)'

echo "case 35: an exec-form RUN is read, also an interpreter's -c script in it"
n=0
for array in '["go", "work", "edit", "-dropuse=./b"]' '["sh", "-c", "go work edit -dropuse=./b"]'; do
  n=$((n + 1))
  root=$(dropuse_tree "exec-form-$n")
  write_dockerfile "$root" "$DROP_RUN" "RUN $array" "$DOWNLOAD_RUN"
  echo "  RUN $array"
  fails_dropping_b "$root"
done

summary "check-go-work-sum.sh and the checkout's unchanged sum files"
