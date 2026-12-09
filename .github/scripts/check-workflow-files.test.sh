#!/usr/bin/env bash
# Tests for `check-workflow-files.sh`: every file under .github/workflows is within 64,000 bytes,
# parses as YAML, repeats no mapping key after upper-casing, calls at most 46 unique reusable
# workflows, sets JOB_TIMEOUT_MINUTES and STEP_TIMEOUT_MINUTES to the timeout-minutes they stand
# for, starts every Postgres service on postgres-service-settings.sh's command line with a step
# that reads it back, grants each workflow it calls of this repository every scope that
# workflow declares, and writes one condition in each required check's job name and `if:`, and the
# first one's in every `if:` beside them of a job that waits for nothing; and that no action file
# under .github/actions holds `${{` outside `runs`, an input's `default` and an output's `value`
# (rule 11). Rule 10, the bun test reports rule, has a harness of its own:
# .github/scripts/bun_test_steps.test.sh.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script into it, so the script under test is the file CI runs.
#
# Run from anywhere: .github/scripts/check-workflow-files.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-workflow-files.sh"
# The repository's own private-names.yaml is copied into the fixtures of rule 9 that need its jobs.
repo_root=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# colon is the colon of a path:line that the check under test prints. It is built at run
# time so that this file's text holds no path followed by a colon and a line number, which
# ci_citations.py refuses wherever it stands under .github.
colon=':'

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

caller() {
  local file=$1 count=$2 first=$3 index name
  printf 'name: Caller\non: push\njobs:\n' > "$file"
  for ((index = 0; index < count; index++)); do
    name=$(printf 'w%02d' "$((first + index))")
    printf '  call-%s:\n    uses: ./.github/workflows/%s.yaml\n' "$name" "$name" >> "$file"
  done
}

