#!/usr/bin/env bash
# Harness for bazel/test-inventory.sh over a real Bazel graph and separate protocol fixtures.
# The scratch checkout holds one shell harness and what the lock checks read: a root manifest
# whose manifest installs a file: tarball, bun.lock, a patch, and the two bazel-diff answers of
# bazel/testdata/f1 for the lock files (each over a file the checkout tracks), beside a copy of
# bazel/bazel_patterns.py. The stand-in Bazel answers the one query the script asks
# (--output=streamed_jsonproto) with the case's rules, each a line as Bazel prints it, cut to the
# attributes the script asks for, and two rules of its own: a test that holds the case's held
# labels in its data, and each Bun test target of the case, whose direct inputs are the lock inputs
# but those its `missing` file names for it. It keeps each call in the case's `calls`. The pins and
# the ignored directories are .github/scripts/graph-inputs.test.sh's.
#
# The rules are a wrapper, //pkg:x_test, and its inner test, //pkg:x_test_inner, each with every
# attribute the script compares set, the wrapper's holding the inner's. Cases:
#   good                  the pinned Bazel reports a test's actual source edge; removing that
#                         edge from the same workspace leaves a tracked test the check must name;
#   shared answer         with --rules naming a file not there yet, the script asks Bazel and
#                         writes the answer there; run again, it reads that file and calls Bazel
#                         not at all, with the same output; run without --rules beside that file,
#                         it asks Bazel again; a usage it does not know exits 2;
#   no inner              a graph with no ci-inner test passes;
#   not manual            an inner without manual fails, naming it;
#   manual alone          an inner tagged manual but not ci-inner, which a wrapper holds, fails,
#                         naming it and the wrapper;
#   held by no test       an inner no test holds in its data fails, naming it;
#   indirect holder       a non-test direct dependent of an inner is included when a test reaches
#                         it, as rdeps()'s transitive universe requires, but not otherwise;
#   manual beside an      a filegroup in an outer test's data that holds an inner and a test tagged
#     inner               manual alone, which no test holds in its data, passes: that manual test
#                         is outside the rules rdeps(tests(//...), inners, 1) read, so no leak;
#   held by an inner      an inner only another ci-inner test holds fails the same way;
#   <attribute> left      for each attribute the script compares (tags, target_compatible_with,
#                         env, env_inherit, args, data, size, timeout), the wrapper without the
#                         inner's value fails, naming the inner, the attribute, the value and the
#                         wrapper;
#   one wrapper short     of two wrappers that hold the same inner, the one without the inner's
#                         env fails, naming it, and the one with every attribute goes unnamed;
#   file in no target     a test file no target holds still fails, naming it, while the later
#                         checks still run (an answer with no label at all is no query failure);
#   data of no sh_test    a test file in the data of a test that is no sh_test fails;
#   file in a filegroup   a test file only a filegroup holds, in the data of an sh_test, fails,
#                         naming it;
#   Bun file beside one   a Bun test file in no target, beside one a Bun target holds, fails,
#                         naming every test that directly reads the neighboring file;
#   Go file in an inner   a Go test file only a wrapper's inner go_test holds passes; the same file
#                         in the srcs of no go_test fails, naming it;
#   Go file in an sh_test a Go test file only an sh_test holds in its srcs fails, naming it;
#   excluded              two files EXCLUDED names, one through a * that crosses directories, pass
#                         and count as excluded; a file beside them that no pattern matches fails,
#                         naming it;
#   query fails           a failed query fails the check, with Bazel's error;
#   query fails after     a query that prints a whole graph that passes and then fails fails the
#     its answer          check, with Bazel's error, and prints no check's summary;
#   lock input missing    for each lock input (bun.lock, the root manifest, the workspace's, its
#                         file: tarball and the patch), a Bun test target that installs without it
#                         fails, naming both; a target tagged bun-no-install without any passes;
#                         a target that runs the runner from its data under with-tools.sh without
#                         them fails, naming each, and a harness that holds the runner passes; a
#                         timed Bun service owner with no install passes with bun-runner on its
#                         inner alone, and fails, naming it, with the tag on its public test;
#   lock input held       a Bun test target that holds the lock inputs through a filegroup, and
#     through others      bun.lock through the output file of a rule that reads it, passes;
#   no Bun test target    a graph with no Bun test target fails, saying so;
#   answer lost a test    a bazel-diff answer for a lock file that no longer names a test its
#                         expect line lists fails, naming the fixture and the test, and one whose
#                         changed file git tracks no more fails too.
#
# Run it with bazel test //bazel:test_inventory_test, which supplies the pinned Bazel and registry.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
unset LEGION_BASE_SHA CI_COMPARISON_KIND GITHUB_ACTIONS

