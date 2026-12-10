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

# Build path:line separators at run time so ci_citations.py does not read fixture
# locations as citations into the repository.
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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml${colon}5: the mapping key 'HTTP_PROXY', written as the alias \*proxy, is the key 'HTTP_PROXY' of line 4 again")"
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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=11::.github/workflows/ci.yaml${colon}11: the mapping key 'HTTP_PROXY', written as the alias \*proxy, is the key 'HTTP_PROXY' of line 10 again")"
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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=6::.github/workflows/ci.yaml${colon}6: the mapping key 'HTTP_PROXY', written as the alias \*key, is the key 'HTTP_PROXY' of line 5 again")"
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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml${colon}5: the mapping key 'HTTP_PROXY' is written as the alias \*key")"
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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml${colon}5: the mapping key 'http_proxy' is the key 'HTTP_PROXY' of line 4 again after upper-casing")"
check "names line 6's key, alias and the key and line it repeats" \
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=6::.github/workflows/ci.yaml${colon}6: the mapping key 'http_proxy', written as the alias \*proxy, is the key 'HTTP_PROXY' of line 4 again after upper-casing")"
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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml${colon}5: a mapping key is written as the alias \*s")"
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
  "$(contains "$out" "^::error file=.github/workflows/ci.yaml,line=5::.github/workflows/ci.yaml${colon}5: the mapping key '<<', written as the alias \*m, is the key '<<' of line 4 again")"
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

echo "case: a check posted on a merge group alone sets no condition for the other jobs of its file"
# The private-name guard's check must not be supplied by a job with different conditions.
# The file holds no job named `changes`, which would make it the CI router.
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
# Widening the if: admits a pull request; narrowing it drops the scheduled check.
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
root=$(fixture names-allowed)
cat > "$root/.github/workflows/private-names.yaml" <<'YAML'
name: Private names
on: pull_request_target
jobs:
  private-names:
    name: ${{ github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id && 'private-names' || 'private-names (fork)' }}
    if: github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id
    runs-on: ubuntu-latest
    steps:
      - run: echo names
YAML
run_check "$root"
check "private-names.yaml's own job: exits 0" "$(is "$status" 0)"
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

# The shared loader refuses what the runner's own action reader refuses (a repeated key, a merge
# key written as an alias). The router rules read an action only where ci.yaml holds the router
# job, so the fixture's workflow does, and fails on its own.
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

# Fixtures of other rules have neither a census nor the recorder action. Removing the census
# from a real recorder tree must not disable rule 20.
echo "case: a tree with neither census nor recorder action is outside rule 20"
root=$(fixture api-no-census)
cat > "$root/.github/workflows/api.yaml" <<'YAML'
name: API
on: pull_request
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
      - env:
          GH_TOKEN: ${{ github.token }}
        run: gh api repos/o/r
YAML
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says the census is UNKNOWN" "$(contains "$out" '^API census UNKNOWN: there is no .github/api-callers.yaml, so rule 20 read no workflow$')"
mkdir -p "$root/.github/actions/api-record"
printf 'name: API recorder\nruns: {using: node24, main: main.cjs}\n' > "$root/.github/actions/api-record/action.yml"
run_check "$root"
check "a recorder tree without its census exits 1" "$(is "$status" 1)"
check "the refusal names the missing census" \
  "$(contains "$out" 'API census (c): .github/api-callers.yaml is required when .github/actions/api-record/action.yml exists')"
printf 'version: 1\ncallers: []\n' > "$root/.github/api-callers.yaml"
run_check "$root"
check "with an empty census, the grant is refused (c)" \
  "$(is "$status:$(contains "$out" 'API census (c):.*has no row')" 1:true)"

# Rule 20 uses only miniature trees. No case sends a GitHub request.
api_manifest() {
  local root=$1 file=$2 job=$3 client=$4 recorder=$5 extra=${6:-}
  cat > "$root/.github/api-callers.yaml" <<YAML
version: 1
callers:
  - &row
    workflow: .github/workflows/$file
    job: $job
    step: id:checkout
    client: none
    recorder: none
    route: git at these inputs
    events: [push]
    budget_owner_kind: actions_repository
    proof_route: pull_request
    evidence: fixture.sh${colon}1
  - {<<: *row, step: 'id:caller', client: $client, recorder: $recorder, route: fixture recording route$extra}
YAML
}

