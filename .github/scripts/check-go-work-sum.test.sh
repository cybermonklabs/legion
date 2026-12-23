#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+w "$work" 2> /dev/null; rm -rf -- "$work"' EXIT

export GOPROXY="file://$work/proxy" GOTOOLCHAIN=local GOFLAGS=-modcacherw GOWORK='' GOENV=off GONOSUMDB='' GOPRIVATE=''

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

DROP_RUN='RUN go work edit -dropuse=./packages/envoy/infra'
DOWNLOAD_RUN='RUN --mount=type=bind,source=retry-fetch.sh,target=/tmp/retry-fetch.sh \
    sh /tmp/retry-fetch.sh go mod download \
# Docker skips a comment inside a continued instruction: go work edit -dropuse=./a
    && echo downloaded'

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

seed=$(tree seed)
(cd "$seed" && GOMODCACHE="$work/seed-cache" GOSUMDB=off go mod download all)
selected=$(grep '^example\.com/dep v1\.1\.0 h1:' "$seed/go.work.sum" || true)
unselected=$(grep '^example\.com/dep v1\.0\.0/go\.mod h1:' "$seed/go.work.sum" || true)
check "the seed has the selected dep content hash" "$(is "${selected:+present}" present)"
check "the seed has the unselected dep go.mod hash" "$(is "${unselected:+present}" present)"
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

stage_fixture() {
  git -C "$1" add -A
  cp -- "$1/go.work.sum" "$1.committed"
}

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

echo "case 1: every hash the workspace needs is committed"
root=$(tree complete)
cp "$seed/go.work.sum" "$root/go.work.sum"
run_check "$root"
check "exits 0 (got $status)" "$(is "$status" 0)"
check "prints the four success lines" \
  "$(is "$out" 'no checksum is missing: go mod download all in a copy of the root workspace added nothing to go.work.sum
no checksum is missing for the worker image: go mod download all in a copy of go.work without packages/envoy/infra, as the image'"'"'s go-modules stage builds it, added nothing to go.work.sum
each go.mod holds the workspace resolution: go work sync in the copy changed no go.mod
no used module commits a go.sum, so no module was tidied with no workspace')"
assert_unchanged "$root"

echo "case 2: a selected module's content hash is missing"
root=$(tree missing-content)
grep -Fxv -- "$selected" "$seed/go.work.sum" > "$root/go.work.sum"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "counts one missing checksum" \
  "$(contains "$out" '^::error file=go\.work\.sum::no committed file holds 1 of the checksums a download in the root workspace needs')"
check "names the selected content hash verbatim, once" "$(is "$(grep -Fxc -- "  $selected" <<< "$out" || true)" 1)"
check "names it for the root workspace alone" \
  "$(is "$(contains "$out" '^::error file=go\.work\.sum::no committed file holds [0-9]* of the checksums a download in the worker image'"'"'s workspace needs')" false)"
assert_unchanged "$root"

echo "case 3: an unselected version's go.mod hash is missing"
root=$(tree missing-unselected)
grep -Fxv -- "$unselected" "$seed/go.work.sum" > "$root/go.work.sum"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "names the unselected go.mod hash verbatim" "$(grep -Fxq -- "  $unselected" <<< "$out" && echo true || echo false)"
assert_unchanged "$root"

echo "case 4: a hash is held only in a go.sum outside the use list"
root=$(tree outside-use)
grep -Fxv -- "$selected" "$seed/go.work.sum" > "$root/go.work.sum"
mkdir "$root/b"
printf 'module example.com/b\n\ngo 1.21\n\nrequire example.com/dep v1.1.0\n' > "$root/b/go.mod"
printf '%s\n' "$selected" > "$root/b/go.sum"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "names the hash held only outside the workspace" "$(grep -Fxq -- "  $selected" <<< "$out" && echo true || echo false)"
assert_unchanged "$root"

echo "case 5: SIGKILL while Go writes a checksum leaves the checkout unchanged"
root=$(tree killed)
cp "$seed/go.work.sum" "$root/go.work.sum"
stage_fixture "$root"
mkdir -p "$work/stand-in/bin" "$work/stand-in-root/bin"
cat > "$work/stand-in/bin/go" <<SH
#!/usr/bin/env bash
[ "\$*" = "env GOROOT" ] && { echo "$work/stand-in-root"; exit 0; }
exit 2
SH
cat > "$work/stand-in-root/bin/go" <<'SH'
#!/usr/bin/env bash
set -e
case "$1 $2" in
  'work edit') echo '{"Go":"1.21","Use":[{"DiskPath":"./a"},{"DiskPath":"./packages/envoy/infra"}]}' ;;
  'mod download')
    echo 'example.com/planted v1.0.0 h1:unverified=' >> ./go.work.sum
    touch "$STAND_IN_WROTE"
    exec sleep 60
    ;;
  *) exit 2 ;;
