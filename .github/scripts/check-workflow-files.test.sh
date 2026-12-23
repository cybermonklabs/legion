#!/usr/bin/env bash
# Tests for check-workflow-files.sh; .github/ci-notes/README.md describes the harness scope.
# Run from anywhere: .github/scripts/check-workflow-files.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-workflow-files.sh"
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
  mkdir -p "$root/.github/scripts" "$root/.github/workflows"
  ln -s "$check_script" "$root/.github/scripts/check-workflow-files.sh"
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$(cd "$root" && "./.github/scripts/check-workflow-files.sh" 2>&1)
  status=$?
  set -e
}

errors() { grep -c '^::error file=' <<<"$1" || true; }
has_text() { grep -Fq -- "$2" <<<"$1" && echo true || echo false; }

workflow() {
  cat > "$1" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
}

reusable() {
  cat > "$1" <<'YAML'
name: Reusable
on: workflow_call
jobs:
  work:
    runs-on: ubuntu-latest
    steps:
      - run: echo work
YAML
}

pad_to() {
  local file=$1 want=$2 have gap
  have=$(wc -c < "$file")
  gap=$((want - have))
  if [ "$gap" -lt 2 ]; then
    echo "  FAIL: $file is already $have bytes, which is too long to pad to $want" >&2
    return 1
  fi
  printf '#%*s\n' "$((gap - 2))" '' | tr ' ' 'x' >> "$file"
}

echo "case: a workflow file one byte above GitHub's own cap of 500 KB"
root=$(fixture over-cap)
workflow "$root/.github/workflows/ci.yaml"
pad_to "$root/.github/workflows/ci.yaml" 500001
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names GitHub's cap and what it does to the run" \
  "$(contains "$out" 'is 500,001 bytes, above GitHub.s own cap of 500,000 bytes (500 KB): GitHub starts no run at all')"
check "reports it once, not twice" "$(is "$(errors "$out")" 1)"

# calls_fixture <name> <count>: a workflow, calls.yaml, with one job for each of <count> reusable
# workflows of this repository, r1.yaml to r<count>.yaml, which it calls. Echoes the fixture root.
calls_fixture() {
  local root n
  root=$(fixture "$1")
  {
    printf 'name: Calls\non: push\njobs:\n'
    for n in $(seq 1 "$2"); do
      reusable "$root/.github/workflows/r$n.yaml"
      printf '  call-%s:\n    uses: ./.github/workflows/r%s.yaml\n' "$n" "$n"
    done
  } > "$root/.github/workflows/calls.yaml"
  echo "$root"
}

echo "case: the call limit's boundary: 45 unique reusable workflows pass, 46 are refused"
root=$(calls_fixture calls-at-limit 45)
run_check "$root"
check "45 calls: exits 0" "$(is "$status" 0)"
check "and says the limit it held" "$(contains "$out" 'call at most 45 unique reusable workflows')"
root=$(calls_fixture calls-over-limit 46)
run_check "$root"
check "46 calls: exits 1" "$(is "$status" 1)"
check "names the count, the limit and GitHub's cap" \
  "$(contains "$out" 'calls.yaml calls 46 unique reusable workflows, above this check.s limit of 45: .*GitHub allows 50 from a single workflow file')"
check "reports it once" "$(is "$(errors "$out")" 1)"

echo "case: a workflow file holding one key twice"
root=$(fixture repeated-key)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
name: Build again
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names both keys and the line of the second" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=3::.github/workflows/ci.yaml:3: the mapping key 'name' is the key 'name' of line 1 again after upper-casing")"
check "explains the case comparison" \
  "$(contains "$out" 'compares keys without regard to case')"

echo "case: an env mapping holding http_proxy and HTTP_PROXY"
root=$(fixture folded-env)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  http_proxy: http://proxy.invalid:3128
  HTTP_PROXY: http://proxy.invalid:3128
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names both keys and the line of the second" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml:5: the mapping key 'HTTP_PROXY' is the key 'http_proxy' of line 4 again")"