api_action_fixture() {
  local root=$1 variant=$2 client=${3:-gh} file=${4:-api.yaml}
  local container='' path='' ref='' condition='' recorder_condition='' guard="if: needs.fill.outputs.key != ''"
  local matrix='${{ toJSON(matrix) }}' workflow_file=".github/workflows/$file" coe=''
  local preload='--require=${{ github.workspace }}/.github/actions/api-record/preload.cjs'
  local caller='run: gh_read gh api repos/example/repository' recorder_action='./.github/actions/api-record'
  local before='' after='' recorder row_extra='' token='${{ github.token }}'
  case "$variant" in
    node|missing-preload|container|container-named|trusted)
      client=node
      caller='uses: actions/configure-pages@pin'
      token="''"
      ;;
    curl) client=curl; caller='run: gh_read_curl "$headers" -- curl "$url"' ;;
    go) client=go; caller='run: quality report' ;;
    mise)
      client=mise; caller='run: mise install "$tool"'
      row_extra=", forward_routes: [{method: GET, route: '/repos/{owner}/{repo}/releases/tags/{tag}'}]"
      mkdir -p "$root/.github/actions/api-record"
      printf '[{"method":"GET","route":"/repos/{owner}/{repo}/releases/tags/{tag}"}]\n' \
        > "$root/.github/actions/api-record/forward-routes.json"
      ;;
  esac
  case "$variant" in
    wrong-matrix) matrix='${{ matrix }}' ;;
    wrong-workflow) workflow_file='${{ job.workflow_file_path }}' ;;
    conditional) recorder_condition='if: success()' ;;
    continue) coe='continue-on-error: false' ;;
    misplaced) before='      - run: echo between checkout and recorder' ;;
    duplicate) after='      - uses: ./.github/actions/api-record' ;;
    wrong-ref) ref='ref: main' ;;
    sparse-missing) ref='sparse-checkout: packages/daemon' ;;
    missing-preload) preload='' ;;
    container) container='container: example/image:tag' ;;
    container-named)
      container='container: example/image:tag'
      preload='--require=/workspace/.github/actions/api-record/preload.cjs'
      row_extra=", container_preload: '$preload'"
      ;;
    trusted)
      path='path: trusted'
      recorder_action='./trusted/.github/actions/api-record'
      preload='--require=${{ github.workspace }}/trusted/.github/actions/api-record/preload.cjs'
      ;;
    image)
      condition='if: always()'
      recorder_condition='if: always()'
      ;;
    guarded) condition=$guard; recorder_condition=$guard ;;
    unguarded) condition=$guard ;;
    mismatched) condition=$guard; recorder_condition='if: always()' ;;
    env-sha) container=$'env:\n      BUILT_SHA: ${{ github.sha }}'; ref='ref: ${{ env.BUILT_SHA }}' ;;
    env-head) container=$'env:\n      BUILT_SHA: ${{ github.event.pull_request.head.sha || github.sha }}'; ref='ref: ${{ env.BUILT_SHA }}' ;;
    raw-gh) caller='run: gh api repos/example/repository' ;;
    version) caller='run: gh --version' ;;
    wrapper) caller=$'run: |\n          "$RUNNER_TEMP/api-record/bin/gh" api repos/example/repository' ;;
    wait-reset) caller='run: gh_wait_reset gh api repos/example/repository' ;;
    marker) caller=$'run: |\n          echo "api-record: forged"\n          gh_read gh api repos/example/repository' ;;
  esac
  recorder=$(cat <<YAML
      - id: recorder
        uses: $recorder_action
        $recorder_condition
        $coe
        with:
          matrix: $matrix
          job-workflow: $workflow_file
YAML
)
  if [ "$variant" = missing ]; then recorder=''; fi
  cat > "$root/.github/workflows/$file" <<YAML
name: API fixture
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    permissions: {}
    $container
    steps:
      - id: checkout
        uses: actions/checkout@pin
        $condition
        with:
          persist-credentials: false
          $path
          $ref
$before
$recorder
      - id: caller
        $caller
        env:
          GH_TOKEN: $token
          NODE_OPTIONS: '$preload'
$after
YAML
  api_manifest "$root" "$file" build "$client" action "$row_extra"
}

for route in gh node curl go mise wrapper wait-reset version trusted container-named; do
  echo "case: API action route passes for $route"
  root=$(fixture "api-pass-$route")
  api_action_fixture "$root" "$route"
  run_check "$root"
  check "the $route route passes" "$(is "$status" 0)"
done

# Only the image build's jobs retain a checkout condition and copy it exactly.
echo "case: ci-image-build's build job may copy its checkout's exact condition"
root=$(fixture "api-guard-ci-image-build.yaml")
api_action_fixture "$root" image gh ci-image-build.yaml
run_check "$root"
check "the image recorder with its checkout's condition passes in ci-image-build.yaml" "$(is "$status" 0)"

echo "case: worker-image's build job checks out its own commit first, so a condition there is refused"
root=$(fixture "api-guard-worker-image.yaml")
api_action_fixture "$root" image gh worker-image.yaml
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names file, job, step, line and clause a" \
  "$(contains "$out" "^::error file=.github/workflows/worker-image.yaml,line=[0-9]*::.github/workflows/worker-image.yaml${colon}[0-9]*: job build, step [0-9].*API census (a):")"

# A checkout of a ref read from env is the run's own commit where that env holds github.sha, as
# worker-image.yaml's build checks out env.BUILT_SHA; env-head, below, is refused.
echo "case: a checkout of env.BUILT_SHA set to github.sha is the own-commit checkout"
root=$(fixture "api-env-sha")
api_action_fixture "$root" env-sha
run_check "$root"
check "the recorder after it passes" "$(is "$status" 0)"

api_checkout_recovery_fixture() {
  local root=$1 job=$2 variant=$3 file=${4:-ci-job-dispatch-two-builds.yaml}
  cat > "$root/.github/workflows/$file" <<YAML
name: Checkout recovery fixture
on: push
jobs:
  $job:
    runs-on: ubuntu-latest
    steps:
      - id: checkout
        uses: actions/checkout@pin
        timeout-minutes: 2
        continue-on-error: true
        with:
          persist-credentials: false
      - name: End the git processes and the workspace a first attempt cut at its budget leaves
        if: steps.checkout.outcome != 'success'
        timeout-minutes: 2
        run: |
          pgrep -a git || true
          pkill -KILL -x git || true
          pkill -KILL -f git-remote-http || true
          while pgrep -x git > /dev/null || pgrep -f git-remote-http > /dev/null; do sleep 1; done
          pgrep -a git || echo "no git process is left"
          find "\$GITHUB_WORKSPACE" -mindepth 1 -delete
      - name: Check out again, after a first attempt that did not complete
        if: steps.checkout.outcome != 'success'
        uses: actions/checkout@pin
        timeout-minutes: 2
        with:
          persist-credentials: false
      - id: recorder
        uses: ./.github/actions/api-record
        with:
          matrix: \${{ toJSON(matrix) }}
          job-workflow: .github/workflows/$file
      - id: caller
        run: gh_read gh api repos/example/repository
        env:
          GH_TOKEN: \${{ github.token }}
YAML
  # The production retry has no id; its census key is its uses occurrence.
  python3 - "$root/.github/workflows/$file" "$job" "$variant" <<'PY'
import sys
import yaml
path, job, variant = sys.argv[1:]
document = yaml.safe_load(open(path))
steps = document['jobs'][job]['steps']
if variant == 'early':
    steps.insert(1, steps.pop(3))
elif variant == 'late':
    steps.insert(3, {'run': 'echo between recovery and recorder'})
elif variant == 'missing-cleanup':
    del steps[1]
elif variant == 'cleanup-command':
    steps[1]['run'] += 'echo changed cleanup\n'
elif variant == 'cleanup-api':
    steps[1]['run'] += 'gh_read gh api repos/example/repository\n'
elif variant == 'cleanup-condition':
    steps[1]['if'] = 'always()'
elif variant == 'first-continue':
    steps[0]['continue-on-error'] = False
elif variant == 'retry-condition':
    steps[2]['if'] = 'success()'
elif variant == 'retry-ref':
    steps[2]['with']['ref'] = 'main'
elif variant == 'retry-pin':
    steps[2]['uses'] = 'actions/checkout@other-pin'
elif variant == 'caller-before':
    steps.insert(1, steps.pop(4))
with open(path, 'w') as output:
    yaml.safe_dump(document, output, sort_keys=False)
PY
  api_manifest "$root" "$file" "$job" gh action
  cat >> "$root/.github/api-callers.yaml" <<'YAML'
  - {<<: *row, step: 'uses:actions/checkout#1'}
YAML
}