esac
SH
chmod +x "$work/stand-in/bin/go" "$work/stand-in-root/bin/go"
set -m
(cd "$root" && export PATH="$work/stand-in/bin:$PATH" STAND_IN_WROTE="$work/killed.wrote" TMPDIR="$work" &&
  exec .github/scripts/check-go-work-sum.sh > /dev/null 2>&1) &
pid=$!
set +m
limit=${TEST_TIMEOUT:-120}
until [[ -e "$work/killed.wrote" ]] || ((SECONDS >= limit)) || ! kill -0 "$pid" 2> /dev/null; do
  sleep 0.1
done
check "the stand-in wrote a checksum before SIGKILL" "$([[ -e "$work/killed.wrote" ]] && echo true || echo false)"
kill -KILL -- "-$pid" 2> /dev/null || true
status=0
wait "$pid" 2> /dev/null || status=$?
check "the check ends on SIGKILL" "$(is "$status" 137)"
assert_unchanged "$root"

behind_tree() {
  local root
  root=$(tree "$1")
  cp "$seed/go.work.sum" "$root/go.work.sum"
  printf 'go 1.21\n\nuse (\n\t./a\n\t./b\n\t./packages/envoy/infra\n)\n' > "$root/go.work"
  mkdir "$root/b"
  printf 'module example.com/b\n\ngo 1.21\n\nrequire example.com/dep v1.0.0\n' > "$root/b/go.mod"
  printf 'package b\n\nimport _ "example.com/dep"\n' > "$root/b/b.go"
  cp "$root/b/go.mod" "$root.b.go.mod"
  echo "$root"
}

echo "case 6: a module's go.mod requires a version below the one the workspace resolves"
root=$(behind_tree behind)
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "names b/go.mod" \
  "$(contains "$out" '^::error file=b/go\.mod::go work sync in a copy of the root workspace changed this go\.mod, so it does not hold the versions the workspace resolves\.')"
check "shows the requirement the sync raised" \
  "$(grep -Fxq -- '  -require example.com/dep v1.0.0' <<< "$out" && grep -Fxq -- '  +require example.com/dep v1.1.0' <<< "$out" && echo true || echo false)"
check "names no other go.mod" "$(is "$(contains "$out" '^::error file=a/go\.mod')" false)"
check "finds no checksum missing" "$(is "$(contains "$out" '^::error file=go\.work\.sum')" false)"
check "b/go.mod is still the committed file, byte for byte" \
  "$(cmp -s "$root/b/go.mod" "$root.b.go.mod" && echo true || echo false)"
check "no b/go.sum was created" "$([[ ! -e "$root/b/go.sum" ]] && echo true || echo false)"
assert_unchanged "$root"

echo "case 7: the caller's GOCACHE is read-only"
root=$(behind_tree read-only-cache)
cache="$work/gocache-read-only"
mkdir "$cache"
for i in $(seq 0 255); do mkdir "$(printf '%s/%02x' "$cache" "$i")"; done
chmod -R a-w "$cache"
GOCACHE="$cache" run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "names b/go.mod" "$(contains "$out" '^::error file=b/go\.mod::go work sync in a copy')"
check "shows the requirement the sync raised" \
  "$(grep -Fxq -- '  +require example.com/dep v1.1.0' <<< "$out" && echo true || echo false)"
assert_unchanged "$root"

standalone_tree() {
  local root
  root=$(tree "$1")
  cp "$seed/go.work.sum" "$root/go.work.sum"
  printf 'go 1.21\n\nuse (\n\t./a\n\t./b\n\t./packages/envoy/infra\n)\n' > "$root/go.work"
  mkdir "$root/b"
  printf 'module example.com/b\n\ngo 1.21\n\nrequire example.com/dep v1.1.0\n' > "$root/b/go.mod"
  printf 'package b\n\nimport _ "example.com/dep"\n' > "$root/b/b.go"
  (cd "$root/b" && GOWORK=off GOMODCACHE="$work/seed-cache" GOSUMDB=off go mod tidy)
  cp "$root/b/go.sum" "$root.b.go.sum"
  echo "$root"
}

echo "case 8: a used module's go.sum is tidy with no workspace"
root=$(standalone_tree standalone)
run_check "$root"
check "exits 0 (got $status)" "$(is "$status" 0)"
check "counts the one module that commits a go.sum" \
  "$(contains "$out" '^each used module that commits a go\.sum, 1 of them, is tidy with no workspace')"
