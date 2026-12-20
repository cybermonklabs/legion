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

echo "case: the size limit's boundary: a file of exactly 64,000 bytes passes, one of 64,001 is refused"
root=$(fixture size-at-limit)
workflow "$root/.github/workflows/ci.yaml"
pad_to "$root/.github/workflows/ci.yaml" 64000
run_check "$root"
check "the file is 64,000 bytes" "$(is "$(wc -c < "$root/.github/workflows/ci.yaml")" 64000)"
check "64,000 bytes: exits 0" "$(is "$status" 0)"
root=$(fixture size-over-limit)
workflow "$root/.github/workflows/ci.yaml"
pad_to "$root/.github/workflows/ci.yaml" 64001
run_check "$root"
check "64,001 bytes: exits 1" "$(is "$status" 1)"
check "names the limit and GitHub's cap" \
  "$(contains "$out" 'is 64,001 bytes, above this check.s limit of 64,000 bytes. GitHub starts no run at all for a workflow file above its own cap of 500,000 bytes')"
check "reports it once" "$(is "$(errors "$out")" 1)"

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

echo "case: a job named for a required check sets the condition of the jobs of its file that wait for nothing"
# verdict_file <root> <ci-ok's if> [<lint's if>]: a ci.yaml whose ci-ok job is named ci-ok where
# $verdict_if holds and ci-ok (dispatch) where $dispatch_if holds, with that `if:`, beside a lint
# job that waits for nothing, with the second `if:` (ci-ok's where none is given), and a notes job
# that waits for lint and writes an `if:` of its own.
verdict_if="github.event_name == 'pull_request'"
dispatch_if="github.event_name == 'workflow_dispatch'"
verdict_job_if="($verdict_if) || $dispatch_if"
verdict_file() {
  cat > "$1/.github/workflows/ci.yaml" <<YAML
name: CI
on: [pull_request, workflow_dispatch]
jobs:
  lint:
    if: ${3:-$2}
    runs-on: ubuntu-latest
    steps:
      - run: echo changes
  ci-ok:
    name: \${{ $verdict_if && 'ci-ok' || $dispatch_if && 'ci-ok (dispatch)' || 'ci-ok (not run)' }}
    if: $2
    runs-on: ubuntu-latest
    steps:
      - run: echo verdict
  notes:
    needs: lint
    if: github.event_name == 'pull_request'
    runs-on: ubuntu-latest
    steps:
      - run: echo notes
YAML
}
root=$(fixture verdict-condition)
verdict_file "$root" "$verdict_job_if"
run_check "$root"
check "exits 0: the job beside it writes its if:, and the job that waits writes its own" "$(is "$status" 0)"
root=$(fixture verdict-condition-other)
verdict_file "$root" "$verdict_job_if" '${{ !github.event.pull_request.draft }}'
run_check "$root"
check "a job beside it that writes another if:: exits 1" "$(is "$status" 1)"
check "names that job and the job named for the check" \
  "$(contains "$out" "job 'lint' waits for no job and writes .* where job 'ci-ok', named for the check ci-ok, writes")"
check "names no job that waits for another" "$(is "$(contains "$out" "job 'notes'")" false)"
check "refuses that one and nothing else" "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"

echo "case: a required check's name whose conditions are not the job's if:"
# Widening the if: posts ci-ok (not run) where the job runs; narrowing it drops the dispatch's
# ci-ok (dispatch).
for drift in widened narrowed; do
  case $drift in
    widened) drift_if="$verdict_job_if || github.event_name == 'schedule'" label="an if: that admits a scheduled run too" ;;
    narrowed) drift_if=$verdict_if label="an if: of the pull request alone" ;;
  esac
  root=$(fixture "verdict-condition-$drift")
  verdict_file "$root" "$drift_if"
  run_check "$root"
  check "$label, beside the three-arm name: exits 1" "$(is "$status" 1)"
  check "names both conditions, the if: and the one it must be" \
    "$(has_text "$out" ".github/workflows/ci.yaml: job 'ci-ok' is named ci-ok, a check main's ruleset requires, where \`$verdict_if\` holds, and ci-ok (dispatch) where \`$dispatch_if\` holds, and runs where \`$drift_if\` holds. GitHub evaluates the name only where the job runs, so its \`if:\` must be \`$verdict_job_if\`")"
  check "refuses that one and nothing else" "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"
done