echo "case: both two-build jobs open only after their unchanged checkout recovery"
for job in dispatch-two-builds dispatch-two-builds-same; do
  root=$(fixture "api-recovery-$job")
  api_checkout_recovery_fixture "$root" "$job" pass
  run_check "$root"
  check "the exact $job recovery passes" "$(is "$status" 0)"
done
for fault in early late missing-cleanup cleanup-command cleanup-api cleanup-condition first-continue retry-condition retry-ref retry-pin caller-before wrong-job wrong-workflow; do
  echo "case: checkout recovery refuses $fault (a)"
  root=$(fixture "api-recovery-$fault")
  job=dispatch-two-builds
  file=ci-job-dispatch-two-builds.yaml
  if [ "$fault" = wrong-job ]; then job=build; fi
  if [ "$fault" = wrong-workflow ]; then file=api.yaml; fi
  api_checkout_recovery_fixture "$root" "$job" "$fault" "$file"
  run_check "$root"
  check "the changed or misplaced recovery is refused" "$(is "$status" 1)"
  check "names the recorder placement clause" "$(contains "$out" 'API census (a):')"
done

for fault in missing duplicate misplaced wrong-matrix wrong-workflow conditional guarded unguarded mismatched continue wrong-ref env-head sparse-missing; do
  echo "case: API action route refuses $fault (a)"
  root=$(fixture "api-a-$fault")
  api_action_fixture "$root" "$fault"
  run_check "$root"
  check "exits 1" "$(is "$status" 1)"
  check "names file, job, step, line and clause a" \
    "$(contains "$out" "^::error file=.github/workflows/api.yaml,line=[0-9]*::.github/workflows/api.yaml${colon}[0-9]*: job build, step [0-9].*API census (a):")"
done

for fault in missing-preload container; do
  echo "case: API Node route refuses $fault (b)"
  root=$(fixture "api-b-$fault")
  api_action_fixture "$root" "$fault"
  run_check "$root"
  check "exits 1" "$(is "$status" 1)"
  check "names the Node step and clause b" "$(contains "$out" 'job build, step 3 (caller): API census (b):')"
done

echo "case: an uncovered explicit grant and a default-token action are refused (c)"
for kind in gh node; do
  root=$(fixture "api-c-missing-$kind")
  api_action_fixture "$root" "$kind"
  # Keep checkout's row but omit the caller's row.
  cat > "$root/.github/api-callers.yaml" <<'YAML'
version: 1
callers:
  - {workflow: .github/workflows/api.yaml, job: build, step: 'id:checkout', client: none, recorder: none, route: git, events: [push], budget_owner_kind: actions_repository, proof_route: pull_request, evidence: fixture}
YAML
  run_check "$root"
  check "the uncovered caller is refused" "$(is "$status" 1)"
  check "names clause c and the missing row" "$(contains "$out" 'API census (c): id:caller.*has no row')"
done

echo "case: a census step that no longer exists is refused (c)"
root=$(fixture api-c-stale)
api_action_fixture "$root" gh
cat >> "$root/.github/api-callers.yaml" <<'YAML'
  - {<<: *row, step: 'id:removed'}
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the stale step" "$(contains "$out" 'job build, step id:removed: API census (c):.*does not exist')"

echo "case: a bare workflow gh is refused (c), not confused with gh --version"
root=$(fixture api-c-bare)
api_action_fixture "$root" raw-gh
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the raw command" "$(contains "$out" 'API census (c): bare gh')"

echo "case: rule 6 reachability follows a nested sourced script, but not echoes or comments"
root=$(fixture api-c-reachable)
api_action_fixture "$root" gh
cat > "$root/.github/scripts/outer.sh" <<'SH'
#!/usr/bin/env bash
source "$(dirname "$0")/inner.sh"
SH
printf '%s\n' '#!/usr/bin/env bash' 'gh api repos/example/repository' > "$root/.github/scripts/inner.sh"
cat >> "$root/.github/workflows/api.yaml" <<'YAML'
      - run: bash -c '.github/scripts/outer.sh'
YAML
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the workflow step and reached script" "$(contains "$out" 'job build, step 4: API census (c): bare gh at .github/scripts/inner.sh')"
printf '%s\n' '#!/usr/bin/env bash' '# gh api is not executed' 'echo gh api' \
  "echo 'x; gh api repos/example/repository'" 'gh --version' 'gh_read \' '  gh api repos/example/repository' \
  'body=$(gh_read gh api repos/example/repository)' \
  'if ! body=$(gh_wait_reset gh api repos/example/repository); then exit 1; fi' \
  'case "$1" in' '  gh)' '    gh_read gh "$@"' '    ;;' 'esac' \
  > "$root/.github/scripts/inner.sh"
