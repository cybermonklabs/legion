#!/usr/bin/env bash
# The Go test targets that need Postgres or NATS, and every target that owns a server, follow the
# rules below: each Postgres target starts its own PostgreSQL 18 through rules_itest, each NATS
# test runs its server in its own process, and each target that owns a server runs under
# block-network, so no test reaches a server that a CI job started. A Postgres target that waits
# for a cut keeps the job's Postgres (bazel/go/services-kept.txt), and an image-subject test that
# the approved test-isolation spec excepts keeps Docker (bazel/go/services-r10-exceptions.txt). A
# target that breaks a rule would reach a server outside its sandbox with no failure, so this check
# fails, naming each target or line. Its model is bazel/test-inventory.sh: a bazel query, a list of
# what breaks each rule, exit 1.
#
# The classes, each a bazel query:
# - Postgres: the go_test targets that reach the internal/testpg/testdb of either module, the
#   helper that gives a test its database.
# - NATS: the go_test targets that reach the internal/testnats of either module. Envoy's public
#   packages/envoy/testnatsinprocess depends on Envoy's internal/testnats, so a target that reaches
#   it is in this class too.
# - Version harness: the sh_tests that harness_test makes in packages/envoy/scripts whose args name
#   forced-order (forced-order.sh, its version harnesses and its refusal harness). Each runs an
#   embedded nats-server of another version.
# - Runfiles binary: the go_test and service_test targets that reach a pinned server binary of
#   PINNED below: a Go test that starts its servers itself from its runfiles, and a service_test
#   whose services run one, such as the wrapper of a Go test (bazel/go/defs.bzl's, or one written
#   by hand), which may be in no other class (//bazel/postgres:server_test is in none). The query
#   names those two rule kinds, since kind() matches its pattern anywhere in a kind: `test` alone
#   would also take each itest_service, which is no test, and each sh_test, a Bun suite or a shell
#   harness, while the approved check leaves a test that is no Go test its tags and its job's
#   service. A label of PINNED that the tree does not hold yet is left out of the query (bazel
#   query fails on a label that does not exist) and is named in a notice.
# A wrapped target is three targets (bazel/go/defs.bzl, go_test with services): the go_test
# <name>_inner, which the classes hold; the sh_test <name>_run, which runs it; and the service_test
# <name>, whose test is <name>_run, which Bazel runs. A service_test whose test is a go_test wraps
# that go_test.
#
# The rules:
# 1. Each Postgres member is wrapped in a service_test whose services hold //bazel/postgres:server
#    or //bazel/postgres:server_pg_stat, or its label is a line of the kept file or of the
#    exceptions file. A go_test_part copies the deps of its `of`, so a part is a member too.
# 2. Each NATS member runs its server in the process. The kept file holds only Postgres targets
#    (rule 7), so no file takes a NATS member out of rule 4 but the exceptions file.
# 3. The version-harness and runfiles-binary members own their servers. Where SELECTIONS below is
#    in the tree, each version harness whose args run forced-order.sh (SCRIPT below) holds those
#    args, less the script, on a line of SELECTIONS after its version and any NAME=VALUE: the
#    offline row (packages/envoy/scripts/forced-order-offline.test.sh) builds every line from the
#    module lists packages/envoy/scripts/forced-order-inputs.sh wrote, so a target with no line
#    would run on lists that never read its build.
# 4. An owner is a member of rules 1 to 3 that is no line of the kept file or of the exceptions
#    file and, for a Postgres member, is wrapped. The target that Bazel runs for it (for a wrapped
#    member, its service_test) carries block-network and none of no-sandbox, local and
#    requires-network. A kept target's runnable wrapper, or the target itself when unwrapped,
#    carries no block-network: it reads the job's Postgres outside that network namespace.
#    It may own another service and runs any NATS server in its process all the same.
# 5. Each itest_service under //bazel/... has so_reuseport_aware False: svcinit then chooses the
#    port itself, and PostgreSQL binds none with SO_REUSEPORT.
# 6. .bazelrc passes neither NATS URL to the tests. When the kept file names no target, it passes
#    none of the three Postgres URLs either. A job of .github/workflows/ci-job-*.yaml, ci.yaml or
#    its docs-site.yaml callee keeps a postgres or nats service only for the targets it names in
#    the service, each on a line `# service for: <label>` indented under the service's key.
#    Each such label is a line of the
#    kept file (a postgres service only: a kept target runs its NATS in the process), a test
#    target that is no Go test (a Bun suite, Stage 1's //scripts:stage1_skeleton_test), or a
#    go_binary which a step of that same job runs with that service's URL in its environment.
#    The program class requires a binary target, execution by its exact label or the output of
#    a Go build of its real package, and the URL on that executing step; another job, an
#    unrelated binary, a comment or an echoed command proves none of these conditions, and
#    neither does a step that defines a shell function, since this check follows no call.
# 7. Each line of the kept file that does not start with # is three fields separated by tabs,
#    <label>\t<service>\t<bar>: the logical label names a Postgres member, or its service_test
#    owning only other services, on no other line. Manual _inner and _run labels are refused.
#    The service is postgres (port 5432) or postgres-5433 (the second server), postgres-5433
#    exactly when the target's env names DISPATCH_PG_STAT_DATABASE_URL.
#    The bar is `half-limit <config> <median>s/<limit>s` or
#    `suite <job> <path>s`. Each line of the exceptions file that does not start with # is
#    `<label> docker-subject <APPROVED>`, three fields separated by single spaces, as
#    tools/servicespilot reads it, APPROVED below being exactly the content hash of the approved
#    test-isolation spec version that names the route, and its target takes no service URL from
#    the job, so it is no line of the kept file. Where the shard jobs' service declaration file
#    (DECLARATION below) is in the tree, each kept target holds it in its data and no owner does.
# 8. A member whose selected tests need no running server carries the tag no-test-services
#    (NO_SERVICES below; bazel/go/defs.bzl), and it is in the no-service class beside the classes
#    its dependencies give it. It owns no server and keeps none of the job's: rules 1 and 4 leave it
#    out, no service_test wraps it, it is no line of the kept file, its env gives each Postgres
#    URL variable and each NATS URL a job runs empty, and its env_inherit names none of them (a
#    variable Bazel inherits overrides one the env gives), so no job's URL that .bazelrc or the job
#    passes reaches its tests.
# A missing kept file or exceptions file reads as empty.
#
# Usage: bazel/services-inventory.sh [--members]
#   --members prints each member, its label and its classes separated by a tab (no-service last for
#   a member of rule 8), and checks nothing.
# BAZEL names the Bazel command to run (default: bazel). SERVICES_INVENTORY_ROOT names the checkout
# it reads (default: the one that holds this script); bazel/services-inventory.test.sh points both
# at its fixtures. Exit 0 when every rule holds, 1 when one breaks, 2 when a query fails.
set -euo pipefail
shopt -s nullglob

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "${SERVICES_INVENTORY_ROOT:-$(dirname "${BASH_SOURCE[0]}")/..}"