callees() {
  local dir=$1 count=$2 first=$3 index name
  for ((index = 0; index < count; index++)); do
    name=$(printf 'w%02d' "$((first + index))")
    reusable "$dir/$name.yaml"
  done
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

echo "case: a workflow file one byte above 64,000"
root=$(fixture over-limit)
workflow "$root/.github/workflows/ci.yaml"
pad_to "$root/.github/workflows/ci.yaml" 64001
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file and its bytes" \
  "$(contains "$out" '^::error file=.github/workflows/ci.yaml::.github/workflows/ci.yaml is 64,001 bytes, above this check.s limit of 64,000 bytes')"
check "names GitHub's cap too" "$(contains "$out" 'its own cap of 500,000 bytes (500 KB)')"
check "names the file the rule is in" \
  "$(contains "$out" 'into the workflow.s notes file, as \.github/ci-notes/README\.md says\.$')"
check "counts the problem" \
  "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"

echo "case: a workflow file one byte above GitHub's own cap of 500 KB"
root=$(fixture over-cap)
workflow "$root/.github/workflows/ci.yaml"
pad_to "$root/.github/workflows/ci.yaml" 500001
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names GitHub's cap and what it does to the run" \
  "$(contains "$out" 'is 500,001 bytes, above GitHub.s own cap of 500,000 bytes (500 KB): GitHub starts no run at all')"
check "says it is above this check's limit as well" \
  "$(contains "$out" "above this check's limit of 64,000 bytes as well")"
check "names the file the rule is in" \
  "$(contains "$out" 'into the workflow.s notes file, as \.github/ci-notes/README\.md says\.$')"
check "reports it once, not twice" "$(is "$(errors "$out")" 1)"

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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=3::.github/workflows/ci.yaml${colon}3: the mapping key 'name' is the key 'name' of line 1 again after upper-casing")"
check "says why GitHub refuses it" \
  "$(contains "$out" 'compares keys without regard to case')"
check "names this check's limit and GitHub's cap, with the file's bytes" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=3::.* The file is [0-9,]* bytes, against this check.s limit of 64,000 bytes and GitHub.s cap of 500,000 bytes (500 KB), above which GitHub starts no run at all\.$")"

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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml${colon}5: the mapping key 'HTTP_PROXY' is the key 'http_proxy' of line 4 again")"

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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml${colon}5: the mapping key 'HTTP_PROXY' is the key 'http_proxy' of line 4 again")"
check "reports it once, not once per alias" "$(is "$(errors "$out")" 1)"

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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml${colon}5: the mapping key 'A%0A::WARNING TITLE=FORGED::INJECTED' is the key 'a%0A::warning title=forged::injected' of line 4 again")"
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

echo "case: a mapping holding an alias of itself ends, and passes"
# The alias makes the composed nodes a cycle, which the key walk would follow for ever if it did
# not visit each node once. The file is valid YAML with no folded key and no call, so it passes.
root=$(fixture recursive-alias)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs: &jobs
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
  again: *jobs
YAML
set +e
out=$(cd "$root" && timeout 60 "./.github/scripts/check-workflow-files.sh" 2>&1)
status=$?
set -e
check "exits 0 within 60 seconds" "$(is "$status" 0)"
check "says what it read" \
  "$(contains "$out" '^all 1 workflow files under .github/workflows are within 64,000 bytes')"

echo "case: a workflow file that is not valid YAML"
root=$(fixture bad-yaml)
printf 'name: "CI\non: push\n' > "$root/.github/workflows/ci.yaml"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file and the parser's message" \
  "$(contains "$out" '^::error file=.github/workflows/ci.yaml::.github/workflows/ci.yaml is not valid YAML: ')"
check "no traceback" "$(is "$(contains "$out" 'Traceback')" false)"
check "names this check's limit and GitHub's cap, with the file's bytes" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml::.* The file is [0-9,]* bytes, against this check.s limit of 64,000 bytes and GitHub.s cap of 500,000 bytes (500 KB), above which GitHub starts no run at all\.$")"

echo "case: two files at fault at once, one of each class"
root=$(fixture two-faults)
workflow "$root/.github/workflows/big.yaml"
pad_to "$root/.github/workflows/big.yaml" 64001
cat > "$root/.github/workflows/folded.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    env:
      path: /usr/bin
      PATH: /usr/bin
    steps:
      - run: echo build
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file above the limit" \
  "$(contains "$out" '^::error file=.github/workflows/big.yaml::.github/workflows/big.yaml is 64,001 bytes')"
check "and the file with the folded keys, in the same run" \
  "$(contains "$out" "^::error file=.github/workflows/folded.yaml,line=8::.github/workflows/folded.yaml:8: the mapping key 'PATH' is the key 'path' of line 7 again")"
check "counts both" \
  "$(contains "$out" '^2 problem(s) across the 2 workflow file(s) under .github/workflows$')"

echo "case: exactly 64,000 bytes and exactly 46 unique reusable workflows passes"
root=$(fixture at-both-limits)
caller "$root/.github/workflows/ci.yaml" 46 1
callees "$root/.github/workflows" 46 1
pad_to "$root/.github/workflows/ci.yaml" 64000
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says what it read" \
  "$(contains "$out" '^all 47 workflow files under .github/workflows are within 64,000 bytes')"
check "and says it read no action file, rather than that every one is sound" \
  "$(contains "$out" '^action files UNKNOWN: there is no file named action.yml or action.yaml under .github/actions, so rule 11 read none$')"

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

echo "case: a file calling 47 unique reusable workflows"
root=$(fixture over-calls)
caller "$root/.github/workflows/ci.yaml" 47 1
callees "$root/.github/workflows" 47 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the count and the limit" \
  "$(contains "$out" '^::error file=.github/workflows/ci.yaml::.github/workflows/ci.yaml calls 47 unique reusable workflows, above this check.s limit of 46:')"
check "lists the callees" "$(contains "$out" '.github/workflows/w47.yaml')"
check "names GitHub's own cap of 50" \
  "$(contains "$out" 'GitHub allows 50 from a single workflow file, counting every tree of nested calls')"
check "names this check's limit and GitHub's cap, with the file's bytes" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml::.* The file is [0-9,]* bytes, against this check.s limit of 64,000 bytes and GitHub.s cap of 500,000 bytes (500 KB), above which GitHub starts no run at all\.$")"

echo "case: 45 calls, one of which calls two more, is a tree of 47"
root=$(fixture nested-calls)
caller "$root/.github/workflows/ci.yaml" 45 1
callees "$root/.github/workflows" 45 1
caller "$root/.github/workflows/w01.yaml" 2 46
callees "$root/.github/workflows" 2 46
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "counts the whole tree" \
  "$(contains "$out" '^::error file=.github/workflows/ci.yaml::.github/workflows/ci.yaml calls 47 unique reusable workflows')"
check "names a workflow only the nested call reaches" \
  "$(contains "$out" '.github/workflows/w47.yaml')"
check "the nested caller itself, which calls two, passes" \
  "$(is "$(contains "$out" 'file=.github/workflows/w01.yaml')" false)"

echo "case: a .yml file is covered, and a file of that directory that is neither is passed over"
root=$(fixture suffixes)
workflow "$root/.github/workflows/ci.yml"
pad_to "$root/.github/workflows/ci.yml" 64001
printf 'The workflows of this repository live here.\n' > "$root/.github/workflows/README.md"
pad_to "$root/.github/workflows/README.md" 70000
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the .yml file" \
  "$(contains "$out" '^::error file=.github/workflows/ci.yml::.github/workflows/ci.yml is 64,001 bytes')"
check "says nothing of the README beside the workflows" \
  "$(is "$(contains "$out" 'workflows/README\.md')" false)"
check "names .github/ci-notes/README.md, where the rule is" \
  "$(contains "$out" '^::error file=.github/workflows/ci.yml::.* into the workflow.s notes file, as \.github/ci-notes/README\.md says\.$')"
check "read one file" \
  "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"

echo "case: JOB_TIMEOUT_MINUTES that is its job's timeout-minutes passes, at job and at step level"
# gh-read.sh waits for a spent API budget within JOB_TIMEOUT_MINUTES, measured from the job's
# start: a value above the job's timeout-minutes would let the wait outlive the job.
root=$(fixture timeout-equal)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    env:
      JOB_TIMEOUT_MINUTES: 10
    steps:
      - run: echo build
        timeout-minutes: 3
        env:
          JOB_TIMEOUT_MINUTES: 10
          STEP_TIMEOUT_MINUTES: 3
  plain:
    runs-on: ubuntu-latest
    env:
      JOB_TIMEOUT_MINUTES: 360
    steps:
      - run: echo plain
YAML
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says it holds the two equal" "$(contains "$out" 'JOB_TIMEOUT_MINUTES and STEP_TIMEOUT_MINUTES')"

echo "case: JOB_TIMEOUT_MINUTES that is not its job's timeout-minutes is refused, by file, line and both values"
root=$(fixture timeout-differs)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    env:
      JOB_TIMEOUT_MINUTES: 30
    steps:
      - run: echo build
        env:
          JOB_TIMEOUT_MINUTES: 12
  plain:
    runs-on: ubuntu-latest
    env:
      JOB_TIMEOUT_MINUTES: 30
    steps:
      - run: echo plain
        timeout-minutes: 4
        env:
          STEP_TIMEOUT_MINUTES: 5
      - run: echo bare
        env:
          STEP_TIMEOUT_MINUTES: 2
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job-level value, its line and the job's limit with its line" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=8::.github/workflows/ci.yaml${colon}8: job build sets JOB_TIMEOUT_MINUTES to 30, but its timeout-minutes is 10 (line 6)")"
check "names a step-level value too" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=12::.github/workflows/ci.yaml${colon}12: job build sets JOB_TIMEOUT_MINUTES to 12, but its timeout-minutes is 10 (line 6)")"
check "reads a job with no timeout-minutes as GitHub's default of 360" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=16::.github/workflows/ci.yaml${colon}16: job plain sets JOB_TIMEOUT_MINUTES to 30, but its timeout-minutes is 360 (GitHub's default, as the job sets none)")"
check "names a step's STEP_TIMEOUT_MINUTES against that step's timeout-minutes" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=21::.github/workflows/ci.yaml${colon}21: step 1 of job plain sets STEP_TIMEOUT_MINUTES to 5, but its timeout-minutes is 4 (line 19)")"
check "and one whose step sets no timeout-minutes at all" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=24::.github/workflows/ci.yaml${colon}24: step 2 of job plain sets STEP_TIMEOUT_MINUTES to 2, but the step sets no timeout-minutes")"
check "says why the two must be one number" "$(contains "$out" "gh-read.sh waits for a spent API budget within")"
check "refuses those five and nothing else" "$(contains "$out" '^5 problem(s) across the 1 workflow file(s) under .github/workflows$')"

echo "case: a misplaced limit name, and a step with its own limit that reaches gh-read.sh without passing it, are refused"
# gh-read.sh, a script that sources it, a script that only names it in a comment, and an action
# that runs the first script: the reach follows a run or a source, never a mention.
root=$(fixture timeout-reach)
printf '%s\n' 'gh_wait_reset() { "$@"; }' > "$root/.github/scripts/gh-read.sh"
printf '%s\n' '#!/usr/bin/env bash' 'source "$(dirname "$0")/gh-read.sh"' 'gh_wait_reset gh api x' \
  > "$root/.github/scripts/reader.sh"
printf '%s\n' '#!/usr/bin/env bash' '# reader.sh, beside this, reads the API; this script does not.' 'echo quiet' \
  > "$root/.github/scripts/mention.sh"
mkdir -p "$root/.github/actions/report"
cat > "$root/.github/actions/report/action.yml" <<'YAML'
name: report
description: Runs .github/scripts/reader.sh, in its description too.
runs:
  using: composite
  steps:
    - shell: bash
      run: .github/scripts/reader.sh
YAML
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  JOB_TIMEOUT_MINUTES: 10
jobs:
  build:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    env:
      STEP_TIMEOUT_MINUTES: 3
    steps:
      - run: .github/scripts/reader.sh
        timeout-minutes: 3
      - uses: ./.github/actions/report
        timeout-minutes: 4
      - run: .github/scripts/mention.sh
        timeout-minutes: 5
      - run: echo .github/scripts/reader.sh is a script
        timeout-minutes: 6
      - run: .github/scripts/reader.sh
        timeout-minutes: 7
        env:
          STEP_TIMEOUT_MINUTES: 7
      - run: .github/scripts/reader.sh
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the workflow-level JOB_TIMEOUT_MINUTES" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=4::.github/workflows/ci.yaml${colon}4: the workflow's env sets JOB_TIMEOUT_MINUTES, which stands for no one job's timeout-minutes")"
check "names a job-level STEP_TIMEOUT_MINUTES" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=10::.github/workflows/ci.yaml${colon}10: job build's env sets STEP_TIMEOUT_MINUTES, which stands for no one step's timeout-minutes")"
check "names the step that runs the reader with a limit and no STEP_TIMEOUT_MINUTES" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=13::.github/workflows/ci.yaml${colon}13: step 1 of job build sets timeout-minutes 3 and reaches gh-read.sh (through reader.sh), but sets no STEP_TIMEOUT_MINUTES")"
check "and the step that uses the action that runs it" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=15::.github/workflows/ci.yaml${colon}15: step 2 of job build sets timeout-minutes 4 and reaches gh-read.sh (through ./.github/actions/report), but sets no STEP_TIMEOUT_MINUTES")"
check "not the step whose script only mentions the reader" "$(is "$(contains "$out" 'step 3 of job build')" false)"
check "nor the step that only echoes its path" "$(is "$(contains "$out" 'step 4 of job build')" false)"
check "nor the one that passes its limit, nor the one with no limit of its own" \
  "$(is "$(contains "$out" 'step [56] of job build')" false)"
check "refuses those four and nothing else" "$(contains "$out" '^4 problem(s) across the 1 workflow file(s) under .github/workflows and the 1 action file(s) under .github/actions$')"

echo "case: STEP_TIMEOUT_MINUTES in a workflow's env, and steps reaching gh-read.sh through ./base/, bash -c, \${{ github.workspace }} or a bare source, are refused"
root=$(fixture timeout-reach-ways)
printf '%s\n' 'gh_wait_reset() { "$@"; }' > "$root/.github/scripts/gh-read.sh"
printf '%s\n' '#!/usr/bin/env bash' 'source "$(dirname "$0")/gh-read.sh"' 'gh_wait_reset gh api x' \
  > "$root/.github/scripts/reader.sh"
printf '%s\n' '#!/usr/bin/env bash' 'cd "$(dirname "$0")"' 'source gh-read.sh' 'gh_wait_reset gh api x' \
  > "$root/.github/scripts/bare.sh"
mkdir -p "$root/.github/actions/report"
printf '%s\n' 'name: report' 'description: d' 'runs:' '  using: composite' '  steps:' '    - shell: bash' \
  '      run: .github/scripts/reader.sh' > "$root/.github/actions/report/action.yml"
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
env:
  STEP_TIMEOUT_MINUTES: 3
jobs:
  build:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    steps:
      - uses: ./base/.github/actions/report
        timeout-minutes: 3
      - run: bash -c '.github/scripts/reader.sh'
        timeout-minutes: 4
      - run: '"${{ github.workspace }}/.github/scripts/reader.sh"'
        timeout-minutes: 5
      - run: .github/scripts/bare.sh
        timeout-minutes: 6
      - run: bash -c 'echo .github/scripts/reader.sh'
        timeout-minutes: 7
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the workflow-level STEP_TIMEOUT_MINUTES" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=4::.github/workflows/ci.yaml${colon}4: the workflow's env sets STEP_TIMEOUT_MINUTES, which stands for no one step's timeout-minutes")"
check "names the step that uses the action from ./base/" \
  "$(contains "$out" "line=11::.github/workflows/ci.yaml${colon}11: step 1 of job build sets timeout-minutes 3 and reaches gh-read.sh (through ./base/.github/actions/report)")"