run_check "$root"
check "comments, quoted echoes, version, continuations, case labels and wrapped command substitutions pass" "$(is "$status" 0)"
# The census reads commands with check-release-credentials.sh's lexer: a gh that an interpreter's
# -c string or eval runs is in command position, though quoted.
for form in "bash -c 'gh api repos/example/repository'" 'eval "gh api repos/example/repository"'; do
  echo "case: $form runs a bare gh (c)"
  printf '%s\n' '#!/usr/bin/env bash' 'echo before' "$form" > "$root/.github/scripts/inner.sh"
  run_check "$root"
  check "exits 1" "$(is "$status" 1)"
  check "names the reached script's line" "$(contains "$out" "bare gh at .github/scripts/inner.sh${colon}3;")"
done

echo "case: the e2e inventory follows hosted scripts and leaves elsewhere scripts out"
root=$(fixture api-c-hosted)
api_action_fixture "$root" gh
mkdir -p "$root/scripts/e2e"
printf '%s\n' '{"hosted":[{"script":"hosted.sh"}],"elsewhere":[{"script":"elsewhere.sh"}]}' \
  > "$root/.github/e2e-scripts.json"
printf '%s\n' 'gh api repos/example/repository' > "$root/scripts/e2e/hosted.sh"
printf '%s\n' 'gh api repos/example/repository' > "$root/scripts/e2e/elsewhere.sh"
cat >> "$root/.github/workflows/api.yaml" <<'YAML'
      - run: bash "scripts/e2e/$SCRIPT"
YAML
run_check "$root"
check "hosted raw gh is refused" "$(contains "$out" 'bare gh at scripts/e2e/hosted.sh')"
check "elsewhere is not traversed" "$(is "$(contains "$out" 'bare gh at scripts/e2e/elsewhere.sh')" false)"

echo "case: the census uses the release credential rule's scope and exact secret-name semantics"
credential_status=0
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 - <<'PY' || credential_status=$?
from pathlib import Path
from api_caller_steps import is_credentialed
path = Path('.github/workflows/release.yaml')
for ref in ('secrets.DEPLOY_KEY', "secrets['DEPLOY_KEY']", 'secrets["DEPLOY_KEY"]', 'SECRETS.deploy_key'):
    assert is_credentialed(path, {}, {'env': {'KEY': '${{ ' + ref + ' }}'}}), ref
    assert is_credentialed(path, {'env': {'KEY': '${{ ' + ref + ' }}'}}, {}), ref
for ref in ('secrets.DEPLOY_KEY_X', "secrets['DEPLOY_KEY_X']"):
    assert not is_credentialed(path, {}, {'env': {'KEY': '${{ ' + ref + ' }}'}}), ref
assert is_credentialed(path, {'permissions': {'contents': 'write'}}, {})
assert not is_credentialed(path, {'permissions': {'contents': 'write'}}, {'permissions': {}})
assert not is_credentialed(path, {'permissions': 'write-all'}, {'permissions': None})
assert not is_credentialed(Path('.github/workflows/other.yaml'), {}, {'permissions': 'write-all'})
PY
check "the exact deploy-key forms and inherited/overridden scopes agree" "$(is "$credential_status" 0)"

api_release_fixture() {
  local root=$1 variant=$2 open='api-record-open' close='api-record-close'
  local condition='${{ always() }}' matrix='${{ toJSON(matrix) }}' file='.github/workflows/release.yaml'
  local extra='' final='' open_env='' command='"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" gh api repos/example/repository'
  case "$variant" in
    missing) open=not-open ;;
    close-condition) condition='success()' ;;
    matrix) matrix='{}' ;;
    not-last) final='      - run: echo after close' ;;
    action) extra='      - uses: ./.github/actions/api-record' ;;
    direct-wrapper) command='"$RUNNER_TEMP/api-record/bin/gh" api repos/example/repository' ;;
    raw-gh) command+='; gh api repos/example/uncovered' ;;
    extra-token) extra=$'      - name: Extra credentialed caller\n        run: curl https://api.github.com/rate_limit\n        env:\n          GH_TOKEN: ${{ github.token }}' ;;
    default-action) extra='      - uses: actions/download-artifact@pin' ;;
    open-extra-token) open_env='          OTHER_TOKEN: ${{ github.token }}' ;;
  esac
  cat > "$root/.github/workflows/release.yaml" <<YAML
name: Release fixture
on: push
jobs:
  publish:
    runs-on: ubuntu-latest
    permissions: {contents: write}
    steps:
      - id: checkout
        uses: actions/checkout@pin
      - run: '"\$GITHUB_WORKSPACE/.github/scripts/release-push.sh" $open'
        env:
          GH_TOKEN: \${{ github.token }}
$open_env
          API_RECORD_MATRIX: $matrix
          API_RECORD_JOB_WORKFLOW: $file
$extra
      - id: caller
        run: '$command'
      - run: '"\$GITHUB_WORKSPACE/.github/scripts/release-push.sh" $close'
        if: $condition
$final
YAML
  api_manifest "$root" release.yaml publish gh release-push
}

echo "case: a credentialed release job opens and closes through release-push"
root=$(fixture api-release-pass)
api_release_fixture "$root" pass
cp "$script_dir/release-push.sh" "$root/.github/scripts/release-push.sh"
run_check "$root"
check "the release route passes" "$(is "$status" 0)"
check "the real bridge's own gh fallback is not a bare production caller" "$(is "$(contains "$out" 'bare gh')" false)"

echo "case: both standalone image attest jobs use the approved helper route"
for file in ci-image-build.yaml worker-image.yaml; do
  root=$(fixture "api-native-attest-${file%.yaml}")
  cat > "$root/.github/workflows/$file" <<YAML
