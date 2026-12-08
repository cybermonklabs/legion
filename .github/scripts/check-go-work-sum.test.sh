#!/usr/bin/env bash
# Tests for check-go-work-sum.sh over fixture trees. Each tree holds a root workspace using ./a
# and workspaces of their own at packages/envoy and tools, as the repository does. A file proxy
# serves their requirements, so no case reaches the network. Each download uses GOTOOLCHAIN=local.
# Each check starts on a cold module cache, which its three workspaces share.
#
# Complete sums pass, whether a used module's go.sum or its workspace holds the hash.
# Missing hashes are named for each workspace without stopping checks of the others.
# Every case checks that the checkout's sum files stay unchanged, including when tools/go.work.sum
# is absent. The last case kills the check with SIGKILL while a stand-in Go writes to the copy.
#
# Run from anywhere: .github/scripts/check-go-work-sum.test.sh
# CI runs it in ci.yaml's test job.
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

# tree <name>: create a root workspace using ./a and workspaces of their own at packages/envoy
# and tools, and echo the root. It keeps a Git index, as a checkout does, so the Verification
# document's negative control can run these cases over the script at b836532eab4f, which read
# the tracked go.sum files with `git ls-files`.
tree() {
  local root="$work/$1"
  mkdir -p "$root/.github/scripts" "$root/a" "$root/packages/envoy" "$root/tools"
  cp "$script_dir/check-go-work-sum.sh" "$root/.github/scripts/"
  printf 'go 1.21\n\nuse ./a\n' > "$root/go.work"
  cat > "$root/a/go.mod" <<'MOD'
module example.com/a

go 1.21

require (
	example.com/dep v1.1.0
	example.com/other v1.0.0
)
MOD
  printf 'package a\n\nimport (\n\t_ "example.com/dep"\n\t_ "example.com/other"\n)\n' > "$root/a/a.go"
  printf 'go 1.21\n\nuse .\n' > "$root/packages/envoy/go.work"
  printf 'module example.com/envoy\n\ngo 1.21\n\nrequire example.com/dep v1.1.0\n' > "$root/packages/envoy/go.mod"
  printf 'package envoy\n\nimport _ "example.com/dep"\n' > "$root/packages/envoy/envoy.go"
  : > "$root/go.work.sum"
  : > "$root/packages/envoy/go.work.sum"
  printf 'go 1.21\n\nuse .\n' > "$root/tools/go.work"
  printf 'module example.com/tools\n\ngo 1.21\n' > "$root/tools/go.mod"
  : > "$root/tools/go.sum"
  : > "$root/tools/go.work.sum"
  git -C "$root" init -q && git -C "$root" add -A
  echo "$root"
}

seed=$(tree seed)
(cd "$seed" && GOMODCACHE="$work/seed-cache" GOSUMDB=off go mod download all)
(cd "$seed/packages/envoy" && GOMODCACHE="$work/seed-cache" GOSUMDB=off go mod download all)
selected=$(grep '^example\.com/dep v1\.1\.0 h1:' "$seed/go.work.sum" || true)
unselected=$(grep '^example\.com/dep v1\.0\.0/go\.mod h1:' "$seed/go.work.sum" || true)
envoy_selected=$(grep '^example\.com/dep v1\.1\.0 h1:' "$seed/packages/envoy/go.work.sum" || true)
check "the seed has the selected dep content hash" "$(is "${selected:+present}" present)"
check "the seed has the unselected dep go.mod hash" "$(is "${unselected:+present}" present)"
check "the seed's packages/envoy has the selected dep content hash" "$(is "${envoy_selected:+present}" present)"
if ((FAIL > 0)); then
  summary "fixture seed"
fi

