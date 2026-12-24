#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner="$here/named-go-test.sh"
# shellcheck source=.github/scripts/test-lib.sh
source "$here/test-lib.sh"
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/named-go-test.XXXXXXXX")
printf 'Fixture: %s\n' "$work"

route_status=0
PYTHONDONTWRITEBYTECODE=1 python3 - "$here" "$work" <<'PY' || route_status=$?
import os
from pathlib import Path
import subprocess
import sys

import yaml

sys.path.insert(0, sys.argv[1])
from workflow_expressions import Evaluator, interpolate, resolved_matrix, runs

workflow = yaml.safe_load((Path(sys.argv[1]) / '../workflows/e2e.yaml').read_text())
jobs = workflow['jobs']
inputs = workflow.get('on', workflow.get(True))['workflow_dispatch']['inputs']
defaults = {name: spec.get('default', False if spec['type'] == 'boolean' else '') for name, spec in inputs.items()}
failures = []
for event, provided, builds_image, want in [
    ('schedule', {}, False, ['select', 'proof']),
    ('workflow_dispatch', {'script': 'child-adoption', 'race': True, 'request_id': 'id'}, False, ['select', 'proof']),
    ('workflow_dispatch', {'script': 'shared-clone-kind'}, True, ['select', 'head-worker-image', 'proof']),
    ('workflow_dispatch', {'go_test': 'module:.:TestOne'}, False, ['named-go-test']),
    ('workflow_dispatch', {'go_test': 'module:.:TestOne', 'services': True}, False, ['named-go-test']),
    ('workflow_dispatch', {'services': True, 'script': 'child-adoption'}, False, ['named-go-test']),
    ('workflow_dispatch', {'expected_sha': '0' * 40}, False, ['named-go-test']),
]:
    context = {
        'github': {'event_name': event},
        'inputs': defaults | provided,
        'needs': {},
    }
    started = []
    states = {}
    outputs = {'head_worker_image': str(builds_image).lower()}
    for job in ['select', 'head-worker-image', 'proof', 'named-go-test']:
        needed = jobs.get(job, {}).get('needs', [])
        needed = [needed] if isinstance(needed, str) else needed
        context['needs'] = {key: states[key] for key in needed}
        admitted = job in jobs and runs(jobs[job], Evaluator(context), job)
        if admitted:
            started.append(job)
        states[job] = {'result': 'success' if admitted else 'skipped', 'outputs': outputs if job == 'select' else {}}
    if started != want:
        failures.append(f'{event} {provided}: started {started}; want {want}')
    if 'named-go-test' in started:
        named = jobs['named-go-test']
        matrix, unresolved = resolved_matrix(named['strategy']['matrix'], Evaluator(context))
        if unresolved or len(matrix) != 1:
            failures.append(f'{event} {provided}: named dispatch must start exactly one job, got {matrix}')
            continue
        evaluator = Evaluator(context | {'matrix': matrix[0]})
        active = {key for key, service in named['services'].items() if interpolate(service['image'], evaluator)}
        fixtures = {'postgres', 'nats'} if provided.get('services') else set()
        if active != fixtures:
            failures.append(f'{event} {provided}: active services {active}; want {fixtures}')