name: Native attest fixture
on: push
jobs:
  attest:
    runs-on: ubuntu-latest
    permissions: {id-token: write, attestations: write}
    steps:
      - id: checkout
        uses: actions/checkout@pin
      - env:
          GH_TOKEN: \${{ github.token }}
          API_RECORD_MATRIX: \${{ toJSON(matrix) }}
          API_RECORD_JOB_WORKFLOW: .github/workflows/$file
        run: '"\$GITHUB_WORKSPACE/.github/scripts/release-push.sh" api-record-open'
      - id: caller
        uses: actions/attest@508db95dd578ae2727ebd6217d5ba78e4fbda05d
        env:
          NODE_OPTIONS: '--max-http-header-size=32768 --require=\${{ github.workspace }}/.github/actions/api-record/preload.cjs'
      - if: \${{ always() }}
        run: '"\$GITHUB_WORKSPACE/.github/scripts/release-push.sh" api-record-close'
YAML
  api_manifest "$root" "$file" attest node release-push
  run_check "$root"
  check "$file helper route passes" "$(is "$status" 0)"
  sed -i 's/api-record-open/not-open/' "$root/.github/workflows/$file"
  run_check "$root"
  check "$file without its real opener is refused" "$(is "$status" 1)"
  check "$file names the helper-route refusal" "$(contains "$out" 'API census (e):')"
done

for fault in raw-gh extra-token default-action open-extra-token; do
  echo "case: the trusted release opener and bridge do not hide $fault"
  root=$(fixture "api-release-negative-$fault")
  api_release_fixture "$root" "$fault"
  cp "$script_dir/release-push.sh" "$root/.github/scripts/release-push.sh"
  run_check "$root"
  check "the unrelated $fault caller remains refused" "$(is "$status" 1)"
  if [ "$fault" = raw-gh ]; then
    check "the raw workflow gh is still named" "$(contains "$out" 'API census (c): bare gh')"
  else
    check "the unrecorded grant still needs a row" "$(contains "$out" 'API census (c):.*has no row')"
  fi
done

echo "case: another raw gh in release-push.sh is never excluded"
root=$(fixture api-release-extra-raw)
api_release_fixture "$root" pass
cp "$script_dir/release-push.sh" "$root/.github/scripts/release-push.sh"
printf '\ngh api repos/example/uncovered\n' >> "$root/.github/scripts/release-push.sh"
run_check "$root"
check "a second raw gh in the release script is refused" "$(is "$status" 1)"
check "the release script's extra raw call is named" "$(contains "$out" 'API census (c): bare gh at .github/scripts/release-push.sh')"

echo "case: the exact fallback text in another reached script is never excluded"
root=$(fixture api-release-other-raw)
api_release_fixture "$root" pass
cp "$script_dir/release-push.sh" "$root/.github/scripts/release-push.sh"
cp "$script_dir/release-push.sh" "$root/.github/scripts/other.sh"
printf '\nsource .github/scripts/other.sh\n' >> "$root/.github/scripts/release-push.sh"
run_check "$root"
check "another reached script's fallback is refused" "$(is "$status" 1)"
check "the other script is named" "$(contains "$out" 'API census (c): bare gh at .github/scripts/other.sh')"
for fault in missing close-condition matrix not-last action direct-wrapper; do
  echo "case: a credentialed release job refuses $fault (e or c)"
  root=$(fixture "api-e-$fault")
  api_release_fixture "$root" "$fault"
  run_check "$root"
  check "exits 1" "$(is "$status" 1)"
  if [ "$fault" = direct-wrapper ]; then
    check "names the credentialed gh route" "$(contains "$out" 'API census (c): this credentialed job must call gh through')"
  else
    check "names clause e" "$(contains "$out" 'API census (e):')"
  fi
done

# api_inline_fixture <root> <variant>: the listener's inline route. Its request function prints its
# lines itself, or through the step's line function (printer); unrecorded leaves that function
# printing none, though the step prints the same text elsewhere. Each line is built from a
# variable marker, since GitHub prints the run text in the log; literal prints a literal marker.
api_inline_fixture() {
  local root=$1 variant=$2 permission='{actions: read, packages: write}' checkout='' digest=observation_digest
  local helper='' record=$'            local marker=api-inline\n            printf \'%s\\n\' "$marker: request_start response"' outside=''
  case "$variant" in
    permission) permission='{actions: write, packages: write}' ;;
    checkout) checkout='      - uses: actions/checkout@pin' ;;
    close) digest=not_the_digest ;;
    printer)
      helper=$'          emit() {\n            local marker=api-inline\n            printf \'%s\\n\' "$marker: $1"\n          }\n'
      record='            emit request_start' ;;
    unrecorded)
      record='            : prints no line'
      outside=$'          printf \'%s\\n\' "$marker: request_start response"' ;;
    literal) record="            printf 'api-inline: request_start response\\n'" ;;
  esac
  cat > "$root/.github/workflows/image-candidate.yaml" <<YAML
name: Listener fixture
on: workflow_run
jobs:
  listener:
    runs-on: ubuntu-latest
    permissions: $permission
    steps:
$checkout
      - id: caller
        env:
          GH_TOKEN: \${{ github.token }}
        run: |
$helper          api_call() {
$record
            gh api -i repos/example/repository/actions/runs/1/artifacts
            curl -D headers --max-redirs 0 "\$url"
          }
          close() {
            printf '%s\\n' "\$marker: job_close expected_request_count response_count last_request_seq unacknowledged_ids $digest"
          }
          trap close EXIT
          marker=api-inline
          printf '%s\\n' "\$marker: job_open"
$outside
          api_call
YAML
  # This route has no checkout, so its census contains only the actual caller.
  cat > "$root/.github/api-callers.yaml" <<'YAML'