echo "case: a mapping an alias repeats, holding http_proxy and HTTP_PROXY, is reported once"
root=$(fixture folded-aliased)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env: &proxy
  http_proxy: http://proxy.invalid:3128
  HTTP_PROXY: http://proxy.invalid:3128
jobs:
  build:
    runs-on: ubuntu-latest
    env: *proxy
    steps:
      - run: echo build
  test:
    runs-on: ubuntu-latest
    env: *proxy
    steps:
      - run: echo test
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the anchored mapping's second key" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml:5: the mapping key 'HTTP_PROXY' is the key 'http_proxy' of line 4 again")"
check "reports it once, not once per alias" "$(is "$(errors "$out")" 1)"

echo "case: a key written again as an alias of itself"
root=$(fixture aliased-key)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  &proxy HTTP_PROXY: http://proxy.invalid:3128
  *proxy : http://proxy.invalid:3128
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the alias's line, the alias, and the key and line it repeats" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml:5: the mapping key 'HTTP_PROXY', written as the alias \*proxy, is the key 'HTTP_PROXY' of line 4 again")"
check "reports it once" "$(is "$(errors "$out")" 1)"

echo "case: an alias of a key anchored in another mapping, beside the plain key"
root=$(fixture aliased-key-elsewhere)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  NO_PROXY: localhost
  &proxy HTTP_PROXY: http://proxy.invalid:3128
jobs:
  build:
    runs-on: ubuntu-latest
    env:
      HTTP_PROXY: http://proxy.invalid:3128
      *proxy : http://proxy.invalid:3128
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the alias's own line and the plain key's, not the anchor's" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=11::.github/workflows/ci.yaml:11: the mapping key 'HTTP_PROXY', written as the alias \*proxy, is the key 'HTTP_PROXY' of line 10 again")"
check "reports it once" "$(is "$(errors "$out")" 1)"

echo "case: an alias of a value that repeats a plain key"
root=$(fixture aliased-value-key)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  ANCHOR: &key HTTP_PROXY
  HTTP_PROXY: http://proxy.invalid:3128
  *key : http://proxy.invalid:3128
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the alias's own line and the plain key's, not the anchor's" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=6::.github/workflows/ci.yaml:6: the mapping key 'HTTP_PROXY', written as the alias \*key, is the key 'HTTP_PROXY' of line 5 again")"
check "reports it once" "$(is "$(errors "$out")" 1)"

echo "case: a key written as an alias that repeats no key"
# Rule 4 refuses this key-position alias even though it repeats no key.
root=$(fixture aliased-key-once)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  NAME: &key HTTP_PROXY
  *key : http://proxy.invalid:3128
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the key, its line and the alias it is written as" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml:5: the mapping key 'HTTP_PROXY' is written as the alias \*key")"
check "explains the alias-key refusal" \
  "$(contains "$out" "GitHub's workflow parser refuses a mapping key written as an alias\.")"
check "reports it once" "$(is "$(errors "$out")" 1)"

echo "case: an alias of a differently cased key anchored in the same mapping"
root=$(fixture aliased-folded-key)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  HTTP_PROXY: y
  &proxy http_proxy: x
  *proxy : z
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names line 5's key and the key and line it repeats" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml:5: the mapping key 'http_proxy' is the key 'HTTP_PROXY' of line 4 again after upper-casing")"
check "names line 6's key, alias and the key and line it repeats" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=6::.github/workflows/ci.yaml:6: the mapping key 'http_proxy', written as the alias \*proxy, is the key 'HTTP_PROXY' of line 4 again after upper-casing")"
check "explains both the alias-key refusal and case comparison" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=6::.*GitHub's workflow parser refuses a mapping key written as an alias and compares keys without regard to case")"
check "reports both keys, once each" "$(is "$(errors "$out")" 2)"