assert_unchanged "$root"

echo "case 9: a used module's go.sum lacks a go.mod hash that go.work.sum holds"
root=$(standalone_tree standalone-missing)
dep_mod=$(grep '^example\.com/dep v1\.1\.0/go\.mod h1:' "$root/b/go.sum" || true)
check "the tidied go.sum has the dep go.mod hash" "$(is "${dep_mod:+present}" present)"
check "go.work.sum holds the same hash" "$(grep -Fxq -- "$dep_mod" "$root/go.work.sum" && echo true || echo false)"
grep -Fxv -- "$dep_mod" "$root.b.go.sum" > "$root/b/go.sum"
cp "$root/b/go.sum" "$root.b.go.sum"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "names b/go.sum" \
  "$(contains "$out" '^::error file=b/go\.sum::go mod tidy with no workspace would change this module'"'"'s go\.mod or go\.sum')"
check "shows the go.mod hash tidy adds" "$(grep -Fxq -- "  +$dep_mod" <<< "$out" && echo true || echo false)"
check "finds no checksum missing from go.work.sum" "$(is "$(contains "$out" '^::error file=go\.work\.sum')" false)"
check "b/go.sum is still the committed file, byte for byte" \
  "$(cmp -s "$root/b/go.sum" "$root.b.go.sum" && echo true || echo false)"
assert_unchanged "$root"

echo "case 10: the worker image's workspace needs a content hash the root workspace does not"
root=$(image_tree image-missing)
check "go.work.sum lacks dep v1.0.0's content hash" \
  "$(grep -Fxq -- "$image_only" "$root/go.work.sum" && echo false || echo true)"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "counts one checksum missing for the worker image's workspace" \
  "$(contains "$out" '^::error file=go\.work\.sum::no committed file holds 1 of the checksums a download in the worker image'"'"'s workspace needs')"
check "names dep v1.0.0's content hash verbatim" "$(grep -Fxq -- "  $image_only" <<< "$out" && echo true || echo false)"
check "says how to write it" \
  "$(contains "$out" 'run `go work edit -dropuse=\./packages/envoy/infra`, then `go mod download all`, then `git checkout go\.work`')"
check "finds no checksum missing for the root workspace" \
  "$(is "$(contains "$out" '^::error file=go\.work\.sum::no committed file holds [0-9]* of the checksums a download in the root workspace needs')" false)"
assert_unchanged "$root"

echo "case 11: go.work.sum holds the content hash the worker image's workspace needs"
root=$(image_tree image-complete)
cp "$image_seed/go.work.sum" "$root/go.work.sum"
run_check "$root"
check "exits 0 (got $status)" "$(is "$status" 0)"
check "prints the worker image's success line" \
  "$(contains "$out" '^no checksum is missing for the worker image: go mod download all in a copy of go\.work without packages/envoy/infra')"
assert_unchanged "$root"

echo "case 12: the Dockerfile drops packages/envoy/infra, which go.work does not use"
root=$(tree no-infra)
cp "$seed/go.work.sum" "$root/go.work.sum"
printf 'go 1.21\n\nuse ./a\n' > "$root/go.work"
drop_line=$(grep -n '^RUN go work edit' "$root/packages/daemon/docker/worker.Dockerfile" | cut -d: -f1)
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "names the Dockerfile's line $drop_line and the flag that drops nothing" \
  "$(contains "$out" "^::error file=packages/daemon/docker/worker\.Dockerfile,line=$drop_line::go work edit -dropuse=\./packages/envoy/infra, in the worker image's go-modules stage, drops no module from go\.work")"
assert_unchanged "$root"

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

echo "case 13: the real stage's shape, one -dropuse of packages/envoy/infra, passes"
root=$(dropuse_tree one-drop)
run_check "$root"
check "exits 0 (got $status)" "$(is "$status" 0)"
check "prints the worker image's success line, which names infra alone" \
  "$(contains "$out" '^no checksum is missing for the worker image: go mod download all in a copy of go\.work without packages/envoy/infra, as')"
assert_unchanged "$root"

passes_dropping_infra_alone() {
  run_check "$1"
  check "exits 0 (got $status)" "$(is "$status" 0)"
  check "drops infra alone" \
    "$(contains "$out" '^no checksum is missing for the worker image: go mod download all in a copy of go\.work without packages/envoy/infra, as')"
  assert_unchanged "$1"
}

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
write_dockerfile "$root" "$DROP_RUN" $'RUN echo the second edit \\\n    && go work edit \\\n    -dropuse=./b' "$DOWNLOAD_RUN"
fails_dropping_b "$root"

