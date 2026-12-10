#!/usr/bin/env bash
# Tests for go-tagged-tests.sh's added tests and go_build_tags.py's cross-platform tag sets.
#
# Each case builds a miniature package under a temporary directory and runs the real script over
# it, so the script under test is the file CI runs. One case runs it over this repository's own
# tree, so the fixtures cannot quietly drift from the source they stand for.
#
# Run from anywhere: .github/scripts/go-tagged-tests.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
lister="$script_dir/go-tagged-tests.sh"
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
  mkdir -p "$root"
  echo "$root"
}

gofile() {
  local path=$1 constraint=$2
  shift 2
  : >"$path"
  if [ -n "$constraint" ]; then
    printf '//go:build %s\n\n' "$constraint" >>"$path"
  fi
  printf 'package main\n\n' >>"$path"
  printf '%s\n' "$@" >>"$path"
}

# run_lister <argument>...: sets out, err and status, keeping the two streams apart, because what
# a refusal must print on standard output is nothing.
run_lister() {
  set +e
  out=$("$lister" "$@" 2>"$work/stderr")
  status=$?
  set -e
  err=$(cat "$work/stderr")
}

echo "case: the bare form, over several files"
root=$(fixture bare)
gofile "$root/alpha_test.go" demo \
  'func TestAlpha(t *testing.T) {}' \
  'func TestBeta(t *testing.T) {}' \
  'func (h *harness) TestMethodIsNoTest(t *testing.T) {}'
gofile "$root/gamma_test.go" '  demo  ' \
  'func TestGamma(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "prints the anchored alternation of exactly their tests" \
  "$(is "$out" '^(TestAlpha|TestBeta|TestGamma)$')"
check "says nothing on standard error" "$(is "$err" "")"

echo "case: the names come back sorted"
root=$(fixture sorted)
gofile "$root/out_of_order_test.go" demo \
  'func TestZulu(t *testing.T) {}' \
  'func TestAlpha(t *testing.T) {}' \
  'func TestMike(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "sorted, not in file order" "$(is "$out" '^(TestAlpha|TestMike|TestZulu)$')"

echo "case: TestMain is excluded, and a name that only begins with it is not"
root=$(fixture testmain)
gofile "$root/main_test.go" demo \
  'func TestMain(m *testing.M) {}' \
  'func TestMainlineStaysIn(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "the entry point is gone, the test is not" "$(is "$out" '^(TestMainlineStaysIn)$')"

echo "case: go's own rule for what the name after Test may start with"
# go runs a TestXxx whose Xxx does not start with a lower-case letter, so Testify is an ordinary
# function and naming it in a -run would be a dead alternative.
root=$(fixture namerule)
gofile "$root/name_rule_test.go" demo \
  'func Test(t *testing.T) {}' \
  'func Test_one(t *testing.T) {}' \
  'func Testify(t *testing.T) {}' \
  'func TestifyHelper(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "the bare name and the underscore one are tests, the lower-case ones are not" \
  "$(is "$out" '^(Test|Test_one)$')"

echo "case: a fuzz target and an example of a tagged file"
root=$(fixture fuzz)
gofile "$root/fuzz_test.go" demo \
  'func FuzzTheParser(f *testing.F) {}' \
  'func ExampleTheClient() {}' \
  'func TestThePlainTest(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "all three kinds are named" \
  "$(is "$out" '^(ExampleTheClient|FuzzTheParser|TestThePlainTest)$')"

echo "case: a non-test file carrying the tag contributes nothing"
# Real: packages/envoy/internal/testnats/image.go carries //go:build natslive and declares no test.
root=$(fixture nontestfile)
gofile "$root/image.go" demo 'func TestLookingButNotInATestFile(t *testing.T) {}'
gofile "$root/image_test.go" demo 'func TestFromTheTestFile(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "only the _test.go file is read" "$(is "$out" '^(TestFromTheTestFile)$')"

