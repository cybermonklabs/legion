# shellcheck shell=bash
# The rule graphs bazel/coverage-list-bep.test.sh hands the list as the stand-in Bazel's query
# answer, each rule as bazel query --output=streamed_jsonproto prints it. The harness sources this
# file and writes each graph to a file of its own work directory: service_graph >
# service-query.jsonl, wrap_graph > wrap.jsonl.

# The graph of the service owners bazel/go/defs.bzl, bazel/sh/defs.bzl and bazel/bun/defs.bzl write:
# a Go owner's public service_test holds its ci-inner Go test in data and runs it through its manual
# runner, tagged ci-service-inner; a timed owner's public timed_service_test holds the inner too,
# with the deadline and its manual service_test before its args; a shell owner's service_test holds
# the harness runner and passes it the harness; a Bun owner's holds the Bun runner, its tools'
# runner and its test files, and passes the Bun runner its args, timed or not; the untimed one names
# tools, so its inner is with-tools.sh, which execs the Bun runner (LEGION_WRAPPED_TEST).
#
# srule <label> <rule class> <tags> <srcs> <data> <race> [<arg>...]: one rule of service_graph;
# each list is comma-separated, - for none (and, for race, an attribute the rule does not have).
srule() {
  python3 - "$@" <<'PY'
import json
import sys

label, kind, tags, srcs, data, race, *args = sys.argv[1:]
listed = lambda text: [] if text == "-" else text.split(",")
attributes = [{"name": name, "stringListValue": value} for name, value in
              (("tags", listed(tags)), ("srcs", listed(srcs)), ("data", listed(data)), ("args", args))]
if race != "-":
    attributes.append({"name": "race", "stringValue": race})
print(json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes}}))
PY
}

service_graph() {
  srule //plain:plain_test go_test - //plain:plain_test.go //plain:all_files auto
  srule //db:store_test service_test block-network - \
    //db:fixture,//db:store_test_inner,//db:store_test_run,//bazel/go:service-test-run.sh - '-test.run=^TestKeep$'
  srule //db:store_test_run sh_test manual,ci-service-inner //bazel/go:service-test-run.sh //db:store_test_inner -
  srule //db:store_test_inner go_test ci-inner,manual //db:store_test.go //db:all_files on '-test.run=^TestKeep$'
  srule //db:timed_test timed_service_test block-network,deadline:900 - \
    //db:timed_test_service,//db:timed_test_inner,//db:timed_test_run - 900 '$(rootpath :timed_test_service)'
  srule //db:timed_test_service service_test manual,ci-service-inner - //db:timed_test_inner,//db:timed_test_run -
  srule //db:timed_test_run sh_test manual,ci-service-inner //bazel/go:service-test-run.sh //db:timed_test_inner -
  srule //db:timed_test_inner go_test ci-inner,manual //db:store_test.go //db:all_files auto
  srule //shell:db_test service_test block-network - //shell:db.test.sh,//bazel/sh:harness.sh,//:bazel_pins - \
    shell/db.test.sh
  srule //shell:db_test_inner sh_test manual,ci-service-inner //bazel/sh:harness.sh //shell:db.test.sh -
  srule //bunpkg:bun_test service_test block-network - \
    //bunpkg:a.test.ts,//bazel/bun:runner.sh,//bazel/tools:with-tools.sh,//:bazel_pins - \
    '$(rlocationpath @bun//:bun)' - bunpkg --junit -- bun test
  srule //bunpkg:bun_test_inner sh_test manual,ci-service-inner //bazel/tools:with-tools.sh \
    //bunpkg:a.test.ts,//bazel/bun:runner.sh -
  srule //bunpkg:timed_test timed_service_test block-network,deadline:900 - \
    //bunpkg:timed_test_service,//bunpkg:b.test.ts,//bazel/bun:runner.sh,//:bazel_pins - \
    900 '$(rootpath :timed_test_service)' '$(rlocationpath @bun//:bun)' - bunpkg --junit -- bun test b.test.ts
  srule //bunpkg:timed_test_service service_test manual,ci-service-inner - \
    //bunpkg:b.test.ts,//bazel/bun:runner.sh,//:bazel_pins - '$(rlocationpath @bun//:bun)' - bunpkg --junit -- bun test b.test.ts
  srule //bunpkg:timed_test_inner sh_test manual,ci-service-inner //bazel/bun:runner.sh //bunpkg:b.test.ts -
}