# make_tree <dir>: a scratch checkout under <dir>, its files tracked by git.
make_tree() {
  local tree=$1
  mkdir -p "$tree/bazel/testdata/f1" "$tree/pkg" "$tree/web" "$tree/vendor" "$tree/patches"
  cp "$script_dir"/{test-inventory.sh,bazel_patterns.py,size_ratchet.py} "$tree/bazel/"
  touch "$tree/pkg/BUILD.bazel"
  printf '#!/usr/bin/env bash\n' > "$tree/pkg/a.test.sh"
  echo '{"workspaces": ["web"]}' > "$tree/package.json"
  echo '{"devDependencies": {"sdk": "file:../vendor/sdk.tgz"}}' > "$tree/web/package.json"
  echo sdk > "$tree/vendor/sdk.tgz"
  echo lock > "$tree/bun.lock"
  echo patch > "$tree/patches/one.patch"
  echo sum > "$tree/pkg/go.sum"
  echo lock > "$tree/MODULE.bazel.lock"
  printf 'test:ci --test_timeout=60,300,900,4200\n' > "$tree/.bazelrc"
  local fixture changed
  for fixture in go-sum:pkg/go.sum module-bazel-lock:MODULE.bazel.lock; do
    changed=${fixture#*:}
    printf '# changed: %s\n# expect: //pkg:x_test\n//pkg:x_test\n//pkg:other_test\n' "$changed" \
      > "$tree/bazel/testdata/f1/${fixture%%:*}.txt"
  done
  git -C "$tree" init -q
  git -C "$tree" add -A
}

echo "real Bazel target membership"
real_bazel=$(command -v bazel)
# The sandbox has no network, so the pinned Bazel resolves its own default module graph from the
# pinned registry the target declares (@downloader_config_registry), laid out as a local registry:
# each locked MODULE.bazel and source.json, and a metadata.json with no yanked version for each
# module. The query fetches no module, so no archive is needed.
registry=$work/registry
python3 - "${TEST_SRCDIR:?}/${INVENTORY_REGISTRY_ANCHOR:?}" "$registry" <<'PY'
import json, pathlib, sys
anchor, registry = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
manifest = json.loads(anchor.read_text())
files = {path: (anchor.parent / "files" / digest).read_bytes() for path, digest in manifest["files"].items()}
files.update({f"modules/{name}/metadata.json": b'{"yanked_versions":{}}' for name in manifest["modules"]})
files["bazel_registry.json"] = b"{}"
for path, body in files.items():
    (registry / path).parent.mkdir(parents=True, exist_ok=True)
    (registry / path).write_bytes(body)
PY
actual=$work/real-graph
make_tree "$actual"
: > "$actual/bazel/test-size-exceptions.tsv"
: > "$actual/MODULE.bazel"
cat > "$actual/pkg/rule.bzl" <<'BZL'
def _test_impl(ctx):
    script = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(script, "#!/bin/sh\nexit 0\n", is_executable = True)
    return [DefaultInfo(executable = script)]

sh_test = rule(
    implementation = _test_impl,
    test = True,
    attrs = {"srcs": attr.label_list(allow_files = True)},
)
BZL
cat > "$work/real-bazel" <<'SH'
#!/usr/bin/env bash
exec "$INVENTORY_REAL_BAZEL" --batch --ignore_all_rc_files \
  --output_user_root="$INVENTORY_OUTPUT_ROOT" "$@" \
  --registry="file://$INVENTORY_REGISTRY" --lockfile_mode=off --incompatible_autoload_externally=
SH
chmod +x "$work/real-bazel"
for case_name in held omitted; do
  sources='["a.test.sh"]'
  [ "$case_name" = held ] || sources='[]'
  cat > "$actual/pkg/BUILD.bazel" <<BZL
load(":rule.bzl", "sh_test")

sh_test(
    name = "owned_test",
    size = "small",
    srcs = $sources,
    tags = ["bun-no-install", "bun-runner"],
)
BZL
  graph_status=0
  BAZEL="$work/real-bazel" INVENTORY_REAL_BAZEL="$real_bazel" INVENTORY_OUTPUT_ROOT="$work/bazel-output" \
    INVENTORY_REGISTRY="$registry" \
    "$actual/bazel/test-inventory.sh" > "$work/real-$case_name.out" 2>&1 || graph_status=$?
  if [ "$case_name" = held ]; then
    check "a live source edge places the tracked harness in a test" "$(is "$graph_status" 0)"
    check "the inventory saw one file" \
      "$(contains "$(cat "$work/real-held.out")" "every test file git tracks is in a Bazel test target (1 files")"
  else
    check "removing the edge fails the inventory" "$(is "$graph_status" 1)"
    check "the inventory names the now unowned file" \
      "$(contains "$(cat "$work/real-omitted.out")" "::error file=pkg/a.test.sh::pkg/a.test.sh is in no Bazel test target")"
  fi
done
if [ "$FAIL" -ne 0 ]; then cat "$work/real-held.out" "$work/real-omitted.out"; fi

tree=$work/tree
make_tree "$tree"

# The stand-in Bazel: `query --output=streamed_jsonproto ...` prints $STUB_DIR/answer.jsonl, which
# run writes, or fails when $STUB_DIR/query-fails exists, as a query Bazel cannot answer does; when
# $STUB_DIR/query-fails-after-answer exists, it prints the answer and then fails. It keeps each
# call's arguments in $STUB_DIR/calls, a --query_file as the query it holds.
cat > "$work/bazel" <<'SH'
#!/usr/bin/env bash
words=()
for arg in "$@"; do
  case $arg in
    --query_file=*) words+=("$(cat "${arg#--query_file=}")") ;;
    *) words+=("$arg") ;;
  esac
done
printf '%s\n' "${words[*]}" >> "$STUB_DIR/calls"
case " $* " in
  *" query --output=streamed_jsonproto "*)
    if [ -e "$STUB_DIR/query-fails" ]; then
      echo "ERROR: no such package 'broken'" >&2
      exit 7
    fi
    cat "$STUB_DIR/answer.jsonl"
    if [ -e "$STUB_DIR/query-fails-after-answer" ]; then
      echo "ERROR: no such package 'late'" >&2
      exit 7
    fi ;;
  *) echo "stand-in bazel: unexpected $*" >&2; exit 2 ;;
esac
SH
chmod +x "$work/bazel"