echo "case: a sequence's alias written as a mapping key"
root=$(fixture aliased-sequence-key)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  SEQ: &s [a]
  *s : x
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the non-scalar key's line and alias" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml:5: a mapping key is written as the alias \*s")"
check "reports it once" "$(is "$(errors "$out")" 1)"

echo "case: an alias of a merge key with a mapping value"
root=$(fixture aliased-merge-key)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  &m <<: {A: 1}
  *m : {B: 2}
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the merge key's alias line, alias and first key and line" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml:5: the mapping key '<<', written as the alias \*m, is the key '<<' of line 4 again")"
check "reports it once" "$(is "$(errors "$out")" 1)"

echo "case: a key holding a newline and a workflow command, and its upper-case twin"
# The message repeats both keys, and the runner reads each line of a step's output as a command
# of its own: unescaped, the newline in each key would start a ::warning the file never asked for.
root=$(fixture forged-command)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  "a\n::warning title=forged::injected": one
  "A\n::WARNING TITLE=FORGED::INJECTED": two
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names both keys and the line of the second, each newline escaped" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml:5: the mapping key 'A%0A::WARNING TITLE=FORGED::INJECTED' is the key 'a%0A::warning title=forged::injected' of line 4 again")"
check "starts no line with ::warning, in either case" "$(is "$(grep -ci '^::warning' <<<"$out" || true)" 0)"
check "reports it once" "$(is "$(errors "$out")" 1)"

echo "case: a file name holding a comma and a colon, and a key holding the legacy ##[ command"
# The runner ends a command's properties at the first `::` and splits them on `,`, so the file
# name is escaped as a property; and it recognises `##[` anywhere in a line, so the message's keys
# are escaped as the check escapes an annotation's message.
root=$(fixture escaped-property)
cat > "$root/.github/workflows/a,b:c.yaml" <<'YAML'
name: Build
on: push
env:
  "x##[group]": one
  "X##[GROUP]": two
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "escapes the file property's comma and colon, and each key's ##[" \
  "$(contains "$out" "^::error file=.github/workflows/a%2Cb%3Ac.yaml,line=5::.github/workflows/a,b:c.yaml:5: the mapping key 'X%23%23%5BGROUP]' is the key 'x%23%23%5Bgroup]' of line 4 again")"
check "leaves no ##[ in its output" "$(is "$(grep -c '##\[' <<<"$out" || true)" 0)"
check "reports it once" "$(is "$(errors "$out")" 1)"

echo "case: a workflow file that is not valid YAML"
root=$(fixture bad-yaml)
printf 'name: "CI\non: push\n' > "$root/.github/workflows/ci.yaml"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file and the parser's message" \
  "$(contains "$out" '^::error file=.github/workflows/ci.yaml::.github/workflows/ci.yaml is not valid YAML: ')"
check "no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: job ids and with: keys that differ only in case"
root=$(fixture folded-elsewhere)
cat > "$root/.github/workflows/jobs.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo one
  Build:
    runs-on: ubuntu-latest
    steps:
      - run: echo two
YAML
reusable "$root/.github/workflows/called.yaml"
cat > "$root/.github/workflows/with.yaml" <<'YAML'
name: Caller
on: push
jobs:
  call:
    uses: ./.github/workflows/called.yaml
    with:
      token: one
      Token: two
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the two job ids" \
  "$(contains "$out" "^::error file=.github/workflows/jobs.yaml,line=8::.github/workflows/jobs.yaml:8: the mapping key 'Build' is the key 'build' of line 4 again")"
check "and the two with: keys" \
  "$(contains "$out" "^::error file=.github/workflows/with.yaml,line=8::.github/workflows/with.yaml:8: the mapping key 'Token' is the key 'token' of line 7 again")"