echo "case 15: the go-modules stage has no -dropuse"
root=$(tree no-drop)
cp "$seed/go.work.sum" "$root/go.work.sum"
write_dockerfile "$root" '' '' "$DOWNLOAD_RUN"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "names the Dockerfile" \
  "$(contains "$out" '^::error file=packages/daemon/docker/worker\.Dockerfile::no `go work edit` in a RUN of this Dockerfile'"'"'s go-modules stage drops a module with -dropuse before its go mod download')"
assert_unchanged "$root"

echo "case 16: RUN echo go work edit -dropuse=./b before the download drops nothing"
root=$(dropuse_tree echo-drop)
write_dockerfile "$root" "$DROP_RUN" 'RUN echo go work edit -dropuse=./b' "$DOWNLOAD_RUN"
passes_dropping_infra_alone "$root"

echo "case 17: a LABEL before the download that holds the text drops nothing"
root=$(dropuse_tree label-drop)
write_dockerfile "$root" "$DROP_RUN" 'LABEL note="go work edit -dropuse=./b"' "$DOWNLOAD_RUN"
passes_dropping_infra_alone "$root"

echo "case 18: a go work edit -dropuse=./b in another stage drops nothing from go-modules"
echo "  in a later stage"
root=$(dropuse_tree later-stage-drop)
write_dockerfile "$root" "$DROP_RUN" '' "$DOWNLOAD_RUN"$'\nFROM go-modules AS go-source\nRUN go work edit -dropuse=./b'
passes_dropping_infra_alone "$root"
echo "  in an earlier stage"
root=$(dropuse_tree earlier-stage-drop)
{
  printf '%s\n' 'FROM golang:1.21 AS go-prep' 'COPY go.work ./' 'RUN go work edit -dropuse=./b'
  cat "$root/packages/daemon/docker/worker.Dockerfile"
} > "$root/Dockerfile.edited"
mv "$root/Dockerfile.edited" "$root/packages/daemon/docker/worker.Dockerfile"
passes_dropping_infra_alone "$root"

echo "case 19: a go work edit -dropuse=./b after the download, in the go-modules stage, drops nothing"
root=$(dropuse_tree after-download-drop)
write_dockerfile "$root" "$DROP_RUN" '' "$DOWNLOAD_RUN"$'\nRUN go work edit -dropuse=./b'
passes_dropping_infra_alone "$root"

echo "case 20: a blank line inside the drop's continuation does not end it, as in Docker"
root=$(dropuse_tree blank-continuation)
write_dockerfile "$root" $'RUN go work edit -dropuse=./packages/envoy/infra \\\n\n    -dropuse=./b' '' "$DOWNLOAD_RUN"
fails_dropping_b "$root"

echo "case 21: a go work edit of the go-modules stage that changes go.work with another flag"
n=0
for flag in '-use=./b' '-use ./b' '-replace=example.com/dep=example.com/dep@v1.0.0' \
  '-dropreplace=example.com/dep' '-go=1.22' '-toolchain=go1.22.0'; do
  n=$((n + 1))
  root=$(dropuse_tree "other-flag-$n")
  write_dockerfile "$root" "RUN go work edit -dropuse=./packages/envoy/infra $flag" '' "$DOWNLOAD_RUN"
  run_check "$root"
  check "$flag: exits 1 (got $status)" "$(is "$status" 1)"
  check "$flag: names the Dockerfile's line $DROP_LINE and ${flag%%[= ]*}" \
    "$(contains "$out" "^::error file=packages/daemon/docker/worker\.Dockerfile,line=$DROP_LINE::go work edit ${flag%%[= ]*}, in this RUN of stage go-modules, changes go\.work")"
  assert_unchanged "$root"
done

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

echo "case 23: no stage is named go-modules"
root=$(dropuse_tree no-stage)
sed -i 's/ AS go-modules$/ AS go-mods/' "$root/packages/daemon/docker/worker.Dockerfile"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "names the Dockerfile and the stage" \
  "$(contains "$out" '^::error file=packages/daemon/docker/worker\.Dockerfile::no stage of this Dockerfile is named go-modules')"
assert_unchanged "$root"

echo "case 24: the go-modules stage runs no go mod download"
root=$(dropuse_tree no-download)
write_dockerfile "$root" "$DROP_RUN" 'RUN echo go mod download' ''
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "names the Dockerfile and the stage" \
  "$(contains "$out" '^::error file=packages/daemon/docker/worker\.Dockerfile::no RUN of stage go-modules runs go mod download')"