if 'named-go-test' in jobs:
    named = jobs['named-go-test']
    go_step = next(step for step in named['steps'] if step.get('name') == 'Run the named Go tests')
    ready = next(step for step in named['steps'] if step.get('name') == 'Record PostgreSQL extensions and JetStream readiness')
    expected = dict.fromkeys(
        ('DISPATCH_TEST_DATABASE_URL', 'BROKER_TEST_DATABASE_URL', 'LEGION_TEST_PG_DSN', 'LEGION_E2E_PG_DSN'),
        'postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable',
    )
    expected |= dict(LEGION_TEST_NATS_URL='nats://127.0.0.1:4222', LEGION_TEST_NATS_MONITOR_URL='http://127.0.0.1:8222')
    direct_env = named.get('env', {}) | go_step.get('env', {})
    if direct_env.get('GOWORK') != 'off':
        failures.append('the selected module must not inherit the checkout workspace')
    for services in (False, True):
        scratch = Path(sys.argv[2]) / f'services-{services}'
        (scratch / 'named-go-test').mkdir(parents=True)
        envfile = scratch / 'github-env'
        envfile.touch()
        if runs(ready, Evaluator({'inputs': {'services': services}}), 'service readiness'):
            # Execute the same Bash as Actions, without starting the external services.
            stubs = """docker() { printf '%s\\n' '18.6'; }
curl() { printf '%s\\n' '{"version":"2.15.4"}'; }
"""
            subprocess.run(
                ['bash', '-euo', 'pipefail', '-c', stubs + ready['run']],
                env=os.environ | {'RUNNER_TEMP': str(scratch), 'GITHUB_ENV': str(envfile), 'POSTGRES_ID': 'fixture'},
                check=True, stdout=subprocess.DEVNULL,
            )
        written = dict(line.split('=', 1) for line in envfile.read_text().splitlines())
        if written != (expected if services else {}) or expected.keys() & direct_env.keys():
            failures.append(f'services={services}: expected fixture variables only from opted-in readiness')
if failures:
    print('\n'.join(failures))
    sys.exit(1)
PY
check 'dispatch routes, service environment and module mode match the request' "$(is "$route_status" 0)"

# Run the workflow's first post-checkout shell step with a real checkout, not a copy of its guard.
repo="$work/checkout"
fixture_git_env() (
  unset "${!GIT_@}"
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file "$@"
)
fixture_git_env git init -q --template= "$repo" && fixture_git_env git -C "$repo" \
  -c user.email=test@example.com -c user.name=Test commit -qm fixture --allow-empty --no-gpg-sign
sha=$(fixture_git_env git -C "$repo" rev-parse HEAD)
other=0000000000000000000000000000000000000000
verify=$(python3 - "$here/../workflows/e2e.yaml" <<'PY'
import sys
import yaml

with open(sys.argv[1]) as reader:
    workflow = yaml.safe_load(reader)
steps = workflow['jobs'].get('named-go-test', {}).get('steps', [])
if len(steps) > 1 and steps[1].get('id') == 'verify':
    print(steps[1]['run'])
PY
)

verify_sha() {
  status=0
  (cd "$repo" && fixture_git_env env EXPECTED_SHA="$1" GITHUB_SHA="$2" RUNNER_TEMP="$work" \
    bash -euo pipefail -c "$verify") || status=$?
}

if [[ -n $verify ]]; then
  verify_sha "$sha" "$sha"
  check 'accepts the exact dispatch and checkout commit' "$(is "$status" 0)"
  verify_sha "${sha:0:12}" "$sha"
  check 'rejects a short SHA' "$(is "$status" 1)"
  verify_sha "$other" "$sha"
  check 'rejects a different dispatch SHA' "$(is "$status" 1)"
  verify_sha "$other" "$other"
  check 'rejects a different checkout even when the input and dispatch SHA agree' "$(is "$status" 1)"
else
  check 'named dispatch verifies the SHA immediately after checkout' false
fi

mkdir -p "$repo/module/pkg"
printf 'module example.com/module\n' > "$repo/module/go.mod"
printf 'package pkg\n' > "$repo/module/pkg/doc.go"
ln -s "$work" "$repo/module/escape"

prepare() {
  : > "$work/github-output"
  status=0
  (cd "$repo" && GO_TEST="$1" SCRIPT="$2" GITHUB_OUTPUT="$work/github-output" RUNNER_TEMP="$work" \
    GITHUB_SHA="$sha" bash "$runner" prepare) || status=$?
}

prepare 'module:./pkg:TestPassed,TestSkipped' ''
check 'accepts one local module, one package and multiple exact names' "$(is "$status" 0)"
for selection in '' 'module:./pkg:TestPassed.*' 'module:./pkg:TestPassed/sub' 'module:./pkg:TestPassed,' \
  'module:./pkg:TestPassed,TestPassed' 'module:./pkg/../pkg:TestPassed' 'module:./...:TestPassed' \
  'module:./escape:TestPassed' 'module:./missing:TestPassed' '../module:./pkg:TestPassed'; do
  prepare "$selection" ''
  check "refuses invalid selection [$selection]" "$(is "$status" 1)"