# stage_fixture <root>: track what the case wrote, as a checkout tracks it, and keep a copy of
# each workspace's go.work.sum to compare with after the check.
stage_fixture() {
  git -C "$1" add -A
  cp -- "$1/go.work.sum" "$1.committed"
  cp -- "$1/packages/envoy/go.work.sum" "$1.envoy.committed"
  cp -- "$1/tools/go.sum" "$1.tools.committed"
  if [[ -e "$1/tools/go.work.sum" ]]; then
    cp -- "$1/tools/go.work.sum" "$1.tools-work.committed"
  fi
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
  check "packages/envoy/go.work.sum is still the committed file, byte for byte" \
    "$(cmp -s "$1/packages/envoy/go.work.sum" "$1.envoy.committed" && echo true || echo false)"
  check "no a/go.sum was created" "$([[ ! -e "$1/a/go.sum" ]] && echo true || echo false)"
  check "no packages/envoy/go.sum was created" "$([[ ! -e "$1/packages/envoy/go.sum" ]] && echo true || echo false)"
  check "tools/go.sum is still the committed file, byte for byte" \
    "$(cmp -s "$1/tools/go.sum" "$1.tools.committed" && echo true || echo false)"
  if [[ -e "$1.tools-work.committed" ]]; then
    check "tools/go.work.sum is still the committed file, byte for byte" \
      "$(cmp -s "$1/tools/go.work.sum" "$1.tools-work.committed" && echo true || echo false)"
  else
    check "no tools/go.work.sum was created" "$([[ ! -e "$1/tools/go.work.sum" ]] && echo true || echo false)"
  fi
}

# repair_set <file>: read only the checksum lines under that file's repair label.
# Identical hashes in another workspace's output cannot satisfy a file's assertion.
repair_set() {
  local line reading=false
  while IFS= read -r line; do
    if [[ "$line" = "$1:" ]]; then
      reading=true
    elif [[ "$reading" = true && "$line" = '  '* ]]; then
      printf '%s\n' "${line#  }"
    else
      reading=false
    fi
  done <<< "$out"
}

echo "case 1: every hash each workspace needs is committed"
root=$(tree complete)
cp "$seed/go.work.sum" "$root/go.work.sum"
cp "$seed/packages/envoy/go.work.sum" "$root/packages/envoy/go.work.sum"
run_check "$root"
check "exits 0 (got $status)" "$(is "$status" 0)"
assert_unchanged "$root"

echo "case 2: a selected module's content hash is missing"
root=$(tree missing-content)
grep -Fxv -- "$selected" "$seed/go.work.sum" > "$root/go.work.sum"
cp "$seed/packages/envoy/go.work.sum" "$root/packages/envoy/go.work.sum"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "annotates the root workspace's sum file" \
  "$(contains "$out" '^::error file=go\.work\.sum::')"
check "the root repair set contains exactly the selected content hash" "$(is "$(repair_set go.work.sum)" "$selected")"
assert_unchanged "$root"

echo "case 3: an unselected version's go.mod hash is missing"
root=$(tree missing-unselected)
grep -Fxv -- "$unselected" "$seed/go.work.sum" > "$root/go.work.sum"
cp "$seed/packages/envoy/go.work.sum" "$root/packages/envoy/go.work.sum"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "the root repair set contains exactly the unselected go.mod hash" "$(is "$(repair_set go.work.sum)" "$unselected")"
assert_unchanged "$root"

echo "case 4: a hash is held only in a go.sum outside the use list"
root=$(tree outside-use)
grep -Fxv -- "$selected" "$seed/go.work.sum" > "$root/go.work.sum"
cp "$seed/packages/envoy/go.work.sum" "$root/packages/envoy/go.work.sum"
mkdir "$root/b"
printf 'module example.com/b\n\ngo 1.21\n\nrequire example.com/dep v1.1.0\n' > "$root/b/go.mod"
printf '%s\n' "$selected" > "$root/b/go.sum"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "the root repair set contains exactly the hash held outside the workspace" "$(is "$(repair_set go.work.sum)" "$selected")"
assert_unchanged "$root"

echo "case 5: the workspace of packages/envoy lacks a selected module's content hash"
root=$(tree missing-envoy-content)
cp "$seed/go.work.sum" "$root/go.work.sum"
grep -Fxv -- "$envoy_selected" "$seed/packages/envoy/go.work.sum" > "$root/packages/envoy/go.work.sum"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "annotates the workspace sum file of packages/envoy" \
  "$(contains "$out" '^::error file=packages/envoy/go\.work\.sum::')"
check "the envoy repair set contains exactly its missing content hash" "$(is "$(repair_set packages/envoy/go.work.sum)" "$envoy_selected")"
assert_unchanged "$root"

