#!/usr/bin/env bash
# End-to-end test of ci's affected-target selection for an edit of MODULE.bazel. It runs the step
# "Select affected targets with bazel-diff" of .github/workflows/ci.yaml, as the workflow runs it,
# on the four-test fixture of the #16408 review
# (https://github.com/cybermonklabs/legion/pull/16408#issuecomment-8194636011), with this tree's
# .github/scripts/ci-selection-inputs.py, Bazel and bazel-diff of the .github/ci-tools.yaml pins,
# and a repository cache that holds each file the fixture fetches (@ci_selection_fixture_cache),
# downloads off. Then it runs the fixture's small tests that the step selected, with the filters
# of ci's build step.
#
# Each edit is a one-file change of the fixture's MODULE.bazel:
# - payload: the version that the repository @payload holds, one to two. Only
#   //:compiler_reader_test reads it, through the toolchain that MODULE.bazel registers, an edge
#   that bazel-diff's query does not see. The test must run and fail.
# - cr: a carriage return before the register_toolchains statement. Bazel's lexer reads no line end
#   there, so the statement becomes part of the comment, and //:compiler_reader_test has no
#   toolchain; Python's ast reads the statements as before. The test must be selected, and its
#   build fails.
# - comment: a comment line, no statement changed. The step selects what bazel-diff selects,
#   //:module_reader_test alone, which reads MODULE.bazel as a file: this shows bazel-diff ran.
#
# Run as the Bazel test //:ci_selection_e2e_test; LEGION_CI_SELECTION_CACHE names the listing of
# the repository cache.
set -euo pipefail
shopt -s inherit_errexit

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$root/bazel/sh/test-lib.sh"

listing=${TEST_SRCDIR:?run as a Bazel test}/${LEGION_CI_SELECTION_CACHE:?the repository cache listing}
work=${TEST_TMPDIR:?run as a Bazel test}/e2e
mkdir -p "$work/runner"
# Bazel may write the cache, so it reads a copy: the listing's directory holds repository-cache/.
cp -RL "$(dirname "$listing")/repository-cache" "$work/repository-cache"
listed=$(wc -l < "$listing")
copied=$(find "$work/repository-cache" -type f | wc -l)
echo "repository cache: $copied files copied, $listed listed in $listing"
check "the repository cache holds each listed file, and some" "$( ((listed > 0 && copied == listed)) && echo true || echo false)"

# Inside a test, Bazel puts its output root under TEST_TMPDIR. The repository rules of the fixture's
# modules name each archive by digest and URLs; with URLs as no canonical id, the cache serves it by
# its digest alone, as the sealed nested Bazel of tools/moves/internal/sealedbazel does. Bazel keeps
# no repo contents cache here unless one is named, so each output base would extract every module
# archive again; the step's base hashes run in an output base of their own, so they reuse the
# repositories that the baseline extracted from this one.
unset XDG_CACHE_HOME
cat > "$HOME/.bazelrc" <<EOF
startup --host_jvm_args=-Xmx512m
common --repository_cache=$work/repository-cache
common --repo_contents_cache=$work/repo-contents-cache
common --repository_disable_download
common --repo_env=BAZEL_HTTP_RULES_URLS_AS_DEFAULT_CANONICAL_ID=0
EOF
# pyyaml is on PYTHONPATH (the pyyaml tool), so this python3 does not run isolated.
python3 -B - "$root/.github/workflows/ci.yaml" > "$work/step.sh" <<'PY'
import sys
import yaml
steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["ci"]["steps"]
print(next(s["run"] for s in steps if s.get("name") == "Select affected targets with bazel-diff"), end="")
PY
unset RUNFILES_DIR RUNFILES_MANIFEST_FILE JAVA_RUNFILES LEGION_PACKAGE_TESTS LEGION_SELECT_ALL LEGION_CI_COMPARISON LEGION_MAIN_COMPARISON BAZEL
export GITHUB_WORKSPACE=$root RUNNER_TEMP=$work/runner GITHUB_ENV=$work/env
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null