done
prepare 'module:./pkg:TestPassed' 'child-adoption'
check 'refuses a script and a named Go test in the same dispatch' "$(is "$status" 1)"

# Go's package and test events are evidence; output whose text looks like a test result is not.
evidence="$work/evidence"
mkdir "$evidence"
log="$evidence/go.jsonl"
result="$evidence/results.json"
package=example.com/module/pkg
report() {
  status=0
  # An early exit must not leave the previous case's evidence looking current.
  rm -f -- "$result" "$evidence/verdict.tsv" "$evidence/envoy-skip-check.json"
  : > "$evidence/summary.md"
  out=$(cd "${report_checkout:-$PWD}" && GITHUB_STEP_SUMMARY="$evidence/summary.md" \
    bash "$runner" report "$evidence" "$package" "$1" "$2" "${3:-packages/daemon}") || status=$?
  printf '%s\n' "$out"
}
field() { if [[ -s $result ]]; then jq -r "$1" "$result"; fi; }

cat > "$log" <<'JSON'
{"Action":"start","Package":"example.com/module/pkg"}
{"Action":"run","Package":"example.com/module/pkg","Test":"TestPassed"}
{"Action":"attr","Package":"example.com/module/pkg","Test":"TestPassed","Key":"fixture","Value":"small"}
{"Action":"artifacts","Package":"example.com/module/pkg","Test":"TestPassed","Path":"testdata/out"}
{"Action":"run","Package":"example.com/module/pkg","Test":"TestPassed/sub"}
{"Action":"pass","Package":"example.com/module/pkg","Test":"TestPassed/sub","Elapsed":0}
{"Action":"pass","Package":"example.com/module/pkg","Test":"TestPassed","Elapsed":0}
{"Action":"run","Package":"example.com/module/pkg","Test":"TestSkipped"}
{"Action":"skip","Package":"example.com/module/pkg","Test":"TestSkipped","Elapsed":0}
{"Action":"output","Package":"example.com/module/pkg","Output":"--- PASS: TestAbsent (0.00s)\n"}
{"Action":"pass","Package":"example.com/module/pkg","Elapsed":0.001}
JSON
report 'TestPassed' 0
check 'a passing test succeeds' "$(is "$status" 0)"
check 'reports PASS from a top-level terminal event' "$(is "$(field '.tests.TestPassed')" PASS)"
report 'TestPassed,TestSkipped' 0
check 'a skip makes GitHub non-successful without being a test failure' "$(is "$status:$(field '.verdict + ":" + .tests.TestSkipped')" 4:SKIP:SKIP)"
check 'the tab-separated evidence also records SKIP' "$(contains "$(< "$evidence/verdict.tsv")" $'^TestSkipped\tSKIP$')"
report 'TestSkipped' 0
check 'skip-only exits 4 and prints VERDICT skip' "$(is "$status:$(contains "$out" '^VERDICT skip$')" 4:true)"
check 'the Actions summary records the skipped test' \
  "$(contains "$(< "$evidence/summary.md")" '^| TestSkipped | SKIP |$')"
report 'TestPassed,TestAbsent' 0
check 'a missing test fails the run' "$(is "$status" 1)"
check 'reports MISSING only after a successful package exit' "$(is "$(field '.verdict + ":" + .tests.TestAbsent')" MISSING:MISSING)"

cat > "$log" <<'JSON'
{"Action":"start","Package":"example.com/module/pkg"}
{"Action":"run","Package":"example.com/module/pkg","Test":"TestNeedsHelper"}
{"Action":"run","Package":"example.com/module/pkg","Test":"TestNeedsHelper/child"}
{"Action":"attr","Package":"example.com/module/pkg","Test":"TestNeedsHelper/child","Key":"legion.not_run","Value":"image-helper-absent"}
{"Action":"skip","Package":"example.com/module/pkg","Test":"TestNeedsHelper/child"}
{"Action":"pass","Package":"example.com/module/pkg","Test":"TestNeedsHelper"}
{"Action":"pass","Package":"example.com/module/pkg"}
JSON
cp "$log" "$work/marked.jsonl"
report TestNeedsHelper 0
check 'a marked missing helper is NOT_RUN and exits 4' \
  "$(is "$status:$(field '.verdict + ":" + .tests.TestNeedsHelper')" 4:SKIP:NOT_RUN)"