bazel=${BAZEL:-bazel}

members_only=false
case ${1:-} in
  '') ;;
  --members) members_only=true ;;
  *)
    echo "usage: bazel/services-inventory.sh [--members]" >&2
    exit 2
    ;;
esac

PG_HELPERS='//packages/daemon/internal/testpg/testdb:testdb //packages/envoy/internal/testpg/testdb:testdb'
NATS_HELPERS='//packages/daemon/internal/testnats:testnats //packages/envoy/internal/testnats:testnats'
PG_SERVERS='//bazel/postgres:server //bazel/postgres:server_pg_stat'
# The pinned server binaries that a test may start itself from its runfiles: PostgreSQL 18 (the
# tree that //bazel/postgres:server runs), PostgreSQL 16, PgBouncer and SeaweedFS's weed (plan tasks
# pg-binary and servers). A target added for another pinned server joins this one list.
PINNED='//bazel/postgres:postgres //bazel/postgres:postgres16 //bazel/postgres:pgbouncer //bazel/seaweedfs:weed'
KEPT=bazel/go/services-kept.txt
EXCEPTIONS=bazel/go/services-r10-exceptions.txt
# Rule 8's tag: a member whose tests need no running server (bazel/go/defs.bzl's NO_TEST_SERVICES).
NO_SERVICES=no-test-services
# The service declaration file of the planned CI shard jobs: the one file that declares a service
# container's image digest and its settings in the job. Their plan names no path for it yet;
# whichever of this change and theirs merges second writes its path here.
DECLARATION=.github/ci/service-containers.yaml
# The approved test-isolation spec version that names each exception's route (rule 7), by the
# content hash Dispatch gives that version: the public tree names no deployment issue, and the
# services pilot's record holds the version's link.
APPROVED=sha256:4e25c8d470638bac2df339604aab48e3e84a95567bc4d29f885d4bf6fd5b7b5b
NATS_URLS='LEGION_TEST_NATS_URL LEGION_TEST_NATS_MONITOR_URL'
PG_URLS='LEGION_TEST_PG_DSN DISPATCH_TEST_DATABASE_URL BROKER_TEST_DATABASE_URL'
PG_STAT_URL=DISPATCH_PG_STAT_DATABASE_URL
# The builds of forced-order.sh, which forced-order-inputs.sh writes from the args of the version
# harnesses (rule 3).
SELECTIONS=packages/envoy/internal/testnats/testdata/hooked/selections.txt
SCRIPT=packages/envoy/scripts/forced-order.sh

