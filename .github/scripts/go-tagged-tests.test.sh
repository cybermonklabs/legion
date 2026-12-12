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
check "says no file carries it" "$(contains "$err" \
  "no \*_test.go file in '$root' is constrained by '//go:build demo', alone or in a disjunction")"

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
for shape in 'demo && linux' '!demo' '(demo || othertag) && linux' '!demo || linux' \
  'demo || !linux'; do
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

echo "case: a tag joined with the base tag testhooks, in either order"
# Every go test of the envoy module passes -tags testhooks beside its own tag, so a file of a tag
# that names a symbol only the test hooks' build declares carries the compound line. The rows are
# the compound lines of the tags whose steps run this script, and of basebuild; the last one is
# written without spaces.
row_number=0
for row in 'natslive natslive && testhooks' 'natslive testhooks && natslive' 'memory memory && testhooks' \
  'multiprocess multiprocess && testhooks' 'twobuild twobuild && testhooks' \
  'basebuild basebuild && testhooks' 'serverchange serverchange&&testhooks'; do
  row_number=$((row_number + 1))
  read -r row_tag row_constraint <<<"$row"
  root=$(fixture "base$row_number")
  gofile "$root/bare_test.go" "$row_tag" 'func TestOfTheBareTag(t *testing.T) {}'
  gofile "$root/compound_test.go" "$row_constraint" 'func TestOfTheCompound(t *testing.T) {}'
  gofile "$root/base_test.go" testhooks 'func TestOfTheBaseTagAlone(t *testing.T) {}'
  run_lister "$row_tag" "$root"
  check "'$row_constraint' exits 0" "$(is "$status" 0)"
  check "'$row_constraint' is read as $row_tag, and the base tag alone contributes nothing" \
    "$(is "$out" '^(TestOfTheBareTag|TestOfTheCompound)$')"
  check "'$row_constraint' says nothing on standard error" "$(is "$err" "")"
done

echo "case: a compound line alone is the tag's file"
root=$(fixture base-only)
gofile "$root/compound_test.go" 'memory && testhooks' 'func TestOfTheCompound(t *testing.T) {}'
run_lister memory "$root"
check "exits 0" "$(is "$status" 0)"
check "its tests are the tag's" "$(is "$out" '^(TestOfTheCompound)$')"

echo "case: a line joining the base tag in a shape it refuses"
shape_number=0
for shape in '!natslive && testhooks' 'natslive && testhooks && linux' '(natslive && testhooks)' \
  'natslive && !testhooks' 'natslive && testhooks || linux'; do
  shape_number=$((shape_number + 1))
  root=$(fixture "base-shape$shape_number")
  gofile "$root/ok_test.go" natslive 'func TestOfTheTag(t *testing.T) {}'
  gofile "$root/compound_test.go" "$shape" 'func TestOfTheCompound(t *testing.T) {}'
  run_lister natslive "$root"
  check "'$shape' exits non-zero" "$(is "$((status != 0))" 1)"
  check "'$shape' prints nothing on standard output" "$(is "$out" "")"
  check "'$shape' names the file and the constraint line" \
    "$(contains "$err" "$root/compound_test.go: '//go:build $shape' names 'natslive' in a shape this script will not read")"
done

echo "case: the base tag itself, asked for by name, reads no compound line as its own"
root=$(fixture base-asked)
gofile "$root/base_test.go" testhooks 'func TestOfTheBaseTagAlone(t *testing.T) {}'
gofile "$root/compound_test.go" 'natslive && testhooks' 'func TestOfTheCompound(t *testing.T) {}'
run_lister testhooks "$root"
check "exits non-zero" "$(is "$((status != 0))" 1)"
check "names the compound file, whose tests the base tag adds only beside natslive" \
  "$(contains "$err" "$root/compound_test.go: '//go:build natslive && testhooks' names 'testhooks' in a shape")"

echo "case: a disjunction with the base tag is a disjunction like any other"
# Go builds a 'natslive || testhooks' file under -tags natslive,testhooks, so its tests are the
# tag's, as a disjunction's are.
root=$(fixture base-either)
gofile "$root/bare_test.go" natslive 'func TestOfTheBareTag(t *testing.T) {}'
gofile "$root/either_test.go" 'testhooks || natslive' 'func TestOfTheDisjunction(t *testing.T) {}'
run_lister natslive "$root"
check "exits 0" "$(is "$status" 0)"
check "its test is the tag's" "$(is "$out" '^(TestOfTheBareTag|TestOfTheDisjunction)$')"

echo "case: a disjunction naming the tag, beside a bare-tag file"
# Go builds a file under -tags demo when any one term of its disjunction is demo.
root=$(fixture disjunction)
gofile "$root/bare_test.go" demo 'func TestOfTheBareTag(t *testing.T) {}'
gofile "$root/either_test.go" 'demo || linux' \
  'func TestOfTheDisjunction(t *testing.T) {}' \
  'func newSharedHarness(t *testing.T) {}'
gofile "$root/spaced_test.go" 'othertag||demo ||  third' \
  'func TestAnAlsoTaggedOne(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "every file's tests, sorted" \
  "$(is "$out" '^(TestAnAlsoTaggedOne|TestOfTheBareTag|TestOfTheDisjunction)$')"
check "says nothing on standard error" "$(is "$err" "")"

echo "case: a disjunction naming the tag as the only constrained file"
root=$(fixture disjunctiononly)
gofile "$root/either_test.go" 'othertag || demo' 'func TestOfTheDisjunction(t *testing.T) {}'
gofile "$root/plain_test.go" '' 'func TestWithNoConstraint(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "its test is named" "$(is "$out" '^(TestOfTheDisjunction)$')"