check 'the summary names the test that could not run and its missing helper' \
  "$(contains "$(< "$evidence/summary.md")" 'TestNeedsHelper.*image helper')"

jq -c 'if .Action == "skip" then .Action = "pass" else . end' "$work/marked.jsonl" > "$log"
report TestNeedsHelper 0
check 'an attribute without a skip does not change a pass' \
  "$(is "$status:$(field '.verdict + ":" + .tests.TestNeedsHelper')" 0:PASS:PASS)"

jq -c 'select(.Action == "run" or .Action == "pass") |
  select(.Test == "TestNeedsHelper") | .Package = "example.com/module/other"' "$work/marked.jsonl" >> "$log"
cat "$work/marked.jsonl" >> "$log"
bash -c 'source "$1"; daemon_go_results "$2" '"'"'["TestNeedsHelper"]'"'"' example.com/module' _ \
  "$here/../../scripts/e2e/lib/daemon-go-job-run.sh" "$log" > "$work/two-packages.tsv"
check 'the non-run reason applies only to the same-named test that did not run' \
  "$(is "$(< "$work/two-packages.tsv")" $'TestNeedsHelper\tNOT_RUN\t./pkg\t0')"

jq -c 'select(.Action != "pass")' "$work/marked.jsonl" > "$log"
printf '%s\n' '{"Action":"fail","Package":"example.com/module/pkg"}' >> "$log"
report TestNeedsHelper 1
check 'a marked skip cannot complete a parent with no terminal event' \
  "$(is "$status:$(field '.verdict + ":" + .tests.TestNeedsHelper')" 1:ERROR:ERROR)"

jq -c '
  if .Action == "pass" then
    if .Test then
      (. + {Action:"run",Test:"TestNeedsHelper/failing"}), (. + {Action:"fail",Test:"TestNeedsHelper/failing"})
    else .Action = "fail" end
  else . end
' "$work/marked.jsonl" > "$log"
bash -c 'source "$1"; daemon_go_results "$2" '"'"'["TestNeedsHelper"]'"'"' example.com/module' _ \
  "$here/../../scripts/e2e/lib/daemon-go-job-run.sh" "$log" > "$work/failing-child.tsv"
check 'a failing sibling wins over a marked skip even without a terminal parent' \
  "$(contains "$(< "$work/failing-child.tsv")" $'^TestNeedsHelper\tFAIL\t')"

cat > "$log" <<'JSON'
{"Action":"start","Package":"example.com/module/pkg"}
{"Action":"run","Package":"example.com/module/pkg","Test":"TestFailed"}
{"Action":"fail","Package":"example.com/module/pkg","Test":"TestFailed","Elapsed":0}
{"Action":"fail","Package":"example.com/module/pkg","Elapsed":0.001}
JSON
report 'TestFailed,TestAbsent' 1
check 'a failed test fails the run' "$(is "$status:$(field '.verdict')" 1:FAIL)"
check 'reports the observed FAIL but not MISSING on a failed package' "$(is "$(field '.tests.TestFailed + ":" + .tests.TestAbsent')" FAIL:ERROR)"

cat > "$log" <<'JSON'
{"ImportPath":"example.com/module/pkg [example.com/module/pkg.test]","Action":"build-output","Output":"./pkg_test.go:5:2: undefined: bad\n"}
{"ImportPath":"example.com/module/pkg [example.com/module/pkg.test]","Action":"build-fail"}
{"Action":"start","Package":"example.com/module/pkg"}
{"Action":"output","Package":"example.com/module/pkg","Output":"FAIL\texample.com/module/pkg [build failed]\n"}
{"Action":"fail","Package":"example.com/module/pkg","Elapsed":0,"FailedBuild":"example.com/module/pkg [example.com/module/pkg.test]"}
JSON
report 'TestAbsent' 1
check 'a compiler error fails without calling the test missing' "$(is "$(field '.verdict + ":" + .tests.TestAbsent')" ERROR:ERROR)"