check "names the step that runs the reader through bash -c" \
  "$(contains "$out" "line=13::.github/workflows/ci.yaml${colon}13: step 2 of job build sets timeout-minutes 4 and reaches gh-read.sh (through reader.sh)")"
check "names the step that runs it from \${{ github.workspace }}" \
  "$(contains "$out" "line=15::.github/workflows/ci.yaml${colon}15: step 3 of job build sets timeout-minutes 5 and reaches gh-read.sh (through reader.sh)")"
check "names the step whose script sources gh-read.sh by its bare name" \
  "$(contains "$out" "line=17::.github/workflows/ci.yaml${colon}17: step 4 of job build sets timeout-minutes 6 and reaches gh-read.sh (through bare.sh)")"
check "not the step whose bash -c only echoes the path" "$(is "$(contains "$out" 'step 5 of job build')" false)"
check "refuses those five and nothing else" "$(contains "$out" '^5 problem(s) across the 1 workflow file(s) under .github/workflows and the 1 action file(s) under .github/actions$')"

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

echo "case: a browser build caller gets only its build permissions"
root=$(fixture browser-build-scopes)
cat > "$root/.github/workflows/browser-image.yaml" <<'YAML'
name: Browser build
on: workflow_call
permissions:
  contents: read
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo build
YAML
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Caller
on: push
permissions:
  contents: read
  issues: read
jobs:
  explicit:
    permissions:
      contents: read
    uses: ./.github/workflows/browser-image.yaml
  inherited:
    uses: ./.github/workflows/browser-image.yaml
YAML
run_check "$root"
check "refuses the extra inherited scope" "$(is "$status" 1)"
check "names the job and the extra scope" \
  "$(contains "$out" "job 'inherited' grants extra permissions [(]issues[)]")"
check "accepts the explicit build scopes" "$(is "$(contains "$out" "job 'explicit'")" false)"

cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Caller
on: push
jobs:
  unnamed:
    uses: ./.github/workflows/browser-image.yaml
YAML
run_check "$root"
check "refuses a browser caller with no permissions block" "$(is "$status" 1)"
check "reports that caller once" "$(is "$(grep -c '^::error file=' <<<"$out")" 1)"

sed -i '/^permissions:$/,+1d' "$root/.github/workflows/browser-image.yaml"
run_check "$root"
check "the browser workflow must declare its own permissions even when its caller declares none" \
  "$(is "$status" 1)"

# The command line the services below must carry, from the script the check under test reads it
# from, so a change to the settings changes no case here.
command=$("$script_dir/postgres-service-settings.sh" --command)

echo "case: a Postgres service off the settings' command line, or with no read-back of it or one whose own env: does not set the workflow revision, is refused, and one with all of them passes"
root=$(fixture service-settings)
cat > "$root/.github/workflows/ci.yaml" <<YAML
name: Build
on: push
jobs:
  bare:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: echo .github/scripts/postgres-service-settings.sh
      # .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
      - run: go test ./...
  by-image:
    runs-on: ubuntu-latest
    services:
      db:
        image: pgvector/pgvector:pg17
        command: postgres -c fsync=off
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\${{ job.services.db.id }}" db
      - run: go test ./...
  other-id:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\${{ job.services.other.id }}" postgres
      - run: go test ./...
  two:
    runs-on: ubuntu-latest
    services:
      postgres-a:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
      postgres-b:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres-a.id }}" postgres-a
      - run: go test ./...
  misplaced:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: |
          # .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
          .github/scripts/postgres-service-settings.sh --command
          echo "\${{ job.services.postgres.id }}"
      - run: go test ./...
  folded:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: >-
          ${command% -c *}
          -c ${command##* -c }
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
      - run: go test ./...
  safe:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - name: Read the service's settings back
        env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
      - run: go test ./...
  nats-only:
    runs-on: ubuntu-latest
    services:
      nats:
        image: nats:2.15.1
    steps:
      - run: go test ./...
  no-env:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
      - run: go test ./...
  repository-only:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
        run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
      - run: go test ./...
  wrong-value:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ github.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
      - run: go test ./...
  swapped:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_sha }}
          WORKFLOW_SHA: \${{ job.workflow_repository }}
        run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
      - run: go test ./...
  revision-elsewhere:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: go test ./...
  job-env:
    runs-on: ubuntu-latest
    env:
      WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
      WORKFLOW_SHA: \${{ job.workflow_sha }}
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
      - run: go test ./...
  positional:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres "\${{ job.workflow_repository }}" "\${{ job.workflow_sha }}"
      - run: go test ./...
  unquoted:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          WORKFLOW_REPOSITORY: "\${{job.workflow_repository}}"
          WORKFLOW_SHA: "\${{job.workflow_sha}}"
        run: .github/scripts/postgres-service-settings.sh \${{ job.services.postgres.id }} postgres
      - run: go test ./...
