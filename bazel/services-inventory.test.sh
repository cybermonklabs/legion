#!/usr/bin/env bash
# Tests for bazel/services-inventory.sh: one row for each rule it holds, each planting one fault
# and checking that the run fails and names the target or the line; the rows that pass; and the
# tree at #6877's head, where nothing is wrapped yet, so rules 1, 4 and 6 break.
#
# Each row builds a checkout of its own under $work from a fixture of
# bazel/testdata/services-inventory/: its .bazelrc, its .github/workflows/ci-job-*.yaml, its
# bazel/go/services-kept.txt and bazel/go/services-r10-exceptions.txt where the fixture holds them
# (the program reads a missing one as empty), and its selections.txt where it holds one, at
# packages/envoy/internal/testnats/testdata/hooked/selections.txt. Bazel is a stand-in that answers
# each query from the fixture's queries/ file whose first line is that very command, and logs each
# query.
#
# head/ is the tree at 4ba204e8 (the head of #6877): bazelrc and the two workflows
# are copies of .bazelrc, ci-job-daemon-go.yaml and ci-job-pi-envoy.yaml there; queries/ holds what
# bazel/services-inventory.sh asked the pod's Bazel there, captured through bazelisk v1.31.0
# (Bazel 8.9.0) with each command in its header:
#   bazel query --output=label 'kind(rule, //bazel/...)'
#   bazel query --output=label 'kind("go_test rule", rdeps(//..., set(//packages/daemon/internal/testpg/testdb:testdb //packages/envoy/internal/testpg/testdb:testdb)))'
#   bazel query --output=label 'kind("go_test rule", rdeps(//..., set(//packages/daemon/internal/testnats:testnats //packages/envoy/internal/testnats:testnats)))'
#   bazel query --output=label 'attr(generator_function, harness_test, //packages/envoy/scripts:all) intersect attr(args, "forced-order", //packages/envoy/scripts:all)'
#   bazel query --output=streamed_jsonproto --proto:output_rule_attrs=tags,env,services,test,so_reuseport_aware --noproto:rule_inputs_and_outputs --noproto:locations '<the four above> + kind("service_test rule", //...) + kind("itest_service rule", //bazel/...)'
# The program has since added env_inherit to that attribute list, so head/'s rules.jsonl gives the
# command it asks now on its first line, over the records as captured; its header says why the
# answer checks the same.
# The pinned server binaries are not in that tree, so the program asks no runfiles-binary query
# there. Once plan task pg-binary lands, that class's answer is captured with
#   bazel query --output=label 'let bin = rdeps(//..., set(//bazel/postgres:postgres //bazel/postgres:postgres16 //bazel/postgres:pgbouncer //bazel/seaweedfs:weed)) in kind("go_test rule", $bin) + kind("service_test rule", $bin)'
# (the labels of PINNED in bazel/services-inventory.sh, those that the tree holds).
#
# moved/ is the shape after plan tasks pg-binary, pg-macro, servers, nats-versions and move, which
# no tree has yet, so it is written by hand from head/'s labels: three wrapped Postgres targets
# (<name>_inner, <name>_run and the service_test <name>), two kept ones, two excepted ones, a NATS
# target, two version harnesses, tests3_test and the macro's own test, and the itest_services. Its
# .bazelrc is head/'s without its two NATS lines; its kept file is not empty, so the three Postgres
# lines stay. Its selections.txt holds the args of both version harnesses, which its rules.jsonl
# gives them as the query of plan task nats-versions' tree answers them. A row edits a copy of it
# to plant its fault.
# The moved fixture also keeps formal-models' conditional Postgres route for its actual
# go_binary client. Rule 6's three independent program-client controls change only its binary
# kind, its same-job execution or its executing step's URL; other class controls stay unchanged.
#
# No case reaches the network or runs Bazel.
#
# Run from anywhere: bazel/services-inventory.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
inventory="$script_dir/services-inventory.sh"
fixtures="$script_dir/testdata/services-inventory"
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

# The stand-in Bazel: `query <flag>... <expression>`, answered from the file of STUB_QUERIES whose
# first line is `# bazel query <flag>... '<expression>'`, less its # lines. It logs each command
# to STUB_LOG. STUB_FAIL makes every query fail; a command no file answers fails too.
cat > "$work/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = query ] || { echo "stand-in bazel: $* is no query" >&2; exit 2; }
command="# bazel"
for arg in "${@:1:$#-1}"; do command+=" $arg"; done
command+=" '${!#}'"
printf '%s\n' "$command" >> "$STUB_LOG"
if [ -n "${STUB_FAIL:-}" ]; then
  echo "ERROR: the stand-in fails every query" >&2
  exit 7