# A head whose test targets are wrapped as bazel/go/defs.bzl, bazel/sh/defs.bzl and
# packages/envoy/scripts/defs.bzl write them, each public test an sh_test but the scenario's:
# race_test, a Go test given a deadline (deadline.sh runs its inner, a race build); smoke_test, a
# tagged Go wrapper given a deadline (deadline.sh runs wrapper.sh, which runs its inner, built with
# the smoke tag); scenario_test, a two-build scenario, a timed_service_test whose manual
# service_test runs dispatch-build-test.sh, which runs one test of its inner, built with the
# twobuild tag, and whose args name that inner (service_runner_test); checked_test, a checked Go
# wrapper with no deadline (wrapper.sh is its src and runs its inner, a plain build); walk_test, a
# harness given a deadline; and, unwrapped, plain_test, a go_test, and e2e_test, a step_test tagged
# browser and x86_64; tools_test, a with_tools_test with no deadline (with-tools.sh runs its inner,
# a plain build with the pulumilive tag), and tools_deadline_test, one given a deadline (deadline.sh
# runs with-tools.sh, which runs its inner, a race build), each naming its inner in its env's
# LEGION_WRAPPED_TEST; and six
# with_tools_tests whose env names a runner, not an inner: tools_harness_test (with-tools.sh runs
# harness.sh on pkg/tools.test.sh), tools_bun_test, given a deadline (deadline.sh runs
# with-tools.sh, which runs the Bun runner's `bun test`), docker_bun_test, a requires-docker
# bun_test (with-tools.sh runs the Bun runner its env names, with the target's args),
# tool_harness_test, a tool_harness_test given a deadline (deadline.sh runs with-tools.sh, which
# runs harness.sh), tool_checkout_test, a tool_harness_test with checkout (with-tools.sh runs
# checkout.sh on pkg/check.sh), and tool_step_test (with-tools.sh runs checkout.sh's step form).
# Each inner is tagged ci-inner and manual.
#
# rule <label> <rule class> <tags> <srcs> <data> <race> <gotags> [<arg>...]: one rule as bazel
# query --output=streamed_jsonproto prints it; each list is comma-separated, - for none (and, for
# race, an attribute the rule does not have). RULE_ENV, where set, is its env's one entry, KEY=VALUE.
rule() {
  python3 - "$@" <<'PY'
import json
import os
import sys

label, kind, tags, srcs, data, race, gotags, *args = sys.argv[1:]
listed = lambda text: [] if text == "-" else text.split(",")
attributes = [{"name": name, "stringListValue": value} for name, value in
              (("tags", listed(tags)), ("srcs", listed(srcs)), ("data", listed(data)), ("gotags", listed(gotags)),
               ("args", args))]
if race != "-":
    attributes.append({"name": "race", "stringValue": race})
if os.environ.get("RULE_ENV"):
    key, _, value = os.environ["RULE_ENV"].partition("=")
    attributes.append({"name": "env", "stringDictValue": [{"key": key, "value": value}]})
print(json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes}}))
PY
}