echo "case: a required check's name of four arms, beside the if: of its three conditions"
# Rule 9 reads any number of conditioned arms, and the three-arm form above still passes.
schedule_if="github.event_name == 'schedule'"
four_arm_if="$verdict_job_if || $schedule_if"
four_arm_file() {
  cat > "$1/.github/workflows/ci.yaml" <<YAML
name: CI
on: [pull_request, workflow_dispatch, schedule]
jobs:
  ci-ok:
    name: \${{ $verdict_if && 'ci-ok' || $dispatch_if && 'ci-ok (dispatch)' || $schedule_if && 'ci-ok (schedule)' || 'ci-ok (not run)' }}
    if: $2
    runs-on: ubuntu-latest
    steps:
      - run: echo verdict
YAML
}
root=$(fixture verdict-four-arms)
four_arm_file "$root" "$four_arm_if"
run_check "$root"
check "four arms beside the if: of their three conditions: exits 0" "$(is "$status" 0)"
for drift in three-arm-if other-order; do
  case $drift in
    three-arm-if) drift_if=$verdict_job_if label="an if: without the fourth arm's condition" ;;
    other-order) drift_if="($verdict_if) || $schedule_if || $dispatch_if" label="an if: of the conditions in another order" ;;
  esac
  root=$(fixture "verdict-four-arms-$drift")
  four_arm_file "$root" "$drift_if"
  run_check "$root"
  check "$label: exits 1" "$(is "$status" 1)"
  check "$label: names every arm, the if: and the one it must be" \
    "$(has_text "$out" ".github/workflows/ci.yaml: job 'ci-ok' is named ci-ok, a check main's ruleset requires, where \`$verdict_if\` holds, and ci-ok (dispatch) where \`$dispatch_if\` holds, and ci-ok (schedule) where \`$schedule_if\` holds, and runs where \`$drift_if\` holds. GitHub evaluates the name only where the job runs, so its \`if:\` must be \`$four_arm_if\`")"
  check "$label: refuses that one and nothing else" "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"
done
# A required check's name in an arm between the first and the last is still a form the rule
# cannot read.
root=$(fixture verdict-middle-arm)
four_arm_file "$root" "$four_arm_if"
replace_text() { local file=$1 text; text=$(<"$file"); printf '%s\n' "${text/"$2"/"$3"}" > "$file"; }
replace_text "$root/.github/workflows/ci.yaml" "'ci-ok (dispatch)'" "'ci-ok'"
run_check "$root"
check "the check's name in a middle arm: exits 1" "$(is "$status" 1)"
check "names the form it cannot read" "$(contains "$out" "in a form this rule does not read")"

echo "case: a job named for a required check as a plain word"
# title_file <root> <if: line or nothing>: a workflow whose job is named pr-title by its job id,
# as .github/workflows/pr-title.yaml's is. Where an if: skips such a job, its check run pr-title
# reads as a pass.
title_file() {
  printf 'name: Title\non: pull_request\njobs:\n  pr-title:\n%s    runs-on: ubuntu-latest\n    steps:\n      - run: echo title\n' "$2" \
    > "$1/.github/workflows/title.yaml"
}
root=$(fixture plain-name)
title_file "$root" ''
run_check "$root"
check "with no if:: exits 0" "$(is "$status" 0)"
root=$(fixture plain-name-if)
title_file "$root" $'    if: github.event.pull_request.draft == false\n'
run_check "$root"
check "with an if:: exits 1" "$(is "$status" 1)"
check "names the job, the name it is given and the if: beside it" \
  "$(contains "$out" "job 'pr-title' is named pr-title by its job id, which GitHub names a job by when it has no .name:., a check main's ruleset requires, as a plain word, and carries an .if:.")"