Q_PG="kind(\"go_test rule\", rdeps(//..., set($PG_HELPERS)))"
Q_NATS="kind(\"go_test rule\", rdeps(//..., set($NATS_HELPERS)))"
Q_HARNESS='attr(generator_function, harness_test, //packages/envoy/scripts:all) intersect attr(args, "forced-order", //packages/envoy/scripts:all)'
Q_BIN=

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

# query <output> <expression> [<flag>...]: bazel query's stdout, or exit 2 with its stderr.
query() {
  local output=$1 expression=$2
  shift 2
  if ! "$bazel" query "--output=$output" "$@" "$expression" 2> "$scratch/query.err"; then
    echo "::error::bazel query '$expression' failed, so this check cannot say which targets the services rules hold:" >&2
    cat "$scratch/query.err" >&2
    exit 2
  fi
}

# labels <file>: the labels of a query's --output=label lines, sorted, the main repository's
# written //package:name.
labels() {
  sed -nE 's#^@{0,2}(//[^ ]+)$#\1#p' "$1" | LC_ALL=C sort -u
}

# label_of <path>: the label of the file at <path>, in the package of the nearest directory above
# it with a BUILD.bazel or BUILD file.
label_of() {
  local dir
  dir=$(dirname "$1")
  while [ "$dir" != . ] && [ ! -f "$dir/BUILD.bazel" ] && [ ! -f "$dir/BUILD" ]; do
    dir=$(dirname "$dir")
  done
  if [ "$dir" = . ]; then
    printf '//:%s\n' "$1"
  else
    printf '//%s:%s\n' "$dir" "${1#"$dir"/}"
  fi
}

breaks=0
# fail <location> <message>: one annotation; <location> is "" or ` file=<path>,line=<n>`.
fail() {
  printf '::error%s::%s\n' "$1" "$2"
  breaks=$((breaks + 1))
}

query label 'kind(rule, //bazel/...)' > "$scratch/bazel-rules.out"
labels "$scratch/bazel-rules.out" > "$scratch/bazel-rules"
present=()
for label in $PINNED; do
  if grep -qxF -- "$label" "$scratch/bazel-rules"; then
    present+=("$label")
  else
    echo "::notice::$label, a pinned server binary of PINNED in bazel/services-inventory.sh, is no target of this tree yet, so the runfiles-binary class leaves it out" >&2
  fi
done
[ "${#present[@]}" -eq 0 ] ||
  Q_BIN="let bin = rdeps(//..., set(${present[*]})) in kind(\"go_test rule\", \$bin) + kind(\"service_test rule\", \$bin)"

query label "$Q_PG" > "$scratch/postgres.out"
query label "$Q_NATS" > "$scratch/nats.out"
query label "$Q_HARNESS" > "$scratch/version-harness.out"
if [ -n "$Q_BIN" ]; then
  query label "$Q_BIN" > "$scratch/runfiles-binary.out"
else
  : > "$scratch/runfiles-binary.out"
fi

declare -A classes=() in_postgres=()
for class in postgres nats version-harness runfiles-binary; do
  labels "$scratch/$class.out" > "$scratch/$class"
  while IFS= read -r label; do
    classes[$label]+="${classes[$label]:+,}$class"
  done < "$scratch/$class"
done
while IFS= read -r label; do in_postgres[$label]=1; done < "$scratch/postgres"
LC_ALL=C sort -u "$scratch/postgres" "$scratch/nats" "$scratch/version-harness" "$scratch/runfiles-binary" > "$scratch/members"

# The attributes the rules read, of each member, each service_test and each itest_service under
# //bazel/..., one target a line of streamed_jsonproto. args is read only for SELECTIONS, data only
# for the declaration file.
attributes=tags,env,env_inherit,services,test,so_reuseport_aware
[ ! -f "$SELECTIONS" ] || attributes+=,args
declaration_label=
if [ -f "$DECLARATION" ]; then
  attributes+=,data
  declaration_label=$(label_of "$DECLARATION")
fi
targets="($Q_PG) + ($Q_NATS) + ($Q_HARNESS)${Q_BIN:+ + ($Q_BIN)} + kind(\"service_test rule\", //...) + kind(\"itest_service rule\", //bazel/...)"
query streamed_jsonproto "$targets" "--proto:output_rule_attrs=$attributes" \
  --noproto:rule_inputs_and_outputs --noproto:locations > "$scratch/rules.jsonl"