version: 1
callers:
  - {workflow: .github/workflows/image-candidate.yaml, job: listener, step: 'id:caller', client: gh, recorder: inline, route: inline request function, events: [workflow_run], budget_owner_kind: actions_repository, proof_route: proof_push, evidence: fixture}
YAML
}

for variant in pass printer; do
  echo "case: the isolated listener's inline route keeps its access and close ($variant)"
  root=$(fixture "api-inline-$variant")
  api_inline_fixture "$root" "$variant"
  run_check "$root"
  check "the inline route passes" "$(is "$status" 0)"
done
for fault in permission checkout close unrecorded; do
  echo "case: the isolated listener refuses $fault (f)"
  root=$(fixture "api-f-$fault")
  api_inline_fixture "$root" "$fault"
  run_check "$root"
  check "exits 1" "$(is "$status" 1)"
  check "names clause f" "$(contains "$out" 'API census (f):')"
done
check "a gh request in a function that prints no line is outside the recording function" \
  "$(contains "$out" 'API census (f): a listener gh request is outside its inline recording function.')"

# GitHub prints a step's run text in the job log, and the reading takes the first record marker on
# a log line for a record: the listener's old line, `printf 'api-inline: …'`, made its job unreadable.
echo "case: a recorded job's run text holding a literal record marker is refused (g)"
root=$(fixture api-g-literal)
api_inline_fixture "$root" literal
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file, the run line and why" \
  "$(contains "$out" "^::error file=.github/workflows/image-candidate.yaml,line=[0-9]*::.github/workflows/image-candidate.yaml${colon}[0-9]*: job listener, step 1 (caller): API census (g): the run text at .github/workflows/image-candidate.yaml${colon}[0-9]* holds the literal 'api-inline:'.*reads the job unreadable")"
check "and only clause g" "$(is "$(grep -c 'API census (' <<<"$out")" 1)"
root=$(fixture api-g-log)
api_action_fixture "$root" marker
run_check "$root"
check "a log-mode caller's literal api-record marker is refused too" "$(contains "$out" 'job build, step 3 (caller): API census (g): .*holds the literal .api-record:.')"

# These are native mise caller rows, not shard-target rows: main runs install-jj as action steps.
api_mise_routes_fixture() {
  local root=$1 variant=$2 tag='/repos/{owner}/{repo}/releases/tags/{tag}'
  local attest='/repos/{owner}/{repo}/attestations/{subject_digest}' method=GET
  local census file
  api_action_fixture "$root" mise
  [ "$variant" != post ] || method=POST
  census="{method: $method, route: '$tag'}"
  file="{\"method\":\"$method\",\"route\":\"$tag\"}"
  case "$variant" in
    json-extra) file+=",{\"method\":\"GET\",\"route\":\"$attest\"}" ;;
    census-extra) census+=",{method: GET, route: '$attest'}" ;;
  esac
  mkdir -p "$root/.github/actions/api-record"
  printf '[%s]\n' "$file" > "$root/.github/actions/api-record/forward-routes.json"
  api_manifest "$root" api.yaml build mise action ", forward_routes: [$census]"
}
echo "case: the mise census and JSON forwarder route sets agree"
root=$(fixture api-forwarder-routes)
api_mise_routes_fixture "$root" good
run_check "$root"
check "matching allowlists pass" "$(is "$status" 0)"
for fault in post json-extra census-extra; do
  echo "case: forwarder allowlist $fault is refused"
  root=$(fixture "api-forwarder-$fault")
  api_mise_routes_fixture "$root" "$fault"
  run_check "$root"
  check "exits 1" "$(is "$status" 1)"
  case "$fault" in
    post) expected='is no GET or HEAD' ;;
    json-extra) expected='which no mise caller row of this step names in forward_routes' ;;
    census-extra) expected='which .github/actions/api-record/forward-routes.json lacks' ;;
  esac
  check "the allowlist refusal says why" "$(contains "$out" "API census (g):.*$expected")"
done

# api_upload_fixture <root> <variant>: an action-route job whose check-upload step guards the
# pinned upload right after it, with rows for its checkout, its caller and its check. Each variant
# changes one thing in the workflow or, for the rows, in the census.
api_upload_fixture() {
  local root=$1 variant=$2
  local caller_row="  - {<<: *row, step: 'id:caller', client: gh, recorder: action, route: fixture recording route}"
  local guard_row="  - {<<: *row, step: 'id:guard', route: 'one local python3 checker subprocess; no network request'}"
  case "$variant" in
    no-caller*) caller_row='' ;;
    missing-row|tokenless) guard_row='' ;;
    wrong-row) guard_row="  - {<<: *row, step: 'id:guard', route: 'no subprocess or network request'}" ;;
  esac
  cat > "$root/.github/workflows/api.yaml" <<'YAML'
name: Upload fixture
on: push
jobs:
  build:
    runs-on: ubuntu-latest
    permissions: {}
    steps:
      - id: checkout
        uses: actions/checkout@pin
        with:
          persist-credentials: false
      - id: recorder
        uses: ./.github/actions/api-record
        with:
          matrix: ${{ toJSON(matrix) }}
          job-workflow: .github/workflows/api.yaml
      - id: caller
        run: gh_read gh api repos/example/repository
        env:
          GH_TOKEN: ${{ github.token }}
      - id: guard
        uses: ./.github/actions/api-record
        with:
          mode: check-upload
          matrix: ${{ toJSON(matrix) }}
          job-workflow: .github/workflows/api.yaml
          github-token: ${{ github.token }}
          upload-path: ${{ runner.temp }}/out/
          artifact-name: example-a${{ github.run_attempt }}
      - id: upload
        if: ${{ always() && steps.guard.outcome == 'success' }}
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: example-a${{ github.run_attempt }}
          path: ${{ runner.temp }}/out/