fixture=$work/fixture
mkdir "$fixture"
cd "$fixture"
git init -q
git config user.email test@example.com
git config user.name test
printf '8.9.0\n' > .bazelversion
printf 'common:ci --color=no\nbuild:ci --keep_going\nbuild --symlink_prefix=/\n' > .bazelrc
cp "$root/.github/scripts/ci-selection-e2e.MODULE.bazel.lock" MODULE.bazel.lock
cat > MODULE.bazel <<'EOF'
module(name = "sample")
source = use_repo_rule("//:fixture.bzl", "source")
source(name = "payload", version = "one")
provider = use_repo_rule("//:fixture.bzl", "provider_repo")
provider(name = "compiler")
register_toolchains("@compiler//:chosen")
source(name = "go_module_proxy", version = "one")
source(name = "go_module_proxy_served", version = "one")
source(name = "go_module_proxy_go_licenses", version = "one")
source(name = "go_module_proxy_graph", version = "one")
EOF
cat > BUILD.bazel <<'EOF'
load(":fixture.bzl", "compile_test", "read_test", "tool")
package(default_visibility = ["//visibility:public"])
exports_files(["MODULE.bazel"])
toolchain_type(name="type")
tool(name="driver", src="@payload//:version")
compile_test(size="small", name="compiler_reader_test")
read_test(size="small", name="direct_reader_test", src="@payload//:version")
read_test(size="small", name="module_reader_test", src="MODULE.bazel")
read_test(size="small", name="other_test", src="unrelated.txt")
EOF
cat > fixture.bzl <<'EOF'
def _source(ctx):
    ctx.file("BUILD.bazel", 'exports_files(["version"])\nfilegroup(name="proxy", srcs=["version"])')
    ctx.file("version", ctx.attr.version + "\n")
source = repository_rule(implementation=_source, attrs={"version":attr.string()})
def _provider(ctx):
    ctx.file("BUILD.bazel", '[toolchain(name=n, toolchain_type="@@//:type", toolchain="@@//:driver") for n in ["chosen","other"]]')
provider_repo = repository_rule(implementation=_provider)
def _tool(ctx):
    return [platform_common.ToolchainInfo(src=ctx.file.src)]
tool = rule(implementation=_tool, attrs={"src":attr.label(allow_single_file=True)})
def _check(ctx, f):
    exe=ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(exe, "#!/bin/bash\nset -eu\ncat %s\ngrep -q %s %s\n" % (f.short_path, "one" if ctx.label.name == "compiler_reader_test" else "[a-z]", f.short_path), is_executable=True)
    return [DefaultInfo(executable=exe,runfiles=ctx.runfiles(files=[f]))]
def _compile(ctx):
    return _check(ctx,ctx.toolchains["//:type"].src)
compile_test=rule(implementation=_compile,test=True,toolchains=["//:type"])
def _read(ctx):
    return _check(ctx,ctx.file.src)
read_test=rule(implementation=_read,test=True,attrs={"src":attr.label(allow_single_file=True)})
EOF
printf 'one\n' > unrelated.txt

# run_tests <log> <pattern file or pattern>...: the fixture's small tests of the patterns, with the
# filters of ci's build step; prints the exit status.
run_tests() {
  local log=$1 status=0
  shift
  bazel test --config=ci --build_tests_only --test_size_filters=small --test_tag_filters=-manual \
    --test_output=errors --nocache_test_results "$@" > "$log" 2>&1 || status=$?
  echo "$status"
}

# outcome <log> <label>: the status bazel test's summary gives the label (PASSED, FAILED,
# FAILED TO BUILD, NO STATUS), or "not run" where the summary does not name it.
outcome() {
  local status
  status=$(sed -nE "s#^$2 +(\(cached\) )?([A-Z][A-Z ]*[A-Z])( in [0-9.]+s)?\$#\2#p" "$1" | head -n 1)
  echo "${status:-not run}"
}