cat > "$log" <<'JSON'
{"Action":"start","Package":"example.com/module/pkg"}
{"Action":"run","Package":"example.com/module/pkg","Test":"TestPassed"}
{"Action":"pass","Package":"example.com/module/pkg","Test":"TestPassed","Elapsed":0}
{"Action":"run","Package":"example.com/module/pkg","Test":"TestAlsoPassed"}
{"Action":"pass","Package":"example.com/module/pkg","Test":"TestAlsoPassed","Elapsed":0}
{"Action":"fail","Package":"example.com/module/pkg","Elapsed":0.001}
JSON
report 'TestPassed,TestAlsoPassed' 1
check 'a failed package process fails even after every selected test passed' \
  "$(is "$status:$(field '[.verdict, .go_exit, .tests.TestPassed, .tests.TestAlsoPassed] | join(":")')" 1:ERROR:1:PASS:PASS)"

cat > "$log" <<'JSON'
{"Action":"start","Package":"example.com/module/pkg"}
{"Action":"pass","Package":"example.com/module/pkg","Elapsed":0.001}
{"Action":
JSON
report 'TestAbsent' 0
check 'malformed output fails rather than reporting MISSING' "$(is "$status:$(field '.verdict + ":" + .tests.TestAbsent')" 1:ERROR:ERROR)"
cat > "$log" <<'JSON'
{"Action":"start","Package":"example.com/module/pkg"}
{"Action":"pass","Package":"example.com/module/pkg","Test":[],"Elapsed":0}
{"Action":"pass","Package":"example.com/module/pkg","Elapsed":0.001}
JSON
report 'TestAbsent' 0
check 'invalid event fields fail rather than reporting MISSING' "$(is "$status:$(field '.verdict + ":" + .tests.TestAbsent')" 1:ERROR:ERROR)"
cat > "$log" <<'JSON'
{"Action":"start","Package":"example.com/module/pkg"}
{"Action":"pass","Package":"example.com/module/pkg","Test":"TestPassed","Elapsed":0}
{"Action":"pass","Package":"example.com/module/pkg","Elapsed":0.001}
JSON
report 'TestPassed' 0
check 'a selected terminal event without a run cannot pass' "$(is "$status:$(field '.verdict + ":" + .tests.TestPassed')" 1:ERROR:ERROR)"
: > "$log"
report 'TestAbsent' 0
check 'an empty stream fails rather than reporting MISSING' "$(is "$status:$(field '.verdict + ":" + .tests.TestAbsent')" 1:ERROR:ERROR)"

report_checkout="$work/envoy-checkout"
mkdir -p "$report_checkout/packages/envoy/scripts"
cp "$here/../../packages/envoy/scripts/database-skips.sh" "$report_checkout/packages/envoy/scripts/"
package=github.com/sjawhar/envoy/internal/dispatch/api
cat > "$log" <<'JSON'
{"Action":"start","Package":"github.com/sjawhar/envoy/internal/dispatch/api"}
{"Action":"run","Package":"github.com/sjawhar/envoy/internal/dispatch/api","Test":"TestPassed"}
{"Action":"run","Package":"github.com/sjawhar/envoy/internal/dispatch/api","Test":"TestPassed/database"}
{"Action":"output","Package":"github.com/sjawhar/envoy/internal/dispatch/api","Test":"TestPassed/database","Output":"    api_test.go:7: test fixture is unavailable\n"}
{"Action":"skip","Package":"github.com/sjawhar/envoy/internal/dispatch/api","Test":"TestPassed/database"}
{"Action":"pass","Package":"github.com/sjawhar/envoy/internal/dispatch/api","Test":"TestPassed"}
{"Action":"pass","Package":"github.com/sjawhar/envoy/internal/dispatch/api"}
JSON
report TestPassed 0 packages/envoy
check 'an unallowed Envoy subtest skip cannot pass the hosted run' \
  "$(is "$status:$(field '.verdict + ":" + .tests.TestPassed')" 4:SKIP:SKIP)"
check 'the hosted verdict names the skipped subtest and its reason' \
  "$(contains "$out" '^SKIP TestPassed/database .*test fixture is unavailable$')"

cp "$log" "$work/envoy-ordinary-skip.jsonl"
jq -c '
  if .Action == "skip" then (. + {Action:"attr",Key:"legion.not_run",Value:"image-helper-absent"}), .
  else . end
' "$log" > "$work/envoy-missing-helper.jsonl"
cp "$work/envoy-missing-helper.jsonl" "$log"
report TestPassed 0 packages/envoy
check 'Envoy skip validation does not turn a missing helper into an ordinary skip' \
  "$(is "$status:$(field '.verdict + ":" + .tests.TestPassed')" 4:SKIP:NOT_RUN)"
check 'Envoy reports the verified missing helper, not an ordinary skip' \
  "$(contains "$out" '^NOT RUN TestPassed/database .*image helper')"

jq -c '
  if .Action == "skip" then
    ., (. + {Action:"run"}), (. + {Action:"output",Output:"    api_test.go:8: ordinary second skip\n"}), .
  else . end
' "$work/envoy-missing-helper.jsonl" > "$log"
report TestPassed 0 packages/envoy
check 'a new run of the same subtest keeps its ordinary skip reason' \
  "$(contains "$out" '^SKIP TestPassed/database .*ordinary second skip$')"

cp "$work/envoy-ordinary-skip.jsonl" "$log"

mkdir "$work/malformed-policy-bin"
cat > "$work/malformed-policy-bin/python3" <<'SH'
#!/usr/bin/env bash
cat <<'JSON'
{"status":0,"tests":[{"package":"github.com/sjawhar/envoy/internal/dispatch/api","test":"TestPassed/database","reason":"test fixture is unavailable","target":null}]}
JSON
SH
chmod +x "$work/malformed-policy-bin/python3"
PATH="$work/malformed-policy-bin:$PATH" report TestPassed 0 packages/envoy
check 'the hosted route refuses a skip record with no disposition' \
  "$(is "$status:$(field '.verdict + ":" + .tests.TestPassed')" 1:ERROR:ERROR)"

package=github.com/sjawhar/envoy/infra/seed
jq -c --arg package "$package" '.Package = $package' "$log" > "$work/infra-go.jsonl"
cp "$work/infra-go.jsonl" "$log"
report TestPassed 0 packages/envoy/infra
check 'a subtest skip in the separate Envoy infra module does not use the Envoy policy' \
  "$(is "$status:$(field '.verdict + ":" + .tests.TestPassed')" 0:PASS:PASS)"
check 'the Envoy infra module does not write an Envoy policy report' "$([ ! -e "$evidence/envoy-skip-check.json" ] && echo true || echo false)"
package=github.com/sjawhar/envoy/internal/dispatch/api

cat > "$log" <<'JSON'
{"Action":"start","Package":"github.com/sjawhar/envoy/internal/dispatch/api"}
{"Action":"run","Package":"github.com/sjawhar/envoy/internal/dispatch/api","Test":"TestPassed"}
{"Action":"pass","Package":"github.com/sjawhar/envoy/internal/dispatch/api","Test":"TestPassed"}
{"Action":"run","Package":"github.com/sjawhar/envoy/internal/dispatch/api","Test":"TestPrioritiesReadTimeOnTheClock"}
{"Action":"skip","Package":"github.com/sjawhar/envoy/internal/dispatch/api","Test":"TestPrioritiesReadTimeOnTheClock"}
{"Action":"pass","Package":"github.com/sjawhar/envoy/internal/dispatch/api"}
JSON
report TestPassed,TestPrioritiesReadTimeOnTheClock 0 packages/envoy
check 'an allowed Envoy skip keeps a passing hosted verdict' "$(is "$status:$(field '.verdict')" 0:PASS)"

summary 'named Go dispatch'