# One line for each fact: <label> <field> <value>, tab-separated. @tsv escapes a backslash, tab or
# newline of a value; args go through it as base64, which it leaves alone, so the comparison with
# SELECTIONS (rule 3) reads the argument bytes Bazel holds, a regexp's backslashes included.
jq -r '
  def canonical: sub("^@@?//"; "//");
  select(.type == "RULE") | .rule | (.name | canonical) as $label
  | ([$label, "kind", .ruleClass]),
    (.attribute[]? | (
      if .name == "tags" then (.stringListValue // [])[] | [$label, "tag", .]
      elif .name == "env" then (.stringDictValue // [])[] | [$label, "env", "\(.key)=\(.value // "")"]
      elif .name == "env_inherit" then (.stringListValue // [])[] | [$label, "inherit", .]
      elif .name == "data" then (.stringListValue // [])[] | [$label, "data", canonical]
      elif .name == "services" then (.stringListValue // [])[] | [$label, "service", canonical]
      elif .name == "test" and .stringValue then [$label, "test", (.stringValue | canonical)]
      elif .name == "so_reuseport_aware" and (.booleanValue == true or .intValue == 1) then [$label, "reuseport", "True"]
      elif .name == "args" then [$label, "args", ((.stringListValue // []) | map(gsub("\\$\\$"; "$")) | join(" ") | @base64)]
      else empty end))
  | @tsv' "$scratch/rules.jsonl" > "$scratch/rules.tsv"

declare -A kind=() tags=() envs=() inherits=() data=() services=() test_of=() reuseport=() args=()
while IFS=$'\t' read -r label field value; do
  case $field in
    kind) kind[$label]=$value ;;
    tag) tags[$label]+=" $value " ;;
    env) envs[$label]+=" $value " ;;
    inherit) inherits[$label]+=" $value " ;;
    data) data[$label]+=" $value " ;;
    service) services[$label]+=" $value " ;;
    test) test_of[$label]=$value ;;
    reuseport) reuseport[$label]=$value ;;
    args)
      # The x keeps a trailing newline of the bytes from the substitution's strip.
      decoded=$(printf '%s' "$value" | base64 -d && printf x)
      args[$label]=${decoded%x}
      ;;
  esac
done < "$scratch/rules.tsv"

has_tag() { [[ ${tags[$1]:-} == *" $2 "* ]]; }

# Rule 8's members: no_service[<label>] is set for each member tagged NO_SERVICES.
declare -A no_service=()
while IFS= read -r label; do
  ! has_tag "$label" "$NO_SERVICES" || no_service[$label]=1
done < "$scratch/members"

if $members_only; then
  while IFS= read -r label; do
    printf '%s\t%s%s\n' "$label" "${classes[$label]}" "${no_service[$label]:+,no-service}"
  done < "$scratch/members"
  exit 0
fi
holds_data() { [[ ${data[$1]:-} == *" $2 "* ]]; }

# wrapper[<target>]: the service_test whose test is <target>, or whose test is <name>_run when
# <target> is <name>_inner; pg_wrapper[<target>]: the same, of a service_test whose services hold
# a Postgres server.
declare -A wrapper=() pg_wrapper=() pg_service_test=() pg_member=()
for st in "${!kind[@]}"; do
  [ "${kind[$st]}" = service_test ] || continue
  postgres=false
  for server in $PG_SERVERS; do
    [[ ${services[$st]:-} != *" $server "* ]] || postgres=true
  done
  ! $postgres || pg_service_test[$st]=1
  test=${test_of[$st]:-}
  [ -n "$test" ] || continue
  wrapped=("$test")
  [[ $test != *_run ]] || wrapped+=("${test%_run}_inner")
  for target in "${wrapped[@]}"; do
    wrapper[$target]=$st
    ! $postgres || pg_wrapper[$target]=$st
    [ -z "${in_postgres[$target]:-}" ] || pg_member[$st]=$target
  done
done

# The kept file and the exceptions file: kept[<label>] and excepted[<label>] are the line of each
# line's first word, so a line that rule 7 refuses still takes its target out of rule 1.
# first_words <file>: <line> <first word> of each line that is not blank and does not start with #.
first_words() {
  [ ! -f "$1" ] || awk '!/^#/ && NF { print FNR, $1 }' "$1"
}
declare -A kept=() excepted=()
kept_entries=0
while read -r number first; do
  kept[$first]=$number
  kept_entries=$((kept_entries + 1))
done < <(first_words "$KEPT")
while read -r number first; do
  excepted[$first]=$number
done < <(first_words "$EXCEPTIONS")
for member in "${!wrapper[@]}"; do
  st=${wrapper[$member]}
  if [ -n "${in_postgres[$member]:-}" ] && [ -z "${pg_service_test[$st]:-}" ] && [ -n "${kept[$st]:-}" ]; then
    kept[$member]=${kept[$st]}
  fi
done