wrap_graph() {
  rule //pkg:plain_test go_test - //pkg:plain_test.go //pkg:all_files auto -
  rule //pkg:race_test sh_test x86_64,deadline:900 //bazel/sh:deadline.sh //pkg:race_test_inner,//:bazel_pins - - \
    900 '$(rootpath :race_test_inner)'
  rule //pkg:race_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files on -
  rule //pkg:smoke_test sh_test deadline:300 //bazel/sh:deadline.sh \
    //bazel/go:wrapper.sh,//pkg:smoke_test_inner,//tools/bazelci/cmd/tagged-tests:tagged-tests - - \
    300 '$(rootpath //bazel/go:wrapper.sh)' --tagged '$(rootpath //tools/bazelci/cmd/tagged-tests)' smoke pkg \
    '$(rootpath :smoke_test_inner)'
  rule //pkg:smoke_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files auto smoke
  rule //pkg:scenario_test timed_service_test x86_64,block-network,deadline:1800 - \
    //pkg:scenario_test_service,//packages/envoy/scripts:dispatch-build-test.sh,//bazel/go:wrapper.sh,//pkg:scenario_inner,//packages/envoy/scripts:dispatch_previous_release - - \
    1800 '$(rootpath :scenario_test_service)' --declare 'DISPATCH_PREVIOUS_BUILD=$(rlocationpath //packages/envoy/scripts:dispatch_previous_release)' \
    --wrapper '$(rootpath //bazel/go:wrapper.sh)' --check '$(rootpath //packages/envoy/scripts:require_one_go_test_pass)' \
    --test TestOne '$(rootpath :scenario_inner)' -test.v=test2json
  rule //pkg:scenario_test_service service_test manual,ci-service-inner - \
    //pkg:scenario_test_inner,//packages/envoy/scripts:dispatch-build-test.sh,//bazel/go:wrapper.sh,//pkg:scenario_inner,//packages/envoy/scripts:dispatch_previous_release - - \
    --declare 'DISPATCH_PREVIOUS_BUILD=$(rlocationpath //packages/envoy/scripts:dispatch_previous_release)' \
    --wrapper '$(rootpath //bazel/go:wrapper.sh)' --check '$(rootpath //packages/envoy/scripts:require_one_go_test_pass)' \
    --test TestOne '$(rootpath :scenario_inner)' -test.v=test2json
  rule //pkg:scenario_test_inner sh_test manual,ci-service-inner //packages/envoy/scripts:dispatch-build-test.sh \
    //bazel/go:wrapper.sh,//pkg:scenario_inner,//packages/envoy/scripts:dispatch_previous_release - -
  rule //pkg:scenario_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files auto twobuild
  rule //pkg:checked_test sh_test x86_64 //bazel/go:wrapper.sh //pkg:checked_test_inner,//pkg:check.sh - - \
    --check '$(rootpath :check.sh)' '$(rootpath :checked_test_inner)'
  rule //pkg:checked_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files off -
  rule //pkg:walk_test sh_test deadline:600 //bazel/sh:deadline.sh //bazel/sh:harness.sh,//pkg:walk.test.sh - - \
    600 '$(rootpath //bazel/sh:harness.sh)' pkg/walk.test.sh
  rule //pkg:e2e_test sh_test browser,x86_64,no-sandbox //bazel/sh:checkout.sh //pkg:e2e.test.sh - - \
    --in pkg -- bash e2e.test.sh
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath :tools_test_inner)' \
    rule //pkg:tools_test sh_test - //bazel/tools:with-tools.sh //pkg:tools_test_inner,//bazel/tools:go - - \
    -test.run '^(TestOne)$$'
  rule //pkg:tools_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files off pulumilive
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath :tools_deadline_test_inner)' \
    rule //pkg:tools_deadline_test sh_test deadline:900 //bazel/sh:deadline.sh \
    //bazel/tools:with-tools.sh,//pkg:tools_deadline_test_inner,//bazel/tools:go - - \
    900 '$(rootpath //bazel/tools:with-tools.sh)'
  rule //pkg:tools_deadline_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files on -
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath //bazel/sh:harness.sh)' \
    rule //pkg:tools_harness_test sh_test - //bazel/tools:with-tools.sh \
    //bazel/sh:harness.sh,//pkg:tools.test.sh,//bazel/tools:codex - - \
    pkg/tools.test.sh codex
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath //bazel/bun:runner.sh)' \
    rule //pkg:tools_bun_test sh_test deadline:600 //bazel/sh:deadline.sh \
    //bazel/tools:with-tools.sh,//bazel/bun:runner.sh,//pkg:b.test.ts,//bazel/tools:codex - - \
    600 '$(rootpath //bazel/tools:with-tools.sh)' '$(rlocationpath @bun//:bun)' - pkg --junit -- bun test
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath //bazel/bun:runner.sh)' \
    rule //pkg:docker_bun_test sh_test requires-docker,requires-network //bazel/tools:with-tools.sh \
    //bazel/bun:runner.sh,//pkg:held.test.ts,//bazel/images:ci_busybox - - \
    '$(rlocationpath @bun//:bun)' - pkg --junit -- bun test
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath //bazel/sh:harness.sh)' \
    rule //pkg:tool_harness_test sh_test deadline:600 //bazel/sh:deadline.sh \
    //bazel/tools:with-tools.sh,//bazel/sh:harness.sh,//pkg:tool.test.sh - - \
    600 '$(rootpath //bazel/tools:with-tools.sh)' pkg/tool.test.sh
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath //bazel/sh:checkout.sh)' \
    rule //pkg:tool_checkout_test sh_test no-sandbox //bazel/tools:with-tools.sh \
    //bazel/sh:checkout.sh,//pkg:check.sh - - \
    pkg/check.sh tree
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath //bazel/sh:checkout.sh)' \
    rule //pkg:tool_step_test sh_test no-sandbox //bazel/tools:with-tools.sh \
    //bazel/sh:checkout.sh,//pkg:step.sh - - \
    --in pkg -- bash step.sh
}