echo "case: another tag, and no constraint at all, each contribute nothing"
root=$(fixture othertag)
gofile "$root/other_test.go" othertag 'func TestOfAnotherTag(t *testing.T) {}'
gofile "$root/plain_test.go" '' 'func TestWithNoConstraint(t *testing.T) {}'
gofile "$root/wanted_test.go" demo 'func TestOfTheTag(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "neither is named, and neither is an error" "$(is "$out" '^(TestOfTheTag)$')"

echo "case: a tag no file carries"
root=$(fixture notag)
gofile "$root/plain_test.go" '' 'func TestWithNoConstraint(t *testing.T) {}'
run_lister demo "$root"
check "exits non-zero" "$(is "$((status != 0))" 1)"
check "prints nothing on standard output" "$(is "$out" "")"
check "says no file carries it" \
  "$(contains "$err" "no \*_test.go file in '$root' is constrained by '//go:build demo' alone")"

echo "case: a tagged file that declares no test"
root=$(fixture notests)
gofile "$root/helpers_test.go" demo 'func newHarness(t *testing.T) {}'
run_lister demo "$root"
check "exits non-zero" "$(is "$((status != 0))" 1)"
check "prints nothing on standard output" "$(is "$out" "")"
check "says the tagged files declare none" \
  "$(contains "$err" "declare no Test, Fuzz or Example function")"

echo "case: a constraint shape it refuses"
shape_number=0
for shape in 'demo && linux' '!demo' 'demo || linux' '(demo || othertag) && linux'; do
  shape_number=$((shape_number + 1))
  root=$(fixture "shape$shape_number")
  gofile "$root/ok_test.go" demo 'func TestOfTheTag(t *testing.T) {}'
  gofile "$root/compound_test.go" "$shape" 'func TestOfTheCompound(t *testing.T) {}'
  run_lister demo "$root"
  check "'$shape' exits non-zero" "$(is "$((status != 0))" 1)"
  check "'$shape' prints nothing on standard output" "$(is "$out" "")"
  check "'$shape' names the file" "$(contains "$err" "$root/compound_test.go")"
  check "'$shape' names the constraint line" "$(contains "$err" "//go:build $shape")"
done

echo "case: a constraint that merely begins with the tag is no refusal"
root=$(fixture neighbour)
gofile "$root/neighbour_test.go" demonstration 'func TestOfTheOtherTag(t *testing.T) {}'
gofile "$root/wanted_test.go" demo 'func TestOfTheTag(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "'demonstration' is another tag, not this one" "$(is "$out" '^(TestOfTheTag)$')"

echo "case: a subdirectory does not contribute"
root=$(fixture subdir)
gofile "$root/top_test.go" demo 'func TestAtTheTop(t *testing.T) {}'
mkdir -p "$root/sub"
gofile "$root/sub/deep_test.go" demo 'func TestInTheSubdirectory(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "one directory is read, not a tree" "$(is "$out" '^(TestAtTheTop)$')"

echo "case: the wrong number of arguments"
root=$(fixture arguments)
gofile "$root/wanted_test.go" demo 'func TestOfTheTag(t *testing.T) {}'
run_lister
check "none exits non-zero" "$(is "$((status != 0))" 1)"
check "none prints nothing on standard output" "$(is "$out" "")"
check "none says what it takes" "$(contains "$err" 'takes a build tag and one directory, got 0')"
run_lister demo
check "one exits non-zero" "$(is "$((status != 0))" 1)"
check "one says what it takes" "$(contains "$err" 'takes a build tag and one directory, got 1')"
run_lister demo "$root" extra
check "three exits non-zero" "$(is "$((status != 0))" 1)"
check "three says what it takes" "$(contains "$err" 'takes a build tag and one directory, got 3')"

echo "case: a directory that does not exist"
run_lister demo "$work/no-such-directory"
check "exits non-zero" "$(is "$((status != 0))" 1)"
check "prints nothing on standard output" "$(is "$out" "")"
check "names the path" "$(contains "$err" "'$work/no-such-directory' is not a directory")"

echo "case: this repository's own tree"
# packages/envoy/cmd/listener/server_change_test.go is the one serverchange file today, and
# TestServerChange the one test it declares.
run_lister serverchange "$repo_root/packages/envoy/cmd/listener"
check "exits 0" "$(is "$status" 0)"
check "the listener's serverchange test" "$(is "$out" '^(TestServerChange)$')"