YAML
run_check "$root"
# env_refusal <step line> <job> <service line> <what is off>: the refusal of a read-back step
# whose own env: does not set the workflow revision, up to the reason it gives.
env_refusal() {
  echo "^::error file=.github/workflows/ci.yaml,line=$1::.github/workflows/ci.yaml${colon}$1: job $2 reads back the Postgres service 'postgres' (line $3) in a step whose own \`env:\` does not set WORKFLOW_REPOSITORY to \`\${{ job.workflow_repository }}\` and WORKFLOW_SHA to \`\${{ job.workflow_sha }}\`: $4\. "
}
check "exits 1" "$(is "$status" 1)"
check "names the service with no command: line" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=7::.github/workflows/ci.yaml${colon}7: job bare runs the Postgres service 'postgres' with no command: line, not the one")"
check "and its job, whose step only echoes the script's path, for the read-back" \
  "$(contains "$out" "line=7::.github/workflows/ci.yaml${colon}7: job bare runs the Postgres service 'postgres' and no step of it runs .github/scripts/postgres-service-settings.sh")"
check "names the service whose command: line is another, Postgres by its image alone" \
  "$(contains "$out" "line=19::.github/workflows/ci.yaml${colon}19: job by-image runs the Postgres service 'db' on the command: line 'postgres -c fsync=off', not the one")"