fi
for answer in "$STUB_QUERIES"/*; do
  if [ "$(head -n 1 "$answer")" = "$command" ]; then
    sed '/^#/d' "$answer"
    exit 0
  fi
done
echo "stand-in bazel: no file of $STUB_QUERIES answers $command" >&2
exit 2
STUB
chmod +x "$work/bazel"

tab=$'\t'
selections=packages/envoy/internal/testnats/testdata/hooked/selections.txt
kept_line() { printf '%s\t%s\t%s\n' "$@"; }

# checkout <fixture> <name>: a checkout at $work/<name> from bazel/testdata/services-inventory/
# <fixture>, with its queries at $work/<name>.queries; sets root.
checkout() {
  local from="$fixtures/$1" file
  root="$work/$2"
  mkdir -p "$root/.github/workflows" "$root/bazel/go"
  if [ -f "$from/bazelrc" ]; then
    cp "$from/bazelrc" "$root/.bazelrc"
  else
    grep -v LEGION_TEST_NATS "$fixtures/head/bazelrc" > "$root/.bazelrc"
  fi
  cp "$from"/workflows/*.yaml "$root/.github/workflows/"
  for file in services-kept.txt services-r10-exceptions.txt; do
    [ ! -f "$from/$file" ] || cp "$from/$file" "$root/bazel/go/$file"
  done
  if [ -f "$from/selections.txt" ]; then
    mkdir -p "$root/$(dirname "$selections")"
    cp "$from/selections.txt" "$root/$selections"
  fi
  cp -R "$from/queries" "$root.queries"
}

# run [<argument>...]: the program over $root with the stand-in. Sets out (its stdout and stderr),
# status, and asked (the commands the stand-in answered, one a line).
run() {
  : > "$root.log"
  status=0
  out=$(BAZEL="$work/bazel" STUB_QUERIES="$root.queries" STUB_LOG="$root.log" SERVICES_INVENTORY_ROOT="$root" \
    "$inventory" "$@" 2>&1) || status=$?
  asked=$(cat "$root.log")
}

# has <text> <string>...: true when the text holds each string as it is (no pattern).
has() {
  local text=$1 string
  shift
  for string; do
    grep -qF -- "$string" <<<"$text" || { echo false; return; }
  done
  echo true
}
errors() { grep -c '^::error' <<<"$out" || true; }

# rules <jq argument>...: applies a jq filter to each target of $root's rules.jsonl, keeping its
# header.
rules() {
  local file="$root.queries/rules.jsonl"
  { grep '^#' "$file"; grep -v '^#' "$file" | jq -c "$@"; } > "$file.new"
  mv "$file.new" "$file"
}
# tags <label> <JSON list>: the target's tags.
tags() {
  # shellcheck disable=SC2016 # a jq program: $label and $tags are jq's
  rules --arg label "$1" --argjson tags "$2" '
    if .rule.name == $label then
      .rule.attribute |= map(select(.name != "tags")) + [{name: "tags", type: "STRING_LIST", stringListValue: $tags, explicitlySpecified: true, nodep: false}]
    else . end'
}
# data <label> <label>: the target's data holds the second label.
data() {
  # shellcheck disable=SC2016 # a jq program: $label and $file are jq's
  rules --arg label "$1" --arg file "$2" '
    if .rule.name == $label then
      .rule.attribute += [{name: "data", type: "LABEL_LIST", stringListValue: [$file], explicitlySpecified: true, nodep: false}]
    else . end'
}
# drop <queries file> <label>: the query's answer without the label.
drop() {
  local file="$root.queries/$1"
  grep -vxF -- "$2" "$file" > "$file.new"
  mv "$file.new" "$file"
}
kept_file() { printf '%s\n' "$root/bazel/go/services-kept.txt"; }
exceptions_file() { printf '%s\n' "$root/bazel/go/services-r10-exceptions.txt"; }
# The content hash of the approved test-isolation spec version, which the program's APPROVED holds
# and moved/'s exceptions file names on each line.
approved=sha256:30d59e9abf6a6fcc1e666946597f360e6a9df2138dff4ee9d2202986a8ba3a6d
# no_service <label> [<env JSON object>] [<env_inherit JSON list>]: a Postgres and NATS member
# tagged no-test-services, a go_test_part as bazel/go/defs.bzl writes it: its env gives each
# Postgres URL and each NATS URL a job runs empty unless the second argument (empty or absent for
# that default) names its env, and it has an env_inherit attribute only where the third argument
# names its list.
no_service() {
  local env=${2:-'{"GOPROXY": "off", "BROKER_TEST_DATABASE_URL": "", "DISPATCH_PG_STAT_DATABASE_URL": "", "DISPATCH_TEST_DATABASE_URL": "", "LEGION_TEST_NATS_MONITOR_URL": "", "LEGION_TEST_NATS_URL": "", "LEGION_TEST_PG_DSN": ""}'}
  local inherit=${3:-[]}
  echo "$1" >> "$root.queries/postgres.txt"
  echo "$1" >> "$root.queries/nats.txt"
  # shellcheck disable=SC2016 # a jq program: $label, $env and $inherit are jq's
  jq -cn --arg label "$1" --argjson env "$env" --argjson inherit "$inherit" '{type: "RULE", rule: {name: $label, ruleClass: "go_test", attribute: ([
    {name: "env", type: "STRING_DICT", stringDictValue: ($env | to_entries | map({key, value})), explicitlySpecified: true},
    {name: "tags", type: "STRING_LIST", stringListValue: ["exclusive", "no-sandbox", "no-test-services", "requires-network"], explicitlySpecified: true, nodep: false}]
    + (if $inherit == [] then [] else [{name: "env_inherit", type: "STRING_LIST", stringListValue: $inherit, explicitlySpecified: true, nodep: false}] end))}}' \
    >> "$root.queries/rules.jsonl"
}
alone=//packages/envoy/loadtest:loadtest_alone_test

echo "case: the tree at #6877's head breaks rules 1, 4 and 6, naming each target and line"
checkout head head
run
check "exits 1" "$(is "$status" 1)"
check "rule 1 names a Postgres target that no service_test wraps and no file names" \
  "$(has "$out" "::error:://packages/daemon/internal/store:store_test reaches testdb, but no service_test of //bazel/postgres:server wraps it and it is no line of bazel/go/services-kept.txt or bazel/go/services-r10-exceptions.txt")"
check "rule 1 names each of the 135 Postgres members" "$(is "$(grep -c '(rule 1)$' <<<"$out")" 135)"
check "rule 4 names a NATS member without block-network" \
  "$(has "$out" "::error:://packages/daemon/internal/natsauth:natsauth_test carries no block-network tag, but it owns its servers (itself, in the nats class): tag it block-network (rule 4)")"
check "and its no-sandbox" "$(has "$out" "::error:://packages/daemon/internal/natsauth:natsauth_test carries no-sandbox, but it owns its servers")"
check "rule 4 names a version harness without block-network" \
  "$(has "$out" "::error:://packages/envoy/scripts:forced_order_daemon_test carries no block-network tag, but it owns its servers (itself, in the version-harness class)")"
check "rule 4 leaves out a Postgres member that rule 1 names: an unwrapped target owns nothing yet" \
  "$(is "$(has "$out" "::error:://packages/daemon/internal/store:store_test carries")" false)"
check "rule 6 names .bazelrc's NATS lines" \
  "$(has "$out" "::error file=.bazelrc,line=63::.bazelrc:63 passes LEGION_TEST_NATS_URL to the tests" "::error file=.bazelrc,line=64::.bazelrc:64 passes LEGION_TEST_NATS_MONITOR_URL to the tests")"
check "and, with no kept file, its three Postgres lines" \
  "$(has "$out" "::error file=.bazelrc,line=60::.bazelrc:60 passes LEGION_TEST_PG_DSN to the tests, but bazel/go/services-kept.txt names no target" ".bazelrc:61 passes DISPATCH_TEST_DATABASE_URL" ".bazelrc:62 passes BROKER_TEST_DATABASE_URL")"
check "rule 6 names each job service that names no target: daemon-go's three Postgres services and pi-envoy's NATS" \
  "$(has "$out" "::error file=.github/workflows/ci-job-daemon-go.yaml,line=120::job daemon-go-legs of .github/workflows/ci-job-daemon-go.yaml starts the postgres service for no target it names" "line=298::job daemon-go-race-legs" "line=472::job daemon-go-race-rest" "::error file=.github/workflows/ci-job-pi-envoy.yaml,line=59::job pi-envoy of .github/workflows/ci-job-pi-envoy.yaml starts the nats service for no target it names")"
check "a notice names each pinned binary the tree lacks" \
  "$(is "$(grep -c '^::notice:://bazel/.*is no target of this tree yet' <<<"$out")" 4)"
check "so it asks no runfiles-binary query, and no kinds when no service names a target: five queries in all" \
  "$(is "$(wc -l <<<"$asked")/$(has "$asked" "kind(test, ")" "5/false")"
check "it ends with the count" "$(has "$out" "::error::the services class breaks its rules $(($(errors) - 1)) times")"

echo "case: --members at the head lists each member once with its classes, and checks nothing"
run --members
check "exits 0" "$(is "$status" 0)"
check "176 members: 135 Postgres and 73 NATS (170 targets) and 6 version harnesses" "$(is "$(grep -vc '^::notice' <<<"$out")" 176)"
check "a target of both classes" "$(has "$out" "//packages/envoy/internal/dispatch/api:api_test${tab}postgres,nats")"
check "a version harness" "$(has "$out" "//packages/envoy/scripts:forced_order_test${tab}version-harness")"
check "no error" "$(is "$(errors)" 0)"

echo "case: the moved tree holds every rule"
checkout moved moved
run
check "exits 0" "$(is "$status" 0)"
check "says so, with each class" \
  "$(is "$(grep -v '^::notice' <<<"$out")" "the services class holds its rules: 6 Postgres members (3 wrapped), 5 NATS members, 2 version-harness members, 6 runfiles-binary members; 2 kept, 2 excepted")"
check "asks the runfiles-binary query over the two pinned targets the tree holds" \
  "$(has "$asked" "# bazel query --output=label 'let bin = rdeps(//..., set(//bazel/postgres:postgres //bazel/seaweedfs:weed)) in kind(\"go_test rule\", \$bin) + kind(\"service_test rule\", \$bin)'")"
check "and names the two it lacks" \
  "$(has "$out" "::notice:://bazel/postgres:postgres16, a pinned server binary" "::notice:://bazel/postgres:pgbouncer, a pinned server binary")"
check "a NATS member on the exceptions file (smoke_test) keeps no-sandbox, and a kept one (api_pg_stat_test) too" \
  "$(is "$(has "$out" "smoke_test carries")/$(has "$out" "api_pg_stat_test carries")" false/false)"

echo "case: --members lists a wrapped target by its go_test and its service_test"
run --members
check "the go_test is in the Postgres and runfiles-binary classes" \
  "$(has "$out" "//packages/daemon/internal/launcher:launcher_test_inner${tab}postgres,runfiles-binary")"
check "its service_test in the runfiles-binary class" "$(has "$out" "//packages/daemon/internal/launcher:launcher_test${tab}runfiles-binary")"

echo "case: rule 8, a member tagged no-test-services keeps its classes in --members and adds no-service"
checkout moved r8-members
no_service "$alone"
run --members
check "exits 0" "$(is "$status" 0)"
check "its line holds its classes and no-service" "$(has "$out" "$alone${tab}postgres,nats,no-service")"
check "an ordinary member's line is as it was" "$(has "$out" "//packages/envoy/internal/kvwatch:kvwatch_test${tab}nats")"

echo "case: rule 8, a no-service member is neither wrapped nor kept nor an owner, and passes"
run
check "exits 0" "$(is "$status" 0)"
check "rules 1 and 4 leave it out, and the count names it" \
  "$(is "$(grep -v '^::notice' <<<"$out")" "the services class holds its rules: 7 Postgres members (3 wrapped), 6 NATS members, 2 version-harness members, 6 runfiles-binary members; 2 kept, 2 excepted; 1 no-service")"

echo "case: rule 8, a no-service member that a service_test wraps"
checkout moved r8-wrapped
tags //packages/daemon/internal/store:store_test_inner '["manual", "no-test-services"]'
run
check "exits 1" "$(is "$status" 1)"
check "names it and its service_test" \
  "$(has "$out" "::error:://packages/daemon/internal/store:store_test_inner is tagged no-test-services, its tests need no server, but the service_test //packages/daemon/internal/store:store_test starts servers for it")"

echo "case: rule 8, a no-service member on the kept file"
checkout moved r8-kept
no_service "$alone"
kept_line "$alone" postgres "half-limit plain 1s/300s" >> "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the line" \
  "$(has "$out" "::error file=bazel/go/services-kept.txt,line=4::bazel/go/services-kept.txt:4 names $alone, which is tagged no-test-services")"

echo "case: rule 8, a no-service member whose env gives a Postgres URL, a NATS URL, or none"
checkout moved r8-url
no_service "$alone" '{"GOPROXY": "off", "BROKER_TEST_DATABASE_URL": "", "DISPATCH_PG_STAT_DATABASE_URL": "", "DISPATCH_TEST_DATABASE_URL": "", "LEGION_TEST_NATS_MONITOR_URL": "", "LEGION_TEST_NATS_URL": "", "LEGION_TEST_PG_DSN": "postgres://postgres:ci@localhost:5432/postgres"}'
run
check "exits 1" "$(is "$status" 1)"
check "names the member and the variable" \
  "$(has "$out" "::error::$alone is tagged no-test-services, but its env does not give LEGION_TEST_PG_DSN empty")"
check "and no other variable" "$(is "$(grep -c 'does not give' <<<"$out")" 1)"
checkout moved r8-nats-url
no_service "$alone" '{"GOPROXY": "off", "BROKER_TEST_DATABASE_URL": "", "DISPATCH_PG_STAT_DATABASE_URL": "", "DISPATCH_TEST_DATABASE_URL": "", "LEGION_TEST_NATS_MONITOR_URL": "", "LEGION_TEST_PG_DSN": ""}'
run
check "exits 1" "$(is "$status" 1)"
check "names the NATS URL its env leaves out" \
  "$(has "$out" "::error::$alone is tagged no-test-services, but its env does not give LEGION_TEST_NATS_URL empty")"
check "and no other variable" "$(is "$(grep -c 'does not give' <<<"$out")" 1)"
checkout moved r8-no-env
no_service "$alone" '{"GOPROXY": "off"}'
run
check "an env that names no URL names each of the six" "$(is "$(grep -c "$alone is tagged no-test-services, but its env does not give" <<<"$out")" 6)"

echo "case: rule 8, a no-service member whose env gives each URL empty, but whose env_inherit names one"
checkout moved r8-inherit
no_service "$alone" '' '["GOPROXY", "LEGION_TEST_PG_DSN"]'
run
check "exits 1" "$(is "$status" 1)"
check "names the member and the inherited variable" \
  "$(has "$out" "::error::$alone is tagged no-test-services, but its env_inherit names LEGION_TEST_PG_DSN, the URL of a job's server")"
check "and nothing else: GOPROXY is no URL, and the empty env is no fault" "$(is "$(errors)" 2)"

echo "case: rule 1, a Postgres member that is neither wrapped nor kept"
checkout moved r1-unwrapped
rules 'select(.rule.name != "//packages/daemon/internal/store:store_test")'
drop runfiles-binary.txt //packages/daemon/internal/store:store_test
run
check "exits 1" "$(is "$status" 1)"
check "names the member" \
  "$(has "$out" "::error:://packages/daemon/internal/store:store_test_inner reaches testdb, but no service_test of //bazel/postgres:server wraps it")"
check "and nothing else" "$(is "$(errors)" 2)"

echo "case: rule 1, a service_test that starts no Postgres wraps no Postgres member"
checkout moved r1-other-service
rules '(select(.rule.name == "//packages/daemon/internal/store:store_test") | .rule.attribute[] | select(.name == "services") | .stringListValue) = ["//bazel/seaweedfs:server"]'
run
check "names the member" "$(has "$out" "::error:://packages/daemon/internal/store:store_test_inner reaches testdb, but no service_test")"

echo "case: rule 7, a kept service_test owns SeaweedFS but reads the job's Postgres"
checkout moved r7-mixed
mixed=//packages/daemon/internal/store:store_test
rules --arg label "$mixed" '(select(.rule.name == $label) | .rule.attribute[] | select(.name == "services") | .stringListValue) = ["//bazel/seaweedfs:server"]'
tags "$mixed" '[]'
kept_line "$mixed" postgres "half-limit plain 40s/300s" >> "$(kept_file)"
run
check "exits 0: rules 1, 4 and 7 accept the logical kept wrapper" "$(is "$status" 0)"

echo "case: rule 4, the kept SeaweedFS wrapper cannot carry block-network"
checkout moved r4-mixed
rules --arg label "$mixed" '(select(.rule.name == $label) | .rule.attribute[] | select(.name == "services") | .stringListValue) = ["//bazel/seaweedfs:server"]'
kept_line "$mixed" postgres "half-limit plain 40s/300s" >> "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the wrapper and rule 4" "$(has "$out" "$mixed is a line of bazel/go/services-kept.txt, but it carries block-network" "(rule 4)")"

echo "case: rule 7, a kept service_test cannot own Postgres"
checkout moved r7-postgres-owner
kept_line "$mixed" postgres "half-limit plain 40s/300s" >> "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the Postgres owner" "$(has "$out" "names $mixed, which a service_test of its own server wraps" "(rule 7)")"

for suffix in inner run; do
  echo "case: rule 7, a kept line cannot name a manual _$suffix target"
  checkout moved "r7-manual-$suffix"
  kept_line "${mixed}_$suffix" postgres "half-limit plain 40s/300s" >> "$(kept_file)"
  run
  check "exits 1" "$(is "$status" 1)"
  check "names the manual target" "$(has "$out" "names ${mixed}_$suffix, a manual _inner or _run target: name its logical target instead (rule 7)")"
done

echo "case: rule 1, an excepted go_test_part that is a Postgres member passes, and fails off the exceptions file"
checkout moved r1-excepted
grep -v core_health_test "$fixtures/moved/services-r10-exceptions.txt" > "$(exceptions_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the part" "$(has "$out" "::error:://packages/envoy/infra/core:core_health_test reaches testdb, but no service_test")"

echo "case: rule 4, a wrapped member's service_test without block-network"
checkout moved r4-wrapped
tags //packages/daemon/internal/store:store_test '[]'
run
check "exits 1" "$(is "$status" 1)"
check "names the service_test, and the member it runs" \
  "$(has "$out" "::error:://packages/daemon/internal/store:store_test carries no block-network tag, but it owns its servers (itself, in the runfiles-binary class; the service_test of //packages/daemon/internal/store:store_test_inner, in the postgres class): tag it block-network (rule 4)")"

for tag in no-sandbox local requires-network; do
  echo "case: rule 4, an owner that carries $tag"
  checkout moved "r4-$tag"
  tags //packages/envoy/internal/kvwatch:kvwatch_test "[\"block-network\", \"$tag\"]"
  run
  check "exits 1" "$(is "$status" 1)"
  check "names it" "$(has "$out" "::error:://packages/envoy/internal/kvwatch:kvwatch_test carries $tag, but it owns its servers (itself, in the nats class)")"
done

echo "case: rule 4, a NATS member without block-network"
checkout moved r4-nats
tags //packages/envoy/internal/kvwatch:kvwatch_test '[]'
run
check "names it" "$(has "$out" "::error:://packages/envoy/internal/kvwatch:kvwatch_test carries no block-network tag")"

echo "case: rule 4, a kept member that is also a NATS member and carries block-network"
checkout moved r4-kept
tags //packages/envoy/internal/dispatch/api:api_pg_stat_test '["block-network"]'
run
check "exits 1" "$(is "$status" 1)"
check "names it" \
  "$(has "$out" "::error:://packages/envoy/internal/dispatch/api:api_pg_stat_test is a line of bazel/go/services-kept.txt, but it carries block-network")"

echo "case: rule 3, a version harness without block-network"
checkout moved r3-harness
tags //packages/envoy/scripts:forced_order_daemon_test '["no-sandbox", "requires-network"]'
run
check "exits 1" "$(is "$status" 1)"
check "names it" \
  "$(has "$out" "::error:://packages/envoy/scripts:forced_order_daemon_test carries no block-network tag, but it owns its servers (itself, in the version-harness class)")"

echo "case: rule 3, a version harness whose args are no line of selections.txt"
checkout moved r3-selections
grep -v -- '-server 2.15.3 ' "$fixtures/moved/selections.txt" > "$root/$selections"
run
check "exits 1" "$(is "$status" 1)"
check "names the target and its args" \
  "$(has "$out" "::error:://packages/envoy/scripts:forced_order_v2_15_3_test runs packages/envoy/scripts/forced-order.sh with \"-C packages/envoy -server 2.15.3 ./internal/testnats/hooktest/ ./cmd/listener/\", which is no line of $selections: run packages/envoy/scripts/forced-order-inputs.sh")"
check "and only it" "$(is "$(errors)" 2)"

echo "case: rule 3, a version harness added with no line"
checkout moved r3-added
rules '(select(.rule.name == "//packages/envoy/scripts:forced_order_v2_15_3_test") | .rule.attribute[] | select(.name == "args") | .stringListValue) += ["./internal/bus/"]'
run
check "exits 1" "$(is "$status" 1)"
check "names it" \
  "$(has "$out" "::error:://packages/envoy/scripts:forced_order_v2_15_3_test runs packages/envoy/scripts/forced-order.sh with \"-C packages/envoy -server 2.15.3 ./internal/testnats/hooktest/ ./cmd/listener/ ./internal/bus/\", which is no line of")"

echo "case: rule 3, a selections line's NAME=VALUE and \$\$ of Bazel's args match"
checkout moved r3-dollar
rules '(select(.rule.name == "//packages/envoy/scripts:forced_order_daemon_test") | .rule.attribute[] | select(.name == "args") | .stringListValue) |= .[0:3] + ["-run", "^(TestX)$$"] + .[3:]'
sed -i 's#^2.15.1 -C packages/daemon ./internal/testnats/$#2.15.1 GOFLAGS=-p=1 -C packages/daemon -run ^(TestX)$ ./internal/testnats/#' "$root/$selections"
run
check "exits 0" "$(is "$status" 0)"

# backslash_selection <fixture> <selections line>: the moved selections with daemon's line replaced
# by the given one, written byte for byte; and the daemon harness's args given a -run regexp
# whose backslash escapes a dot, as Bazel's query answers a BUILD string "^(TestA\\.B)$$".
backslash_selection() {
  checkout moved "$1"
  rules '(select(.rule.name == "//packages/envoy/scripts:forced_order_daemon_test") | .rule.attribute[] | select(.name == "args") | .stringListValue) |= .[0:3] + ["-run", "^(TestA\\.B)$$"] + .[3:]'
  {
    grep -vxF '2.15.1 -C packages/daemon ./internal/testnats/' "$fixtures/moved/selections.txt"
    printf '%s\n' "$2"
  } > "$root/$selections"
  run
}

echo "case: rule 3, a -run regexp with a backslash matches its selections line byte for byte"
backslash_selection r3-backslash '2.15.1 -C packages/daemon -run ^(TestA\.B)$ ./internal/testnats/'
check "exits 0" "$(is "$status" 0)"

echo "case: rule 3, a selections line whose regexp differs from the backslash one is refused"
other=0
for line in '2.15.1 -C packages/daemon -run ^(TestA\\.B)$ ./internal/testnats/' \
  '2.15.1 -C packages/daemon -run ^(TestA.B)$ ./internal/testnats/'; do
  other=$((other + 1))
  backslash_selection "r3-backslash-other-$other" "$line"
  check "${line#* -run }: exits 1" "$(is "$status" 1)"
  check "${line#* -run }: names the target with its regexp's one backslash" \
    "$(has "$out" '::error:://packages/envoy/scripts:forced_order_daemon_test runs packages/envoy/scripts/forced-order.sh with "-C packages/daemon -run ^(TestA\.B)$ ./internal/testnats/", which is no line of')"
done

echo "case: rule 3, tests3_test (a runfiles-binary target) without block-network"
checkout moved r3-tests3
tags //packages/envoy/internal/tests3:tests3_test '["no-sandbox", "requires-network"]'
run
check "exits 1" "$(is "$status" 1)"
check "names it" \
  "$(has "$out" "::error:://packages/envoy/internal/tests3:tests3_test carries no block-network tag, but it owns its servers (itself, in the runfiles-binary class)")"

echo "case: rule 3, a wrapped target's go_test in the runfiles-binary class is held through its service_test"
checkout moved r3-run
tags //packages/daemon/internal/launcher:launcher_test '[]'
run
check "names the service_test once" "$(is "$(grep -c 'launcher:launcher_test carries no block-network' <<<"$out")" 1)"
check "and not its manual _run or _inner" "$(is "$(has "$out" "launcher_test_run carries")/$(has "$out" "launcher_test_inner carries")" false/false)"

echo "case: rule 4, an itest_service, a Bun suite and a wrapped target's sh_test that reach a pinned binary are in no class"
checkout moved r4-not-go
# //bazel/postgres:server runs the pinned tree, pi-envoy's Bun suite inherits its job's NATS URL,
# and launcher_test_run holds launcher_test_inner, whose data holds the tree: none is a Go test.
tags //bazel/postgres:server '["no-sandbox", "requires-network"]'
run --members
check "the runfiles-binary query takes the go_test and service_test kinds alone" \
  "$(is "$(has "$asked" "in kind(\"go_test rule\", \$bin) + kind(\"service_test rule\", \$bin)'")/$(has "$asked" "kind(test, rdeps(")" true/false)"
check "and --members lists none of the three" \
  "$(is "$(grep -cE "^//(bazel/postgres:server|packages/pi-envoy:bun_test|packages/daemon/internal/launcher:launcher_test_run)$tab" <<<"$out" || true)" 0)"
run
check "exits 0: rule 4 names none of them, the itest_service's no-sandbox included" "$(is "$status" 0)"

echo "case: rule 4, //bazel/postgres:server_test, which only the runfiles-binary class holds, without no-sandbox"
checkout moved r4-server-test
run --members
check "it is a member of the runfiles-binary class" "$(has "$out" "//bazel/postgres:server_test${tab}runfiles-binary")"
tags //bazel/postgres:server_test '["block-network", "no-sandbox"]'
run
check "exits 1" "$(is "$status" 1)"
check "names it" \
  "$(has "$out" "::error:://bazel/postgres:server_test carries no-sandbox, but it owns its servers (itself, in the runfiles-binary class): a server it owns runs in the sandbox's own network namespace, so drop no-sandbox (rule 4)")"
check "and only it" "$(is "$(errors)" 2)"

echo "case: rule 5, an itest_service with so_reuseport_aware True"
checkout moved r5
rules '(select(.rule.name == "//bazel/postgres:server") | .rule.attribute[] | select(.name == "so_reuseport_aware")) |= (.intValue = 1 | .booleanValue = true)'
run
check "exits 1" "$(is "$status" 1)"
check "names it" "$(has "$out" "::error::the itest_service //bazel/postgres:server has so_reuseport_aware True")"

for variable in LEGION_TEST_NATS_URL LEGION_TEST_NATS_MONITOR_URL; do
  echo "case: rule 6, .bazelrc passes $variable"
  checkout moved "r6-$variable"
  echo "test:ci --test_env=$variable" >> "$root/.bazelrc"
  run
  lines=$(wc -l < "$root/.bazelrc")
  check "exits 1" "$(is "$status" 1)"
  check "names the line" "$(has "$out" "::error file=.bazelrc,line=$lines::.bazelrc:$lines passes $variable to the tests")"
done

echo "case: rule 6, .bazelrc passes the Postgres URLs while the kept file names no target"
checkout moved r6-postgres
grep '^#' "$fixtures/moved/services-kept.txt" > "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names each line" \
  "$(has "$out" "::error file=.bazelrc,line=60::.bazelrc:60 passes LEGION_TEST_PG_DSN to the tests, but bazel/go/services-kept.txt names no target" "line=61::.bazelrc:61 passes DISPATCH_TEST_DATABASE_URL" "line=62::.bazelrc:62 passes BROKER_TEST_DATABASE_URL")"

echo "case: rule 6, a job's Postgres service with no '# service for:' line"
checkout moved r6-unnamed
sed -i '/# service for: \/\/scripts:stage1_skeleton_test/d' "$root/.github/workflows/ci-job-daemon-go.yaml"
run
check "exits 1" "$(is "$status" 1)"
check "names the job, its file and the service's line" \
  "$(has "$out" "::error file=.github/workflows/ci-job-daemon-go.yaml,line=13::job daemon-go-legs of .github/workflows/ci-job-daemon-go.yaml starts the postgres service for no target it names")"

echo "case: rule 6, a job's service for a target that moved"
checkout moved r6-moved
sed -i 's#service for: //scripts:stage1_skeleton_test#service for: //packages/daemon/internal/store:store_test#' "$root/.github/workflows/ci-job-daemon-go.yaml"
run
check "exits 1" "$(is "$status" 1)"
check "names the label and its line" \
  "$(has "$out" "::error file=.github/workflows/ci-job-daemon-go.yaml,line=14::job daemon-go-legs of .github/workflows/ci-job-daemon-go.yaml starts the postgres service for //packages/daemon/internal/store:store_test, a Go test that is no line of bazel/go/services-kept.txt")"

echo "case: rule 6, a job's service for a go_test that is no line of the kept file"
checkout moved r6-go-test
sed -i 's#service for: //scripts:stage1_skeleton_test#service for: //packages/envoy/internal/kvwatch:kvwatch_test#' "$root/.github/workflows/ci-job-daemon-go.yaml"
run
check "names the label" "$(has "$out" "starts the postgres service for //packages/envoy/internal/kvwatch:kvwatch_test, a Go test that is no line of")"

echo "case: rule 6, a job's service for a label that is no test target"
checkout moved r6-unknown
sed -i 's#service for: //scripts:stage1_skeleton_test#service for: //scripts:stage1_skeleton#' "$root/.github/workflows/ci-job-daemon-go.yaml"
run
check "names the label" "$(has "$out" "starts the postgres service for //scripts:stage1_skeleton, which is no test target of this tree")"

echo "case: rule 6, a job's NATS service for a kept target"
checkout moved r6-nats-kept
sed -i 's#service for: //packages/pi-envoy:bun_test#service for: //packages/envoy/internal/dispatch/api:api_pg_stat_test#' "$root/.github/workflows/ci-job-pi-envoy.yaml"
run
check "exits 1" "$(is "$status" 1)"
check "names the label" \
  "$(has "$out" "::error file=.github/workflows/ci-job-pi-envoy.yaml,line=16::job pi-envoy of .github/workflows/ci-job-pi-envoy.yaml starts the nats service for //packages/envoy/internal/dispatch/api:api_pg_stat_test, a line of bazel/go/services-kept.txt")"

echo "case: rule 6, the conditional model service serves its real go_binary program"
checkout moved r6-program
run
check "exits 0" "$(is "$status" 0)"

echo "case: rule 6 program condition a, the client label is no binary"
checkout moved r6-program-not-binary
drop binaries.txt //tools/models/cmd/models:models
run
check "exits 1" "$(is "$status" 1)"
check "names the job and client" \
  "$(has "$out" 'job formal-models-legs' 'for //tools/models/cmd/models:models, which is no test target of this tree and no go_binary')"

echo "case: rule 6 program condition b, no step of this job runs the program"
checkout moved r6-program-not-run
sed -i 's#^          "\$RUNNER_TEMP/models" run#          echo "\$RUNNER_TEMP/models" run#' "$root/.github/workflows/ci-job-formal-models.yaml"
cat >> "$root/.github/workflows/ci-job-formal-models.yaml" <<'YAML'
          # "$RUNNER_TEMP/models" run "$MODEL" --depth ci
          # bazel run //tools/models/cmd/models:models
YAML
run
check "exits 1" "$(is "$status" 1)"
check "names the job/client and ignores comments, echo and the other job's real execution" \
  "$(has "$out" 'job formal-models-legs' 'for //tools/models/cmd/models:models, a go_binary, but no step of this job runs the program')"

echo "case: rule 6 program condition b, the executing step holds the program's line only in shell this check does not follow"
# Only that step's shell changes, around its program line: a function nothing calls, in each of
# bash's two forms; a condition that is false; an exit before the line; a `&&` behind a command
# that fails; and a here-document that holds the line as text. The binary, its build and the
# step's URL are the passing row's, so each row fails on the shell alone.
while IFS='|' read -r name before after shape; do
  checkout moved "r6-program-$name"
  sed -i 's#^\(          "\$RUNNER_TEMP/models" run.*\)#'"$before"'\1'"$after"'#' "$root/.github/workflows/ci-job-formal-models.yaml"
  run
  check "$name: exits 1" "$(is "$status" 1)"
  check "$name: names the job/client and the step's $shape" \
    "$(has "$out" 'job formal-models-legs' "for //tools/models/cmd/models:models, a go_binary, but step 2 (Run the formal models) holds $shape, which this check does not follow, so no command of that step proves that the program runs")"
done <<'ROWS'
uncalled-function|          run_models() {\n|\n          }\n          :|a shell function definition
uncalled-function-keyword|          function run_models {\n|\n          }\n          :|a shell function definition
false-condition|          if false; then\n|\n          fi|`if`
early-exit|          exit 0\n||`exit`
short-circuit|          false \&\& ||`&&`
here-document|          cat <<'EOF'\n|\n          EOF|a here-document
ROWS

echo "case: rule 6 program condition b, a build behind a short-circuit builds no binary this check can name"
# The executing step is the passing row's; only the build step's command sits behind `false &&`,
# so the binary it runs has no package this check can establish.
checkout moved r6-program-build-short-circuit
sed -i 's#^        run: go -C tools build#        run: false \&\& go -C tools build#' "$root/.github/workflows/ci-job-formal-models.yaml"
run
check "exits 1 and names job/client" \
  "$(is "$status/$(has "$out" 'job formal-models-legs' 'for //tools/models/cmd/models:models, a go_binary, but no step of this job runs the program')" 1/true)"

echo "case: rule 6 program condition c, the executing step gets no URL"
checkout moved r6-program-no-url
sed -i '/^          DISPATCH_TEST_DATABASE_URL:/d' "$root/.github/workflows/ci-job-formal-models.yaml"
run
check "exits 1" "$(is "$status" 1)"
check "names job/client and the executing step, not the build step or other job with a URL" \
  "$(has "$out" 'job formal-models-legs' 'for //tools/models/cmd/models:models, a go_binary, but step 2 (Run the formal models) runs the program but its environment gets no URL of the postgres service')"

echo "case: rule 6, the same binary basename built from an unrelated package proves nothing"
checkout moved r6-program-other-package
sed -i 's#run: go -C tools build -o "\$RUNNER_TEMP/models" ./models/cmd/models#run: go -C tools build -o "\$RUNNER_TEMP/models" ./unrelated/cmd/models#' "$root/.github/workflows/ci-job-formal-models.yaml"
run
check "exits 1 and names job/client" \
  "$(is "$status/$(has "$out" 'job formal-models-legs' 'for //tools/models/cmd/models:models, a go_binary, but no step of this job runs the program')" 1/true)"

echo "case: rule 6, a program's exact Bazel label is execution too"
checkout moved r6-program-label
sed -i 's#^          "\$RUNNER_TEMP/models" run.*#          bazel run //tools/models/cmd/models:models -- run "$MODEL" --depth ci#' "$root/.github/workflows/ci-job-formal-models.yaml"
run
check "exits 0" "$(is "$status" 0)"

echo "case: rule 7, a kept line that names a wrapped target"
for label in //packages/daemon/internal/store:store_test; do
  checkout moved "r7-wrapped-${label##*:}"
  kept_line "$label" postgres "half-limit plain 40s/300s" >> "$(kept_file)"
  run
  check "$label: exits 1" "$(is "$status" 1)"
  check "$label: names the line" \
    "$(has "$out" "::error file=bazel/go/services-kept.txt,line=4::bazel/go/services-kept.txt:4 names $label, which a service_test of its own server wraps")"
done

echo "case: rule 7, a kept line with a space in place of a tab"
checkout moved r7-space
sed -i "3s#$tab# #" "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the line" \
  "$(has "$out" "::error file=bazel/go/services-kept.txt,line=3::bazel/go/services-kept.txt:3 \"//packages/envoy/internal/dispatch/legionfacts:legionfacts_test postgres${tab}half-limit plain 843s/300s\" is not three fields separated by tabs")"
check "and only it: its label still counts as kept for rule 1" "$(is "$(errors)" 2)"

echo "case: rule 7, a kept line whose service is neither postgres nor postgres-5433"
checkout moved r7-service
sed -i "3s#${tab}postgres${tab}#${tab}postgres-5434${tab}#" "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the line" \
  "$(has "$out" "::error file=bazel/go/services-kept.txt,line=3::bazel/go/services-kept.txt:3 gives //packages/envoy/internal/dispatch/legionfacts:legionfacts_test the service postgres-5434, which is neither postgres nor postgres-5433")"

echo "case: rule 7, postgres for api_pg_stat_test, whose env names the second server"
checkout moved r7-pg-stat
sed -i "2s#postgres-5433#postgres#" "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the line" \
  "$(has "$out" "::error file=bazel/go/services-kept.txt,line=2::bazel/go/services-kept.txt:2 gives //packages/envoy/internal/dispatch/api:api_pg_stat_test the service postgres, but its env names DISPATCH_PG_STAT_DATABASE_URL")"

echo "case: rule 7, postgres-5433 for a target whose env names no second server"
checkout moved r7-5433
sed -i "3s#${tab}postgres${tab}#${tab}postgres-5433${tab}#" "$(kept_file)"
run
check "names the line" \
  "$(has "$out" "::error file=bazel/go/services-kept.txt,line=3::bazel/go/services-kept.txt:3 gives //packages/envoy/internal/dispatch/legionfacts:legionfacts_test the service postgres-5433, but its env names no DISPATCH_PG_STAT_DATABASE_URL")"

echo "case: rule 7, a kept line whose bar is neither form"
checkout moved r7-bar
sed -i "3s#half-limit plain 843s/300s#over the limit#" "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the line" \
  "$(has "$out" "::error file=bazel/go/services-kept.txt,line=3::bazel/go/services-kept.txt:3 gives //packages/envoy/internal/dispatch/legionfacts:legionfacts_test the bar \"over the limit\"")"
checkout moved r7-suite-bar
sed -i "3s#half-limit plain 843s/300s#suite dispatch-multiprocess 419s#" "$(kept_file)"
run
check "a suite bar passes" "$(is "$status" 0)"

echo "case: rule 7, a kept line that names a target that is no Postgres member"
checkout moved r7-nats
kept_line //packages/envoy/internal/kvwatch:kvwatch_test postgres "half-limit plain 40s/300s" >> "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the line" \
  "$(has "$out" "::error file=bazel/go/services-kept.txt,line=4::bazel/go/services-kept.txt:4 names //packages/envoy/internal/kvwatch:kvwatch_test, which is no Postgres member")"

echo "case: rule 7, a kept label on a second line"
checkout moved r7-again
kept_line //packages/envoy/internal/dispatch/legionfacts:legionfacts_test postgres "half-limit plain 843s/300s" >> "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the second line and the first" \
  "$(has "$out" "::error file=bazel/go/services-kept.txt,line=4::bazel/go/services-kept.txt:4 names //packages/envoy/internal/dispatch/legionfacts:legionfacts_test again, after line 3")"
check "and only it" "$(is "$(errors)" 2)"

echo "case: rule 7, a # line of the kept file passes"
checkout moved r7-comment
kept_line "# //packages/daemon/internal/pause:pause_test" postgres "a bar of no form" >> "$(kept_file)"
run
check "exits 0" "$(is "$status" 0)"
check "and counts no kept target for it" "$(has "$out" "; 2 kept, 2 excepted")"

echo "case: rule 7, an exception line that names an unapproved digest"
# A digest of no approved spec version: every one of its 64 hex digits is 0.
unapproved=sha256:0000000000000000000000000000000000000000000000000000000000000000
checkout moved r7-version
sed -i "3s#$approved#$unapproved#" "$(exceptions_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the line" \
  "$(has "$out" "::error file=bazel/go/services-r10-exceptions.txt,line=3::bazel/go/services-r10-exceptions.txt:3 \"//packages/envoy/internal/smoke:smoke_test docker-subject $unapproved\" is not '<label> docker-subject $approved'")"
checkout moved r7-no-version
sed -i "3s# $approved##" "$(exceptions_file)"
run
check "a line with no version at all fails too" "$(has "$out" "::error file=bazel/go/services-r10-exceptions.txt,line=3::")"

echo "case: rule 7, an exception line whose route is not docker-subject"
checkout moved r7-route
sed -i '3s#docker-subject#nats-process#' "$(exceptions_file)"
run
check "names the line" "$(has "$out" "::error file=bazel/go/services-r10-exceptions.txt,line=3::bazel/go/services-r10-exceptions.txt:3 \"//packages/envoy/internal/smoke:smoke_test nats-process")"

echo "case: rule 7, an exception line whose fields a tab or a doubled space separates"
checkout moved r7-exception-tab
sed -i "3s# #$tab#g" "$(exceptions_file)"
run
check "a tab: exits 1" "$(is "$status" 1)"
check "a tab: names the line" \
  "$(has "$out" "::error file=bazel/go/services-r10-exceptions.txt,line=3::bazel/go/services-r10-exceptions.txt:3 \"//packages/envoy/internal/smoke:smoke_test${tab}docker-subject${tab}$approved\" is not '<label> docker-subject $approved', three fields separated by single spaces")"
check "a tab: and only it" "$(is "$(errors)" 2)"
checkout moved r7-exception-spaces
sed -i '3s# #  #' "$(exceptions_file)"
run
check "a doubled space: exits 1" "$(is "$status" 1)"
check "a doubled space: names the line" \
  "$(has "$out" "::error file=bazel/go/services-r10-exceptions.txt,line=3::bazel/go/services-r10-exceptions.txt:3 \"//packages/envoy/internal/smoke:smoke_test  docker-subject $approved\" is not '<label> docker-subject $approved', three fields separated by single spaces")"
check "a doubled space: and only it" "$(is "$(errors)" 2)"

echo "case: rule 7, an excepted target on the kept file takes a service URL from the job"
checkout moved r7-excepted-kept
kept_line //packages/envoy/infra/core:core_health_test postgres "half-limit plain 40s/300s" >> "$(kept_file)"
run
check "exits 1" "$(is "$status" 1)"
check "names the line" \
  "$(has "$out" "::error file=bazel/go/services-kept.txt,line=4::bazel/go/services-kept.txt:4 names //packages/envoy/infra/core:core_health_test, a line of bazel/go/services-r10-exceptions.txt: such a target takes no service URL from the job")"

echo "case: rule 7, the declaration file in the tree: a kept target without it, then an owner with it"
checkout moved r7-declaration
mkdir -p "$root/.github/ci"
echo "# The shard jobs' service declaration file, as this row plants it" > "$root/.github/ci/service-containers.yaml"
sed -i '1s#so_reuseport_aware,args --noproto#so_reuseport_aware,args,data --noproto#' "$root.queries/rules.jsonl"
run
check "exits 1" "$(is "$status" 1)"
check "names each kept target" \
  "$(has "$out" "::error:://packages/envoy/internal/dispatch/api:api_pg_stat_test is a line of bazel/go/services-kept.txt, but it holds no .github/ci/service-containers.yaml in its data" "::error:://packages/envoy/internal/dispatch/legionfacts:legionfacts_test is a line of bazel/go/services-kept.txt, but it holds no")"
data //packages/envoy/internal/dispatch/api:api_pg_stat_test //:.github/ci/service-containers.yaml
data //packages/envoy/internal/dispatch/legionfacts:legionfacts_test //:.github/ci/service-containers.yaml
run
check "with the file in their data, it passes" "$(is "$status" 0)"
data //packages/envoy/internal/kvwatch:kvwatch_test //:.github/ci/service-containers.yaml
data //packages/daemon/internal/store:store_test_inner //:.github/ci/service-containers.yaml
run
check "an owner that holds it fails" "$(is "$status" 1)"
check "naming it" \
  "$(has "$out" "::error:://packages/envoy/internal/kvwatch:kvwatch_test holds .github/ci/service-containers.yaml in its data, but //packages/envoy/internal/kvwatch:kvwatch_test owns its servers")"
check "and a wrapped member's go_test that holds it" \
  "$(has "$out" "::error:://packages/daemon/internal/store:store_test_inner holds .github/ci/service-containers.yaml in its data, but //packages/daemon/internal/store:store_test owns its servers")"

echo "case: a missing kept file and exceptions file read as empty"
checkout moved missing-files
rm "$(kept_file)" "$(exceptions_file)"
run
check "exits 1, not 2" "$(is "$status" 1)"
check "rule 1 names the targets they held" \
  "$(has "$out" "::error:://packages/envoy/internal/dispatch/legionfacts:legionfacts_test reaches testdb" "::error:://packages/envoy/infra/core:core_health_test reaches testdb")"
check "and rule 6 the Postgres lines of .bazelrc" "$(has "$out" ".bazelrc:60 passes LEGION_TEST_PG_DSN")"

echo "case: a query that fails stops the check"
checkout moved query-fails
status=0
out=$(BAZEL="$work/bazel" STUB_QUERIES="$root.queries" STUB_LOG="$root.log" STUB_FAIL=1 SERVICES_INVENTORY_ROOT="$root" \
  "$inventory" 2>&1) || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the query and Bazel's error" \
  "$(has "$out" "::error::bazel query 'kind(rule, //bazel/...)' failed" "ERROR: the stand-in fails every query")"

echo "case: an argument it does not know"
run --list
check "exits 2 with its usage" "$(is "$status/$out" "2/usage: bazel/services-inventory.sh [--members]")"

summary "bazel/services-inventory.sh holds each rule and names what breaks it"