# Rule 1.
wrapped_count=0
while IFS= read -r member; do
  if [ -n "${no_service[$member]:-}" ]; then
    continue # rule 8 holds it
  elif [ -n "${pg_wrapper[$member]:-}" ]; then
    wrapped_count=$((wrapped_count + 1))
  elif [ -z "${kept[$member]:-}" ] && [ -z "${excepted[$member]:-}" ]; then
    fail '' "$member reaches testdb, but no service_test of //bazel/postgres:server wraps it and it is no line of $KEPT or $EXCEPTIONS: give its go_test services = [\"postgres\"] (bazel/go/defs.bzl), or add its line to $KEPT with the bar the pilot's record gives it (rule 1)"
  fi
done < "$scratch/postgres"

# Rule 4, and the declaration file's owners (rule 7). owned[<target>] holds the members whose
# servers <target> owns: a wrapped member's go_test, its _run and its service_test are one owner.
declare -A owned=()
while IFS= read -r member; do
  [ -z "${kept[$member]:-}" ] && [ -z "${excepted[$member]:-}" ] && [ -z "${no_service[$member]:-}" ] || continue
  if [ -n "${in_postgres[$member]:-}" ]; then
    target=${pg_wrapper[$member]:-}
    [ -n "$target" ] || continue # rule 1 names it
  else
    target=${wrapper[$member]:-$member}
  fi
  owned[$target]+=" $member"
done < "$scratch/members"
in_classes() {
  case ${classes[$1]} in
    *,*) echo "in the ${classes[$1]} classes" ;;
    *) echo "in the ${classes[$1]} class" ;;
  esac
}
while IFS= read -r target; do
  [ -n "$target" ] || continue
  read -ra owners <<< "${owned[$target]}"
  owns=
  for member in "${owners[@]}"; do
    if [ "$member" = "$target" ]; then
      owns+="${owns:+; }itself, $(in_classes "$member")"
    else
      owns+="${owns:+; }the service_test of $member, $(in_classes "$member")"
    fi
  done
  has_tag "$target" block-network ||
    fail '' "$target carries no block-network tag, but it owns its servers ($owns): tag it block-network (rule 4)"
  for tag in no-sandbox local requires-network; do
    ! has_tag "$target" "$tag" ||
      fail '' "$target carries $tag, but it owns its servers ($owns): a server it owns runs in the sandbox's own network namespace, so drop $tag (rule 4)"
  done
  [ -n "$declaration_label" ] || continue
  holders=" $target "
  for member in "${owners[@]}"; do
    [[ $holders == *" $member "* ]] || holders+="$member "
  done
  for holder in $holders; do
    ! holds_data "$holder" "$declaration_label" ||
      fail '' "$holder holds $DECLARATION in its data, but $target owns its servers ($owns) and reaches no job's service container: take the file out of the data of $holder (rule 7)"
  done
done < <(printf '%s\n' "${!owned[@]}" | LC_ALL=C sort)

while IFS= read -r member; do
  # A kept label with no Postgres member, or owning Postgres itself, is rule 7's to name.
  [ -n "$member" ] && [ -n "${in_postgres[$member]:-}" ] && [ -z "${pg_wrapper[$member]:-}" ] || continue
  target=${wrapper[$member]:-$member}
  ! has_tag "$target" block-network ||
    fail '' "$target is a line of $KEPT, but it carries block-network: it reads the job's Postgres, which is outside the network namespace block-network gives it, so drop the tag until the target moves (rule 4)"
done < <(printf '%s\n' "${!kept[@]}" | LC_ALL=C sort)