assert_unchanged "$root"

echo "case 25: a RUN of the go-modules stage holds a heredoc"
root=$(dropuse_tree heredoc)
write_dockerfile "$root" "$DROP_RUN" $'RUN <<EOF\ngo work edit -dropuse=./b\nEOF' "$DOWNLOAD_RUN"
heredoc_line=$(grep -n '^RUN <<EOF' "$root/packages/daemon/docker/worker.Dockerfile" | cut -d: -f1)
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "names the Dockerfile's line $heredoc_line" \
  "$(contains "$out" "^::error file=packages/daemon/docker/worker\.Dockerfile,line=$heredoc_line::this RUN of stage go-modules holds a heredoc")"
assert_unchanged "$root"

refused_at() {
  run_check "$1"
  check "exits 1 (got $status)" "$(is "$status" 1)"
  check "names the Dockerfile's line $2" \
    "$(contains "$out" "^::error file=packages/daemon/docker/worker\.Dockerfile,line=$2::$3")"
  assert_unchanged "$1"
}

echo "case 26: a script other than the retry wrapper, before the download, is refused"
echo "  /tmp/noop.sh handed go work edit -dropuse=./b"
root=$(dropuse_tree script-edit)
write_dockerfile "$root" "$DROP_RUN" 'RUN /tmp/noop.sh go work edit -dropuse=./b' "$DOWNLOAD_RUN"
refused_at "$root" $((DROP_LINE + 1)) 'this RUN of stage go-modules runs the script /tmp/noop\.sh'
echo "  sh ./setup.sh, handed nothing"
root=$(dropuse_tree script-alone)
write_dockerfile "$root" "$DROP_RUN" 'RUN sh ./setup.sh' "$DOWNLOAD_RUN"
refused_at "$root" $((DROP_LINE + 1)) 'this RUN of stage go-modules runs the script \./setup\.sh'

echo "case 27: a script other than the retry wrapper handed go mod download, before a real drop, is refused"
root=$(dropuse_tree script-download)
write_dockerfile "$root" "$DROP_RUN" $'RUN /tmp/noop.sh go mod download\nRUN go work edit -dropuse=./b' "$DOWNLOAD_RUN"
refused_at "$root" $((DROP_LINE + 1)) 'this RUN of stage go-modules runs the script /tmp/noop\.sh'

echo "case 28: the retry wrapper handed anything but go mod download is refused"
root=$(dropuse_tree wrapper-edit)
write_dockerfile "$root" "$DROP_RUN" 'RUN sh /tmp/retry-fetch.sh go work edit -dropuse=./b' "$DOWNLOAD_RUN"
refused_at "$root" $((DROP_LINE + 1)) '/tmp/retry-fetch\.sh, in this RUN of stage go-modules, runs `go work edit -dropuse=\./b`'

echo "case 29: another program handed a go command is refused"
root=$(dropuse_tree handed-edit)
write_dockerfile "$root" "$DROP_RUN" 'RUN timeout 60 go work edit -dropuse=./b' "$DOWNLOAD_RUN"
refused_at "$root" $((DROP_LINE + 1)) 'this RUN of stage go-modules hands a go command to timeout'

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
n=0
for file in other.work /go.work; do
  n=$((n + 1))
  root=$(dropuse_tree "other-file-$n")
  write_dockerfile "$root" "$DROP_RUN" "RUN go work edit -dropuse=./b $file" "$DOWNLOAD_RUN"
  echo "  go work edit -dropuse=./b $file"
  refused_at "$root" $((DROP_LINE + 1)) "go work edit, in this RUN of stage go-modules, edits $file, which is not the stage's go\.work (/src/go\.work"
done
echo "  go work edit -dropuse=./b go.work extra"
root=$(dropuse_tree two-files)
write_dockerfile "$root" "$DROP_RUN" 'RUN go work edit -dropuse=./b go.work extra' "$DOWNLOAD_RUN"
refused_at "$root" $((DROP_LINE + 1)) 'go work edit, in this RUN of stage go-modules, is given 2 files (go\.work extra)'

echo "case 34: a go work subcommand other than edit is refused"
n=0
for form in 'use ./b' 'use -r ./b' 'sync'; do
  n=$((n + 1))
  root=$(dropuse_tree "work-subcommand-$n")
  write_dockerfile "$root" "$DROP_RUN" "RUN go work $form" "$DOWNLOAD_RUN"
  echo "  go work $form"
  refused_at "$root" $((DROP_LINE + 1)) "go work ${form%% *}, in this RUN of stage go-modules, changes the workspace"
done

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