# Exercise the cross-platform helper's real Go listing and the vet macros' actual commands.
echo "case: cross-platform tag sets include negated, legacy, Unicode and tag-only packages"
root=$(fixture tagsets)
mkdir -p "$root/.github/scripts" "$root/mod/lib" "$root/mod/only"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/tagsets\n\ngo 1.21\n' > "$root/mod/go.mod"
printf 'package lib\n' > "$root/mod/lib/lib.go"
printf '//go:build probe\n\npackage lib\n\nfunc Probe() {}\n' > "$root/mod/lib/probe.go"
printf '//go:build linux\n\npackage lib\n\nfunc Linux() {}\n' > "$root/mod/lib/linux_only.go"
printf '//go:build race\n\npackage lib\n\nconst Race = true\n' > "$root/mod/lib/race_on.go"
printf '//go:build amd64.v1\n\npackage lib\n\nconst Feature = true\n' > "$root/mod/lib/feature.go"
printf '//go:build hidden\n\npackage only\n' > "$root/mod/only/only.go"
printf '//go:build probe_\xce\xb2\n\npackage lib\n\nfunc Beta() {}\n' > "$root/mod/lib/beta.go"
printf '// +build legacy,!probe\n\npackage lib\n\nfunc Legacy() {}\n' > "$root/mod/lib/legacy.go"
printf '//go:build !probe\n\npackage lib\n\nfunc NoProbe() {}\n' > "$root/mod/lib/noprobe.go"
printf '//go:build odatrace\n\npackage lib\n\nconst Hooked = true\n' > "$root/mod/lib/hooked.go"
sets=$(cd "$root" && GOPROXY=off python3 .github/scripts/go_build_tags.py mod darwin arm64)
check "prints every application tag, then the set without probe" \
  "$(is "$sets" $'-tags=hidden,legacy,probe,probe_\xce\xb2\n-tags=hidden,legacy,probe_\xce\xb2')"
mkdir -p "$work/refusing-go"
cat > "$work/refusing-go/go" <<'GO'
#!/usr/bin/env bash
echo 'stand-in go: refusing the listing' >&2
exit 2
GO
chmod +x "$work/refusing-go/go"
status=0
sets=$(cd "$root" && PATH="$work/refusing-go:$PATH" python3 .github/scripts/go_build_tags.py mod darwin arm64 2>&1) || status=$?
check "a failed Go listing fails the helper" "$(is "$status" 1)"
check "the failure names the Go command and exit code" "$(contains "$sets" 'go_build_tags.py: in mod, go tool dist list ... exited 2; its standard error is above')"
check "the failure keeps Go's standard error" "$(contains "$sets" 'stand-in go: refusing the listing')"

echo "case: tag sets read constraint headers as Go does"
printf '/* A block comment. */\n//go:build blocked\n\npackage lib\n\nfunc Blocked() {}\n' > "$root/mod/lib/blocked.go"
printf '  //go:build indented\n\npackage lib\n\nfunc Indented() {}\n' > "$root/mod/lib/indented.go"
printf '\xef\xbb\xbf//go:build marked\n\npackage lib\n\nfunc Marked() {}\n' > "$root/mod/lib/marked.go"
covered=$(GOPROXY=off PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$root/mod" <<'PY'
import sys
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from go_build_tags import compiled, tag_sets
module = Path(sys.argv[2])
covered = set().union(*(compiled(module, "darwin", "arm64", tags, [module / "lib", module / "only"])
                        for tags in tag_sets(module, "darwin", "arm64")))
print(" ".join(sorted(Path(path).name for path in covered)))
PY
)
check "every file that darwin can build is covered, including all three header forms" \
  "$(is "$covered" "beta.go blocked.go indented.go legacy.go lib.go marked.go noprobe.go only.go probe.go")"