echo "case: a disjunction that does not name the tag contributes nothing"
root=$(fixture disjunctionother)
gofile "$root/other_test.go" 'othertag || linux' \
  'func TestOfTheOtherDisjunction(t *testing.T) {}'
gofile "$root/wanted_test.go" demo 'func TestOfTheTag(t *testing.T) {}'
run_lister demo "$root"
check "exits 0" "$(is "$status" 0)"
check "it is not named, and it is no error" "$(is "$out" '^(TestOfTheTag)$')"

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
# TestServerChange the one test it declares. packages/envoy/cmd/dispatch/broker_rig_test.go carries
# `//go:build multiprocess || failover` and declares no test; the multiprocess list is not pinned
# whole here, only that it reads past that file to a test of the multiprocess files.
run_lister serverchange "$repo_root/packages/envoy/cmd/listener"
check "exits 0" "$(is "$status" 0)"
check "the listener's serverchange test" "$(is "$out" '^(TestServerChange)$')"
run_lister multiprocess "$repo_root/packages/envoy/cmd/dispatch"
check "the dispatch multiprocess run exits 0" "$(is "$status" 0)"
check "the dispatch multiprocess list is an anchored alternation" "$(contains "$out" '^\^(')"
check "the dispatch multiprocess list names the revocation test" \
  "$(contains "$out" 'TestARevokedCredentialClosesItsSocketsOnTheOtherProcessWithinTenSeconds')"

# Exercise the cross-platform helper's real Go listing and the Darwin vet macro's actual command.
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

# vet_fixture <root>: a module at <root>/deep/module beside the two scripts the darwin vet runs, and
# <root>/step.sh, the script of the go_vet_darwin step of bazel/go/defs.bzl for that directory.
vet_fixture() {
  local root=$1
  mkdir -p "$root/.github/scripts" "$root/deep/module"
  cp "$script_dir/go_build_tags.py" "$script_dir/go-vet-tool.sh" "$root/.github/scripts/"
  PYTHONDONTWRITEBYTECODE=1 python3 - "$repo_root/bazel/go/defs.bzl" "$root/step.sh" <<'PY'
import ast
import sys
from pathlib import Path
from types import SimpleNamespace
source = ast.parse(Path(sys.argv[1]).read_text())
function = next(node for node in source.body if isinstance(node, ast.FunctionDef) and node.name == "go_vet_darwin")
steps = []
scope = {"native": SimpleNamespace(package_name=lambda: "deep/module"), "step_test": lambda **step: steps.append(step)}
exec(compile(ast.Module(body=[function], type_ignores=[]), sys.argv[1], "exec"), scope)
scope["go_vet_darwin"]("fixture")
command = steps[0]["command"]
Path(sys.argv[2]).write_text(command[-1].replace("$$", "$"))
PY
}

echo "case: the replacement Darwin vet command vets the file under a negated tag"
root=$(fixture vet-negated)
vet_fixture "$root"
printf 'module example.com/negated\n\ngo 1.21\n' > "$root/deep/module/go.mod"
printf '//go:build feature\n\npackage module\n\nvar On = 1\n' > "$root/deep/module/on.go"
printf '//go:build !feature\n\npackage module\n\nvar _ = notDefined\n' > "$root/deep/module/off.go"
status=0
loop=$(cd "$root/deep/module" && GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' bash -eo pipefail "$root/step.sh" 2>&1) || status=$?
check "the actual vet command fails on the negated file" "$(is "$status" 1)"
check "both tag sets are vetted" "$(is "$(grep -c '^Vetting for darwin with -tags=' <<<"$loop")" 2)"
check "the error names the file only the empty tag set compiles" "$(contains "$loop" 'off.go:5:9: undefined: notDefined')"

# go vet put the tag set into the cache key of every package's vet (.github/scripts/go-vet-tool.sh
# says how), so each set vetted every package again. -x prints each run of the vet tool after the
# `cd` into the package's directory; the build cache is the case's own, so the first set finds none.
echo "case: the Darwin vet command vets a package that both tag sets build alike once"
root=$(fixture vet-shared)
vet_fixture "$root"
mkdir -p "$root/deep/module/plain"
printf 'module example.com/shared\n\ngo 1.21\n' > "$root/deep/module/go.mod"
printf '//go:build feature\n\npackage module\n\nvar On = 1\n' > "$root/deep/module/on.go"
printf '//go:build !feature\n\npackage module\n\nvar Off = 1\n' > "$root/deep/module/off.go"
printf 'package plain\n\nfunc Plain() {}\n' > "$root/deep/module/plain/plain.go"
mkdir "$root/gocache"
status=0
loop=$(cd "$root/deep/module" && GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-x GOCACHE="$root/gocache" bash -eo pipefail "$root/step.sh" 2>&1) || status=$?
vets() { grep -A1 -x -F "cd $1" <<<"$loop" | grep -c 'vet\.cfg$' || true; }
check "the vet command passes" "$(is "$status" 0)"
check "both tag sets are vetted" "$(is "$(grep -c '^Vetting for darwin with -tags=' <<<"$loop")" 2)"
check "the package whose files the tag chooses is vetted under each set" "$(is "$(vets "$root/deep/module")" 2)"
check "the package both sets build alike is vetted once" "$(is "$(vets "$root/deep/module/plain")" 1)"

summary "go-tagged-tests.sh"