echo "case: a caller that grants every scope its callee's jobs declare, by its own block or its workflow's"
root=$(fixture call-scopes-held)
cat > "$root/.github/workflows/called.yaml" <<'YAML'
name: Called
on: workflow_call
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      checks: write
    steps:
      - run: echo one
YAML
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Caller
on: push
permissions:
  contents: write
  checks: write
jobs:
  own:
    permissions:
      contents: read
      checks: write
      issues: read
    uses: ./.github/workflows/called.yaml
  inherited:
    uses: ./.github/workflows/called.yaml
YAML
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a caller that grants less than its callee's jobs declare, or names no permissions at all"
root=$(fixture call-scopes-short)
cat > "$root/.github/workflows/called.yaml" <<'YAML'
name: Called
on: workflow_call
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    permissions:
      checks: write
      id-token: write
    steps:
      - run: echo one
  quiet:
    runs-on: ubuntu-latest
    steps:
      - run: echo two
YAML
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Caller
on: push
jobs:
  short:
    permissions:
      contents: read
      checks: read
    uses: ./.github/workflows/called.yaml
  unnamed:
    uses: ./.github/workflows/called.yaml
  everything:
    permissions: write-all
    uses: ./.github/workflows/called.yaml
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, the callee and each scope it lacks, with the level it grants" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml::.github/workflows/ci.yaml: job 'short' calls .github/workflows/called.yaml, and grants less than that workflow declares: checks: write (granted read), id-token: write (granted none)")"
check "and the job that names no permissions, nor its workflow" \
  "$(contains "$out" "job 'unnamed' calls .github/workflows/called.yaml, which declares checks: write, contents: read, id-token: write, and names no \`permissions\`, nor does its workflow")"
check "not the job that grants write-all" "$(is "$(contains "$out" "job 'everything'")" false)"
check "refuses those two and nothing else" "$(contains "$out" '^2 problem(s) across the 2 workflow file(s) under .github/workflows$')"

echo "case: calls that pass each secret their callee reads, by name or by inherit, and a call of a callee that reads none"
root=$(fixture call-secrets-held)
# A secret named in a quoted string or outside an expression is text, GITHUB_TOKEN is every job's,
# and a secret declared without required: true is one the workflow runs without.
cat > "$root/.github/workflows/called.yaml" <<'YAML'
name: Called
on:
  workflow_call:
    secrets:
      DEPLOY_KEY:
        required: true
      OTHER_KEY:
        required: true
      WORKFLOW_ENV_KEY:
        required: true
      CACHE_KEY:
        required: false
env:
  FROM_WORKFLOW: ${{ secrets.Workflow_Env_Key }}
jobs:
  publish:
    runs-on: ubuntu-latest
    environment: release
    steps:
      - env:
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
          TOKEN: ${{ secrets.GITHUB_TOKEN }}
          CACHE: ${{ secrets.CACHE_KEY }}
          OTHER: ${{ secrets['other_key'] }}
          TEXT: ${{ format('{0}', 'secrets.QUOTED_KEY') }}
        run: echo secrets.UNEXPANDED_KEY
YAML
cat > "$root/.github/workflows/quiet.yaml" <<'YAML'
name: Quiet
on: workflow_call
jobs:
  work:
    runs-on: ubuntu-latest
    steps:
      - env:
          TOKEN: ${{ secrets.GITHUB_TOKEN }}
          PAYLOAD: ${{ fromJSON(inputs.payload). secrets.PROPERTY_KEY }}
        run: echo work
YAML
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Caller
on: push
permissions: {}
jobs:
  named:
    uses: ./.github/workflows/called.yaml
    secrets:
      deploy_key: ${{ secrets.DEPLOY_KEY }}
      OTHER_KEY: ${{ secrets.OTHER_KEY }}
      WORKFLOW_ENV_KEY: ${{ secrets.WORKFLOW_ENV_KEY }}
  inherited:
    uses: ./.github/workflows/called.yaml
    secrets: inherit
  quiet:
    uses: ./.github/workflows/quiet.yaml
YAML
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "and says every call passes what its callee reads" "$(contains "$out" 'pass it every secret it reads')"

echo "case: calls that pass neither by name nor by inherit a secret their callee reads"
root=$(fixture call-secrets-short)
# called.yaml declares no secret. Each of its jobs names the Environment that holds the secret it
# reads, and that does not pass the secret: the call must.
cat > "$root/.github/workflows/called.yaml" <<'YAML'
name: Called
on: workflow_call
jobs:
  names:
    runs-on: ubuntu-latest
    environment: release
    steps:
      - env:
          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
        run: echo check
  publish:
    runs-on: ubuntu-latest
    environment: release
    steps:
      - env:
          DEPLOY_KEY: ${{ Secrets.Deploy_Key }}
        run: echo push
YAML
cat > "$root/.github/workflows/partly.yaml" <<'YAML'
name: Partly
on:
  workflow_call:
    secrets:
      DEPLOY_KEY:
        required: true
      CACHE_KEY:
        required: false
jobs:
  publish:
    runs-on: ubuntu-latest
    environment: release
    steps:
      - env:
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
          CACHE: ${{ secrets.CACHE_KEY }}
        run: echo push
YAML
cat > "$root/.github/workflows/dynamic.yaml" <<'YAML'
name: Dynamic
on: workflow_call
jobs:
  dump:
    runs-on: ubuntu-latest
    steps:
      - env:
          ALL: ${{ toJSON(secrets) }}
        run: echo dump
YAML
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Caller
on: push
permissions: {}
jobs:
  bare:
    uses: ./.github/workflows/called.yaml
  partial:
    uses: ./.github/workflows/partly.yaml
    secrets:
      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
  dynamic:
    uses: ./.github/workflows/dynamic.yaml
  dynamic-inherited:
    uses: ./.github/workflows/dynamic.yaml
    secrets: inherit
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, the callee and each secret it reads that the call does not pass, as written" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml::.github/workflows/ci.yaml: job 'bare' calls .github/workflows/called.yaml, which reads secrets.Deploy_Key, secrets.PRIVATE_NAME_TERMS, and passes them neither by name nor by \`secrets: inherit\`")"
check "names only the secret a partial call leaves out, not the one it passes or the optional one" \
  "$(contains "$out" "job 'partial' calls .github/workflows/partly.yaml, which reads secrets.PRIVATE_NAME_TERMS, and passes it neither")"
check "refuses a read that names no secret where the call does not inherit" \
  "$(contains "$out" "job 'dynamic' calls .github/workflows/dynamic.yaml, which reads the secrets context in a form that names no secret")"
check "not the call that inherits" "$(is "$(contains "$out" "job 'dynamic-inherited'")" false)"
check "refuses those three and nothing else" "$(contains "$out" '^3 problem(s) across the 4 workflow file(s) under .github/workflows$')"

required_name_workflow() {
  cat > "$1/.github/workflows/checks.yaml" <<YAML
name: Checks
on:
  pull_request:
  schedule:
    - cron: '0 4 * * *'
  workflow_dispatch:
jobs:
  verify:
    name: $2
    if: $3
    runs-on: ubuntu-latest
    steps:
      - run: echo verify
  lint:
    if: ${4:-$3}
    runs-on: ubuntu-latest
    steps:
      - run: echo lint
YAML
}

pr_if="github.event_name == 'pull_request'"
schedule_if="github.event_name == 'schedule'"
dispatch_if="github.event_name == 'workflow_dispatch'"

echo "case: a conditional job with a plain required check name would post a passing skip"
for required in ci-ok pr-title; do
  root=$(fixture "required-name-plain-$required")
  required_name_workflow "$root" "$required" "$pr_if"
  run_check "$root"
  check "$required: exits 1" "$(is "$status" 1)"
  check "$required: names the job that could pass when skipped" \
    "$(has_text "$out" "job 'verify' is named $required by its \`name:\`, a check main's ruleset requires, as a plain word, and carries an \`if:\`")"
  check "$required: refuses that one and nothing else" "$(is "$(errors "$out")" 1)"
done

echo "case: the name, the job's if: and a job that does not wait must agree"
name="\${{ $pr_if && 'pr-title' || 'pr-title (not run)' }}"
root=$(fixture required-name-matching)
required_name_workflow "$root" "$name" "$pr_if"
run_check "$root"
check "matching conditions: exits 0" "$(is "$status" 0)"
root=$(fixture required-name-peer-drift)
required_name_workflow "$root" "$name" "$pr_if" "$schedule_if"
run_check "$root"
check "a job beside it with a different if:: exits 1" "$(is "$status" 1)"
check "names the job with the different condition" \
  "$(contains "$out" "job 'lint' waits for no job and writes .* where job 'verify', which a required check is named for")"
check "refuses that one and nothing else" "$(is "$(errors "$out")" 1)"

echo "case: a multi-arm required check name holds the job to all its conditions in order"
three_arms="$pr_if && 'ci-ok' || $schedule_if && 'ci-ok (schedule)'"
three_arm_if="($pr_if) || $schedule_if"
four_arms="$three_arms || $dispatch_if && 'ci-ok (dispatch)'"
four_arm_if="$three_arm_if || $dispatch_if"
for arms in three four; do
  case $arms in
    three) name=$three_arms expected_if=$three_arm_if ;;
    four) name=$four_arms expected_if=$four_arm_if ;;
  esac
  root=$(fixture "required-name-$arms-arms")
  required_name_workflow "$root" "\${{ $name || 'ci-ok (not run)' }}" "$expected_if"
  run_check "$root"
  check "$arms arms with matching conditions: exits 0" "$(is "$status" 0)"
done
for drift in wider narrower missing-arm reordered; do
  case $drift in
    wider) name=$three_arms expected_if=$three_arm_if actual_if=$four_arm_if ;;
    narrower) name=$three_arms expected_if=$three_arm_if actual_if=$pr_if ;;
    missing-arm) name=$four_arms expected_if=$four_arm_if actual_if=$three_arm_if ;;
    reordered) name=$four_arms expected_if=$four_arm_if actual_if="($pr_if) || $dispatch_if || $schedule_if" ;;
  esac
  root=$(fixture "required-name-$drift")
  required_name_workflow "$root" "\${{ $name || 'ci-ok (not run)' }}" "$actual_if"
  run_check "$root"
  check "$drift: exits 1" "$(is "$status" 1)"
  check "$drift: names the required condition" "$(has_text "$out" "so its \`if:\` must be \`$expected_if\`")"
  check "$drift: refuses that one and nothing else" "$(is "$(errors "$out")" 1)"
done
root=$(fixture required-name-middle-arm)
required_name_workflow "$root" \
  "\${{ $three_arms || $dispatch_if && 'ci-ok' || 'ci-ok (not run)' }}" "$four_arm_if"
run_check "$root"
check "the check's name in a middle arm: exits 1" "$(is "$status" 1)"
check "names the form it cannot read" "$(has_text "$out" "in a form this rule does not read")"

# Rule 11's refused expression and its valid, literal replacement.
old_text='  The calling step runs after the job'"'"'s go test step with `if: ${{ !cancelled() }}`: under a
  step'"'"'s default `if: success()`, a go test step whose test failed skips this one.'
new_text='  The calling step runs after the job'"'"'s go test step with an `if:` whose expression is
  `!cancelled()`, written in the expression braces, since YAML reads a bare leading `!` as a tag:
  under a step'"'"'s default `if: success()`, a go test step whose test failed skips this one.'

described_action() {
  mkdir -p "$(dirname "$1")"
  cat > "$1" <<YAML
name: Report
description: >-
  The last step of a CI job.

$2

runs:
  using: composite
  steps:
    - shell: bash
      run: echo report
YAML
}

echo "case: an action whose description holds the old if: \${{ !cancelled() }} paragraph, then the new one"
root=$(fixture action-description)
workflow "$root/.github/workflows/ci.yaml"
described_action "$root/.github/actions/report/action.yml" "$old_text"
run_check "$root"
check "exits 1 on the old paragraph" "$(is "$status" 1)"
check "names the file, the line of the \${{ and the field" \
  "$(has_text "$out" "::error file=.github/actions/report/action.yml,line=5::.github/actions/report/action.yml:5: the action's \`description\` holds \`\${{\`")"
check "says the runner fails the load" "$(has_text "$out" "fails the load of the action (\`Unrecognized function\`, \`Unrecognized named-value\`, then \`Failed to load\` the file)")"
check "counts the action file in the summary" \
  "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows and the 1 action file(s) under .github/actions$')"
described_action "$root/.github/actions/report/action.yml" "$new_text"
run_check "$root"
check "exits 0 on the new paragraph" "$(is "$status" 0)"
check "and says what it held the action file to" \
  "$(contains "$out" '^all 1 action files under .github/actions hold no `${{` outside `runs`, an input.s `default` and an output.s `value`$')"

echo "case: \${{ in an input's and an output's description is refused, and in runs, a default and a value is not"
root=$(fixture action-fields)
workflow "$root/.github/workflows/ci.yaml"
mkdir -p "$root/.github/actions/nested/count"
cat > "$root/.github/actions/nested/count/action.yaml" <<'YAML'
name: Count ${{ inputs.job }}
description: Counts.
inputs:
  job:
    description: The job, `${{ github.job }}` when no step passes it.
    default: ${{ github.job }}
outputs:
  count:
    description: >-
      The count,
      from ${{ steps.run.outputs.count }}.
    value: ${{ steps.run.outputs.count }}
runs:
  using: composite
  steps:
    - id: run
      if: ${{ !cancelled() }}
      shell: bash
      env:
        JOB: ${{ inputs.job }}
      run: echo "count=1" >> "$GITHUB_OUTPUT"
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "refuses the action's name" \
  "$(has_text "$out" ".github/actions/nested/count/action.yaml:1: the action's \`name\` holds")"
check "refuses the input's description" \
  "$(has_text "$out" ".github/actions/nested/count/action.yaml:5: the action's \`inputs.job.description\` holds")"
check "refuses the output's description at the line of its \${{, below the start of the block" \
  "$(has_text "$out" ".github/actions/nested/count/action.yaml:11: the action's \`outputs.count.description\` holds")"
check "refuses those three and nothing else" \
  "$(contains "$out" '^3 problem(s) across the 1 workflow file(s) under .github/workflows and the 1 action file(s) under .github/actions$')"

echo "case: an action file that is not valid YAML is refused, not passed over"
root=$(fixture action-bad-yaml)
workflow "$root/.github/workflows/ci.yaml"
mkdir -p "$root/.github/actions/broken"
printf 'name: Broken\ndescription: [unclosed\n' > "$root/.github/actions/broken/action.yml"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file and says it is not valid YAML" \
  "$(contains "$out" '^::error file=.github/actions/broken/action.yml::.github/actions/broken/action.yml is not valid YAML: ')"
check "and that rule 11 could not read it" "$(has_text "$out" "rule 11 cannot read its text for an expression")"

# The shared loader refuses what the runner's own action reader refuses (a repeated key, a merge
# key written as an alias). The fixture holds a ci.yaml and a ci-caches.yaml, as the repository
# does, so the rules over ci.yaml run too; its ci.yaml fails on its own (a push condition).
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: pull_request
jobs:
  build:
    if: github.event_name == 'push'
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
printf 'name: Caches\non: push\njobs: {}\n' > "$root/.github/workflows/ci-caches.yaml"

echo "case: an action that repeats a key, or writes a merge key as an alias, is refused as that action"
for fault in repeated-key aliased-merge-key; do
  if [ "$fault" = repeated-key ]; then
    printf 'name: Broken\nname: Again\nruns: {using: composite, steps: []}\n' \
      > "$root/.github/actions/broken/action.yml"
  else
    printf 'name: Broken\n&merge <<: {}\n*merge : value\nruns: {using: composite, steps: []}\n' \
      > "$root/.github/actions/broken/action.yml"
  fi
  run_check "$root"
  check "reports an error annotation for the action for $fault" \
    "$(contains "$out" '^::error file=.github/actions/broken/action.yml::')"
done

echo "case: an on: list that holds a mapping is read without a Python traceback, and the faults of the files before and after it are reported"
# build.yaml's on: list holds a mapping. broken.yaml sorts before it and deploy.yaml after it, each
# with a fault of its own, so a run that stops at the list, or at its first fault, fails a row.
root=$(fixture on-list-mapping)
printf 'name: Build\non: [push, {pull_request: {branches: [main]}}]\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo build\n' \
  > "$root/.github/workflows/build.yaml"
printf 'name: Broken\nname: Again\non: push\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo build\n' \
  > "$root/.github/workflows/broken.yaml"
cat > "$root/.github/workflows/deploy.yaml" <<'YAML'
name: Deploy
on: push
env:
  http_proxy: http://proxy.invalid:3128
  HTTP_PROXY: http://proxy.invalid:3128
jobs:
  deploy:
    runs-on: ubuntu-latest
    steps:
      - run: echo deploy
YAML
run_check "$root"
check "the run prints no traceback" "$(is "$(has_text "$out" "Traceback")" false)"
check "  reports broken.yaml's repeated key, before the list" \
  "$(contains "$out" "^::error file=.github/workflows/broken.yaml,line=2::.github/workflows/broken.yaml:2: the mapping key 'name' is the key 'name' of line 1 again after upper-casing")"
check "  reports deploy.yaml's env key repeated after upper-casing, after the list" \
  "$(contains "$out" "^::error file=.github/workflows/deploy.yaml,line=5::.github/workflows/deploy.yaml:5: the mapping key 'HTTP_PROXY' is the key 'http_proxy' of line 4 again after upper-casing")"
check "  and exits 1" "$(is "$status" 1)"

echo "case: each PostgreSQL service requires SCRAM authentication on TCP"
pg_command=$(bash "$script_dir/postgres-service-settings.sh" --command)
for auth in missing trust scram; do
  root=$(fixture "pg-host-auth-$auth")
  {
    cat <<'YAML'
name: PostgreSQL fixture
on: push
jobs:
  test:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: postgres:18
        env:
          POSTGRES_PASSWORD: ci
YAML
    case "$auth" in
      trust) printf '          POSTGRES_INITDB_ARGS: --auth-host=trust\n';;
      scram) printf '          POSTGRES_INITDB_ARGS: --auth-host=scram-sha-256\n';;
    esac
    printf '        command: %s\n' "$pg_command"
    cat <<'YAML'
    steps:
      - env:
          WORKFLOW_REPOSITORY: ${{ job.workflow_repository }}
          WORKFLOW_SHA: ${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "${{ job.services.postgres.id }}" postgres
YAML
  } > "$root/.github/workflows/postgres.yaml"
  run_check "$root"
  if [ "$auth" = scram ]; then
    check "accepts the service with SCRAM host authentication" "$(is "$status" 0)"
  else
    check "rejects $auth host authentication" "$(is "$status" 1)"
    check "names the service and the required option" \
      "$(contains "$out" "job test runs the Postgres service 'postgres'.*POSTGRES_INITDB_ARGS: --auth-host=scram-sha-256")"
  fi
done

summary "check-workflow-files.sh: GitHub/YAML boundaries and required checks"