# vet_command <macro> <file>: writes to <file> the bash script of bazel/go/defs.bzl's <macro> for a
# module at deep/module, as the step runs it: the file's top-level functions run as Python, with
# native and step_test stood in for, and each $$ of the script read as Bazel reads it.
vet_command() {
  PYTHONDONTWRITEBYTECODE=1 python3 - "$repo_root/bazel/go/defs.bzl" "$1" "$2" <<'PY'
import ast
import sys
from pathlib import Path
from types import SimpleNamespace
source = ast.parse(Path(sys.argv[1]).read_text())
body = [node for node in source.body if isinstance(node, ast.FunctionDef)]
steps = []
scope = {"native": SimpleNamespace(package_name=lambda: "deep/module"), "step_test": lambda **step: steps.append(step)}
exec(compile(ast.Module(body=body, type_ignores=[]), sys.argv[1], "exec"), scope)
scope[sys.argv[2]]("fixture")
Path(sys.argv[3]).write_text(steps[0]["command"][-1].replace("$$", "$"))
PY
}

echo "case: the replacement Darwin vet command vets the file under a negated tag"
root=$(fixture vet-negated)
mkdir -p "$root/.github/scripts" "$root/deep/module"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/negated\n\ngo 1.21\n' > "$root/deep/module/go.mod"
printf '//go:build feature\n\npackage module\n\nvar On = 1\n' > "$root/deep/module/on.go"
printf '//go:build !feature\n\npackage module\n\nvar _ = notDefined\n' > "$root/deep/module/off.go"
vet_command go_vet_darwin "$root/step.sh"
status=0
loop=$(cd "$root/deep/module" && GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' bash -eo pipefail "$root/step.sh" 2>&1) || status=$?
check "the actual vet command fails on the negated file" "$(is "$status" 1)"
check "both tag sets are vetted" "$(is "$(grep -c '^Vetting for darwin with -tags=' <<<"$loop")" 2)"
check "the error names the file only the empty tag set compiles" "$(contains "$loop" 'off.go:5:9: undefined: notDefined')"

# A file only a -race build compiles: no tag set compiles it (go_build_tags.py leaves race to the
# toolchain), so the vet that reaches it is the -race one, once, over the package that holds it;
# a package of `!race` files alone, which the sets compile, has no -race vet. A linux -race build
# needs cgo, which the macro's -race vet and go_build_tags.py --race each set themselves, so the
# vet runs here with CGO_ENABLED=0, as an image that turns cgo off runs it.
echo "case: the Linux vet command vets every tag set, then the race file's package under -race"
root=$(fixture vet-race)
mkdir -p "$root/.github/scripts" "$root/deep/module/racy" "$root/deep/module/norace"
cp "$script_dir/go_build_tags.py" "$root/.github/scripts/"
printf 'module example.com/racy\n\ngo 1.21\n' > "$root/deep/module/go.mod"
printf '//go:build feature\n\npackage module\n\nvar On = 1\n' > "$root/deep/module/on.go"
printf '//go:build !feature\n\npackage module\n\nvar Off = 1\n' > "$root/deep/module/off.go"
printf 'package racy\n' > "$root/deep/module/racy/racy.go"
printf '//go:build race\n\npackage racy\n\nvar _ = raceOnly\n' > "$root/deep/module/racy/race_on.go"
printf '//go:build !race\n\npackage norace\n' > "$root/deep/module/norace/norace.go"
races=$(cd "$root/deep/module" && GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' python3 ../../.github/scripts/go_build_tags.py --race . linux "$(go env GOARCH)")
check "one -race vet, under the first set, of the race file's package and not the !race one" "$(is "$races" '-tags=feature ./racy')"
vet_command go_vet_linux "$root/step.sh"
status=0
loop=$(cd "$root/deep/module" && CGO_ENABLED=0 GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' bash -eo pipefail "$root/step.sh" 2>&1) || status=$?
check "the actual vet command fails on the race file" "$(is "$status" 1)"
check "both tag sets are vetted without -race" "$(is "$(grep -c '^Vetting for linux with -tags=' <<<"$loop")" 2)"
check "the -race vet is the line go_build_tags.py --race prints" "$(contains "$loop" '^Vetting for linux under -race with -tags=feature \./racy$')"
check "the error names the file only -race compiles" "$(contains "$loop" 'race_on.go:5:9: undefined: raceOnly')"

summary "go-tagged-tests.sh"