status=$(run_tests "$work/baseline.log" //...)
echo "baseline: bazel test //... exit $status, ${SECONDS} s into the test"
check "baseline: bazel test //... exits 0" "$(is "$status" 0)"
for label in compiler_reader_test direct_reader_test module_reader_test other_test; do
  check "baseline: //:$label passes" "$(is "$(outcome "$work/baseline.log" "//:$label")" PASSED)"
done
# Bazel resolved the module graph from the committed lock, offline, and wrote nothing new into it.
check "baseline: the fixture's lock is the committed one" \
  "$(cmp -s MODULE.bazel.lock "$root/.github/scripts/ci-selection-e2e.MODULE.bazel.lock" && echo true || echo false)"
git add -f .bazelversion .bazelrc MODULE.bazel MODULE.bazel.lock BUILD.bazel fixture.bzl unrelated.txt
git commit -q -m baseline
LEGION_BASE_SHA=$(git rev-parse HEAD)
export LEGION_BASE_SHA TESTED_SHA

# select_for <edit>: commit the edit on the base, run the step on it, and leave the selection at
# $work/<edit>.selected.
select_for() {
  local edit=$1 status=0 started
  git checkout -q "$LEGION_BASE_SHA"
  case $edit in
    payload) sed -i '/name = "payload"/s/version = "one"/version = "two"/' MODULE.bazel ;;
    cr) sed -i 's|^register_toolchains("@compiler//:chosen")$|# A comment.\rregister_toolchains("@compiler//:chosen")|' MODULE.bazel ;;
    comment) sed -i '1i # A comment.' MODULE.bazel ;;
  esac
  check "$edit: the edit changes one file" "$(is "$(git status --porcelain)" " M MODULE.bazel")"
  git commit -q -am "$edit"
  TESTED_SHA=$(git rev-parse HEAD)
  rm -f "$RUNNER_TEMP/affected-targets.txt"
  echo "$edit: the step starts, ${SECONDS} s into the test"
  started=$SECONDS
  bash --noprofile --norc -eo pipefail "$work/step.sh" > "$work/$edit.step.log" 2>&1 || status=$?
  echo "$edit: the step took $((SECONDS - started)) s"
  check "$edit: the selection step exits 0" "$(is "$status" 0)"
  [[ $status == 0 ]] || sed 's/^/    /' "$work/$edit.step.log" | tail -n 20
  cp "$RUNNER_TEMP/affected-targets.txt" "$work/$edit.selected" 2>/dev/null || : > "$work/$edit.selected"
  echo "$edit: $(grep -E '^(Selected|A shared input)' "$work/$edit.step.log" | paste -sd ' ') [$(wc -l < "$work/$edit.selected") patterns: $(paste -sd ' ' "$work/$edit.selected")]"
}

select_for payload
status=$(run_tests "$work/payload.test.log" "--target_pattern_file=$work/payload.selected")
echo "payload: bazel test of the selection exit $status, ${SECONDS} s into the test"
check "payload: //:compiler_reader_test runs and fails" "$(is "$(outcome "$work/payload.test.log" //:compiler_reader_test)" FAILED)"
check "payload: it fails on the version it reads, two" "$(is "$(grep -c -x two "$work/payload.test.log")" 1)"
check "payload: bazel test exits 3, tests failed" "$(is "$status" 3)"

select_for cr
status=$(run_tests "$work/cr.test.log" "--target_pattern_file=$work/cr.selected")
echo "cr: bazel test of the selection exit $status, ${SECONDS} s into the test"
check "cr: //:compiler_reader_test is selected and has no toolchain" "$(contains "$(cat "$work/cr.test.log")" "resolving toolchains for target //:compiler_reader_test .*No matching toolchains found")"
check "cr: //:compiler_reader_test does not pass" "$(is "$(outcome "$work/cr.test.log" //:compiler_reader_test | grep -c PASSED)" 0)"
check "cr: bazel test exits 1, the build failed" "$(is "$status" 1)"

select_for comment
status=$(run_tests "$work/comment.test.log" "--target_pattern_file=$work/comment.selected")
echo "comment: bazel test of the selection exit $status, ${SECONDS} s into the test"
check "comment: the selection is bazel-diff's, //:module_reader_test alone" "$(is "$(cat "$work/comment.selected")" //:module_reader_test)"
check "comment: //:module_reader_test passes" "$(is "$(outcome "$work/comment.test.log" //:module_reader_test)" PASSED)"
check "comment: bazel test exits 0" "$(is "$status" 0)"

bazel shutdown > /dev/null 2>&1 || true
summary "ci's selection selects every reader of a MODULE.bazel statement change"