echo "case 6: the tools module's go.sum holds all its hashes, with no go.work.sum"
root=$(tree complete-tools)
cp "$seed/go.work.sum" "$root/go.work.sum"
cp "$seed/packages/envoy/go.work.sum" "$root/packages/envoy/go.work.sum"
printf '\nrequire example.com/dep v1.1.0\n' >> "$root/tools/go.mod"
cp "$seed/packages/envoy/go.work.sum" "$root/tools/go.sum"
rm -- "$root/tools/go.work.sum"
run_check "$root"
check "exits 0 (got $status)" "$(is "$status" 0)"
assert_unchanged "$root"

echo "case 7: missing root, envoy and tools hashes are all reported"
root=$(tree missing-all-content)
grep -Fxv -- "$selected" "$seed/go.work.sum" > "$root/go.work.sum"
grep -Fxv -- "$envoy_selected" "$seed/packages/envoy/go.work.sum" > "$root/packages/envoy/go.work.sum"
printf '\nrequire example.com/dep v1.1.0\n' >> "$root/tools/go.mod"
grep -Fxv -- "$envoy_selected" "$seed/packages/envoy/go.work.sum" > "$root/tools/go.sum"
run_check "$root"
check "exits 1 (got $status)" "$(is "$status" 1)"
check "annotates the root workspace's sum file" \
  "$(contains "$out" '^::error file=go\.work\.sum::')"
check "the root repair set contains exactly its missing content hash" \
  "$(is "$(repair_set go.work.sum)" "$selected")"
check "annotates envoy after the root workspace fails" \
  "$(contains "$out" '^::error file=packages/envoy/go\.work\.sum::')"
check "the envoy repair set contains exactly its missing content hash" \
  "$(is "$(repair_set packages/envoy/go.work.sum)" "$envoy_selected")"
check "annotates tools after the root and envoy workspaces fail" \
  "$(contains "$out" '^::error file=tools/go\.work\.sum::')"
check "the tools repair set contains exactly its missing content hash" \
  "$(is "$(repair_set tools/go.work.sum)" "$envoy_selected")"
assert_unchanged "$root"

echo "case 8: tools/go.work.sum alone holds all the tools workspace's hashes"
root=$(tree complete-tools-work)
cp "$seed/go.work.sum" "$root/go.work.sum"
cp "$seed/packages/envoy/go.work.sum" "$root/packages/envoy/go.work.sum"
printf '\nrequire example.com/dep v1.1.0\n' >> "$root/tools/go.mod"
cp "$seed/packages/envoy/go.work.sum" "$root/tools/go.work.sum"
run_check "$root"
check "exits 0 (got $status)" "$(is "$status" 0)"
assert_unchanged "$root"

echo "case 9: SIGKILL while Go writes a checksum leaves the checkout unchanged"
root=$(tree killed)
cp "$seed/go.work.sum" "$root/go.work.sum"
cp "$seed/packages/envoy/go.work.sum" "$root/packages/envoy/go.work.sum"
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
  'work edit') echo '{"Go":"1.21","Use":[{"DiskPath":"./a"}]}' ;;
  'mod download')
    echo 'example.com/planted v1.0.0 h1:unverified=' >> ./go.work.sum
    touch "$STAND_IN_WROTE"
    exec sleep 60
    ;;
  *) exit 2 ;;
esac
SH
chmod +x "$work/stand-in/bin/go" "$work/stand-in-root/bin/go"
# Give the check its own process group so SIGKILL stops both it and the stand-in Go.
set -m
(cd "$root" && export PATH="$work/stand-in/bin:$PATH" STAND_IN_WROTE="$work/killed.wrote" TMPDIR="$work" &&
  exec .github/scripts/check-go-work-sum.sh > /dev/null 2>&1) &
pid=$!
set +m
for ((i = 0; i < 100; i++)); do
  [[ -e "$work/killed.wrote" ]] && break
  sleep 0.1
done
check "the stand-in wrote a checksum before SIGKILL" "$([[ -e "$work/killed.wrote" ]] && echo true || echo false)"
kill -KILL -- "-$pid" 2> /dev/null || true
status=0
wait "$pid" 2> /dev/null || status=$?
check "the check ends on SIGKILL" "$(is "$status" 137)"
assert_unchanged "$root"

summary "check-go-work-sum.sh and the checkout's unchanged sum files"