check "says which command: line to write" "$(contains "$out" "Write \`command: $command\`")"
check "names the service whose job reads another service's id" \
  "$(contains "$out" "line=31::.github/workflows/ci.yaml${colon}31: job other-id runs the Postgres service 'postgres' and no step")"
check "names the second service of a job whose step reads only the first" \
  "$(contains "$out" "job two runs the Postgres service 'postgres-b' and no step")"
check "not the first" "$(is "$(contains "$out" "service 'postgres-a'")" false)"
check "names the service whose id is only in a comment and an echo beside the --command form" \
  "$(contains "$out" "job misplaced runs the Postgres service 'postgres' and no step")"
check "nor the folded command: line with the same words" "$(is "$(contains "$out" 'job folded ')" false)"
check "nor the job with both" "$(is "$(contains "$out" 'job safe ')" false)"
check "nor the job with no Postgres service" "$(is "$(contains "$out" 'job nats-only ')" false)"
check "names the read-back step with no env:, by its line" \
  "$(contains "$out" "$(env_refusal 111 no-env 107 'it does not set WORKFLOW_REPOSITORY, and it does not set WORKFLOW_SHA')")"
check "says why the read-back names the revision" \
  "$(contains "$out" "a push run of a branch runs main's ci-results.yaml, so without the revision the read-back holds main's server to the branch's list")"
check "says why the revision is in env: and not in the arguments" \
  "$(contains "$out" "because main's step runs a branch's copy of the script, and a copy older than the variables refuses more arguments and ignores a variable")"
check "names the read-back step whose env: sets only WORKFLOW_REPOSITORY" \
  "$(contains "$out" "$(env_refusal 120 repository-only 116 'it does not set WORKFLOW_SHA')")"
check "names the read-back step whose env: sets WORKFLOW_SHA to \${{ github.workflow_sha }}" \
  "$(contains "$out" "$(env_refusal 131 wrong-value 127 'it sets WORKFLOW_SHA to `${{ github.workflow_sha }}`')")"
check "names the read-back step whose env: sets each variable to the other's expression" \
  "$(contains "$out" "$(env_refusal 143 swapped 139 'it sets WORKFLOW_REPOSITORY to `${{ job.workflow_sha }}`, and it sets WORKFLOW_SHA to `${{ job.workflow_repository }}`')")"
check "names the read-back step whose revision is in another step's env:" \
  "$(contains "$out" "$(env_refusal 155 revision-elsewhere 151 'it does not set WORKFLOW_REPOSITORY, and it does not set WORKFLOW_SHA')")"
check "names the read-back step whose revision is in its job's env: alone" \
  "$(contains "$out" "$(env_refusal 170 job-env 166 'it does not set WORKFLOW_REPOSITORY, and it does not set WORKFLOW_SHA')")"
check "names the read-back step that passes the revision as its third and fourth arguments, with no env:" \
  "$(contains "$out" "$(env_refusal 179 positional 175 'it does not set WORKFLOW_REPOSITORY, and it does not set WORKFLOW_SHA')")"
check "nor the job whose container id is unquoted and whose env: values have no spaces inside the braces" "$(is "$(contains "$out" 'job unquoted ')" false)"
check "refuses those thirteen and nothing else" "$(contains "$out" '^13 problem(s) across the 1 workflow file(s) under .github/workflows$')"

echo "case: a read-back that passes the container id through a variable its own step's env: sets to that id passes, and every other variable is refused"
root=$(fixture service-settings-variable)
cat > "$root/.github/workflows/ci.yaml" <<YAML
name: Build
on: push
jobs:
  variable:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  braced-variable:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: "\${{job.services.postgres.id}}"
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\${POSTGRES_CONTAINER}" postgres
      - run: go test ./...
  variable-no-revision:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  no-mapping:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  wrong-mapping:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.container.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  other-service:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.other.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  unquoted-variable:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh \$POSTGRES_CONTAINER postgres
      - run: go test ./...
  single-quoted:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh '\$POSTGRES_CONTAINER' postgres
      - run: go test ./...
  changed:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\${POSTGRES_CONTAINER:-none}" postgres
      - run: go test ./...
  reassigned:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: |
          POSTGRES_CONTAINER=other
          .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  echoed:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: |
          # .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
          .github/scripts/postgres-service-settings.sh --command
          echo "\$POSTGRES_CONTAINER"
      - run: go test ./...
  job-env-variable:
    runs-on: ubuntu-latest
    env:
      POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  job-bash:
    runs-on: ubuntu-latest
    defaults:
      run:
        shell: bash
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  step-sh:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - shell: "sh -e {0}"
        env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  step-bash-over-job-pwsh:
    runs-on: ubuntu-latest
    defaults:
      run:
        shell: pwsh
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - shell: bash
        env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  pwsh-direct:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - shell: pwsh
        env:
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\${{ job.services.postgres.id }}" postgres
      - run: go test ./...
  step-pwsh:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - shell: pwsh
        env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  job-pwsh:
    runs-on: ubuntu-latest
    defaults:
      run:
        shell: pwsh
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  dynamic-shell:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - shell: \${{ vars.SHELL }}
        env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "passes the variable its step's env: sets to the service's id" "$(is "$(contains "$out" 'job variable ')" false)"
check "and the braced form, from an env: value with no spaces inside the braces" "$(is "$(contains "$out" 'job braced-variable ')" false)"
check "still holds such a read-back step to the workflow revision in its env:" \
  "$(contains "$out" "job variable-no-revision reads back the Postgres service 'postgres' (line [0-9]*) in a step whose own \`env:\` does not set WORKFLOW_REPOSITORY to \`\${{ job.workflow_repository }}\` and WORKFLOW_SHA to \`\${{ job.workflow_sha }}\`: it does not set WORKFLOW_REPOSITORY, and it does not set WORKFLOW_SHA\. ")"
for job in job-bash step-sh step-bash-over-job-pwsh pwsh-direct; do
  check "passes job $job, whose step runs under bash or sh, or passes the id's expression itself" \
    "$(is "$(contains "$out" "job $job ")" false)"
done
for job in no-mapping wrong-mapping other-service unquoted-variable single-quoted changed reassigned echoed \
  job-env-variable step-pwsh job-pwsh dynamic-shell; do
  check "refuses job $job, whose variable is no read-back of the service's id" \
    "$(contains "$out" "job $job runs the Postgres service 'postgres' and no step of it runs .github/scripts/postgres-service-settings.sh with that service's container id")"
done
check "refuses those thirteen and nothing else" "$(contains "$out" '^13 problem(s) across the 1 workflow file(s) under .github/workflows$')"

echo "case: a workflow's defaults.run.shell holds a variable read-back to that shell, unless its job sets another"
root=$(fixture service-settings-workflow-shell)
cat > "$root/.github/workflows/ci.yaml" <<YAML
name: Build
on: push
defaults:
  run:
    shell: pwsh
jobs:
  workflow-pwsh:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
  workflow-pwsh-job-bash:
    runs-on: ubuntu-latest
    defaults:
      run:
        shell: bash
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: $command
    steps:
      - env:
          POSTGRES_CONTAINER: \${{ job.services.postgres.id }}
          WORKFLOW_REPOSITORY: \${{ job.workflow_repository }}
          WORKFLOW_SHA: \${{ job.workflow_sha }}
        run: .github/scripts/postgres-service-settings.sh "\$POSTGRES_CONTAINER" postgres
      - run: go test ./...
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "refuses the job that inherits the workflow's pwsh" \
  "$(contains "$out" "job workflow-pwsh runs the Postgres service 'postgres' and no step of it runs .github/scripts/postgres-service-settings.sh with that service's container id")"
check "passes the job whose defaults.run.shell is bash" "$(is "$(contains "$out" 'job workflow-pwsh-job-bash ')" false)"
check "refuses that one and nothing else" "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"

echo "case: a settings script that prints no command line is refused by name, and the read-back is still held"
broken="$work/broken-scripts"
mkdir -p "$broken"
cp "$check_script" "$script_dir/workflow_paths.py" "$script_dir/postgres_service_steps.py" "$script_dir/bun_test_steps.py" \
  "$script_dir/bun_test_record.py" "$script_dir/ci_workflow_rules.py" \
  "$script_dir/ci_ok_classes.py" "$broken/"
printf '#!/usr/bin/env bash\necho "no settings here" >&2\nexit 3\n' > "$broken/postgres-service-settings.sh"
root="$work/broken-settings"
mkdir -p "$root/.github/scripts" "$root/.github/workflows"
ln -s "$broken/check-workflow-files.sh" "$root/.github/scripts/check-workflow-files.sh"
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: push
jobs:
  bare:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: ghcr.io/example/ci@sha256:aaaa
        command: postgres
    steps:
      - run: go test ./...
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the script, its exit and what it printed" \
  "$(contains "$out" "^::error file=.github/scripts/postgres-service-settings.sh::\`.github/scripts/postgres-service-settings.sh --command\` gives no command line (it exited 3 and printed 'no settings here')")"
check "still names the job with no read-back" "$(contains "$out" "job bare runs the Postgres service 'postgres' and no step")"
check "and holds no command: line to a line it could not read" "$(is "$(contains "$out" 'not the one')" false)"
check "refuses those two and nothing else" "$(contains "$out" '^2 problem(s) across the 1 workflow file(s) under .github/workflows$')"

echo "case: a job named for its own condition, and the jobs beside it that the event alone decides"
root=$(fixture one-condition)
trust="github.event.review.state == 'approved' && contains(github.event.pull_request.labels.*.name, 'large-pr')"
cat > "$root/.github/workflows/ci.yaml" <<YAML
name: Lanes
on: pull_request_review
jobs:
  held:
    name: \${{ $trust && 'ci-ok' || 'lanes (not run)' }}
    if: \${{ $trust }}
    runs-on: ubuntu-latest
    steps:
      - run: echo hold
  lead:
    if: \${{ $trust }}
    runs-on: ubuntu-latest
    steps:
      - run: echo lead
  after:
    needs: lead
    if: needs.lead.outputs.run == 'true'
    runs-on: ubuntu-latest
    steps:
      - run: echo after
YAML
run_check "$root"
check "exits 0 while the three texts are one" "$(is "$status" 0)"

held_file() {
  {
    printf 'name: Lanes\non: pull_request_review\njobs:\n  held:\n    name: %s\n' "$2"
    [ -z "$3" ] || printf '    if: %s\n' "$3"
    printf '    runs-on: ubuntu-latest\n    steps:\n      - run: echo hold\n'
    printf '  after:\n    needs: held\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo after\n'
  } > "$1/.github/workflows/ci.yaml"
}
named_trust="\${{ $trust && 'ci-ok' || 'lanes (not run)' }}"
if_trust="\${{ $trust }}"
held_drift() {
  local label=$1 name=$2 if_line=$3 check_name=${4:-ci-ok} wanted own
  echo "case: the name and the if: of a job named for a required check differ: $label"
  root=$(fixture "one-condition-$label")
  held_file "$root" "$name" "$if_line"
  run_check "$root"
  wanted=${name#\$\{\{ }
  wanted=${wanted%% && \'"$check_name"\'*}
  own=${if_line#\$\{\{ }
  own=${own% \}\}}
  if [ -n "$if_line" ]; then own="\`$own\` holds"; else own='nothing skips it (it has no `if:`)'; fi
  check "exits 1" "$(is "$status" 1)"
  check "names the job, the check and both conditions" \
    "$(has_text "$out" ".github/workflows/ci.yaml: job 'held' is named $check_name, a check main's ruleset requires, where \`$wanted\` holds, and runs where $own.")"
  check "refuses that one and nothing else" "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"
}
held_drift name-first-term-changed "\${{ github.event.review.state == 'commented' && contains(github.event.pull_request.labels.*.name, 'large-pr') && 'ci-ok' || 'lanes (not run)' }}" "$if_trust"
held_drift if-prefixed "$named_trust" "\${{ github.repository == 'o/r' && $trust }}"
held_drift name-prefixed "\${{ github.repository == 'o/r' && $trust && 'ci-ok' || 'lanes (not run)' }}" "$if_trust"
held_drift if-first-term-dropped "$named_trust" "\${{ contains(github.event.pull_request.labels.*.name, 'large-pr') }}"
held_drift if-deleted "$named_trust" ""
held_drift other-branch-quote "\${{ $trust && 'ci-ok' || 'lanes (didn''t run)' }}" "\${{ github.repository == 'o/r' && $trust }}"
held_drift pr-title "\${{ $trust && 'pr-title' || 'title (not run)' }}" "\${{ github.repository == 'o/r' && $trust }}" pr-title

middle_arm="\${{ $trust && 'lanes' || github.event_name == 'schedule' && 'ci-ok' || 'lanes (not run)' }}"
four_arms="\${{ $trust && 'ci-ok' || github.event_name == 'schedule' && 'lanes (schedule)' || github.event_name == 'workflow_dispatch' && 'lanes (dispatch)' || 'lanes (not run)' }}"
unread="which can evaluate to ci-ok, a check main's ruleset requires, in a form this rule does not read"
for shape in id-ci-ok id-pr-title unread-form unread-middle-arm unread-four-arms; do
  echo "case: a job a required check is named for, selected by its $shape"
  root=$(fixture "one-condition-select-$shape")
  case $shape in
    id-ci-ok) job=ci-ok name='' want="job 'ci-ok' is named ci-ok by its job id, which GitHub names a job by when it has no \`name:\`" ;;
    id-pr-title) job=pr-title name='' want="job 'pr-title' is named pr-title by its job id" ;;
    unread-form) job=held name="    name: \${{ $trust && 'ci-ok' }}" want="job 'held' carries \`name: \${{ $trust && 'ci-ok' }}\`, which can evaluate to ci-ok, a check main's ruleset requires, in a form this rule does not read" ;;
    unread-middle-arm) job=held name="    name: $middle_arm" want="job 'held' carries \`name: $middle_arm\`, $unread" ;;
    unread-four-arms) job=held name="    name: $four_arms" want="job 'held' carries \`name: $four_arms\`, $unread" ;;
  esac
  {
    printf 'name: Lanes\non: pull_request_review\njobs:\n  %s:\n' "$job"
    [ -z "$name" ] || printf '%s\n' "$name"
    printf '    if: %s\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo hold\n' "$if_trust"
  } > "$root/.github/workflows/ci.yaml"
  run_check "$root"
  check "exits 1" "$(is "$status" 1)"
  check "names it" "$(has_text "$out" "$want")"
done

echo "case: the held job's name drifts, and so does a job beside it: both are reported"
root=$(fixture one-condition-both-drift)
cat > "$root/.github/workflows/ci.yaml" <<YAML
name: Lanes
on: pull_request_review
jobs:
  held:
    name: \${{ github.event.review.state == 'commented' && 'ci-ok' || 'lanes (not run)' }}
    if: $if_trust
    runs-on: ubuntu-latest
    steps:
      - run: echo hold
  lead:
    if: \${{ github.event.review.state == 'approved' }}
    runs-on: ubuntu-latest
    steps:
      - run: echo lead
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "reports the name" "$(has_text "$out" "job 'held' is named ci-ok, a check main's ruleset requires, where")"
check "and the job beside it, held to the held job's own if:" \
  "$(has_text "$out" "job 'lead' waits for no job and writes \`github.event.review.state == 'approved'\` where job 'held', which a required check is named for, writes \`$trust\`")"
check "two problems" "$(contains "$out" '^2 problem(s) across the 1 workflow file(s) under .github/workflows$')"

echo "case: a workflow that calls ci.yaml names no job for ci-ok"
root=$(fixture one-condition-caller)
printf 'name: CI\non:\n  workflow_call:\npermissions:\n  contents: read\njobs:\n  ci-ok:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n' \
  > "$root/.github/workflows/ci.yaml"
cat > "$root/.github/workflows/lanes.yaml" <<YAML
name: Lanes
on: pull_request_review
permissions:
  contents: read
jobs:
  held:
    name: \${{ $trust && 'ci_ok' || 'lanes (not run)' }}
    if: $if_trust
    runs-on: ubuntu-latest
    steps:
      - run: echo hold
  approval:
    if: $if_trust
    uses: ./.github/workflows/ci.yaml
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "says nothing holds the queue while the call runs" \
  "$(has_text "$out" "a job of this workflow calls .github/workflows/ci.yaml, whose own verdict is posted as \`<job> / ci-ok\`, which main's ruleset does not read, and no job of this workflow is named for ci-ok")"

echo "case: a workflow that calls ci.yaml names its job for pr-title, not ci-ok"
root=$(fixture one-condition-caller-pr-title)
printf 'name: CI\non:\n  workflow_call:\npermissions:\n  contents: read\njobs:\n  ci-ok:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n' \
  > "$root/.github/workflows/ci.yaml"
cat > "$root/.github/workflows/lanes.yaml" <<YAML
name: Lanes
on: pull_request_review
permissions:
  contents: read
jobs:
  held:
    name: \${{ $trust && 'pr-title' || 'lanes (not run)' }}
    if: $if_trust
    runs-on: ubuntu-latest
    steps:
      - run: echo hold
  approval:
    if: $if_trust
    uses: ./.github/workflows/ci.yaml
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "says no job of it is named for ci-ok, though one is named for pr-title" \
  "$(has_text "$out" "a job of this workflow calls .github/workflows/ci.yaml, whose own verdict is posted as \`<job> / ci-ok\`, which main's ruleset does not read, and no job of this workflow is named for ci-ok")"

echo "case: a job named for a required check as a plain word, with an if:"
root=$(fixture one-condition-plain-name)
held_file "$root" "ci-ok" "$if_trust"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "says a skip would post a passing check" \
  "$(contains "$out" "job 'held' is named ci-ok by its \`name:\`, a check main's ruleset requires, as a plain word, and carries an \`if:\`")"

echo "case: a job beside it that the event alone decides writes another condition"
root=$(fixture one-condition-job-drift)
cat > "$root/.github/workflows/ci.yaml" <<YAML
name: Lanes
on: pull_request_review
jobs:
  held:
    name: $named_trust
    if: $if_trust
    runs-on: ubuntu-latest
    steps:
      - run: echo hold
  lead:
    if: \${{ github.event.review.state == 'approved' }}
    runs-on: ubuntu-latest
    steps:
      - run: echo lead
  after:
    needs: lead
    if: needs.lead.outputs.run == 'true'
    runs-on: ubuntu-latest
    steps:
      - run: echo after
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job that waits for nothing" \
  "$(contains "$out" "job 'lead' waits for no job and writes \`github.event.review.state == 'approved'\` where job 'held', which a required check is named for, writes")"
check "and not the job that waits for lead" "$(is "$(contains "$out" "job 'after'")" false)"
check "refuses that one and nothing else" "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"

echo "case: names that yield another name under their condition hold no required check"
root=$(fixture name-by-event)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Build
on: [push, workflow_dispatch]
jobs:
  pr-title:
    name: ${{ github.event_name == 'workflow_dispatch' && 'pr-title (dispatch)' || 'pr-title' }}
    runs-on: ubuntu-latest
    steps:
      - run: echo title
  ci-ok:
    name: ${{ github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && 'ci-ok (dispatch)' || 'ci-ok' }}
    if: ${{ always() }}
    needs: pr-title
    runs-on: ubuntu-latest
    steps:
      - run: echo verdict
YAML
run_check "$root"
check "exits 0: each yields its required name where its condition fails, and so is no such job" "$(is "$status" 0)"

# The jobs of private-names.yaml's shape: two jobs that wait for nothing, each named for a required
# check under a condition of its own, the scan job's and the edit job's. Rule 9's cases of them
# write the two jobs alone, a miniature of each, so they stand in ci.yaml, whose job private-names
# may carry that check's name (rule 9's poster rule) and which holds no router here: rule 20 holds
# private-names.yaml itself to its two jobs' whole fixed shape, which no miniature meets.
same='github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id'
text_edit='(github.event.changes.title || github.event.changes.body)'
scan_if="$same && !$text_edit && (github.event.action != 'edited' || github.event.changes.base)"
scan_name="\${{ $scan_if && 'private-names' || 'private-names (not run)' }}"
edit_name="\${{ $text_edit && 'pr-title' || 'pr-title (not run)' }}"
# check_job <id> <name> <if>: one job that waits for nothing, so named, with that if: (none where empty).
check_job() {
  printf '  %s:\n    name: %s\n' "$1" "$2"
  [ -z "$3" ] || printf '    if: %s\n' "$3"
  printf '    runs-on: ubuntu-latest\n    steps:\n      - run: echo %s\n' "$1"
}
# two_checks <root> <job>...: ci.yaml holding those jobs, in that order, on private-names.yaml's event.
two_checks() {
  local root=$1
  shift
  { printf 'name: Private names\non:\n  pull_request_target:\n    types: [opened, edited]\njobs:\n'; printf '%s\n' "$@"; } \
    > "$root/.github/workflows/ci.yaml"
}
scan_job=$(check_job private-names "$scan_name" "$scan_if")
edit_job=$(check_job pr-title "$edit_name" "$text_edit")
one_problem='^1 problem(s) across the 1 workflow file(s) under .github/workflows$'

echo "case: G-required-independent: two jobs, each named for a required check under a condition of its own"
root=$(fixture two-checks)
two_checks "$root" "$scan_job" "$edit_job"
run_check "$root"
check "G-required-independent: the scan job and the edit job, each name's condition its own if:: exits 0" "$(is "$status" 0)"
root=$(fixture two-checks-reversed)
two_checks "$root" "$edit_job" "$scan_job"
run_check "$root"
check "G-required-independent: the same two jobs, the edit job first: exits 0" "$(is "$status" 0)"
root=$(fixture two-checks-real)
cp "$repo_root/.github/workflows/private-names.yaml" "$root/.github/workflows/private-names.yaml"
run_check "$root"
check "G-required-independent: the repository's private-names.yaml, whose two jobs these are: exits 0" "$(is "$status" 0)"

echo "case: G-unheld-job: a job beside them that is named for no required check writes another condition"
root=$(fixture two-checks-unheld)
two_checks "$root" "$scan_job" "$edit_job" "$(check_job notes notes "github.event.action == 'opened'")"
run_check "$root"
check "G-unheld-job: exits 1" "$(is "$status" 1)"
check "G-unheld-job: names that job, held to the first required check's if:" \
  "$(has_text "$out" "job 'notes' waits for no job and writes \`github.event.action == 'opened'\` where job 'private-names', which a required check is named for, writes \`$scan_if\`")"
check "G-unheld-job: refuses that one and nothing else" "$(contains "$out" "$one_problem")"
root=$(fixture two-checks-held)
two_checks "$root" "$scan_job" "$edit_job" "$(check_job notes notes "$scan_if")"
run_check "$root"
check "G-unheld-job: the same job writing the first required check's if:: exits 0" "$(is "$status" 0)"

for drift in edit-name edit-if edit-plain scan-if; do
  echo "case: G-name-drift: a drift of one required check's name or if:, or its plain name, is that job's refusal alone: $drift"
  root=$(fixture "two-checks-drift-$drift")
  scan=$scan_job edit=$edit_job
  case $drift in
    edit-name)
      edit=$(check_job pr-title "\${{ github.event.changes.title && 'pr-title' || 'pr-title (not run)' }}" "$text_edit")
      want="job 'pr-title' is named pr-title, a check main's ruleset requires, where \`github.event.changes.title\` holds, and runs where \`$text_edit\` holds." ;;
    edit-if)
      edit=$(check_job pr-title "$edit_name" "github.event.changes.title || github.event.changes.body")
      want="job 'pr-title' is named pr-title, a check main's ruleset requires, where \`$text_edit\` holds, and runs where \`github.event.changes.title || github.event.changes.body\` holds." ;;
    edit-plain)
      edit=$(check_job pr-title pr-title "$text_edit")
      want="job 'pr-title' is named pr-title by its \`name:\`, a check main's ruleset requires, as a plain word, and carries an \`if:\`" ;;
    scan-if)
      scan=$(check_job private-names "$scan_name" "$same && (github.event.action != 'edited' || github.event.changes.base)")
      want="job 'private-names' is named private-names, a check main's ruleset requires, where \`$scan_if\` holds, and runs where \`$same && (github.event.action != 'edited' || github.event.changes.base)\` holds." ;;
  esac
  two_checks "$root" "$scan" "$edit"
  run_check "$root"
  check "G-name-drift ($drift): exits 1" "$(is "$status" 1)"
  check "G-name-drift ($drift): names the job and what it drifted from" "$(has_text "$out" "$want")"
  check "G-name-drift ($drift): refuses that one and nothing else" "$(contains "$out" "$one_problem")"
done

echo "case: a check posted on a merge group alone sets no condition for the other jobs of its file"
# merge_group_file <root> <the private-names job's first name condition> <its if:>: ci.yaml's
# shape, a required check posted on a merge group alone, and under a name of its own on a
# scheduled run, beside jobs that run on other events. It holds no job named `changes`, so the
# file is no router and rules 12, 13, 14, 16 and 17 hold nothing in it.
merge_group_file() {
  cat > "$1/.github/workflows/ci.yaml" <<YAML
name: CI
on: [pull_request, merge_group]
jobs:
  lint:
    if: \${{ !github.event.pull_request.draft }}
    runs-on: ubuntu-latest
    steps:
      - run: echo changes
  private-names:
    name: \${{ $2 && 'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || 'private-names (not run)' }}
    if: $3
    runs-on: ubuntu-latest
    steps:
      - run: echo names
  notes:
    if: github.event_name == 'pull_request'
    runs-on: ubuntu-latest
    steps:
      - run: echo notes
YAML
}
merge_group_if="github.event_name == 'merge_group' && github.run_attempt == '1'"
merge_group_job_if="($merge_group_if) || github.event_name == 'schedule'"
root=$(fixture merge-group-check)
merge_group_file "$root" "$merge_group_if" "$merge_group_job_if"
run_check "$root"
check "exits 0: the jobs beside it write conditions of their own" "$(is "$status" 0)"
root=$(fixture merge-group-check-control)
merge_group_file "$root" "github.event_name == 'pull_request'" "(github.event_name == 'pull_request') || github.event_name == 'schedule'"
run_check "$root"
check "the same job named for a pull request's condition: exits 1" "$(is "$status" 1)"
check "names the job beside it that writes another condition" \
  "$(contains "$out" "job 'lint' waits for no job and writes .* where job 'private-names', which a required check is named for")"
root=$(fixture merge-group-check-drift)
merge_group_file "$root" "$merge_group_if" "github.event_name == 'merge_group'"
run_check "$root"
check "a merge-group name whose condition is not the job's if: exits 1" "$(is "$status" 1)"
check "names the drift" "$(contains "$out" "job 'private-names' is named private-names, a check main's ruleset requires, where")"
# Two `if:` drifts that a reading of the last arm as the check would let through, since that arm's
# name is no required check: one that runs the job on a pull request too, and one that skips it on
# a scheduled run.
for drift in widened merge-group-only; do
  case $drift in
    widened) drift_if="$merge_group_job_if || github.event_name == 'pull_request'" label="an if: that admits a pull request too" ;;
    merge-group-only) drift_if=$merge_group_if label="an if: of the merge group alone" ;;
  esac
  root=$(fixture "merge-group-check-$drift")
  merge_group_file "$root" "$merge_group_if" "$drift_if"
  run_check "$root"
  check "$label, beside the three-arm name: exits 1" "$(is "$status" 1)"
  check "names both conditions, the if: and the one it must be" \
    "$(has_text "$out" ".github/workflows/ci.yaml: job 'private-names' is named private-names, a check main's ruleset requires, where \`$merge_group_if\` holds, and private-names (schedule) where \`github.event_name == 'schedule'\` holds, and runs where \`$drift_if\` holds. GitHub evaluates the name only where the job runs, so its \`if:\` must be \`$merge_group_job_if\`")"
  check "refuses that one and nothing else" "$(contains "$out" '^1 problem(s) across the 1 workflow file(s) under .github/workflows$')"
done

echo "case: a job of another workflow that can carry the private-names name"
posting_file() {
  printf 'name: Names\non: pull_request\njobs:\n%s    runs-on: ubuntu-latest\n    steps:\n      - run: echo names\n' "$3" \
    > "$1/.github/workflows/$2"
}
root=$(fixture names-plain)
posting_file "$root" zz-names.yaml $'  names:\n    name: private-names\n'
run_check "$root"
check "a plain name, with no if:: exits 1" "$(is "$status" 1)"
check "names the job and the workflows that may post it" \
  "$(contains "$out" "job 'names' can carry the name private-names, which only .github/workflows/private-names.yaml's job private-names and .github/workflows/ci.yaml's job private-names may post")"
root=$(fixture names-job-id)
posting_file "$root" zz-names.yaml $'  private-names:\n'
run_check "$root"
check "a job id of that name and no name: exits 1" "$(is "$status" 1)"
root=$(fixture names-expression)
posting_file "$root" zz-names.yaml $'  names:\n    name: ${{ always() && \'private-names\' || \'other\' }}\n    if: ${{ always() }}\n'
run_check "$root"
check "a literal of its name expression: exits 1" "$(is "$status:$(contains "$out" "job 'names' can carry the name private-names")" 1:true)"
# private-names.yaml's own job, as the repository holds it: rule 20 holds that file to its two
# jobs' fixed shape, so a miniature of it would be refused there rather than passed here.
root=$(fixture names-allowed)
cp "$repo_root/.github/workflows/private-names.yaml" "$root/.github/workflows/private-names.yaml"
run_check "$root"
check "private-names.yaml's own job: exits 0" "$(is "$status" 0)"
root=$(fixture names-called)
printf 'name: Called\non: workflow_call\njobs:\n  private-names:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo names\n' \
  > "$root/.github/workflows/called.yaml"
run_check "$root"
check "a job of a workflow that runs only when called, whose check carries the caller's prefix: exits 0" "$(is "$status" 0)"

echo "case: a caller of a file that holds no mapping, comments alone or a list"
root=$(fixture call-non-mapping)
printf '# nothing here yet\n' > "$root/.github/workflows/comments.yaml"
printf -- '- one\n- two\n' > "$root/.github/workflows/listed.yaml"
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Caller
on: push
permissions:
  contents: read
jobs:
  a:
    uses: ./.github/workflows/comments.yaml
  b:
    uses: ./.github/workflows/listed.yaml
YAML
run_check "$root"
check "reads each as declaring no scope, with no traceback" "$(is "$(contains "$out" '^Traceback')" false)"
check "and finishes its report, the files sound" "$(contains "$out" '^all 3 workflow files under .github/workflows are within')"

echo "case: a caller of files whose jobs are a list or a string, or whose scope level is a list"
root=$(fixture call-odd-shapes)
printf 'on: workflow_call\njobs:\n  - one\n' > "$root/.github/workflows/jobs-list.yaml"
printf 'on: workflow_call\njobs: none\n' > "$root/.github/workflows/jobs-text.yaml"
printf 'on: workflow_call\npermissions:\n  contents: [read]\njobs:\n  x:\n    permissions:\n      issues: [write]\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo x\n' \
  > "$root/.github/workflows/level-list.yaml"
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Caller
on: push
permissions:
  contents: read
jobs:
  a:
    uses: ./.github/workflows/jobs-list.yaml
  b:
    uses: ./.github/workflows/jobs-text.yaml
  c:
    uses: ./.github/workflows/level-list.yaml
YAML
run_check "$root"
check "reads each as declaring no scope, with no traceback" "$(is "$(contains "$out" '^Traceback\|Error:')" false)"
check "and finishes its report" "$(contains "$out" '^all 4 workflow files under .github/workflows are within')"

# Rule 11. old_text is the paragraph of .github/actions/dispatch-results/action.yml's description
# that stopped every job using the action from loading it (`Unrecognized function: 'cancelled'`,
# then `Failed to load` the file), and new_text the paragraph that replaced it.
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
  "$(has_text "$out" "::error file=.github/actions/report/action.yml,line=5::.github/actions/report/action.yml${colon}5: the action's \`description\` holds \`\${{\`")"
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
  "$(has_text "$out" ".github/actions/nested/count/action.yaml${colon}1: the action's \`name\` holds")"
check "refuses the input's description" \
  "$(has_text "$out" ".github/actions/nested/count/action.yaml${colon}5: the action's \`inputs.job.description\` holds")"
check "refuses the output's description at the line of its \${{, below the start of the block" \
  "$(has_text "$out" ".github/actions/nested/count/action.yaml${colon}11: the action's \`outputs.count.description\` holds")"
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

echo "case: workflow mapping aliases are refused on their own written lines"
alias_case() {
  local name=$1 text=$2 line=$3 expected=$4 count=${5:-1}
  root=$(fixture "alias-$name")
  printf '%s\n' "$text" > "$root/.github/workflows/ci.yaml"
  run_check "$root"
  check "$name exits 1" "$(is "$status" 1)"
  check "$name reports the alias's line and reason" \
    "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=$line::.github/workflows/ci.yaml${colon}$line: $expected")"
  check "$name reports each key once" "$(is "$(errors "$out")" "$count")"
}
alias_case repeated $'name: Build\non: push\nenv:\n  &proxy HTTP_PROXY: x\n  *proxy : y\njobs: {}\n' 5 \
  "the mapping key 'HTTP_PROXY', written as the alias \*proxy, is the key 'HTTP_PROXY' of line 4 again"
alias_case elsewhere $'name: Build\non: push\nenv:\n  NO_PROXY: localhost\n  &proxy HTTP_PROXY: x\njobs:\n  build:\n    runs-on: ubuntu-latest\n    env:\n      HTTP_PROXY: y\n      *proxy : z\n    steps:\n      - run: echo build\n' 11 \
  "the mapping key 'HTTP_PROXY', written as the alias \*proxy, is the key 'HTTP_PROXY' of line 10 again"
alias_case value $'name: Build\non: push\nenv:\n  ANCHOR: &key HTTP_PROXY\n  HTTP_PROXY: y\n  *key : z\njobs: {}\n' 6 \
  "the mapping key 'HTTP_PROXY', written as the alias \*key, is the key 'HTTP_PROXY' of line 5 again"
alias_case once $'name: Build\non: push\nenv:\n  NAME: &key HTTP_PROXY\n  *key : x\njobs: {}\n' 5 \
  "the mapping key 'HTTP_PROXY' is written as the alias \*key"
alias_case folded $'name: Build\non: push\nenv:\n  HTTP_PROXY: y\n  &proxy http_proxy: x\n  *proxy : z\njobs: {}\n' 6 \
  "the mapping key 'http_proxy', written as the alias \*proxy, is the key 'HTTP_PROXY' of line 4 again after upper-casing" 2
alias_case sequence $'name: Build\non: push\nenv:\n  SEQ: &s [a]\n  *s : x\njobs: {}\n' 5 \
  "a mapping key is written as the alias \*s"
alias_case merge $'name: Build\non: push\nenv:\n  &m <<: {A: 1}\n  *m : {B: 2}\njobs: {}\n' 5 \
  "the mapping key '<<', written as the alias \*m, is the key '<<' of line 4 again"
alias_case workflow $'&key name: Build\non: push\n*key : Again\njobs: {}\n' 3 \
  "the mapping key 'name', written as the alias \*key, is the key 'name' of line 1 again"
alias_case job $'name: Build\non: push\njobs:\n  build:\n    &key runs-on: ubuntu-latest\n    *key : ubuntu-latest\n    steps:\n      - run: echo build\n' 6 \
  "the mapping key 'runs-on', written as the alias \*key, is the key 'runs-on' of line 5 again"
alias_case with $'name: Build\non: push\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: example/action@v1\n        with:\n          &key input: x\n          *key : y\n' 10 \
  "the mapping key 'input', written as the alias \*key, is the key 'input' of line 9 again"

# The router also reads action metadata through UniqueKeyLoader. Keep a workflow error beside
# the bad action so that reporting the action cannot discard an earlier workflow refusal.
root=$(fixture action-key-errors)
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: pull_request
jobs:
  changes:
    if: github.event_name == 'push'
    runs-on: ubuntu-latest
    steps:
      - run: echo changes
YAML
printf 'name: Caches\non: push\njobs: {}\n' > "$root/.github/workflows/ci-caches.yaml"
ln -s "$script_dir/ci-ok-classes.jq" "$root/.github/scripts/ci-ok-classes.jq"
mkdir -p "$root/.github/actions/broken"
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
  check "keeps the workflow's earlier error for $fault" \
    "$(contains "$out" '^::error file=.github/workflows/ci.yaml::')"
done

summary "check-workflow-files.sh"