YAML
  python3 - "$root/.github/workflows/api.yaml" "$variant" <<'PY'
import sys
import yaml
path, variant = sys.argv[1:]
document = yaml.safe_load(open(path))
steps = document['jobs']['build']['steps']
guard, upload = steps[3], steps[4]
changes = {
    'record-mode': lambda: steps[1]['with'].update(mode='record'),
    'conjunction': lambda: upload.update({'if': "${{ steps.caller.outcome == 'success' && steps.guard.outcome == 'success' }}"}),
    'no-caller': lambda: steps.pop(2),
    'no-caller-path': lambda: (steps.pop(2), upload['with'].update(path='${{ runner.temp }}/other/')),
    'path': lambda: upload['with'].update(path='${{ runner.temp }}/out'),
    'name': lambda: upload['with'].update(name='example'),
    'no-if': lambda: upload.pop('if'),
    'always': lambda: upload.update({'if': '${{ always() }}'}),
    'other-step': lambda: upload.update({'if': "${{ always() && steps.caller.outcome == 'success' }}"}),
    'or-bypass': lambda: upload.update({'if': "${{ steps.guard.outcome == 'success' || always() }}"}),
    'negated': lambda: upload.update({'if': "${{ always() && !(steps.guard.outcome == 'success') }}"}),
    'grouped-or': lambda: upload.update({'if': "${{ always() && (steps.guard.outcome == 'success' || failure()) }}"}),
    'between': lambda: steps.insert(4, {'run': 'echo between the check and its upload'}),
    'last': lambda: steps.pop(4),
    'unpinned': lambda: upload.update(uses='actions/upload-artifact@v7'),
    'unknown-mode': lambda: guard['with'].update(mode='check'),
    'empty-mode': lambda: guard['with'].update(mode=''),
    'tokenless': lambda: guard['with'].pop('github-token'),
    'check-only': lambda: steps.pop(1),
}
if variant in changes:
    changes[variant]()
    with open(path, 'w') as output:
        yaml.safe_dump(document, output, sort_keys=False, width=1000)
PY
  cat > "$root/.github/api-callers.yaml" <<YAML
version: 1
callers:
  - &row
    workflow: .github/workflows/api.yaml
    job: build
    step: id:checkout
    client: none
    recorder: none
    route: git at these inputs
    events: [push]
    budget_owner_kind: actions_repository
    proof_route: pull_request
    evidence: fixture.sh${colon}1
$caller_row
$guard_row
YAML
}

for variant in pass record-mode conjunction no-caller; do
  echo "case: a check-upload step bound to the upload right after it passes ($variant)"
  root=$(fixture "api-upload-$variant")
  api_upload_fixture "$root" "$variant"
  run_check "$root"
  check "the $variant check passes" "$(is "$status" 0)"
done
for fault in no-caller-path path name no-if always other-step or-bypass negated grouped-or between last unpinned unknown-mode empty-mode wrong-row; do
  echo "case: a check-upload step refuses $fault (h)"
  root=$(fixture "api-h-$fault")
  api_upload_fixture "$root" "$fault"
  run_check "$root"
  case "$fault" in
    no-caller-path|path|name) expected="must be the next upload's path and name" ;;
    no-if|always|other-step|or-bypass|negated|grouped-or) expected="must require steps.<this check's id>.outcome == 'success'" ;;
    between|last|unpinned) expected='the step right after a check-upload invocation must be its upload' ;;
    unknown-mode|empty-mode) expected='unknown api-record mode' ;;
    wrong-row) expected='a check-upload invocation needs its own row' ;;
  esac
  check "exits 1" "$(is "$status" 1)"
  check "names the check step, clause h and why" \
    "$(contains "$out" "^::error file=.github/workflows/api.yaml,line=[0-9]*::.github/workflows/api.yaml${colon}[0-9]*: job build, step [0-9] (guard): API census (h): .*$expected")"
done
for fault in missing-row tokenless check-only; do
  echo "case: a check-upload step refuses $fault (c or a)"
  root=$(fixture "api-upload-$fault")
  api_upload_fixture "$root" "$fault"
  run_check "$root"
  case "$fault" in
    missing-row) expected='API census (c): id:guard grants a GitHub token or runs an action with a token default, but has no row' ;;
    tokenless) expected='API census (c): a check-upload invocation needs its own row' ;;
    check-only) expected='API census (a): the action route needs exactly one recording api-record step' ;;
  esac
  check "exits 1" "$(is "$status" 1)"
  check "names why" "$(contains "$out" "$expected")"
done

# upload_steps <workflow>: a check-upload step and the upload it guards, bound as rule 20 requires,
# so a refusal of the job they stand in comes from that job's own route.
upload_steps() {
  cat <<YAML
      - id: guard
        uses: ./.github/actions/api-record
        with:
          mode: check-upload
          matrix: \${{ toJSON(matrix) }}
          job-workflow: .github/workflows/$1
          github-token: \${{ github.token }}
          upload-path: \${{ runner.temp }}/out/
          artifact-name: example
      - id: upload
        if: \${{ always() && steps.guard.outcome == 'success' }}
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: example
          path: \${{ runner.temp }}/out/
YAML
}
guard_row() {
  printf "  - {workflow: .github/workflows/%s, job: %s, step: 'id:guard', client: none, recorder: none, route: 'one local python3 checker subprocess; no network request', events: [push], budget_owner_kind: actions_repository, proof_route: pull_request, evidence: fixture}\n" "$1" "$2"
}