echo "case: private-names.yaml's job, whose name and if: share one condition"
# names_file <root> <the name's condition> [<if: line>]: private-names.yaml as main has it, its job
# named private-names where that condition holds and private-names (not run) elsewhere.
same_repo="github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id && (github.event.action != 'edited' || github.event.changes.title || github.event.changes.body || github.event.changes.base)"
names_file() {
  cat > "$1/.github/workflows/private-names.yaml" <<YAML
name: Private names
on: pull_request_target
jobs:
  private-names:
    name: \${{ $2 && 'private-names' || 'private-names (not run)' }}
${3:-}    runs-on: ubuntu-latest
    steps:
      - run: echo names
YAML
}
poster_only="a check only .github/workflows/private-names.yaml's job private-names posts"
root=$(fixture names-allowed)
names_file "$root" "$same_repo" "    if: $same_repo"$'\n'
run_check "$root"
check "private-names.yaml's own job, its if: the name's condition: exits 0" "$(is "$status" 0)"
for drift in other-if no-if other-name; do
  name_if=$same_repo
  case $drift in
    other-if) job_if="github.event.pull_request.draft == false" label="an if: of another condition" ;;
    no-if) job_if="" label="no if:" ;;
    other-name) name_if="github.event.pull_request.head.repo.full_name == github.repository" job_if=$same_repo \
      label="a name of another condition" ;;
  esac
  if_line="" runs_where="nothing skips it (it has no \`if:\`)"
  if [ -n "$job_if" ]; then
    if_line="    if: $job_if"$'\n' runs_where="\`$job_if\` holds"
  fi
  root=$(fixture "names-$drift")
  names_file "$root" "$name_if" "$if_line"
  run_check "$root"
  check "$label: exits 1" "$(is "$status" 1)"
  check "$label: names the name's condition, the if: and the one it must be" \
    "$(has_text "$out" ".github/workflows/private-names.yaml: job 'private-names' is named private-names, $poster_only, where \`$name_if\` holds, and runs where $runs_where. GitHub evaluates the name only where the job runs, so its \`if:\` must be \`$name_if\`")"
  check "$label: refuses that one and nothing else" "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"
done
root=$(fixture names-plain-if)
names_file "$root" "$same_repo" "    if: $same_repo"$'\n'
replace_text "$root/.github/workflows/private-names.yaml" "\${{ $same_repo && 'private-names' || 'private-names (not run)' }}" "private-names"
run_check "$root"
check "the plain name private-names beside its if:: exits 1" "$(is "$status" 1)"
check "names the plain word and the if: beside it" \
  "$(has_text "$out" "job 'private-names' is named private-names by its \`name:\`, $poster_only, as a plain word, and carries an \`if:\`")"

echo "case: a job of any other workflow, or another job, that can carry the private-names name"
# posting_file <root> <file> <job lines>: a pull request's workflow holding that one job.
posting_file() {
  printf 'name: Names\non: pull_request\njobs:\n%s    runs-on: ubuntu-latest\n    steps:\n      - run: echo names\n' "$3" \
    > "$1/.github/workflows/$2"
}
poster_refused="which only .github/workflows/private-names.yaml's job private-names may post"
root=$(fixture names-plain)
posting_file "$root" zz-names.yaml $'  names:\n    name: private-names\n'
run_check "$root"
check "a plain name, with no if:: exits 1" "$(is "$status" 1)"
check "names the job and the one job that may post it" "$(has_text "$out" "job 'names' can carry the name private-names, $poster_refused")"
check "refuses that one and nothing else" "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"
root=$(fixture names-job-id)
posting_file "$root" zz-names.yaml $'  private-names:\n'
run_check "$root"
check "a job id of that name and no name: exits 1" "$(has_text "$out" "job 'private-names' can carry the name private-names, $poster_refused")"
root=$(fixture names-expression)
posting_file "$root" zz-names.yaml $'  names:\n    name: ${{ always() && \'private-names\' || \'other\' }}\n    if: ${{ always() }}\n'
run_check "$root"
check "a literal of its name expression, beside its if:: exits 1" \
  "$(is "$status:$(has_text "$out" "job 'names' can carry the name private-names, $poster_refused")" 1:true)"
root=$(fixture names-ci)
posting_file "$root" ci.yaml $'  private-names:\n'
run_check "$root"
check "ci.yaml's job of that id: exits 1" "$(is "$status:$(has_text "$out" "ci.yaml: job 'private-names' can carry the name private-names, $poster_refused")" 1:true)"
root=$(fixture names-second-job)
names_file "$root" "$same_repo" "    if: $same_repo"$'\n'
printf '  again:\n    name: private-names\n    needs: private-names\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo again\n' \
  >> "$root/.github/workflows/private-names.yaml"
run_check "$root"
check "another job of private-names.yaml: exits 1" "$(is "$status:$(has_text "$out" "job 'again' can carry the name private-names, $poster_refused")" 1:true)"
check "and refuses that job alone" "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"
root=$(fixture names-called)
printf 'name: Called\non: workflow_call\njobs:\n  private-names:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo names\n' \
  > "$root/.github/workflows/called.yaml"
run_check "$root"
check "a job of a workflow that runs only when called, whose check carries the caller's prefix: exits 0" "$(is "$status" 0)"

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

summary "check-workflow-files.sh: GitHub/YAML boundaries and the names of required checks and private-names"