# rule <label> <rule class> <attribute JSON>...: a line of streamed_jsonproto.
rule() {
  local name=$1 class=$2
  shift 2
  graph_rule "$name" "$class" \
    "$(printf '%s\n' "$@" | jq -sc '[.[] | select(.name | IN("srcs", "data", "test", "service")) | .. | objects | .stringListValue[]?, .stringValue? // empty]')" \
    '[]' "$@"
}
# set <attribute> <JSON of the value field>: an attribute set explicitly.
set_attr() { printf '{"name":"%s",%s,"explicitlySpecified":true}' "$1" "$2"; }
# graph_rule <label> <rule class> <JSON list of its direct inputs> <JSON list of its outputs>
# <attribute JSON>...: a line of streamed_jsonproto with the rule's inputs and outputs.
graph_rule() {
  local name=$1 class=$2 inputs=$3 outputs=$4
  shift 4
  if [[ $class == *_test && $* != *'"name":"size"'* ]]; then
    set -- "$@" '{"name":"size","stringValue":"small","explicitlySpecified":false}'
  fi
  local IFS=,
  printf '{"type":"RULE","rule":{"name":"%s","ruleClass":"%s","attribute":[%s],"ruleInput":%s,"ruleOutput":%s}}\n' \
    "$name" "$class" "$*" "$inputs" "$outputs"
}
# json_list: each line of stdin as one JSON list of strings.
json_list() { jq -R . | jq -sc .; }
# The lock inputs of the scratch checkout, as labels.
LOCK_INPUTS=(//:bun.lock //:package.json //:web/package.json //:vendor/sdk.tgz //:patches/one.patch)
# What bazel/bun/defs.bzl's macros give every Bun test target, whatever runs first: the tag.
BUN_TAGS=$(set_attr tags '"stringListValue":["bun-runner"]')

declare -A INNER WRAPPER
INNER[tags]=$(set_attr tags '"stringListValue":["ci-inner","manual","no-sandbox","x86_64"]')
INNER[target_compatible_with]=$(set_attr target_compatible_with '"stringListValue":["@platforms//os:linux"]')
INNER[env]=$(set_attr env '"stringDictValue":[{"key":"MODE","value":"ci"}]')
INNER[env_inherit]=$(set_attr env_inherit '"stringListValue":["HOME"]')
INNER[args]=$(set_attr args '"stringListValue":["-test.run","^TestA$$"]')
INNER[data]=$(set_attr data '"stringListValue":["//pkg:all_files","//:bazel_pins"]')
INNER[size]=$(set_attr size '"stringValue":"large"')
INNER[timeout]=$(set_attr timeout '"stringValue":"long"')
WRAPPER[tags]=$(set_attr tags '"stringListValue":["deadline:900","external","no-sandbox","x86_64"]')
WRAPPER[target_compatible_with]=${INNER[target_compatible_with]}
WRAPPER[env]=${INNER[env]}
WRAPPER[env_inherit]=${INNER[env_inherit]}
WRAPPER[args]=$(set_attr args '"stringListValue":["900","$(rootpath :x_test_inner)","-test.run","^TestA$$"]')
WRAPPER[data]=$(set_attr data '"stringListValue":["//pkg:x_test_inner","//pkg:all_files","//:bazel_pins"]')
WRAPPER[size]=${INNER[size]}
WRAPPER[timeout]=$(set_attr timeout '"stringValue":"eternal"')
ATTRS=(tags target_compatible_with env env_inherit args data size timeout)

# wrapper [<attribute>=<its JSON on the wrapper, or nothing to leave it out>]...: the wrapper, its
# attributes changed as given.
wrapper() {
  local -A own=()
  local attr change attributes=()
  for attr in "${ATTRS[@]}"; do own[$attr]=${WRAPPER[$attr]}; done
  for change in "$@"; do own[${change%%=*}]=${change#*=}; done
  for attr in "${ATTRS[@]}"; do
    [ -z "${own[$attr]}" ] || attributes+=("${own[$attr]}")
  done
  rule //pkg:x_test sh_test "${attributes[@]}"
}
# pair [<attribute>=<JSON>]...: the wrapper, its attributes changed as given, and the inner.
pair() {
  wrapper "$@"
  inner
}
# inner [<attribute>=<its JSON on the inner>]...: the inner, its attributes changed as given.
inner() {
  local -A own=()
  local attr change attributes=()
  for attr in "${ATTRS[@]}"; do own[$attr]=${INNER[$attr]}; done
  for change in "$@"; do own[${change%%=*}]=${change#*=}; done
  for attr in "${ATTRS[@]}"; do
    [ -z "${own[$attr]}" ] || attributes+=("${own[$attr]}")
  done
  rule //pkg:x_test_inner go_test "${attributes[@]}"
}

# run <name> [<tree>]: runs the script in the scratch checkout (<tree>, else the shared one) with
# the case's stand-in answer, written to $work/<name>/answer.jsonl from the case's files there:
# rules.jsonl; held, the labels a test holds in its data (pkg/a.test.sh's unless the case writes
# it); and bun, the Bun test targets (//pkg:a_bun_test unless the case writes it), each holding
# every lock input but those the `<label> <target>` lines of missing name for it. Its output is in
# $work/<name>.out and its status in $work/<name>.status.
run() {
  local name=$1 checkout=${2:-$tree} status=0 dir=$work/$1 target fixture
  [ -e "$dir/held" ] || echo '//pkg:a.test.sh' > "$dir/held"
  [ -e "$dir/bun" ] || echo '//pkg:a_bun_test' > "$dir/bun"
  touch "$dir/missing"
  {
    cat "$dir/rules.jsonl"
    [ ! -s "$dir/held" ] || rule //pkg:held_test sh_test "$(set_attr data "\"stringListValue\":$(json_list < "$dir/held")")"
    while read -r target; do
      graph_rule "$target" sh_test \
        "$(printf '%s\n' "${LOCK_INPUTS[@]}" | while read -r label; do grep -qxF "$label $target" "$dir/missing" || echo "$label"; done | json_list)" \
        '[]' "$BUN_TAGS"
    done < "$dir/bun"
  } > "$dir/answer.jsonl"
  fixture=$(< "$dir/rules.jsonl")
  {
    # Oversized wrapper fixtures use literal rows. Other fixture tests are small,
    # except the unlisted medium control.
    if [[ $fixture == *'"name":"//pkg:x_test","ruleClass":'* ]]; then
      case $name in
        left_size)    printf '//pkg:x_test\tmedium\teternal\t900\n' ;;
        left_timeout) printf '//pkg:x_test\tlarge\tlong\t900\n' ;;
        *)            printf '//pkg:x_test\tlarge\teternal\t900\n' ;;
      esac
    fi
    case $name in
      manual|manual_alone|unheld|inner_held) printf '//pkg:x_test_inner\tlarge\tlong\t-\n' ;;
      two_wrappers) printf '//pkg:y_test\tlarge\teternal\t900\n' ;;
      timed_bun_owner|timed_bun_public) printf '//pkg:svc_bun_test\tsmall\tshort\t300\n' ;;
    esac
  } > "$checkout/bazel/test-size-exceptions.tsv"
  STUB_DIR=$dir BAZEL=$work/bazel "$checkout/bazel/test-inventory.sh" ${INVENTORY_ARGS[@]+"${INVENTORY_ARGS[@]}"} \
    > "$work/$name.out" 2>&1 || status=$?
  echo "$status" > "$work/$name.status"
}
# case_dir <name>: the directory of a case's stand-in answers.
case_dir() { mkdir -p "$work/$1"; printf '%s' "$work/$1"; }