# Rule 3: each version harness that runs forced-order.sh holds a line of SELECTIONS. A line is
# `<version> [NAME=VALUE]... <args less the script>`.
if [ -f "$SELECTIONS" ]; then
  declare -A selection=()
  while IFS= read -r line; do
    [[ $line != \#* ]] && [ -n "$line" ] || continue
    read -ra words <<< "$line"
    arguments=("${words[@]:1}")
    while [ "${#arguments[@]}" -gt 0 ] && [[ ${arguments[0]} =~ ^[A-Za-z_][A-Za-z0-9_]*= ]]; do
      arguments=("${arguments[@]:1}")
    done
    selection["${arguments[*]}"]=1
  done < "$SELECTIONS"
  while IFS= read -r member; do
    [ -n "$member" ] || continue
    run=${args[$member]:-}
    [[ $run == "$SCRIPT "* ]] || continue
    [ -n "${selection["${run#"$SCRIPT "}"]:-}" ] ||
      fail '' "$member runs $SCRIPT with \"${run#"$SCRIPT "}\", which is no line of $SELECTIONS: run packages/envoy/scripts/forced-order-inputs.sh, which writes its line and the module lists its build reads, so the offline row builds it (rule 3)"
  done < "$scratch/version-harness"
fi

# Rule 8.
while IFS= read -r member; do
  [ -n "$member" ] || continue
  if [ -n "${wrapper[$member]:-}" ]; then
    fail '' "$member is tagged $NO_SERVICES, its tests need no server, but the service_test ${wrapper[$member]} starts servers for it: drop its services, or drop the tag (rule 8)"
  fi
  if [ -n "${kept[$member]:-}" ]; then
    fail " file=$KEPT,line=${kept[$member]}" "$KEPT:${kept[$member]} names $member, which is tagged $NO_SERVICES: a target whose tests need no server keeps none of the job's (rule 8)"
  fi
  for variable in $PG_URLS $PG_STAT_URL $NATS_URLS; do
    [[ ${envs[$member]:-} == *" $variable= "* ]] ||
      fail '' "$member is tagged $NO_SERVICES, but its env does not give $variable empty: a job's server URL that .bazelrc passes would reach its tests; give it through bazel/go/defs.bzl's go_test, which empties each (rule 8)"
    [[ ${inherits[$member]:-} != *" $variable "* ]] ||
      fail '' "$member is tagged $NO_SERVICES, but its env_inherit names $variable, the URL of a job's server: a variable Bazel inherits overrides what its env gives, so the job's URL would reach its tests; drop it from env_inherit (rule 8)"
  done
done < <(printf '%s\n' "${!no_service[@]}" | LC_ALL=C sort)

# Rule 5.
while IFS= read -r service; do
  [ -n "$service" ] && [ "${kind[$service]}" = itest_service ] && [ -n "${reuseport[$service]:-}" ] || continue
  fail '' "the itest_service $service has so_reuseport_aware True: svcinit then leaves the port to an SO_REUSEPORT bind that its server does not make, so set it False (rule 5)"
done < <(printf '%s\n' "${!kind[@]}" | LC_ALL=C sort)

# Rule 6: .bazelrc.
if [ -f .bazelrc ]; then
  number=0
  while IFS= read -r line || [ -n "$line" ]; do
    number=$((number + 1))
    code=${line%%#*}
    for variable in $NATS_URLS $PG_URLS; do
      pattern="--test_env[=[:space:]]+${variable}([=[:space:]]|\$)"
      [[ $code =~ $pattern ]] || continue
      if [[ " $NATS_URLS " == *" $variable "* ]]; then
        fail " file=.bazelrc,line=$number" ".bazelrc:$number passes $variable to the tests, but a Go test runs its NATS server in its own process and no Go test reads a job's: remove the line (rule 6)"
      elif [ "$kept_entries" -eq 0 ]; then
        fail " file=.bazelrc,line=$number" ".bazelrc:$number passes $variable to the tests, but $KEPT names no target that reads a job's Postgres: remove the line (rule 6)"
      fi
    done
  done < .bazelrc
fi

# Rule 6: the jobs. One line for each service of a job (service <file> <line> <job> <service>) and
# each label one of its `# service for:` lines names (for <file> <line> <job> <service> <label>).
workflows=(.github/workflows/ci-job-*.yaml)
[ ! -f .github/workflows/ci.yaml ] || workflows+=(.github/workflows/ci.yaml)
[ ! -f .github/workflows/docs-site.yaml ] || workflows+=(.github/workflows/docs-site.yaml)
: > "$scratch/services"
if [ "${#workflows[@]}" -gt 0 ]; then
  awk '
    function indent(text) { match(text, /^ */); return RLENGTH }
    function key(text) { sub(/^ */, "", text); sub(/:.*/, "", text); gsub(/"/, "", text); return text }
    FNR == 1 { in_jobs = 0; job = ""; job_indent = -1; service = "" }
    /^[ \t]*$/ { next }
    {
      depth = indent($0)
      text = substr($0, depth + 1)
      if (text ~ /^#/) {
        if (service != "" && depth > service_indent && text ~ /^#[ \t]*service for:/) {
          label = text
          sub(/^#[ \t]*service for:[ \t]*/, "", label)
          sub(/[ \t]+$/, "", label)
          printf "for\t%s\t%d\t%s\t%s\t%s\n", FILENAME, FNR, job, service, label
        }
        next
      }
      if (depth == 0) { in_jobs = (text ~ /^jobs:[ \t]*$/); job = ""; job_indent = -1; service = ""; next }
      if (!in_jobs) next
      if (job_indent < 0 || depth <= job_indent) {
        job = key(text); job_indent = depth; field_indent = -1; in_services = 0; service = ""; next
      }
      if (field_indent < 0 || depth <= field_indent) {
        field_indent = depth; in_services = (key(text) == "services"); service = ""; service_indent = -1; next
      }
      if (!in_services) next
      if (service_indent < 0 || depth <= service_indent) {
        service_indent = depth; service = key(text)
        printf "service\t%s\t%d\t%s\t%s\n", FILENAME, FNR, job, service
      }
    }
  ' "${workflows[@]}" > "$scratch/services"
fi

# A label not on the kept file must be a test target that is no Go test, so its kind is read.
declare -A test_kind=()
need_kinds=false
while IFS=$'\t' read -r record _ _ _ _ label; do
  if [ "$record" = for ] && [ -n "$label" ] && [ -z "${kept[$label]:-}" ]; then
    need_kinds=true
  fi
done < "$scratch/services"
if $need_kinds; then
  query label_kind 'kind(test, //...)' > "$scratch/tests.out"
  while read -r rule_kind _ label; do
    [ -z "$label" ] || test_kind[${label#@@}]=$rule_kind
  done < "$scratch/tests.out"
fi
is_go_test() {
  local test
  case ${test_kind[$1]:-} in
    go_test) return 0 ;;
    service_test)
      test=${test_of[$1]:-}
      [[ $test != *_run ]] || test=${test%_run}_inner
      [ "${test_kind[$test]:-}" = go_test ]
      ;;
    *) return 1 ;;
  esac
}

# Non-test labels have exactly one additional eligible kind: go_binary. The execution and URL
# predicate extends the existing workflow/service reader and its shell-command parser.
declare -A binary=()
need_binaries=false
while IFS=$'\t' read -r record _ _ _ _ label; do
  if [ "$record" = for ] && [ -n "$label" ] && [ -z "${kept[$label]:-}" ] && [ -z "${test_kind[$label]:-}" ]; then
    need_binaries=true
  fi
done < "$scratch/services"
if $need_binaries; then
  query label 'kind("go_binary rule", //...)' > "$scratch/binaries.out"
  while IFS= read -r label; do binary[$label]=1; done < <(labels "$scratch/binaries.out")
fi
program_client_failure() {
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir/../.github/scripts" python3 - "$@" <<'PY'
import sys
from pathlib import Path

import yaml
from postgres_service_steps import program_client_failure
from workflow_paths import UniqueKeyLoader

root = yaml.compose(Path(sys.argv[1]).read_text(), Loader=UniqueKeyLoader)
print(program_client_failure(root, *sys.argv[2:]))
PY
}

declare -A named=()
while IFS=$'\t' read -r record file number job service label; do
  [ "$record" = for ] || continue
  named["$file $job $service"]=1
  case ${service,,} in
    *postgres* | *nats*) ;;
    *) continue ;;
  esac
  location=" file=$file,line=$number"
  if [ -z "$label" ]; then
    fail "$location" "job $job of $file has a '# service for:' line that names no label (rule 6)"
  elif [ -n "${kept[$label]:-}" ]; then
    case ${service,,} in
      *nats*) fail "$location" "job $job of $file starts the $service service for $label, a line of $KEPT: a kept target runs its NATS server in its own process and keeps only the job's Postgres (rule 6)" ;;
    esac
  elif [ -n "${binary[$label]:-}" ]; then
    if ! reason=$(program_client_failure "$file" "$job" "$service" "$label"); then
      fail "$location" "job $job of $file starts the $service service for $label, but its program execution and URL cannot be read (rule 6)"
    elif [ -n "$reason" ]; then
      fail "$location" "job $job of $file starts the $service service for $label, a go_binary, but $reason (rule 6)"
    fi
  elif [ -z "${test_kind[$label]:-}" ]; then
    fail "$location" "job $job of $file starts the $service service for $label, which is no test target of this tree and no go_binary: name a line of $KEPT, a test target that is no Go test, or a go_binary this job runs with the service's URL (rule 6)"
  elif is_go_test "$label"; then
    fail "$location" "job $job of $file starts the $service service for $label, a Go test that is no line of $KEPT: a Go test starts its own servers, so name it no more, and remove the service when it serves no other target (rule 6)"
  fi
done < "$scratch/services"
while IFS=$'\t' read -r record file number job service; do
  [ "$record" = service ] || continue
  case ${service,,} in
    *postgres* | *nats*) ;;
    *) continue ;;
  esac
  [ -z "${named["$file $job $service"]:-}" ] || continue
  fail " file=$file,line=$number" "job $job of $file starts the $service service for no target it names: name each target it serves on a line '# service for: <label>' under the service's key, a line of $KEPT, a test target that is no Go test, or a go_binary this job runs with the service's URL, or remove the service (rule 6)"
done < "$scratch/services"

# Rule 7: the kept file. kept_at[<label>] is the first well-formed line that names the label.
if [ -f "$KEPT" ]; then
  number=0
  declare -A kept_at=()
  while IFS= read -r line || [ -n "$line" ]; do
    number=$((number + 1))
    [[ $line != \#* ]] || continue
    location=" file=$KEPT,line=$number"
    tabs=${line//[^$'\t']/}
    label=${line%%$'\t'*}
    rest=${line#*$'\t'}
    service=${rest%%$'\t'*}
    bar=${rest#*$'\t'}
    if [ "${#tabs}" -ne 2 ] || [ -z "$label" ] || [ -z "$service" ] || [ -z "$bar" ] || [[ $label$service == *[[:space:]]* ]]; then
      fail "$location" "$KEPT:$number \"$line\" is not three fields separated by tabs, <label>\\t<service>\\t<bar> (rule 7)"
      continue
    fi
    if [ -n "${kept_at[$label]:-}" ]; then
      fail "$location" "$KEPT:$number names $label again, after line ${kept_at[$label]}: a kept target has one line, with one service and one bar (rule 7)"
      continue
    fi
    kept_at[$label]=$number
    if [ "$service" != postgres ] && [ "$service" != postgres-5433 ]; then
      fail "$location" "$KEPT:$number gives $label the service $service, which is neither postgres nor postgres-5433 (rule 7)"
    fi
    member=${pg_member[$label]:-$label}
    if [[ $label == *_inner || $label == *_run ]]; then
      fail "$location" "$KEPT:$number names $label, a manual _inner or _run target: name its logical target instead (rule 7)"
    elif [ -n "${pg_wrapper[$label]:-}" ] || [ -n "${pg_service_test[$label]:-}" ]; then
      fail "$location" "$KEPT:$number names $label, which a service_test of its own server wraps: the target moved, so its line goes (rule 7)"
    elif [ -z "${in_postgres[$member]:-}" ]; then
      fail "$location" "$KEPT:$number names $label, which is no Postgres member: it reaches neither testdb (rule 7)"
    elif [ -n "${excepted[$label]:-}" ]; then
      fail "$location" "$KEPT:$number names $label, a line of $EXCEPTIONS: such a target takes no service URL from the job (rule 7)"
    elif [[ ${envs[$label]:-} == *"$PG_STAT_URL"* ]] && [ "$service" = postgres ]; then
      fail "$location" "$KEPT:$number gives $label the service postgres, but its env names $PG_STAT_URL, the second server's: its service is postgres-5433 (rule 7)"
    elif [[ ${envs[$label]:-} != *"$PG_STAT_URL"* ]] && [ "$service" = postgres-5433 ]; then
      fail "$location" "$KEPT:$number gives $label the service postgres-5433, but its env names no $PG_STAT_URL: it reads the job's first server, postgres (rule 7)"
    fi
    [[ $bar =~ ^half-limit\ [^[:space:]]+\ [0-9]+(\.[0-9]+)?s/[0-9]+(\.[0-9]+)?s$ ]] ||
      [[ $bar =~ ^suite\ [^[:space:]]+\ [0-9]+(\.[0-9]+)?s$ ]] ||
      fail "$location" "$KEPT:$number gives $label the bar \"$bar\", which is neither 'half-limit <config> <median>s/<limit>s' nor 'suite <job> <path>s' (rule 7)"
    if [ -n "$declaration_label" ] && [ -n "${in_postgres[$label]:-}" ] && ! holds_data "$label" "$declaration_label"; then
      fail '' "$label is a line of $KEPT, but it holds no $DECLARATION in its data: a test that reaches a job's service container holds the file that declares it (rule 7)"
    fi
  done < "$KEPT"
fi

# Rule 7: the exceptions file.
if [ -f "$EXCEPTIONS" ]; then
  number=0
  while IFS= read -r line || [ -n "$line" ]; do
    number=$((number + 1))
    [[ $line != \#* ]] || continue
    # Three fields separated by single spaces, as tools/servicespilot splits the line, so a tab or
    # a doubled space is refused.
    label=${line%% *}
    if [[ $label != //* ]] || [[ $label == *[[:space:]]* ]] || [ "$line" != "$label docker-subject $APPROVED" ]; then
      fail " file=$EXCEPTIONS,line=$number" "$EXCEPTIONS:$number \"$line\" is not '<label> docker-subject $APPROVED', three fields separated by single spaces: an exception holds only where the approved test-isolation spec version, which that hash names, names its route (rule 7)"
    fi
  done < "$EXCEPTIONS"
fi

count() { wc -l < "$scratch/$1" | tr -d ' '; }
if [ "$breaks" -gt 0 ]; then
  echo "::error::the services class breaks its rules $breaks times (bazel/services-inventory.sh's header says what each rule is for)"
  exit 1
fi
no_service_note=
[ "${#no_service[@]}" -eq 0 ] || no_service_note="; ${#no_service[@]} no-service"
echo "the services class holds its rules: $(count postgres) Postgres members ($wrapped_count wrapped), $(count nats) NATS members, $(count version-harness) version-harness members, $(count runfiles-binary) runfiles-binary members; $kept_entries kept, ${#excepted[@]} excepted$no_service_note"