echo "case: the helper route still refuses every api-record step, a bound check-upload step among them (e)"
root=$(fixture api-e-check-upload)
cat > "$root/.github/workflows/ci-image-build.yaml" <<YAML
name: Native attest fixture
on: push
jobs:
  attest:
    runs-on: ubuntu-latest
    permissions: {id-token: write, attestations: write}
    steps:
      - id: checkout
        uses: actions/checkout@pin
      - env:
          GH_TOKEN: \${{ github.token }}
          API_RECORD_MATRIX: \${{ toJSON(matrix) }}
          API_RECORD_JOB_WORKFLOW: .github/workflows/ci-image-build.yaml
        run: '"\$GITHUB_WORKSPACE/.github/scripts/release-push.sh" api-record-open'
      - id: caller
        uses: actions/attest@508db95dd578ae2727ebd6217d5ba78e4fbda05d
        env:
          NODE_OPTIONS: '--max-http-header-size=32768 --require=\${{ github.workspace }}/.github/actions/api-record/preload.cjs'
$(upload_steps ci-image-build.yaml)
      - if: \${{ always() }}
        run: '"\$GITHUB_WORKSPACE/.github/scripts/release-push.sh" api-record-close'
YAML
api_manifest "$root" ci-image-build.yaml attest node release-push
guard_row ci-image-build.yaml attest >> "$root/.github/api-callers.yaml"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the helper route names its no-recorder-action rule" \
  "$(contains "$out" 'job attest, step [0-9] (caller): API census (e): the credentialed release route needs .* and no recorder action')"
check "the check is bound, so no case h is named" "$(is "$(contains "$out" 'API census (h)')" false)"

echo "case: the isolated listener still refuses every api-record step, a bound check-upload step among them (f)"
root=$(fixture api-f-check-upload)
api_inline_fixture "$root" pass
upload_steps image-candidate.yaml >> "$root/.github/workflows/image-candidate.yaml"
guard_row image-candidate.yaml listener >> "$root/.github/api-callers.yaml"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the listener names its no-recorder-action rule" \
  "$(contains "$out" 'API census (f): the isolated listener keeps actions: read and packages: write, no checkout and no recorder action.')"
check "the check is bound, so no case h is named" "$(is "$(contains "$out" 'API census (h)')" false)"

# The real workflow's conditions, read by the router's evaluator (always() true, as on a run whose
# earlier steps succeeded): each upload runs after its own check's success alone, and each of the
# read job's downloads runs for exactly the slice results the reading takes it from.
echo "case: ci-reading.yaml publishes only after its own check succeeded, and downloads only the expected slices"
gates_status=0
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 - "$script_dir/../workflows/ci-reading.yaml" <<'PY' || gates_status=$?
import sys
import yaml
from api_caller_steps import ApiCallerCheck
from ci_router_outputs import Evaluator, Skipped, runs
document = yaml.safe_load(open(sys.argv[1]))
checks = 0
for job_id, job in document['jobs'].items():
    steps = job['steps']
    for index, step in enumerate(steps):
        if not ApiCallerCheck.is_recorder(step) or ApiCallerCheck.mode(step) != 'check-upload':
            continue
        upload = steps[index + 1]
        for outcome in ('success', 'failure', 'skipped', 'cancelled', None):
            guard = Skipped() if outcome is None else {'outcome': outcome}
            context = {'steps': {'reader': {'outcome': 'success', 'outputs': {'wrote': 'true'}}, step['id']: guard}}
            ran = runs(upload, Evaluator(context), f"{job_id} {upload['name']}")
            assert ran == (outcome == 'success'), (job_id, step['id'], outcome, ran)
        checks += 1
assert checks == 18, checks
downloads = [s for s in document['jobs']['read']['steps'] if str(s.get('uses', '')).startswith('actions/download-artifact@')]
assert len(downloads) == 16, len(downloads)
for k in range(1, 9):
    for kind, step, expected in (('state', downloads[k - 1], {'success', 'failure'}),
                                 ('lease', downloads[7 + k], {'success', 'failure', 'cancelled'})):
        name = f'ci-reading-{kind}-a${{{{ github.run_attempt }}}}-s{k}'
        assert step['with'] == {'name': name, 'path': f'${{{{ runner.temp }}}}/ci-reading/{kind}s/{name}'}, step['with']
        assert step['continue-on-error'] is True, step['name']
        for result in ('success', 'failure', 'cancelled', 'skipped'):
            needs = {f'slice-{j}': {'result': 'success'} for j in range(1, 9)}
            needs[f'slice-{k}'] = {'result': result}
            assert runs(step, Evaluator({'needs': needs}), step['name']) == (result in expected), (kind, k, result)
print(f'{checks} upload gates and {len(downloads)} downloads hold their conditions')
PY
check "every gate and download condition holds" "$(is "$gates_status" 0)"

echo "case: only the named temporary proof workflows are excluded"
root=$(fixture api-probe-exclusion)
for file in api-record-proof api-record-container-probe; do
  cat > "$root/.github/workflows/$file.yaml" <<'YAML'
on: push
jobs:
  probe:
    runs-on: ubuntu-latest
    steps:
      - env:
          GH_TOKEN: ${{ github.token }}
        run: gh api repos/example/repository
YAML
done
cat > "$root/.github/api-callers.yaml" <<'YAML'
version: 1
exclusions:
  - name: temporary-api-record-proofs
    workflows: [.github/workflows/api-record-proof.yaml, .github/workflows/api-record-container-probe.yaml]
    scripts: [.github/scripts/api-record-proof*, .github/actions/api-record-proof-composite/action.yml, tools/quality/cmd/apirecord-proof/main.go]
callers: []
YAML
run_check "$root"
check "the named proofs pass outside the production census" "$(is "$status" 0)"
echo "case: an exclusion that names another workflow is refused"
cp "$root/.github/workflows/api-record-proof.yaml" "$root/.github/workflows/api-record-other.yaml"
sed -i 's|api-record-container-probe.yaml]|api-record-other.yaml]|' "$root/.github/api-callers.yaml"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the one allowed exclusion" "$(contains "$out" 'API census (c): only the named temporary-api-record-proofs exclusion is allowed')"

summary "check-workflow-files.sh: GitHub/YAML boundaries and the private-names guard"