echo "good"
pair > "$(case_dir good)/rules.jsonl"
run good
check "it passes" "$(is "$(cat "$work/good.status")" 0)"
check "it counts the inner test" "$(contains "$(cat "$work/good.out")" "each of the 1 inner tests of wrappers")"
check "the test-file check still passes" "$(contains "$(cat "$work/good.out")" "every test file git tracks is in a Bazel test target (1 files")"
check "the graph checks pass" "$(contains "$(cat "$work/good.out")" "every Bun test target that installs holds the lock inputs")"

echo "shared answer"
pair > "$(case_dir shared)/rules.jsonl"
INVENTORY_ARGS=(--rules "$work/shared/graph.jsonl")
run shared
cp "$work/shared.out" "$work/shared.first.out"
check "it passes" "$(is "$(cat "$work/shared.status")" 0)"
check "it asks Bazel once" "$(is "$(wc -l < "$work/shared/calls")" 1)"
check "it writes the whole answer to the file --rules names" "$(is "$(cmp -s "$work/shared/answer.jsonl" "$work/shared/graph.jsonl" && echo same)" same)"
run shared
check "run again, it calls Bazel not at all" "$(is "$(wc -l < "$work/shared/calls")" 1)"
check "and prints the same" "$(is "$(cmp -s "$work/shared.first.out" "$work/shared.out" && echo same)" same)"
INVENTORY_ARGS=()
run shared
check "run without --rules beside that file, it asks Bazel again" "$(is "$(wc -l < "$work/shared/calls")" 2)"
INVENTORY_ARGS=(--rules)
run shared
check "a usage it does not know exits 2" "$(is "$(cat "$work/shared.status")" 2)"
INVENTORY_ARGS=()

echo "timed service chain"
{
  rule //pkg:service_test timed_service_test \
    "$(set_attr service '"stringValue":"//pkg:service_test_service"')" \
    "$(set_attr data '"stringListValue":["//pkg:service_test_service","//pkg:service_test_inner"]')"
  rule //pkg:service_test_service service_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr test '"stringValue":"//pkg:service_test_run"')" \
    "$(set_attr data '"stringListValue":["//pkg:service_test_inner"]')"
  rule //pkg:service_test_run sh_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr data '"stringListValue":["//pkg:service_test_inner"]')"
  rule //pkg:service_test_inner go_test \
    "$(set_attr tags '"stringListValue":["ci-inner","manual"]')"
} > "$(case_dir service_chain)/rules.jsonl"
run service_chain
check "internal service and runner are not reported as leaked manual tests" "$(is "$(cat "$work/service_chain.status")" 0)"
check "the inner is counted" "$(contains "$(cat "$work/service_chain.out")" "each of the 1 inner tests")"


echo "timed service inherits the inner's environment from the service"
{
  rule //pkg:env_test timed_service_test \
    "$(set_attr service '"stringValue":"//pkg:env_test_service"')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_service","//pkg:env_test_inner"]')"
  rule //pkg:env_test_service service_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr test '"stringValue":"//pkg:env_test_run"')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_inner"]')" \
    "$(set_attr env '"stringDictValue":[{"key":"MODE","value":"ci"}]')"
  rule //pkg:env_test_run sh_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_inner"]')"
  rule //pkg:env_test_inner go_test \
    "$(set_attr tags '"stringListValue":["ci-inner","manual"]')" \
    "$(set_attr env '"stringDictValue":[{"key":"MODE","value":"ci"}]')"
} > "$(case_dir service_env)/rules.jsonl"
run service_env
check "the service carries the environment" "$(is "$(cat "$work/service_env.status")" 0)"
{
  rule //pkg:env_test timed_service_test \
    "$(set_attr service '"stringValue":"//pkg:env_test_service"')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_service","//pkg:env_test_inner"]')"
  rule //pkg:env_test_service service_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr test '"stringValue":"//pkg:env_test_run"')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_inner"]')"
  rule //pkg:env_test_run sh_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr data '"stringListValue":["//pkg:env_test_inner"]')"
  rule //pkg:env_test_inner go_test \
    "$(set_attr tags '"stringListValue":["ci-inner","manual"]')" \
    "$(set_attr env '"stringDictValue":[{"key":"MODE","value":"ci"}]')"
} > "$(case_dir service_env_missing)/rules.jsonl"
run service_env_missing
check "a missing environment fails" "$(is "$(cat "$work/service_env_missing.status")" 1)"
check "it names the public target and missing value" \
  "$(contains "$(cat "$work/service_env_missing.out")" "//pkg:env_test_inner sets env MODE=ci and its wrapper //pkg:env_test does not")"
echo "untimed service chain"
{
  rule //pkg:service_test service_test \
    "$(set_attr test '"stringValue":"//pkg:service_test_run"')" \
    "$(set_attr data '"stringListValue":["//pkg:service_test_inner"]')"
  rule //pkg:service_test_run sh_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')" \
    "$(set_attr data '"stringListValue":["//pkg:service_test_inner"]')"
  rule //pkg:service_test_inner go_test \
    "$(set_attr tags '"stringListValue":["ci-inner","manual"]')"
} > "$(case_dir service_untimed)/rules.jsonl"
run service_untimed
check "a service wrapper's internal runner is accepted" "$(is "$(cat "$work/service_untimed.status")" 0)"

echo "a service wrapper's runner without ci-service-inner"
# As //tools/testservices/porttaker:port_hold_check was: the test of a rules_itest service_test,
# tagged manual alone, which the legs would select and run without the environment its
# service_test gives it.
{
  rule //pkg:port_hold_test service_test \
    "$(set_attr test '"stringValue":"//pkg:port_hold_check"')"
  rule //pkg:port_hold_check sh_test \
    "$(set_attr tags '"stringListValue":["manual"]')"
} > "$(case_dir service_runner_selectable)/rules.jsonl"
run service_runner_selectable
check "it fails" "$(is "$(cat "$work/service_runner_selectable.status")" 1)"
check "it names the runner and its wrapper" \
  "$(contains "$(cat "$work/service_runner_selectable.out")" "::error:://pkg:port_hold_check is the test of the service wrapper //pkg:port_hold_test but is not tagged ci-service-inner")"
{
  rule //pkg:slow_test timed_service_test \
    "$(set_attr service '"stringValue":"//pkg:slow_test_service"')" \
    "$(set_attr data '"stringListValue":["//pkg:slow_test_service"]')"
  rule //pkg:slow_test_service service_test \
    "$(set_attr tags '"stringListValue":["manual"]')" \
    "$(set_attr test '"stringValue":"//pkg:slow_test_run"')"
  rule //pkg:slow_test_run sh_test \
    "$(set_attr tags '"stringListValue":["ci-service-inner","manual"]')"
} > "$(case_dir timed_service_selectable)/rules.jsonl"
run timed_service_selectable
check "a timed wrapper's service without ci-service-inner fails too" "$(is "$(cat "$work/timed_service_selectable.status")" 1)"
check "it names the service and its wrapper" \
  "$(contains "$(cat "$work/timed_service_selectable.out")" "::error:://pkg:slow_test_service is the service of the timed service wrapper //pkg:slow_test but is not tagged ci-service-inner")"

echo "manual target in data is not a service just by name"
{
  rule //pkg:ordinary_test sh_test "$(set_attr data '"stringListValue":["//pkg:ordinary_test_service"]')"
  rule //pkg:ordinary_test_service service_test "$(set_attr tags '"stringListValue":["manual"]')"
} > "$(case_dir service_leak)/rules.jsonl"
run service_leak
check "an unowned manual service remains a leak" "$(is "$(cat "$work/service_leak.status")" 1)"
check "the leaked service is named" \
  "$(contains "$(cat "$work/service_leak.out")" "::error:://pkg:ordinary_test_service is tagged manual but not ci-inner")"

echo "no inner"
: > "$(case_dir none)/rules.jsonl"
run none
check "it passes" "$(is "$(cat "$work/none.status")" 0)"
check "it counts no inner test" "$(contains "$(cat "$work/none.out")" "each of the 0 inner tests")"

echo "a non-test direct dependent in the tests' universe"
{
  rule //pkg:outer_test sh_test "$(set_attr data '"stringListValue":["//pkg:inner_files"]')"
  rule //pkg:inner_files filegroup "$(set_attr data '"stringListValue":["//pkg:wrapped_inner"]')"
  rule //pkg:wrapped_inner go_test "$(set_attr tags '"stringListValue":["ci-inner","manual"]')"
} > "$(case_dir non_test_wrapper)/rules.jsonl"
run non_test_wrapper
check "the old rdeps subset includes the filegroup in the test's dependency closure" \
  "$(is "$(cat "$work/non_test_wrapper.status")" 0)"
{
  rule //pkg:inner_files filegroup "$(set_attr data '"stringListValue":["//pkg:wrapped_inner"]')"
  rule //pkg:wrapped_inner go_test "$(set_attr tags '"stringListValue":["ci-inner","manual"]')"
} > "$(case_dir outside_test_universe)/rules.jsonl"
run outside_test_universe
check "a filegroup outside the tests' closure still cannot supply a wrapper" \
  "$(contains "$(cat "$work/outside_test_universe.out")" "::error:://pkg:wrapped_inner is tagged ci-inner, and no test that is not ci-inner holds it in its data")"

echo "manual beside an inner"
# No test holds //pkg:manual_only in its data and it holds no inner, so it is outside the rules
# rdeps(tests(//...), inners, 1) read; only the filegroup beside it holds it.
{
  rule //pkg:outer_test sh_test "$(set_attr data '"stringListValue":["//pkg:inner_files"]')"
  rule //pkg:inner_files filegroup "$(set_attr data '"stringListValue":["//pkg:wrapped_inner","//pkg:manual_only"]')"
  rule //pkg:wrapped_inner go_test "$(set_attr tags '"stringListValue":["ci-inner","manual"]')"
  rule //pkg:manual_only sh_test "$(set_attr tags '"stringListValue":["manual"]')"
} > "$(case_dir manual_beside_inner)/rules.jsonl"
run manual_beside_inner
check "it passes" "$(is "$(cat "$work/manual_beside_inner.status")" 0)"
check "it names no manual test as held in a test's data" \
  "$(is "$(contains "$(cat "$work/manual_beside_inner.out")" "is tagged manual but not ci-inner")" false)"

echo "not manual"
{ wrapper; inner tags="$(set_attr tags '"stringListValue":["ci-inner","no-sandbox","x86_64"]')"; } > "$(case_dir manual)/rules.jsonl"
run manual
check "it fails" "$(is "$(cat "$work/manual.status")" 1)"
check "it names the inner without manual" "$(contains "$(cat "$work/manual.out")" "::error:://pkg:x_test_inner is tagged ci-inner but not manual")"
check "it names nothing else" "$(is "$(grep -c '^::error:://pkg:' "$work/manual.out")" 1)"

echo "manual alone"
{ wrapper; inner tags="$(set_attr tags '"stringListValue":["manual","no-sandbox","x86_64"]')"; } > "$(case_dir manual_alone)/rules.jsonl"
run manual_alone
check "it fails" "$(is "$(cat "$work/manual_alone.status")" 1)"
check "it names the inner and its wrapper" "$(contains "$(cat "$work/manual_alone.out")" "::error:://pkg:x_test_inner is tagged manual but not ci-inner, and //pkg:x_test holds it in its data")"
check "it names nothing else" "$(is "$(grep -c '^::error:://pkg:' "$work/manual_alone.out")" 1)"

echo "held by no test"
inner > "$(case_dir unheld)/rules.jsonl"
run unheld
check "it fails" "$(is "$(cat "$work/unheld.status")" 1)"
check "it names the inner nothing runs" "$(contains "$(cat "$work/unheld.out")" "::error:://pkg:x_test_inner is tagged ci-inner, and no test that is not ci-inner holds it in its data")"

echo "held by an inner"
{
  rule //pkg:other_inner go_test "$(set_attr tags '"stringListValue":["ci-inner","manual"]')" "${WRAPPER[data]}"
  rule //pkg:other_test sh_test "$(set_attr data '"stringListValue":["//pkg:other_inner"]')"
  inner
} > "$(case_dir inner_held)/rules.jsonl"
run inner_held
check "it fails" "$(is "$(cat "$work/inner_held.status")" 1)"
check "an inner's data does not count" "$(contains "$(cat "$work/inner_held.out")" "::error:://pkg:x_test_inner is tagged ci-inner, and no test that is not ci-inner holds it in its data")"

# For each attribute: the wrapper's value without the inner's, and the value the error names.
declare -A LEFT=(
  [tags]="$(set_attr tags '"stringListValue":["deadline:900","external","x86_64"]')|no-sandbox"
  [target_compatible_with]="|@platforms//os:linux"
  [env]="$(set_attr env '"stringDictValue":[{"key":"MODE","value":"local"}]')|MODE=ci"
  [env_inherit]="|HOME"
  [args]="$(set_attr args '"stringListValue":["900","$(rootpath :x_test_inner)"]')|-test.run ^TestA\\$\\$"
  [data]="$(set_attr data '"stringListValue":["//pkg:x_test_inner","//pkg:all_files"]')|//:bazel_pins"
  [size]='{"name":"size","stringValue":"medium"}|large'
  [timeout]="|long"
)
for attr in "${ATTRS[@]}"; do
  echo "$attr left on the inner"
  wrapper_value=${LEFT[$attr]%|*}
  named=${LEFT[$attr]##*|}
  pair "$attr=$wrapper_value" > "$(case_dir "left_$attr")/rules.jsonl"
  run "left_$attr"
  check "it fails" "$(is "$(cat "$work/left_$attr.status")" 1)"
  check "it names the inner, $attr, its value and the wrapper" \
    "$(contains "$(cat "$work/left_$attr.out")" "::error:://pkg:x_test_inner sets $attr $named and its wrapper //pkg:x_test does not")"
  check "it names nothing else" "$(is "$(grep -c '^::error:://pkg:' "$work/left_$attr.out")" 1)"
done

echo "one wrapper short"
# Two public wrappers hold the same inner: //pkg:x_test carries every attribute the inner sets,
# and //pkg:y_test carries all of them but env.
{
  pair
  rule //pkg:y_test sh_test "${WRAPPER[tags]}" "${WRAPPER[target_compatible_with]}" "${WRAPPER[env_inherit]}" \
    "${WRAPPER[args]}" "${WRAPPER[data]}" "${WRAPPER[size]}" "${WRAPPER[timeout]}"
} > "$(case_dir two_wrappers)/rules.jsonl"
run two_wrappers
check "it fails" "$(is "$(cat "$work/two_wrappers.status")" 1)"
check "it names the inner, env, its value and the wrapper without it" \
  "$(contains "$(cat "$work/two_wrappers.out")" "::error:://pkg:x_test_inner sets env MODE=ci and its wrapper //pkg:y_test does not")"
check "it names nothing else, the wrapper with every attribute among them" \
  "$(is "$(grep -c '^::error:://pkg:' "$work/two_wrappers.out")" 1)"

echo "file in no target"
pair > "$(case_dir file)/rules.jsonl"
: > "$work/file/held"
run file
check "it fails" "$(is "$(cat "$work/file.status")" 1)"
check "it names the test file" "$(contains "$(cat "$work/file.out")" "::error file=pkg/a.test.sh::pkg/a.test.sh is in no Bazel test target")"
check "the wrappers' check still runs and passes" "$(contains "$(cat "$work/file.out")" "each of the 1 inner tests of wrappers")"
check "the graph checks still run and pass" "$(contains "$(cat "$work/file.out")" "every Bun test target that installs holds the lock inputs")"

echo "data of no sh_test"
{ pair; rule //pkg:a_py_test py_test "$(set_attr data '"stringListValue":["//pkg:a.test.sh"]')"; } > "$(case_dir py_data)/rules.jsonl"
: > "$work/py_data/held"
run py_data
check "it fails" "$(is "$(cat "$work/py_data.status")" 1)"
check "it names the test file" "$(contains "$(cat "$work/py_data.out")" "::error file=pkg/a.test.sh::pkg/a.test.sh is in no Bazel test target")"

echo "file in a filegroup"
# The harness reaches an sh_test only through a filegroup in its data: an input of the test, not a
# test it runs.
{
  pair
  rule //pkg:a_files filegroup "$(set_attr srcs '"stringListValue":["//pkg:a.test.sh"]')"
  rule //pkg:a_test sh_test "$(set_attr data '"stringListValue":["//pkg:a_files"]')"
} > "$(case_dir filegroup_data)/rules.jsonl"
: > "$work/filegroup_data/held"
run filegroup_data
check "it fails" "$(is "$(cat "$work/filegroup_data.status")" 1)"
check "it names the test file" "$(contains "$(cat "$work/filegroup_data.out")" "::error file=pkg/a.test.sh::pkg/a.test.sh is in no Bazel test target")"
check "it names nothing else" "$(is "$(grep -c '^::error file=' "$work/filegroup_data.out")" 1)"

echo "Bun file beside one"
make_tree "$work/tree-bun"
: > "$work/tree-bun/pkg/a.test.ts"
: > "$work/tree-bun/pkg/b.test.ts"
git -C "$work/tree-bun" add -A
pair > "$(case_dir bun_beside)/rules.jsonl"
printf '%s\n' //pkg:a.test.sh //pkg:a.test.ts > "$work/bun_beside/held"
run bun_beside "$work/tree-bun"
check "it fails" "$(is "$(cat "$work/bun_beside.status")" 1)"
check "it names the file and the target that holds the one beside it" \
  "$(contains "$(cat "$work/bun_beside.out")" "::error file=pkg/b.test.ts::pkg/b.test.ts is in no Bazel test target: add it to //pkg:held_test, the test targets that hold pkg/a.test.ts, or name it")"
check "it names nothing else" "$(is "$(grep -c '^::error file=' "$work/bun_beside.out")" 1)"

echo "Bun file beside one read through another test attribute"
{
  pair
  rule //pkg:also_reads_test py_test "$(set_attr data '"stringListValue":["//pkg:a.test.ts"]')"
} > "$(case_dir bun_beside_readers)/rules.jsonl"
printf '%s\n' //pkg:a.test.sh //pkg:a.test.ts > "$work/bun_beside_readers/held"
run bun_beside_readers "$work/tree-bun"
check "the repair names every direct test reader, as tests(rdeps(..., 1)) did" \
  "$(contains "$(cat "$work/bun_beside_readers.out")" "::error file=pkg/b.test.ts::pkg/b.test.ts is in no Bazel test target: add it to //pkg:also_reads_test //pkg:held_test, the test targets that hold pkg/a.test.ts, or name it")"

echo "Go file in an inner"
# A Go test file that only the inner of a wrapper holds: Gazelle's go_test is the inner (tagged
# ci-inner and manual), and the public test is an sh_test whose srcs hold no Go file.
make_tree "$work/tree-go"
printf 'package pkg\n' > "$work/tree-go/pkg/x_test.go"
git -C "$work/tree-go" add -A
inner_srcs=$(set_attr srcs '"stringListValue":["//pkg:x_test.go"]')
{ wrapper; rule //pkg:x_test_inner go_test "${INNER[tags]}" "${INNER[data]}" "$inner_srcs"; } > "$(case_dir go_inner)/rules.jsonl"
run go_inner "$work/tree-go"
check "it passes" "$(is "$(cat "$work/go_inner.status")" 0)"
check "it counts the Go file beside the harness" \
  "$(contains "$(cat "$work/go_inner.out")" "every test file git tracks is in a Bazel test target (2 files")"
{ wrapper; rule //pkg:x_test_inner go_test "${INNER[tags]}" "${INNER[data]}"; } > "$(case_dir go_none)/rules.jsonl"
run go_none "$work/tree-go"
check "the same file in the srcs of no go_test fails" "$(is "$(cat "$work/go_none.status")" 1)"
check "it names the Go file" \
  "$(contains "$(cat "$work/go_none.out")" "::error file=pkg/x_test.go::pkg/x_test.go is in the srcs of no go_test target")"

echo "Go file in an sh_test"
# A Go test file runs only from the srcs of a go_test, so the srcs of an sh_test do not count.
{
  wrapper
  rule //pkg:x_test_inner go_test "${INNER[tags]}" "${INNER[data]}"
  rule //pkg:x_sh_test sh_test "$(set_attr srcs '"stringListValue":["//pkg:x_test.go"]')"
} > "$(case_dir go_sh_srcs)/rules.jsonl"
run go_sh_srcs "$work/tree-go"
check "it fails" "$(is "$(cat "$work/go_sh_srcs.status")" 1)"
check "it names the Go file" \
  "$(contains "$(cat "$work/go_sh_srcs.out")" "::error file=pkg/x_test.go::pkg/x_test.go is in the srcs of no go_test target")"
check "it names nothing else" "$(is "$(grep -c '^::error file=' "$work/go_sh_srcs.out")" 1)"

echo "excluded"
# Two files EXCLUDED names, one under a pattern whose * crosses directories and one it names whole,
# need no target and count as excluded; a file beside them that no pattern matches still fails.
make_tree "$work/tree-excluded"
mkdir -p "$work/tree-excluded/scripts/nats-census/cmd" "$work/tree-excluded/docs/research/internet-of-cognition"
printf 'package cmd\n' > "$work/tree-excluded/scripts/nats-census/cmd/a_test.go"
printf '#!/usr/bin/env bash\n' > "$work/tree-excluded/docs/research/internet-of-cognition/check.test.sh"
git -C "$work/tree-excluded" add -A
pair > "$(case_dir excluded)/rules.jsonl"
run excluded "$work/tree-excluded"
check "it passes" "$(is "$(cat "$work/excluded.status")" 0)"
check "it counts both as excluded and checks the harness alone" \
  "$(contains "$(cat "$work/excluded.out")" "every test file git tracks is in a Bazel test target (1 files; 2 excluded with a reason)")"
mkdir -p "$work/tree-excluded/scripts/nats-census-copy"
printf 'package copy\n' > "$work/tree-excluded/scripts/nats-census-copy/a_test.go"
git -C "$work/tree-excluded" add -A
pair > "$(case_dir excluded_miss)/rules.jsonl"
run excluded_miss "$work/tree-excluded"
check "a file no pattern matches fails" "$(is "$(cat "$work/excluded_miss.status")" 1)"
check "it names that file alone" \
  "$(contains "$(cat "$work/excluded_miss.out")" "::error file=scripts/nats-census-copy/a_test.go::scripts/nats-census-copy/a_test.go is in the srcs of no go_test target")"
check "it names nothing else" "$(is "$(grep -c '^::error file=' "$work/excluded_miss.out")" 1)"

echo "query fails"
pair > "$(case_dir query)/rules.jsonl"
touch "$work/query/query-fails"
run query
check "it fails" "$(is "$(cat "$work/query.status")" 1)"
check "it says the query failed, with Bazel's error" \
  "$(contains "$(cat "$work/query.out")" "^::error::bazel query //... failed, so this check cannot say which test files a target holds, how the wrappers hold their inner tests")"
check "Bazel's error is shown" "$(contains "$(cat "$work/query.out")" "no such package 'broken'")"

echo "query fails after its answer"
# Bazel prints the whole graph of the good case, and then fails: what it printed is no answer.
pair > "$(case_dir query_late)/rules.jsonl"
touch "$work/query_late/query-fails-after-answer"
run query_late
check "it fails" "$(is "$(cat "$work/query_late.status")" 1)"
check "it says the query failed, with Bazel's error" \
  "$(contains "$(cat "$work/query_late.out")" "^::error::bazel query //... failed, so this check cannot say which test files a target holds")"
check "Bazel's error is shown" "$(contains "$(cat "$work/query_late.out")" "no such package 'late'")"
check "it prints no check's summary" \
  "$(is "$(grep -cE 'every test file git tracks is in a Bazel test target|each of the [0-9]+ inner tests|every Bun test target that installs' "$work/query_late.out" || true)" 0)"

for input in "${LOCK_INPUTS[@]}"; do
  echo "lock input missing: $input"
  name=lock_${input//[^a-z]/_}
  pair > "$(case_dir "$name")/rules.jsonl"
  echo "$input //pkg:a_bun_test" > "$work/$name/missing"
  run "$name"
  check "it fails" "$(is "$(cat "$work/$name.status")" 1)"
  check "it names the target and the lock input" \
    "$(contains "$(cat "$work/$name.out")" "::error:://pkg:a_bun_test: $input is no input of it, and every Bun test target that installs must hold it")"
  check "it names nothing else" "$(is "$(grep -c '^::error::' "$work/$name.out")" 1)"
done
echo "lock inputs missing on a target tagged bun-no-install"
{ pair; graph_rule //pkg:plain_bun_test sh_test '[]' '[]' "$(set_attr tags '"stringListValue":["bun-runner","bun-no-install"]')"; } > "$(case_dir no_install)/rules.jsonl"
run no_install
check "it passes" "$(is "$(cat "$work/no_install.status")" 0)"

echo "lock inputs missing on a Bun target that runs the runner from its data"
# A requires-docker bun_test (bazel/bun/defs.bzl) runs with-tools.sh, which runs the runner its
# data holds: it installs, so it must hold the lock inputs, as //packages/envoy-client:bun_test
# does. A harness that holds the runner in its data to test it runs harness.sh, and is no Bun test
# target.
{
  pair
  graph_rule //pkg:docker_bun_test sh_test '["//bazel/bun:runner.sh"]' '[]' \
    "$(set_attr srcs '"stringListValue":["//bazel/tools:with-tools.sh"]')" \
    "$(set_attr data '"stringListValue":["//bazel/bun:runner.sh"]')" "$BUN_TAGS"
  graph_rule //pkg:runner_harness_test sh_test '["//bazel/bun:runner.sh"]' '[]' \
    "$(set_attr srcs '"stringListValue":["//bazel/sh:harness.sh"]')" \
    "$(set_attr data '"stringListValue":["//bazel/bun:runner.sh"]')"
} > "$(case_dir wrapped_bun)/rules.jsonl"
run wrapped_bun
check "it fails" "$(is "$(cat "$work/wrapped_bun.status")" 1)"
check "it names the wrapped target and the lock file" \
  "$(contains "$(cat "$work/wrapped_bun.out")" "::error:://pkg:docker_bun_test: //:bun.lock is no input of it, and every Bun test target that installs must hold it")"
check "it names each of the five lock inputs, and no harness" \
  "$(is "$(grep -c '^::error::' "$work/wrapped_bun.out")" 5)"

echo "a timed Bun service owner with no install"
# The inner runs the runner and carries bun-runner.
timed_owner() {
  pair
  graph_rule //pkg:svc_bun_test timed_service_test '["//pkg:svc_bun_test_service","//bazel/bun:runner.sh"]' '[]' \
    "$(set_attr tags "\"stringListValue\":[$1\"bun-no-install\",\"block-network\",\"deadline:300\"]")" \
    "$(set_attr service '"stringValue":"//pkg:svc_bun_test_service"')"
  graph_rule //pkg:svc_bun_test_service service_test '["//pkg:svc_bun_test_inner","//bazel/bun:runner.sh"]' '[]' \
    "$(set_attr tags '"stringListValue":["manual","ci-service-inner"]')" \
    "$(set_attr test '"stringValue":"//pkg:svc_bun_test_inner"')"
  graph_rule //pkg:svc_bun_test_inner sh_test '["//bazel/bun:runner.sh"]' '[]' \
    "$(set_attr srcs '"stringListValue":["//bazel/bun:runner.sh"]')" \
    "$(set_attr tags '"stringListValue":["manual","ci-service-inner","bun-runner","bun-no-install"]')"
}
timed_owner "" > "$(case_dir timed_bun_owner)/rules.jsonl"
run timed_bun_owner
check "it passes" "$(is "$(cat "$work/timed_bun_owner.status")" 0)"
timed_owner '"bun-runner",' > "$(case_dir timed_bun_public)/rules.jsonl"
run timed_bun_public
check "with bun-runner on its public test, it fails" "$(is "$(cat "$work/timed_bun_public.status")" 1)"
check "it names the public test" \
  "$(contains "$(cat "$work/timed_bun_public.out")" "::error:://pkg:svc_bun_test: a timed_service_test carries the tag bun-runner")"

echo "lock inputs held through others"
# bun.lock through the output file of a rule that reads it, the rest through a filegroup.
through() {
  pair
  graph_rule //:bun_install_inputs filegroup '["//:package.json","//:web/package.json","//:vendor/sdk.tgz","//:patches/one.patch"]' '[]'
  graph_rule //:lock_copy genrule '["//:bun.lock"]' "$1"
  graph_rule //pkg:a_bun_test sh_test '["//:bun_install_inputs","//:lock_copy.txt"]' '[]' "$BUN_TAGS"
}
through '["//:lock_copy.txt"]' > "$(case_dir through)/rules.jsonl"
: > "$work/through/bun"
run through
check "it passes" "$(is "$(cat "$work/through.status")" 0)"
through '[]' > "$(case_dir through_cut)/rules.jsonl"
: > "$work/through_cut/bun"
run through_cut
check "without the rule's output, bun.lock reaches the target no more, which fails naming both" \
  "$(contains "$(cat "$work/through_cut.out")" "::error:://pkg:a_bun_test: //:bun.lock is no input of it")"
check "it names nothing else" "$(is "$(grep -c '^::error::' "$work/through_cut.out")" 1)"

echo "no Bun test target"
pair > "$(case_dir nobun)/rules.jsonl"
: > "$work/nobun/bun"
run nobun
check "it fails" "$(is "$(cat "$work/nobun.status")" 1)"
check "it says no target carries the Bun macros' tag" \
  "$(contains "$(cat "$work/nobun.out")" "::error::no test target carries the tag bun-runner, which bazel/bun/defs.bzl gives each that runs //bazel/bun:runner.sh, so no Bun test target exists")"

echo "answer lost a test"
make_tree "$work/tree-f1"
printf '# changed: pkg/go.sum\n# expect: //pkg:x_test\n//pkg:other_test\n' > "$work/tree-f1/bazel/testdata/f1/go-sum.txt"
printf '# changed: gone/MODULE.bazel.lock\n# expect: //pkg:x_test\n//pkg:x_test\n' > "$work/tree-f1/bazel/testdata/f1/module-bazel-lock.txt"
pair > "$(case_dir f1)/rules.jsonl"
run f1 "$work/tree-f1"
check "it fails" "$(is "$(cat "$work/f1.status")" 1)"
check "it names the fixture and the test its answer lost" \
  "$(contains "$(cat "$work/f1.out")" "::error::bazel/testdata/f1/go-sum.txt: bazel-diff's answer for the change to pkg/go.sum does not name //pkg:x_test")"
check "it names a fixture whose changed file git tracks no more" \
  "$(contains "$(cat "$work/f1.out")" "::error::bazel/testdata/f1/module-bazel-lock.txt: its change edits gone/MODULE.bazel.lock, which git tracks no more")"
check "it names nothing else" "$(is "$(grep -c '^::error::' "$work/f1.out")" 2)"

echo "test size ratchet through the inventory command"
pair > "$(case_dir ratchet_shell)/rules.jsonl"
rule //pkg:new_medium sh_test '{"name":"size","stringValue":"medium","explicitlySpecified":false}' \
  "$(set_attr tags '"stringListValue":["manual"]')" >> "$work/ratchet_shell/rules.jsonl"
run ratchet_shell
check "the unlisted medium test fails" "$(is "$(cat "$work/ratchet_shell.status")" 1)"
check "the shell exposes the ratchet diagnostic" \
  "$(contains "$(cat "$work/ratchet_shell.out")" '^::error::test size ratchet: //pkg:new_medium: unlisted test budget')"
summary "test-inventory.sh holds every test file to a target, each ci-inner test to its wrapper, and the lock inputs and bazel-diff's lock answers to the tests that read them"
