#!/usr/bin/env bash
# Tests for ci-ok-replace.sh: the rule that classes an ended job of a run (rows CL1 to CL10 of
# .github/ci-notes/ci-job-ci-ok.md#the-classification-rule), its `classify` mode, and the
# inventories of the workflow files it reads.
#
# Every `class:` and `classify:` case runs the real script's `classify` mode on a jobs file and
# asserts its stdout, its exit status, and the class line it prints on stderr, which names the row.
# GitHub is a stand-in `gh` first on PATH that logs every call, one a line, and answers the reads
# runner-shutdown.sh makes for the script: a job's failure annotations and its log. Its answers come
# from the jobs GitHub recorded, captured in tests/ci/ci-ok-replace (its README.md
# gives each file's command). Each change a case makes to one of them is named there as a stated
# mutation; no fixture file is edited.
#
# The jobs were recorded on the router before this one, whose jobs called workflow files of their
# own (`test / test`, `tool-fallback / tool-fallback`, `daemon-go / daemon-go-race (leg 4)`,
# `claude-envoy / claude-envoy`, `dispatch-browser / shard (3)`, `lint / lint`, ...). This router
# runs every test in an entry of its shard, browser or lint matrix, so a case about such a job
# names its record as the entry that plays its part (a stated mutation, beside the case; the names
# are the variables below), and a time it sets against the job's limit it sets against the
# entry's. A case about a job this router keeps (`changes`, pr-title) names it as it is.
#
# The cases whose subject is the reader's rule for a called file (`<caller> / <leaf>`, a literal
# matrix of a called file, a job-level concurrency group), a wait step's marker (CL9, with a
# .github/wait-in-place-producers.yaml that maps each waiting ci.yaml job id to the producer job
# ids it waits for) or the merge job of a called workflow (CL9b) read a scratch tree that this
# harness writes itself (called_tree), through CI_OK_WORKFLOW: this router calls no workflow file,
# waits in no place and has no such merge job. A case of a job this router has reads a copy of the
# checkout's workflow files where it changes them, and every other case reads the checkout's own.
#
# No capture records the first lost-runner form: each of the probe's three captures, F-q, records
# form 2. So form 1's cases take runner-shutdown.sh's two lines of it with job 145045733165's log,
# whose failed step's lines are made those two (stated mutations).
#
# The failure lines of the test runners that the required jobs run, and Bazel's lines of a target
# that failed (runner-shutdown.sh, "The failure markers"), are put into F-a's log and F-q's, and
# into form 1's, each in its runner's own format, as stated mutations: no captured log holds a go
# test, gotestsum, pytest or vitest failure, or a line of Bazel's. The case of three `classify`
# calls on one cache holds their writes of one file in a stand-in mv until all three have
# written, so their overlap is no matter of timing.
#
# The inventories read the checkout's workflow files through the script's own reader, sourced, and
# through `classify`: each name the reader renders, an entry of each of its matrices, and each name
# of the whole run F-i of a job this router still has, is classed as a job that a cancel ended
# before it ran, which is CL7 when the name has one limit and CL6b when it has none.
#
# Run from anywhere: .github/scripts/ci-ok-replace.test.sh
# Bazel runs it as //.github/scripts:ci_ok_replace_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fixtures=$script_dir/../../tests/ci/ci-ok-replace

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

mkdir "$work/bin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
# The stand-in GitHub, its files in $STAND_IN. It logs each call's arguments to $STAND_IN/calls and
# answers three routes as gh does: the failure annotations of a job's check run
# ($STAND_IN/annotations/<id>.json, an array as GitHub answers it, each element printed as the
# call's --jq prints it; none where no file is; a 502 where <id>.refused is); a job's log
# ($STAND_IN/logs/<id>; else <id>.answer, the HTTP answer GitHub gave in place of a log, which gh
# prints as `gh: HTTP <status>`; a 502 where <id>.refused is; else a 404); and GitHub's rate_limit,
# which gh-read.sh reads after a refusal whose answer it cannot read: every budget far from spent.
# Any other call fails, naming itself.
set -euo pipefail
printf '%s\n' "$*" >> "$STAND_IN/calls"
route='' filter='' previous=''
for argument in "${@:2}"; do
  case $previous in
    --jq) filter=$argument ;;
    -H) ;;
    *) [[ $argument == -* || -n $route ]] || route=$argument ;;
  esac
  previous=$argument
done
case $1:$route in
  api:rate_limit)
    jq -r "$filter" <<< '{"resources": {"core": {"limit": 15000, "remaining": 13927, "reset": 1796498511}, "graphql": {"limit": 5000, "remaining": 4990, "reset": 1796498511}}}'
    ;;
  api:repos/o/r/check-runs/*/annotations*)
    id=${route#repos/o/r/check-runs/}
    id=${id%%/*}
    if [ -e "$STAND_IN/annotations/$id.refused" ]; then
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    fi
    if [ -e "$STAND_IN/annotations/$id.json" ]; then
      jq -c "${filter:-.}" "$STAND_IN/annotations/$id.json"
    fi
    ;;
  api:repos/o/r/actions/jobs/*/logs)
    case " $* " in
      *" --allow-escape-sequences "*) ;;
      *)
        echo "the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway" >&2
        exit 1
        ;;
    esac
    id=${route#repos/o/r/actions/jobs/}
    id=${id%%/*}
    if [ -e "$STAND_IN/logs/$id.refused" ]; then
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    fi
    if [ -e "$STAND_IN/logs/$id" ]; then
      cat "$STAND_IN/logs/$id"
      exit 0
    fi
    if [ -e "$STAND_IN/logs/$id.answer" ]; then
      echo "gh: HTTP $(sed -n '1s|^HTTP/[0-9.]* \([0-9]*\).*|\1|p' "$STAND_IN/logs/$id.answer")" >&2
      exit 1
    fi
    echo "gh: Not Found (HTTP 404)" >&2
    exit 1
    ;;
  *)
    echo "stand-in gh: an unexpected call: gh $*" >&2
    exit 2
    ;;
esac
GH
chmod +x "$work/bin/gh"

stand_in=$work/gh
rows=$work/rows
: > "$rows"
# The tree of the checkout, which every case reads but those that name a scratch tree.
checkout_workflow=$script_dir/../workflows/ci.yaml

# fresh: a case's stand-in GitHub with no answer and no call behind it, its jobs file unwritten, and
# the checkout's workflow files as the ones it reads.
fresh() {
  rm -rf "$stand_in" "$work/jobs.json" "$work/tree"
  mkdir -p "$stand_in/annotations" "$stand_in/logs"
  : > "$stand_in/calls"
  workflow=$checkout_workflow
}

# record <id> [<jq program>]: the job object captured under that id, changed by the program where a
# case gives one (a stated mutation), on one line.
record() { jq -c "${2:-.}" "$fixtures/job-$1.json"; }

# started_for <workflow file> <job id> <end> <seconds past the limit>: the start time that puts that
# end the given number of seconds past the job's timeout-minutes in the checkout's workflow file,
# so a case that sets a run time against a limit follows a change of that limit.
started_for() {
  local minutes
  minutes=$(yq ".jobs[\"$2\"].\"timeout-minutes\"" "$script_dir/../workflows/$1")
  date -u -d "@$(($(date -u -d "$3" +%s) - minutes * 60 - $4))" +%FT%TZ
}

# jobs <job JSON>...: the case's jobs file, those job objects in that order.
jobs() { printf '%s\n' "$@" | jq -s -c . > "$work/jobs.json"; }

# run_jobs <captured jobs file> [<jq program> [<jq option>...]]: a captured jobs list as the case's
# jobs file, changed by the program where a case gives one, with the options it takes.
run_jobs() {
  local file=$1 program=${2:-.}
  shift
  [ "$#" -eq 0 ] || shift
  jq -c "$@" "$program" "$fixtures/$file" > "$work/jobs.json"
}

# serve <id> [<as id>]: GitHub answers the annotations and the log (or the log's answer) captured
# for job <id>, under the id <as id> (the same id where none is given).
serve() {
  local to=${2:-$1}
  cp "$fixtures/annotations-$1.json" "$stand_in/annotations/$to.json"
  if [ -e "$fixtures/job-$1.log" ]; then cp "$fixtures/job-$1.log" "$stand_in/logs/$to"; fi
  if [ -e "$fixtures/job-$1.log.answer" ]; then cp "$fixtures/job-$1.log.answer" "$stand_in/logs/$to.answer"; fi
}

# annotate <id> <message>...: the failure annotations GitHub answers for that job, and no other.
annotate() {
  local id=$1
  shift
  jq -n '[$ARGS.positional[] | {annotation_level: "failure", message: .}]' --args "$@" > "$stand_in/annotations/$id.json"
}

# log_lines <id> <awk program>: that job's served log, rewritten by the program (a stated mutation).
log_lines() {
  awk "$2" "$stand_in/logs/$1" > "$stand_in/logs/$1.next"
  mv "$stand_in/logs/$1.next" "$stand_in/logs/$1"
}

# run_classify <job name>: runs `classify` on the case's jobs file; sets out, err and status.
run_classify() {
  set +e
  out=$(PATH="$work/bin:$PATH" STAND_IN=$stand_in GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 \
    CI_OK_WORKFLOW=$workflow "$script_dir/ci-ok-replace.sh" classify "$work/jobs.json" "$1" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

# calls <pattern>: how many of the case's GitHub calls carried the pattern.
calls() { grep -c -F -- "$1" "$stand_in/calls" || true; }

# says <text> <words>: true when the text holds those words, false otherwise.
says() { grep -q -F -- "$2" <<<"$1" && echo true || echo false; }

# writes: how many of the case's GitHub calls were anything but a read.
writes() { grep -c -v -E '^api (--paginate repos/o/r/check-runs/[0-9]+/annotations\?per_page=100 --jq \.\[\]|--allow-escape-sequences repos/o/r/actions/jobs/[0-9]+/logs|rate_limit)' "$stand_in/calls" || true; }

# expect <job name> <row> <class>: classify classes that job on that row: its stdout is the one
# line `<job name>\t<class>`, its exit status 0, its class line names the row, and it made no
# write. The row is counted for the inventory of the table's rows.
expect() {
  local kind
  run_classify "$1"
  case $2 in
    CL2) kind=success ;;
    CL3) kind=skipped ;;
    CL7 | CL8 | CL9 | CL9b) kind=outside ;;
    *) kind=failure ;;
  esac
  check "classify prints \"$1<tab>$3\"" "$(is "$out" "$(printf '%s\t%s' "$1" "$3")")"
  check "and exits 0" "$(is "$status" 0)"
  check "its class line names $2" "$(has_line "$err" "ci-ok-replace: $1: $2 ($kind)")"
  check "it made no write" "$(is "$(writes)" 0)"
  echo "$2" >> "$rows"
}

# expect_none <job name> <why>: classify classes nothing: nothing on stdout, exit status 1, no
# class line, and the stderr says why.
expect_none() {
  run_classify "$1"
  check "classify prints nothing on stdout" "$(is "$out" "")"
  check "and exits 1" "$(is "$status" 1)"
  check "prints no class line" "$(is "$(contains "$err" '^ci-ok-replace: ')" false)"
  check "says $2" "$(says "$err" "$2")"
  check "it made no write" "$(is "$(writes)" 0)"
}

# tree: the case reads a scratch copy of the checkout's workflow files, which it changes.
tree() {
  mkdir -p "$work/tree/.github"
  cp -R "$script_dir/../workflows" "$work/tree/.github/workflows"
  workflow=$work/tree/.github/workflows/ci.yaml
}

# called_tree: the case reads a scratch tree that this harness writes itself, whose ci.yaml's jobs
# each call a workflow file of the tree, as the jobs of the router before this one did: ci-images,
# tool-fallback and tool-fallback-arm, which need ci-images; dispatch-browser, whose file's
# binaries and dashboard feed its shard and alone legs (a literal matrix each, with no `name:`),
# its multiprocess, embedder and visual jobs, and its merge job, which runs after them even where
# one failed; envoy-go-race, whose legs are a literal matrix with a `name:`; and browser-image and
# worker-image, whose build jobs hold a job-level concurrency group each. Each job has the limit
# and the steps the cases below read, and no other.
called_tree() {
  local dir=$work/tree/.github/workflows
  mkdir -p "$dir"
  workflow=$dir/ci.yaml
  cat > "$workflow" <<'YAML'
name: CI
on:
  merge_group:
jobs:
  ci-images:
    uses: ./.github/workflows/ci-job-ci-images.yaml
  tool-fallback:
    needs: ci-images
    if: ${{ !cancelled() }}
    uses: ./.github/workflows/ci-job-tool-fallback.yaml
  tool-fallback-arm:
    needs: ci-images
    if: ${{ !cancelled() }}
    uses: ./.github/workflows/ci-job-tool-fallback-arm.yaml
  dispatch-browser:
    uses: ./.github/workflows/dispatch-browser.yaml
  envoy-go-race:
    uses: ./.github/workflows/ci-job-envoy-go-race.yaml
  browser-image:
    uses: ./.github/workflows/browser-image.yaml
  worker-image:
    uses: ./.github/workflows/worker-image.yaml
YAML
  cat > "$dir/ci-job-ci-images.yaml" <<'YAML'
on:
  workflow_call:
jobs:
  ci-images:
    runs-on: ubuntu-24.04
    timeout-minutes: 25
    steps:
      - name: Copy every image the package does not hold
        run: .github/scripts/mirror-ci-images.sh
YAML
  local id limit
  for id in tool-fallback tool-fallback-arm; do
    limit=22
    [ "$id" = tool-fallback ] || limit=45
    cat > "$dir/ci-job-$id.yaml" <<YAML
on:
  workflow_call:
jobs:
  $id:
    runs-on: ubuntu-24.04
    timeout-minutes: $limit
    steps:
      - name: Refuse a draft pull request
        run: echo "a draft runs no tool fallback"
      - name: Install each tool through its fallback
        run: .github/scripts/ci-tools.sh install
YAML
  done
  cat > "$dir/dispatch-browser.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      lane:
        type: string
        default: full
jobs:
  binaries:
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - run: bun run build:binaries
  dashboard:
    runs-on: ubuntu-24.04
    timeout-minutes: 6
    steps:
      - run: bun run build:dashboard
  shard:
    needs: [binaries, dashboard]
    runs-on: ubuntu-24.04
    timeout-minutes: 56
    strategy:
      fail-fast: false
      matrix:
        shard: [1, 2, 3, 4, 5, 6]
    steps:
      - name: Run this leg's rows
        run: bun run e2e --shard=${{ matrix.shard }}/6
  alone:
    needs: [binaries, dashboard]
    if: inputs.lane == 'full'
    runs-on: ubuntu-24.04
    timeout-minutes: 18
    strategy:
      fail-fast: false
      matrix:
        project: [chromium-alone, firefox-alone, webkit-alone, chromium-bus]
    steps:
      - run: bun run e2e --project=${{ matrix.project }}
  multiprocess:
    needs: dashboard
    if: inputs.lane == 'full'
    runs-on: ubuntu-24.04
    timeout-minutes: 33
    steps:
      - run: bun run e2e:multiprocess
  embedder:
    needs: dashboard
    if: inputs.lane == 'pull-request' || inputs.lane == 'full'
    runs-on: ubuntu-24.04
    timeout-minutes: 19
    steps:
      - run: bun run e2e:embedder
  visual:
    needs: dashboard
    if: inputs.lane == 'full'
    runs-on: ubuntu-24.04
    timeout-minutes: 15
    steps:
      - run: bun run e2e:visual
  merge:
    needs: [binaries, dashboard, shard, alone, multiprocess, embedder, visual]
    if: ${{ !cancelled() }}
    runs-on: ubuntu-24.04
    timeout-minutes: 5
    steps:
      - name: Merge the legs' blob reports
        run: bun run e2e:merge
YAML
  cat > "$dir/ci-job-envoy-go-race.yaml" <<'YAML'
on:
  workflow_call:
jobs:
  envoy-go-race-legs:
    name: envoy-go-race (leg ${{ matrix.leg }})
    runs-on: ubuntu-24.04
    timeout-minutes: 105
    strategy:
      fail-fast: false
      matrix:
        leg: [1, 2, 3, 4, 5, 6]
    steps:
      - run: go test -race ./...
YAML
  for id in browser-image worker-image; do
    limit=3
    [ "$id" = browser-image ] || limit=30
    cat > "$dir/$id.yaml" <<YAML
on:
  workflow_call:
jobs:
  build:
    runs-on: ubuntu-24.04
    timeout-minutes: $limit
    concurrency:
      group: $id-\${{ github.event_name == 'pull_request' && github.event.pull_request.number || github.sha }}
      cancel-in-progress: \${{ github.event_name == 'pull_request' }}
    steps:
      - run: .github/scripts/$id.sh
  attest:
    needs: build
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - run: echo attest
YAML
  done
}

# Form 1's two lines, as the runner writes them in a log and GitHub files them as annotations
# (runner-shutdown.sh, form 1).
shutdown_lines=('The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.'
  'Process completed with exit code 143.')

# The entries of this router that play the parts of the recorded jobs, each the name a case gives
# such a job's record (a stated mutation): the tests of test / test (F-a, F-h), of tool-fallback /
# tool-fallback (F-s, F-v), of claude-envoy / claude-envoy (F-d's job 144727509829) and of
# daemon-go / daemon-go-race (leg 4) (F-c, and F-d's job 143906756850) run in entries of shard;
# those of dispatch-browser / shard (3) (F-b, F-e and F-o) in browser's alone entry; and those of
# lint / lint in lint's one entry. Each entry's name is its job's `name:` with the plan's name of
# the entry for its matrix expression, or, for lint, which has no such expression, its id and the
# entry, as the other harnesses of ci-ok name them.
tests_entry='shard (x86-64-1)'
fallback_entry='shard (x86-64-2)'
pack_entry='shard (x86-64-3)'
race_entry='shard (arm64-1)'
browser_entry='browser (alone)'
lint_entry='lint (lint)'

# F-a, job 144773559520: `test / test` of run 47251097814, cancelled from outside after its tests
# passed, in F-i, that run's whole jobs list; F-o, job 144781054449 of F-i: `dispatch-browser /
# shard (3)`, force-cancelled before it started.
fa=144773559520
fo=144781054449
fi_jobs=jobs-47251097814.json

# fi_run [<jq program>]: F-i as the case's jobs file, with the stated mutations that name its jobs
# as this router's entries: F-a is $tests_entry, F-o $browser_entry and `lint / lint`
# $lint_entry. The program changes it further.
fi_run() {
  run_jobs $fi_jobs "map(if .id == $fa then .name = \$tests elif .id == $fo then .name = \$browser
    elif .name == \"lint / lint\" then .name = \$lint else . end) | ${1:-.}" \
    --arg tests "$tests_entry" --arg browser "$browser_entry" --arg lint "$lint_entry"
}

echo "case: class: CL1 an unfinished job has no class"
# Stated mutation: F-a while it runs, as the jobs route shows a job that has not ended.
fresh
jobs "$(record $fa ".name = \"$tests_entry\" | .status = \"in_progress\" | .conclusion = null | .completed_at = null")"
serve $fa
expect_none "$tests_entry" "$tests_entry has not ended"
check "it read nothing of GitHub" "$(is "$(wc -l < "$stand_in/calls")" 0)"
echo CL1 >> "$rows"

echo "case: class: CL2 a success of F-i"
fresh
fi_run
expect "$lint_entry" CL2 success
check "it read nothing of GitHub" "$(is "$(wc -l < "$stand_in/calls")" 0)"

echo "case: class: CL3 a skipped job of F-i"
# Stated mutations: F-i's skipped ci-images, whose copy of the CI images this router's changes
# makes, named changes, and F-i's own changes, which succeeded, taken out.
fresh
fi_run 'map(select(.name != "changes") | if .name == "ci-images" then .name = "changes" else . end)'
expect changes CL3 failure

echo "case: class: a skipped job named by its unevaluated name is CL3"
# Run 47334333077 lists pr-title, which its `if:` skipped, under its whole `name:` text.
fresh
run_jobs jobs-47334333077.json
expect "github.event_name == 'workflow_dispatch' && 'pr-title (dispatch)' || github.event_name == 'schedule' && 'pr-title (schedule)' || 'pr-title'" CL3 failure

echo "case: class: CL4 a force-cancel of the whole run"
# F-e and F-o, F-o's record as $browser_entry: force-cancelled before it started, "The run was
# canceled forcefully by @github-actions[bot].".
fresh
fi_run
serve $fo
expect "$browser_entry" CL4 failure

echo "case: class: CL4 a run an account cancelled"
# F-n, the line "The run was canceled by @legion-implementer[bot]." that the controlled cancel of
# run 47563557141 filed on each of its jobs (README.md), put first in F-a's annotations and in
# place of F-o's force-cancel (stated mutations), on F-a's record as $tests_entry, which ran and
# whose log is served, and F-o's as $browser_entry, which never ran.
fresh
jobs "$(record $fa ".name = \"$tests_entry\"")" "$(record $fo ".name = \"$browser_entry\"")"
serve $fa
jq '[{annotation_level: "failure", message: "The run was canceled by @legion-implementer[bot]."}] + .' \
  "$fixtures/annotations-$fa.json" > "$stand_in/annotations/$fa.json"
annotate $fo 'The run was canceled by @legion-implementer[bot].'
expect "$tests_entry" CL4 failure
expect "$browser_entry" CL4 failure
check "having read no log" "$(is "$(calls /logs)" 0)"

echo "case: class: CL4 a superseded run's concurrency cancel"
# F-f: run 47554634390's `changes`, job 145783942678, "Canceling since a higher priority waiting
# request for ci-7292 exists", the workflow-level group of ci.yaml.
fresh
run_jobs jobs-47554634390.json
serve 145783942678
expect changes CL4 failure

echo "case: class: a job displaced by a job-level concurrency group is cancelled from outside"
# F-p was not found (README.md). This router's jobs hold no job-level group, so the case reads the
# scratch tree, whose browser-image.yaml's build job holds one. Stated mutations: F-f's record
# named `browser-image / build`, and its annotation's group made that job-level group,
# browser-image-7292.
fresh
called_tree
jobs "$(record 145783942678 '.name = "browser-image / build"')"
annotate 145783942678 'Canceling since a higher priority waiting request for browser-image-7292 exists'
expect 'browser-image / build' CL7 outside
check "it read no log of a job that never ran" "$(is "$(calls /logs)" 0)"

echo "case: class: CL5 its own limit with no cancelled step"
# F-d: job 144727509829, `claude-envoy / claude-envoy` as $pack_entry, every step success, and
# "The job has exceeded the maximum execution time of 10m0s".
fresh
jobs "$(record 144727509829 ".name = \"$pack_entry\"")"
serve 144727509829
expect "$pack_entry" CL5 failure

echo "case: class: CL5 its own limit at a cancelled step"
# F-d: job 143906756850, `daemon-go / daemon-go-race (leg 4)` as $race_entry, step 9 cancelled
# at its 75 minutes.
fresh
jobs "$(record 143906756850 ".name = \"$race_entry\"")"
serve 143906756850
expect "$race_entry" CL5 failure

echo "case: class: CL6 reads the run time to the cancelled step"
# Stated mutations: F-d's job 143906756850 as $race_entry with its "exceeded the maximum
# execution time" annotation taken out, and started so that its step 9, cancelled at 02:00:03Z,
# ends 12 s past shard's limit, as it ended 75m12s after its start, of a 75-minute limit, when
# captured.
fresh
jobs "$(record 143906756850 ".name = \"$race_entry\" | .started_at = \"$(started_for ci.yaml shard 2026-12-03T02:00:03Z 12)\"")"
jq '[.[] | select(.annotation_level == "failure" and (.message | startswith("The job has exceeded") | not))]' \
  "$fixtures/annotations-143906756850.json" > "$stand_in/annotations/143906756850.json"
expect "$race_entry" CL6 failure

echo "case: class: CL6 with no cancelled step reads the job's end"
# Stated mutation: F-d's job 144727509829 as $pack_entry with its one annotation taken out, and
# started so that it ended 94 s past shard's limit (it ended 11m34s after its start, of a
# 10-minute limit, when captured): no step cancelled.
fresh
jobs "$(record 144727509829 ".name = \"$pack_entry\" | .started_at = \"$(started_for ci.yaml shard 2026-12-04T01:17:04Z 94)\"")"
annotate 144727509829
expect "$pack_entry" CL6 failure

echo "case: class: CL6 a matrix entry cancelled at its limit"
# Stated mutations: F-b's job 143030674554, `dispatch-browser / shard (3)`, as $browser_entry,
# concluded `cancelled`, it and its one cancelled step ending at 22:44:06, started so that this
# end is browser's timeout-minutes in the checkout's ci.yaml after its start, with no annotation.
fresh
jobs "$(record 143030674554 ".name = \"$browser_entry\" | .conclusion = \"cancelled\" | .completed_at = \"2026-12-01T22:44:06Z\"
  | .started_at = \"$(started_for ci.yaml browser 2026-12-01T22:44:06Z 0)\"
  | .steps |= map(if .conclusion == \"cancelled\" then .completed_at = \"2026-12-01T22:44:06Z\" else . end)")"
annotate 143030674554
expect "$browser_entry" CL6 failure

echo "case: class: a cancelled job with no known limit is no outside cancel"
# Stated mutation: F-a named as no job of the workflow files renders.
fresh
jobs "$(record $fa '.name = "no-such-job"')"
serve $fa
expect no-such-job CL6b failure

echo "case: class: the limit of pr-title and of an entry of shard"
# Stated mutations: F-a named pr-title (ci.yaml's job), then $tests_entry, an entry of ci.yaml's
# shard, whose limit the reader gives the name of each entry, each started so that its step 74,
# the cancelled one, ending at 2026-12-04T02:55:53Z, ends at its limit, then one second before it.
fresh
serve $fa
cancelled_at=2026-12-04T02:55:53Z
jobs "$(record $fa ".name = \"pr-title\" | .started_at = \"$(started_for ci.yaml pr-title $cancelled_at 0)\"")"
expect pr-title CL6 failure
jobs "$(record $fa ".name = \"pr-title\" | .started_at = \"$(started_for ci.yaml pr-title $cancelled_at -1)\"")"
expect pr-title CL7 outside
jobs "$(record $fa ".name = \"$tests_entry\" | .started_at = \"$(started_for ci.yaml shard $cancelled_at 0)\"")"
expect "$tests_entry" CL6 failure
jobs "$(record $fa ".name = \"$tests_entry\" | .started_at = \"$(started_for ci.yaml shard $cancelled_at -1)\"")"
expect "$tests_entry" CL7 outside

# fa_record [<jq program>]: F-a's record as $tests_entry (a stated mutation), changed by the program.
fa_record() { record $fa ".name = \"$tests_entry\" | ${1:-.}"; }

echo "case: class: CL7 after its tests passed"
fresh
fi_run
serve $fa
expect "$tests_entry" CL7 outside

echo "case: class: a cancel after a Bun run that passed is outside"
# F-a as captured: its Bun summary reads `0 fail` before the cancel's own line, and its step 74 is
# the one cancelled step.
fresh
fi_run
serve $fa
expect "$tests_entry" CL7 outside
check "it read the job's annotations and its log once each" \
  "$(is "$(calls "check-runs/$fa/annotations") $(calls "actions/jobs/$fa/logs")" '1 1')"

echo "case: class: CL7 while it runs"
# Stated mutation: F-a with steps 2 to 97 `in_progress`, as the jobs route shows them while the job
# runs, the record itself ended `cancelled`.
fresh
jobs "$(fa_record '.steps |= map(if .number >= 2 and .number <= 97 then .status = "in_progress" | .conclusion = null | .completed_at = null else . end)')"
serve $fa
expect "$tests_entry" CL7 outside

echo "case: class: CL7 before it started"
# F-o's record (`started_at` equals `created_at`, `runner_name` empty, no step) as $browser_entry,
# with F-a's annotations (a stated mutation).
fresh
fi_run
cp "$fixtures/annotations-$fa.json" "$stand_in/annotations/$fo.json"
expect "$browser_entry" CL7 outside
check "it read no log of a job that never ran" "$(is "$(calls /logs)" 0)"

echo "case: class: a cancel whose cleanup crosses the limit is outside"
# Stated mutation: F-a started at 01:56:00Z, so that step 74 ends 59m53s after the start and the
# job 60m01s after it, against shard's 60 minutes (started_for gives that start from the job's
# end, 02:56:01Z, and shard's limit), as test's case set them against its 30 minutes.
fresh
jobs "$(fa_record ".started_at = \"$(started_for ci.yaml shard 2026-12-04T02:56:01Z 1)\"")"
serve $fa
expect "$tests_entry" CL7 outside

echo "case: class: a cancel after a failed step is a failure"
# Stated mutation: F-a's step 74 concluded `failure`, as F-h records a failed step.
fresh
jobs "$(fa_record '.steps |= map(if .number == 74 then .conclusion = "failure" else . end)')"
serve $fa
expect "$tests_entry" CL6c failure

# F-s, job 145045733165: a real step that wrote an `::error::` line and exited 1, its log's line 291
# the error, 292 the exit-code line, and 293 the next step's start, 12 ms later.
fs=145045733165

echo "case: class: a step that failed in the second of the cancel is before it"
# Stated mutations of F-s, job 145045733165, whose steps 2 to 4 share the second 12:45:15: it is
# named $fallback_entry and concluded `cancelled`; its step 3 `failure` and its step 4
# `cancelled`, ending in that same second; its one annotation is the cancel's own; and its log's
# lines 291 and 292, step 3's error lines, are taken out, so only the steps' order says that step
# 3 failed before the cancel.
fresh
jobs "$(record $fs ".name = \"$fallback_entry\" | .conclusion = \"cancelled\"
  | .steps |= map(if .number == 4 then .conclusion = \"cancelled\" else . end)")"
serve $fs
annotate $fs 'The operation was canceled.'
log_lines $fs 'NR != 291 && NR != 292'
expect "$fallback_entry" CL6c failure

echo "case: class: a cancel after a failing Bun summary is a failure"
# Stated mutation: F-a's log line 884 made `1 fail`, with a `(fail)` line before it.
fresh
jobs "$(fa_record)"
serve $fa
log_lines $fa 'NR == 884 { print "2026-12-04T02:55:53.0716900Z (fail) census > counts every row [0.12ms]"; print "2026-12-04T02:55:53.0716925Z  1 fail"; next } { print }'
expect "$tests_entry" CL6c failure

echo "case: class: a cancel after Bun's line of a test that failed, before its summary, is a failure"
# Stated mutation: a `(fail)` line, in the shape of F-h's (job 143634541770), after F-a's last
# `(pass)` line (879), and its lines 880 to 886, the group's end and Bun's summary, taken out: the
# cancel stopped Bun before it summed up.
fresh
jobs "$(fa_record)"
serve $fa
log_lines $fa 'NR == 879 { print; print "2026-12-04T02:55:53.0716000Z (fail) census > counts every row [0.12ms]"; next } NR >= 880 && NR <= 886 { next } { print }'
expect "$tests_entry" CL6c failure

# put_before <id> <line number> <log line>...: that job's served log with those lines put in before
# the line of that number (a stated mutation).
put_before() {
  local id=$1 at=$2
  shift 2
  printf '%s\n' "$@" > "$work/put"
  log_lines "$id" "NR == $at { while ((getline line < \"$work/put\") > 0) print line } { print }"
}

# runner_marker <what> <line>: a case of one failure line of a test runner that a required job runs,
# or of Bazel, which runs each (runner-shutdown.sh, "The failure markers"), as its runner prints it:
# F-a with that line in step 74's segment before the cancel's own line (887), in the second of the
# cancel (a stated mutation). The go test and gotestsum lines are those of the standard-quiet
# format the Go jobs run it in; Playwright's are its list reporter's, in the shape F-t's log (job
# 143039316770) holds them; Bazel's are those of its captures in tools/bazelci/testdata, with a
# label and a path of this repository's, and its ERROR line and its count of two kinds Bazel 8's
# documented forms; no captured log holds a go test, gotestsum, pytest or vitest failure, or a line
# of Bazel's.
runner_marker() {
  echo "case: class: a cancel after $1 is a failure"
  fresh
  jobs "$(fa_record)"
  serve $fa
  put_before $fa 887 "2026-12-04T02:55:53.0900000Z $2"
  expect "$tests_entry" CL6c failure
}
runner_marker "go test's line of a test that failed" '--- FAIL: TestCensus (0.02s)'
runner_marker "go test's line of a subtest that failed" '    --- FAIL: TestCensus/counts_every_row (0.01s)'
runner_marker "gotestsum's summary of a test that failed" '=== FAIL: internal/census TestCensus (0.02s)'
runner_marker "go test's line of a package that failed" $'FAIL\tgithub.com/sjawhar/legion/daemon/internal/census\t0.123s'
runner_marker "gotestsum's last line with a failure" 'DONE 812 tests, 1 failure in 41.236s'
runner_marker "Playwright's line of a test that failed" '  ✘     1 [chromium] › e2e/census.e2e.ts:12:3 › counts every row (1.2s)'
runner_marker "Playwright's summary with a test that failed" '  1 failed'
runner_marker "pytest's summary with a test that failed" '============ 1 failed, 2 passed in 0.12s ============'
runner_marker "vitest's summary of its tests with one that failed" '      Tests  1 failed | 2 passed (3)'
runner_marker "vitest's summary of its files with one that failed" ' Test Files  1 failed | 2 passed (3)'
runner_marker "gotestsum's ANSI-colored summary of a test that failed" \
  $'=== \e[31mFAIL\e[0m: internal/dispatch/docs TestADocumentReadWeighsAboutTheHeapItHolds (8.02s)'
runner_marker "Bun's ANSI-colored failing summary" $'\e[0m\e[31m 1 fail\e[0m'
runner_marker "Playwright's ANSI-colored failing test line" \
  $'  \e[31m✘\e[39m  \e[2m1 \e[22m\e[31m[chromium] › e2e/census.e2e.ts:12:3 › counts every row\e[39m (1.2s)'
runner_marker "pytest's ANSI-colored failing summary" \
  $'\e[31m=== \e[0m\e[31m\e[1m1 failed\e[0m, 3 passed in 2.10s\e[31m ===\e[0m'
runner_marker "vitest's ANSI-colored failing summary" \
  $'\e[2m      Tests \e[22m \e[1m\e[31m1 failed\e[39m\e[22m | 3 passed (4)'
# Bazel's lines, as tools/bazelci/testdata/bazel/failure/bep.json and timeout/bep.json hold them.
bazel_log=/home/runner/.cache/bazel/_bazel_runner/3f0c/execroot/_main/bazel-out/k8-fastbuild/testlogs/.github/scripts/ci_ok_test
runner_marker "Bazel's line of a test that failed" "FAIL: //.github/scripts:ci_ok_test (Exit 1) (see $bazel_log/test.log)"
runner_marker "Bazel's line of a test its timeout ended" 'TIMEOUT: //.github/scripts:ci_ok_test (Summary)'
runner_marker "Bazel's summary of a target that failed" \
  '//.github/scripts:ci_ok_test                                          FAILED in 12.3s'
runner_marker "Bazel's summary of a target its timeout ended" \
  '//.github/scripts:ci_ok_test                                          TIMEOUT in 300.1s'
runner_marker "Bazel's summary of a target of another repository that failed" \
  '@ext//:ext_test                                                          FAILED in 0.3s'
runner_marker "Bazel's count of one test that failed" 'Executed 1 out of 1 test: 1 fails locally.'
runner_marker "Bazel's count of tests that passed and failed" 'Executed 12 out of 40 tests: 38 tests pass and 2 fail locally.'
runner_marker "Bazel's error line of a target that failed to build" \
  'ERROR: /home/runner/work/legion/legion/packages/daemon/internal/census/BUILD.bazel:14:8: GoCompilePkg packages/daemon/internal/census/census.a failed: (Exit 1): builder failed: error executing GoCompilePkg command'
runner_marker "Bazel's ANSI-colored line of a test that failed" \
  $'\e[31m\e[1mFAIL: \e[0m//.github/scripts:ci_ok_test (Exit 1) (see '"$bazel_log"$'/test.log)'
runner_marker "Bazel's ANSI-colored summary of a target that failed" \
  $'//.github/scripts:ci_ok_test                                          \e[0m\e[31m\e[1mFAILED\e[0m in 12.3s'
runner_marker "Bazel's ANSI-colored error line" \
  $'\e[31m\e[1mERROR: \e[0mBuild did NOT complete successfully'

# runner_near_miss <runner> <line>...: a case of lines of that runner that are no failure marker:
# a count of 0, a pass, or a test name that holds the runner's word of a failure. F-a with those
# lines in step 74's segment before the cancel's own line (a stated mutation) stays outside, so a
# pattern wider than the runner's own format fails the case.
runner_near_miss() {
  local lines=("${@:2}")
  echo "case: class: a cancel after $1's lines of no failure is outside"
  fresh
  jobs "$(fa_record)"
  serve $fa
  put_before $fa 887 "${lines[@]/#/2026-12-04T02:55:53.0900000Z }"
  expect "$tests_entry" CL7 outside
}
runner_near_miss 'go test and gotestsum' '--- PASS: TestAFAILLineIsAFailure (0.00s)' '=== RUN   TestFAIL' \
  $'ok  \tgithub.com/sjawhar/legion/daemon/internal/census\t0.123s' 'DONE 812 tests in 41.236s' 'DONE 812 tests, 0 failures in 41.236s'
runner_near_miss Bun ' 0 fail' '(pass) run_verdict > reads FAIL for a run that failed a check [5.12ms]' \
  '(pass) census > prints (fail) for each row that failed [0.10ms]'
runner_near_miss Playwright '  0 failed' '  2173 passed (12.2m)' \
  '  ✓     1 [chromium] › e2e/census.e2e.ts:12:3 › a row marked ✘ counts as failed (1.2s)'
runner_near_miss pytest '============ 0 failed, 2 passed in 0.12s ============' '============ 2 passed, 1 xfailed in 0.12s ============'
runner_near_miss vitest '      Tests  0 failed | 2 passed (2)' ' Test Files  3 passed (3)'
# Bazel's lines of tests that passed, the first try of one that passed on its second and the lines
# of that pass (tools/bazelci/testdata/bazel/flaky/bep.json), its passing counts
# (tools/bazelci/testdata/bazel/cold/bep.json and disk-hit/bep.json), and labels that hold FAIL.
runner_near_miss Bazel '//.github/scripts:ci_ok_test                                          PASSED in 12.3s' \
  '//tools/bazelci/testdata:fail_test                                     (cached) PASSED in 0.2s' \
  '//tools/bazelci/testdata:FAILED_test                                            PASSED in 0.2s' \
  "FAIL: //.github/scripts:ci_ok_test (Exit 1) (see $bazel_log/test_attempts/attempt_1.log)" \
  'FLAKY: //.github/scripts:ci_ok_test (Summary)' \
  '//.github/scripts:ci_ok_test                                          FLAKY, failed in 1 out of 2 in 12.3s' \
  'Executed 1 out of 1 test: 1 test passes.' 'Executed 3 out of 3 tests: 3 tests pass.' \
  'Executed 0 out of 3 tests: 3 tests pass.' 'INFO: Build completed successfully, 6 total actions' \
  '(pass) bazel census > reads FAIL: //:x and ERROR: lines of a run [0.10ms]'

echo "case: class: a cancel after an error line in the interrupted step is a failure"
# Stated mutation: an exit-code line in step 74's segment, before the cancel's own line (887).
fresh
jobs "$(fa_record)"
serve $fa
log_lines $fa 'NR == 887 { print "2026-12-04T02:55:53.0980000Z ##[error]Process completed with exit code 1." } { print }'
expect "$tests_entry" CL6c failure

echo "case: class: a cancel after a continue-on-error step that logged an error is a failure"
# Stated mutation: step 14, "Test the semantic line-break checker", which concluded `success`, ends
# its segment with an exit-code line, as a continue-on-error step's does (F-v, whose log in
# tests/ci/ci-ok-replace ends its failed jj install so), and step 74 after it is cancelled.
fresh
jobs "$(fa_record)"
serve $fa
log_lines $fa 'NR == 673 { print "2026-12-04T02:55:47.0950000Z ##[error]Process completed with exit code 1." } { print }'
expect "$tests_entry" CL6c failure

echo "case: class: the lines of the three lost-runner forms are no failure marker"
# Stated mutation: form 1's two lines, and form 3's, in step 74's segment before the cancel's own.
fresh
jobs "$(fa_record)"
serve $fa
log_lines $fa "NR == 887 { print \"2026-12-04T02:55:53.0981000Z ##[error]${shutdown_lines[0]}\"; print \"2026-12-04T02:55:53.0981500Z ##[error]${shutdown_lines[1]}\"; print \"2026-12-04T02:55:53.0982000Z ##[error]The hosted runner lost communication with the server. Anything in your workflow that terminates the runner process, starves it for CPU/Memory, or blocks its network access can cause this error.\" } { print }"
expect "$tests_entry" CL7 outside

echo "case: class: a cleanup step that failed after the cancel is no failure"
# Stated mutation: F-a's step 95, "Keep the bun test reports", which started after step 74 ended,
# concluded `failure`.
fresh
jobs "$(fa_record '.steps |= map(if .number == 95 then .conclusion = "failure" else . end)')"
serve $fa
expect "$tests_entry" CL7 outside

echo "case: class: a cancelled job whose log answers 404 is a failure"
# Stated mutation: F-a's log answered with F-c's 404. A job that ran and has no log shows nothing of
# what it did before the cancel, so no failure of it can be ruled out.
fresh
jobs "$(fa_record)"
cp "$fixtures/annotations-$fa.json" "$stand_in/annotations/$fa.json"
cp "$fixtures/job-140956701409.log.answer" "$stand_in/logs/$fa.answer"
expect "$tests_entry" CL6c failure

echo "case: class: a cancelled job whose log is empty is a failure"
# Stated mutations: F-a with its step 74 concluded `success`, so that no step concluded `cancelled`,
# as F-d's job 144727509829 records a cancel after steps that all succeeded. With its log as
# captured it is outside; with its log answered empty, a job that ran shows nothing of what it did
# before the cancel, as with a 404.
fresh
jobs "$(fa_record '.steps |= map(if .number == 74 then .conclusion = "success" else . end)')"
serve $fa
expect "$tests_entry" CL7 outside
: > "$stand_in/logs/$fa"
expect "$tests_entry" CL6c failure

echo "case: class: a cancelled job whose log holds no cancel line of its cancelled step is a failure"
# Stated mutation: F-a's log with its line 887, `##[error]The operation was canceled.` in the
# seconds of its cancelled step 74, taken out, and the lines after it too, as a log cut short there
# would end: else the error lines its ci-ok report step wrote after the cancel would stand before
# no cancel line and be markers of their own. What is left holds no marker, its last lines Bun's
# summary of a run that passed; a log without the cancel line of its cancelled step shows no proof
# that nothing failed.
fresh
jobs "$(fa_record)"
serve $fa
log_lines $fa 'NR < 887'
check "the cut log ends on the Bun run's last line" \
  "$(is "$(tail -n 1 "$stand_in/logs/$fa")" '2026-12-04T02:55:53.0717422Z Ran 173 tests across 7 files. [5.93s]')"
expect "$tests_entry" CL6c failure

echo "case: class: a cancel line outside the seconds of the cancelled step is no cancel line of it"
# Stated mutation: the time of F-a's line 887 made 02:55:55, past the end of step 74 (02:55:53).
fresh
jobs "$(fa_record)"
serve $fa
log_lines $fa 'NR == 887 { print "2026-12-04T02:55:55.0982303Z" substr($0, 29); next } { print }'
check "the cancel line keeps its text" "$(is "$(sed -n '887p' "$stand_in/logs/$fa")" '2026-12-04T02:55:55.0982303Z ##[error]The operation was canceled.')"
expect "$tests_entry" CL6c failure

echo "case: class: an earlier step's cancel line does not hide a genuine failure before the cancelled step's cancel"
# Stated mutation: an earlier step prints `##[error]The operation was canceled.` at 02:55:45Z
# (outside step 74's seconds 02:55:47Z..02:55:53Z), then step 74 prints a Bun failure and exit 1
# before its own cancel line (887). Stopping marker reads on the first cancel line anywhere in the
# log hides step 74's genuine failure while step 74's own cancel line still satisfies `.cancel`.
fresh
jobs "$(fa_record)"
serve $fa
log_lines $fa 'NR == 650 { print "2026-12-04T02:55:45.1000000Z ##[error]The operation was canceled." } NR == 887 { print "2026-12-04T02:55:53.0900000Z (fail) census > real failure [0.12ms]"; print "2026-12-04T02:55:53.0950000Z ##[error]Process completed with exit code 1." } { print }'
expect "$tests_entry" CL6c failure

marker_of() { printf 'cancelled from outside, upstream: %s' "$1"; }

echo "case: class: a form-1 shutdown whose later step starts in the same second is a failure"
# Stated mutations of F-s: it is named $fallback_entry; its annotations are form 1's two lines; and
# its failed step's lines 291 and 292 are those two lines. Its log goes on as captured: the next
# step starts at line 293, in the second of the exit-143 line, so that line may be an earlier
# step's own, and runner-shutdown.sh reads no lost runner.
fresh
jobs "$(record $fs ".name = \"$fallback_entry\"")"
serve $fs
annotate $fs "${shutdown_lines[@]}"
log_lines $fs "NR == 291 { print substr(\$0, 1, 29) \"##[error]${shutdown_lines[0]}\"; next } NR == 292 { print substr(\$0, 1, 29) \"##[error]${shutdown_lines[1]}\"; next } { print }"
expect "$fallback_entry" CL10 failure

# form1_killed [<log line>]: F-s as the case "CL8 form 1 with both lines in the killed step is
# outside" states it. When given a line, put it into the killed step 3 before form 1's two lines,
# at the time of line 291 (a stated mutation).
form1_killed() {
  fresh
  jobs "$(record $fs ".name = \"$fallback_entry\"
    | .steps |= map(if .number > 3 and .name != \"Complete job\" then .conclusion = \"skipped\" else . end)")"
  serve $fs
  annotate $fs "${shutdown_lines[@]}"
  log_lines $fs "NR == 291 { ${1+print substr(\$0, 1, 29) \"$1\"; }print substr(\$0, 1, 29) \"##[error]${shutdown_lines[0]}\"; next } NR == 292 { print substr(\$0, 1, 29) \"##[error]${shutdown_lines[1]}\"; next } NR >= 293 && NR <= 329 { next } { print }"
}

echo "case: class: CL8 form 1 with both lines in the killed step is outside"
# The same, with the stated mutations of a shutdown that leaves the steps after it undone, as F-q
# records one: steps 4 to 8 and the post step 16 `skipped`, "Complete job" as recorded, and in the
# log their lines, 293 to 329, taken out, the job's last line (330, "Cleaning up orphan processes")
# kept. Every line keeps its captured time.
form1_killed
expect "$fallback_entry" CL8 outside

echo "case: class: a form-1 log read refused at every attempt is no class"
touch "$stand_in/logs/$fs.refused"
: > "$stand_in/calls"
expect_none "$fallback_entry" "GitHub refused the log of job $fs at every attempt"
check "having read the log three times" "$(is "$(calls "actions/jobs/$fs/logs")" 3)"

echo "case: class: a form-1 shutdown after another step failed is a failure"
# Stated mutations of F-s: steps 2 and 3 concluded `failure`; the annotations are form 1's two and
# an error that names no exit code; step 2's lines end on that error, and step 3's lines 291 and 292
# are form 1's two lines. Steps 2 and 3 end in the same second, 12:45:15, as GitHub recorded them.
fresh
jobs "$(record $fs ".name = \"$fallback_entry\" | .steps |= map(if .number == 2 then .conclusion = \"failure\" else . end)")"
serve $fs
annotate $fs 'No files were found with the provided path: dist/. No artifacts will be uploaded.' "${shutdown_lines[@]}"
log_lines $fs "NR == 275 { print \"2026-12-04T12:45:15.3700000Z ##[error]No files were found with the provided path: dist/. No artifacts will be uploaded.\" } NR == 291 { print substr(\$0, 1, 29) \"##[error]${shutdown_lines[0]}\"; next } NR == 292 { print substr(\$0, 1, 29) \"##[error]${shutdown_lines[1]}\"; next } { print }"
expect "$fallback_entry" CL10 failure

echo "case: class: a form-1 shutdown after another step failed in an earlier second is a failure"
# The same, with step 2 ending a second before step 3 starts (a stated mutation of its
# completed_at), so no second of it is step 3's.
fresh
jobs "$(record $fs ".name = \"$fallback_entry\" | .steps |= map(if .number == 2 then .conclusion = \"failure\" | .completed_at = \"2026-12-04T12:45:14Z\" else . end)")"
serve $fs
annotate $fs 'No files were found with the provided path: dist/. No artifacts will be uploaded.' "${shutdown_lines[@]}"
log_lines $fs "NR == 275 { print \"2026-12-04T12:45:14.5000000Z ##[error]No files were found with the provided path: dist/. No artifacts will be uploaded.\" } NR == 291 { print substr(\$0, 1, 29) \"##[error]${shutdown_lines[0]}\"; next } NR == 292 { print substr(\$0, 1, 29) \"##[error]${shutdown_lines[1]}\"; next } { print }"
expect "$fallback_entry" CL10 failure

echo "case: class: CL8 form 1 after a step allowed to fail is outside"
# F-v, job 131016374047, `tool-fallback / tool-fallback`, whose continue-on-error steps failed on
# purpose and concluded `success`. Stated mutations: it is named $fallback_entry; it and its last
# run step, 99, concluded `failure`; form 1's two annotations added to its 50; form 1's two lines
# end that step's segment.
fresh
jobs "$(record 131016374047 ".name = \"$fallback_entry\" | .conclusion = \"failure\" | .steps |= map(if .number == 99 then .conclusion = \"failure\" else . end)")"
serve 131016374047
jq --arg shutdown "${shutdown_lines[0]}" --arg exit "${shutdown_lines[1]}" \
  '. + [{annotation_level: "failure", message: $shutdown}, {annotation_level: "failure", message: $exit}]' \
  "$fixtures/annotations-131016374047.json" > "$stand_in/annotations/131016374047.json"
last_line=$(grep -n -m 1 -F 'tool-fallback ended success on a pull_request run' "$fixtures/job-131016374047.log" | cut -d: -f1 || true)
check "the stated mutation found the step's last line" "$(is "$([ -n "$last_line" ] && echo found)" found)"
log_lines 131016374047 "NR == $last_line { print; print \"2026-11-12T06:35:04.2600000Z ##[error]${shutdown_lines[0]}\"; print \"2026-11-12T06:35:04.2601000Z ##[error]${shutdown_lines[1]}\"; next } { print }"
expect "$fallback_entry" CL8 outside

# fb_run: F-t's jobs list, run 46755306161, as the case's jobs file, F-b in it, job 143030674554
# (`dispatch-browser / shard (3)`), named $browser_entry (a stated mutation).
fb_run() { run_jobs jobs-46755306161.json "map(if .id == 143030674554 then .name = \$b else . end)" --arg b "$browser_entry"; }

echo "case: class: CL8 form 2"
# F-b, job 143030674554 of run 46755306161 (F-t's jobs list), as GitHub recorded it, named
# $browser_entry.
fresh
fb_run
serve 143030674554
expect "$browser_entry" CL8 outside
check "having read its log" "$(is "$(calls 'actions/jobs/143030674554/logs')" 1)"

echo "case: class: CL8 form 2 with one step failure is a failure"
# Stated mutation: F-b's step 2, "Initialize containers", concluded `failure`.
fresh
jobs "$(record 143030674554 ".name = \"$browser_entry\" | .steps |= map(if .number == 2 then .conclusion = \"failure\" else . end)")"
serve 143030674554
expect "$browser_entry" CL10 failure

echo "case: class: CL8 form 2 with a log that holds no shutdown line is a failure"
# Stated mutation: the shutdown line taken out of F-b's log.
fresh
fb_run
serve 143030674554
log_lines 143030674554 '!/The runner has received a shutdown signal/'
expect "$browser_entry" CL10 failure

echo "case: class: an unread log is no class"
# F-b, its log refused at every attempt.
fresh
fb_run
serve 143030674554
touch "$stand_in/logs/143030674554.refused"
expect_none "$browser_entry" 'GitHub refused the log of job 143030674554 at every attempt'

# fq_served: the case's jobs file and GitHub's answers are F-q's, as the cases below serve them.
fq_served() {
  fresh
  jobs "$(jq -c . "$fixtures/f-q-job-145804728034.json")"
  cp "$fixtures/f-q-annotations-145804728034.json" "$stand_in/annotations/145804728034.json"
  cp "$fixtures/f-q-job-145804728034.log" "$stand_in/logs/145804728034"
}

echo "case: class: CL8 form 2 of the probe's capture F-q"
# F-q as corrected, job 145804728034 of run 47561861623: the runner the probe ended on a hosted
# runner, its step 3 `cancelled`, the step after it `skipped`, the cancel's own line its one
# annotation, and its log's shutdown line. The shared cache starts empty, so the real classifier
# and reader must read the log through gh-read.sh's gh_read.
fq_served
cold=$work/cold-cache
rm -rf "$cold"
mkdir "$cold"
RUNNER_SHUTDOWN_CACHE=$cold expect probe CL8 outside
check "the stand-in served the log read exactly once" "$(is "$(calls 'actions/jobs/145804728034/logs')" 1)"
check "and the cache holds the log as GitHub served it" \
  "$(cmp -s "$cold/145804728034.log" "$fixtures/f-q-job-145804728034.log" && echo true || echo false)"

echo "case: class: a form-2 lost runner after a failing Bun summary is a failure"
# Stated mutation: a Bun summary ` 1 fail` in F-q's step 3 before its shutdown line (194): a test
# that failed before the runner was lost failed of itself.
fq_served
put_before 145804728034 194 '2026-12-05T20:04:51.7400000Z  1 fail'
expect probe CL10 failure

echo "case: class: a form-2 lost runner with a failing Bun summary after its shutdown line is outside"
# Stated mutation: the same summary after the shutdown line, before the cancel's own (195). A
# shutdown can end a test and make it print a failure, so neither form reads a marker after it.
fq_served
put_before 145804728034 195 '2026-12-05T20:04:52.0000000Z  1 fail'
expect probe CL8 outside

echo "case: class: a form-2 lost runner after Bazel's line of a test that failed is a failure"
# Stated mutation: Bazel's FAIL line of a test in F-q's step 3 before its shutdown line (194).
fq_served
put_before 145804728034 194 "2026-12-05T20:04:51.7400000Z FAIL: //.github/scripts:ci_ok_test (Exit 1) (see $bazel_log/test.log)"
expect probe CL10 failure

echo "case: class: a form-1 lost runner after a failing Bun summary in the killed step is a failure"
form1_killed ' 1 fail'
expect "$fallback_entry" CL10 failure
# The same with a Bun summary of no failure is the shutdown it was (a control).
form1_killed ' 0 fail'
expect "$fallback_entry" CL8 outside

echo "case: class: a form-1 lost runner after Bazel's summary of a target that failed in the killed step is a failure"
form1_killed '//.github/scripts:ci_ok_test                                          FAILED in 12.3s'
expect "$fallback_entry" CL10 failure
# The same with Bazel's passing count is the shutdown it was (a control).
form1_killed 'Executed 3 out of 3 tests: 3 tests pass.'
expect "$fallback_entry" CL8 outside

echo "case: class: a form-2 lost runner after an ANSI-colored gotestsum failure is a failure"
# Live GitHub Actions gotestsum output (job 146248583355, envoy-go) wraps FAIL in ANSI SGR color.
fq_served
put_before 145804728034 194 $'2026-12-05T20:04:51.7400000Z === \e[31mFAIL\e[0m: internal/dispatch/docs TestADocumentReadWeighsAboutTheHeapItHolds (8.02s)'
expect probe CL10 failure

echo "case: class: a form-1 lost runner after an ANSI-colored gotestsum failure in the killed step is a failure"
form1_killed $'=== \e[31mFAIL\e[0m: internal/dispatch/docs TestADocumentReadWeighsAboutTheHeapItHolds (8.02s)'
expect "$fallback_entry" CL10 failure

echo "case: class: CL8 form 3"
# F-c, job 140956701409, `daemon-go / daemon-go-race (leg 4)` as $race_entry, as GitHub recorded
# it: no step listed, the lost-communication annotation alone, and a log that answers 404.
fresh
jobs "$(record 140956701409 ".name = \"$race_entry\"")"
serve 140956701409
expect "$race_entry" CL8 outside
check "having read no log" "$(is "$(calls /logs)" 0)"

set_up='{"number": 1, "name": "Set up job", "status": "completed", "conclusion": "success", "started_at": "2026-11-28T11:01:26Z", "completed_at": "2026-11-28T11:01:28Z"}'

echo "case: class: CL8 form 3 with one unfinished step"
# Stated mutation: F-c's record lists the step the runner was lost in, `in_progress` with no
# conclusion.
fresh
jobs "$(record 140956701409 ".name = \"$race_entry\" | .steps = [$set_up, {number: 2, name: \"Run go test -race\", status: \"in_progress\", conclusion: null, started_at: \"2026-11-28T11:01:28Z\", completed_at: null}]")"
serve 140956701409
expect "$race_entry" CL8 outside

echo "case: class: CL8 form 3 with one failed step is a failure"
# Stated mutation: F-c's record lists one step that concluded `failure`.
fresh
jobs "$(record 140956701409 ".name = \"$race_entry\" | .steps = [$set_up, {number: 2, name: \"Run go test -race\", status: \"completed\", conclusion: \"failure\", started_at: \"2026-11-28T11:01:28Z\", completed_at: \"2026-11-28T11:46:20Z\"}]")"
serve 140956701409
expect "$race_entry" CL10 failure

echo "case: class: CL8 form 3 with empty steps and another annotation is a failure"
# Stated mutation: F-c's empty steps kept, its annotation made "The operation was canceled.".
fresh
jobs "$(record 140956701409 ".name = \"$race_entry\"")"
serve 140956701409
annotate 140956701409 'The operation was canceled.'
expect "$race_entry" CL10 failure

echo "case: class: CL10 a test failure"
# F-h, job 143634541770, `test / test` of merge-group run 46929397036, as $tests_entry: its step
# 92 failed.
fresh
jobs "$(record 143634541770 ".name = \"$tests_entry\"")"
serve 143634541770
expect "$tests_entry" CL10 failure

# The marker cases, which read the scratch tree (called_tree): this router waits in no place, so the
# names of the router before it stand. Their jobs file is F-s's run, 47334333077, in which F-s's job
# is the consumer, named `tool-fallback / tool-fallback` (as jobs-46040426159-p1.json of
# testdata/go-cpu names it), its failed step 3 named as the wait step of the scratch tree's
# ci-job-tool-fallback.yaml, whose job waits for `ci-images`, and line 291 of its log and its
# annotation the marker; and F-a's record and annotations are the producer, named `ci-images /
# ci-images`, of run 47334333077. A map file lists `ci-images` for `tool-fallback`.
wait_step='Wait for the output of the job this one waits for'

# fallback_tree <words> <map>: the scratch tree, its tool-fallback job beginning with a wait step
# whose `run:` names the words, and its producers map the map (none where it is empty).
fallback_tree() {
  called_tree
  WAIT_STEP=$wait_step WORDS=$1 yq -i '.jobs["tool-fallback"].steps = [{"name": strenv(WAIT_STEP), "run": ".github/scripts/wait-in-place.sh " + strenv(WORDS)}] + .jobs["tool-fallback"].steps' \
    "$work/tree/.github/workflows/ci-job-tool-fallback.yaml"
  if [ -n "$2" ]; then printf '%s\n' "$2" > "$work/tree/.github/wait-in-place-producers.yaml"; fi
}

# marker_case <consumer name> <producer name> <producer JSON> [<consumer jq program>]: the jobs file
# of run 47334333077 with F-s as the consumer and the producer added; F-s's annotations and its log
# line 291 the marker naming the producer; the producer's own answers are the case's.
marker_case() {
  run_jobs jobs-47334333077.json "map(if .id == $fs then .name = \$consumer | .steps |= map(if .number == 3 then .name = \$step else . end) | ${4:-.} else . end) + [\$producer]" \
    --arg consumer "$1" --arg step "$wait_step" --argjson producer "$3"
  serve $fs
  annotate $fs 'Process completed with exit code 1.' "$(marker_of "$2")"
  log_lines $fs "NR == 291 { print substr(\$0, 1, 29) \"##[error]$(marker_of "$2")\"; next } { print }"
}

producer=$(record $fa '.name = "ci-images / ci-images" | .run_id = 47334333077')

echo "case: class: CL9 a marker of the failed step"
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$producer"
serve $fa
expect 'tool-fallback / tool-fallback' CL9 outside

echo "case: class: a marker of another step than the failed one is a failure"
# Stated mutation: a copy of line 293, the next step's start, between line 291 and line 292.
log_lines $fs '{ lines[NR] = $0 } END { for (n = 1; n <= NR; n++) { print lines[n]; if (n == 291) print lines[293] } }'
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a marker naming a producer of another run is a failure"
# F-a's record kept with its own run_id 47251097814.
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$(record $fa '.name = "ci-images / ci-images"')"
serve $fa
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a marker with no exit-code line after it is a failure"
# Stated mutation: line 292 taken out.
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$producer"
serve $fa
log_lines $fs 'NR != 292'
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a consumer whose log answers 404 is a failure"
# Stated mutation: F-c's 404 as the consumer's log's answer.
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$producer"
serve $fa
rm "$stand_in/logs/$fs"
cp "$fixtures/job-140956701409.log.answer" "$stand_in/logs/$fs.answer"
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a consumer whose log read is refused at every attempt is no class"
touch "$stand_in/logs/$fs.refused"
: > "$stand_in/calls"
expect_none 'tool-fallback / tool-fallback' "GitHub refused the log of job $fs at every attempt"

echo "case: class: a marker naming a producer that succeeded is a failure"
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$(jq -c '.conclusion = "success"' <<<"$producer")"
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a marker naming a producer that failed is a failure"
# F-h's failed record as the producer, named `ci-images / ci-images` of run 47334333077.
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$(record 143634541770 '.name = "ci-images / ci-images" | .run_id = 47334333077')"
serve 143634541770
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a marker naming a producer not in the jobs file is a failure"
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$producer"
jq -c 'map(select(.name != "ci-images / ci-images"))' "$work/jobs.json" > "$work/jobs.next"
mv "$work/jobs.next" "$work/jobs.json"
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a consumer with an earlier failed step is a failure"
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$producer" '.steps |= map(if .number == 2 then .conclusion = "failure" else . end)'
serve $fa
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a consumer with a second failure annotation is a failure"
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$producer"
serve $fa
annotate $fs 'Process completed with exit code 1.' "$(marker_of 'ci-images / ci-images')" 'No files were found with the provided path: dist/. No artifacts will be uploaded.'
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a fallback whose map does not list ci-images is a failure"
fresh
fallback_tree ci-images 'tool-fallback-arm: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$producer"
serve $fa
expect 'tool-fallback / tool-fallback' CL10 failure
# The same with no map file at all.
fresh
fallback_tree ci-images ''
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$producer"
serve $fa
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a failed step that names a lost sibling the map does not list is a failure"
# The wait step names `ci-images` and the sibling `tool-fallback-arm`, F-a's record is that sibling,
# cancelled from outside, and the map lists `ci-images` alone.
fresh
fallback_tree 'ci-images tool-fallback-arm' 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'tool-fallback-arm / tool-fallback-arm' \
  "$(record $fa '.name = "tool-fallback-arm / tool-fallback-arm" | .run_id = 47334333077')"
serve $fa
expect 'tool-fallback / tool-fallback' CL10 failure

echo "case: class: a fallback cancelled in an always() step after its wait wrote the marker is outside"
# Stated mutations: the consumer concluded `cancelled`, its later step 8 `cancelled`, and F-a's
# "The operation was canceled." added to its annotations.
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$producer" \
  '.conclusion = "cancelled" | .steps |= map(if .number == 8 then .conclusion = "cancelled" else . end)'
serve $fa
annotate $fs 'Process completed with exit code 1.' "$(marker_of 'ci-images / ci-images')" 'The operation was canceled.'
expect 'tool-fallback / tool-fallback' CL9 outside

echo "case: class: a fallback cancelled after another step failed is a failure"
# The same, with its step 2 concluded `failure` before the wait.
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
marker_case 'tool-fallback / tool-fallback' 'ci-images / ci-images' "$producer" \
  '.conclusion = "cancelled" | .steps |= map(if .number == 8 then .conclusion = "cancelled" elif .number == 2 then .conclusion = "failure" else . end)'
serve $fa
annotate $fs 'Process completed with exit code 1.' "$(marker_of 'ci-images / ci-images')" 'The operation was canceled.'
expect 'tool-fallback / tool-fallback' CL6c failure

# browser_tree: the scratch tree, its dispatch-browser.yaml shard job beginning with a wait step
# whose `run:` names `binaries` and `dashboard`, the producers of the same file it waits for.
browser_tree() {
  called_tree
  WAIT_STEP=$wait_step yq -i '.jobs.shard.steps = [{"name": strenv(WAIT_STEP), "run": ".github/scripts/wait-in-place.sh binaries dashboard"}] + .jobs.shard.steps' \
    "$work/tree/.github/workflows/dispatch-browser.yaml"
}

echo "case: class: CL9 a shard naming its lost dashboard"
# F-s's record, annotations and log as `dispatch-browser / shard (1)`, its marker naming
# `dispatch-browser / dashboard`, which is F-a's record; no map is read for a producer of the same
# caller.
fresh
browser_tree
marker_case 'dispatch-browser / shard (1)' 'dispatch-browser / dashboard' \
  "$(record $fa '.name = "dispatch-browser / dashboard" | .run_id = 47334333077')"
serve $fa
expect 'dispatch-browser / shard (1)' CL9 outside

echo "case: class: a shard naming a lost sibling leg it does not wait for is a failure"
# The marker names `dispatch-browser / shard (2)`, F-a's record, a CL7 leaf.
fresh
browser_tree
marker_case 'dispatch-browser / shard (1)' 'dispatch-browser / shard (2)' \
  "$(record $fa '.name = "dispatch-browser / shard (2)" | .run_id = 47334333077')"
serve $fa
expect 'dispatch-browser / shard (1)' CL10 failure

# The merge job's cases, which read the scratch tree: this router has no called workflow's merge
# job (spec v26 decides CL9b's counterpart on browser-report), so the names of the router before it
# stand. F-t: run 46755306161, whose shard (3) lost its runner (F-b) while every other leg of
# dispatch-browser succeeded, and whose `dispatch-browser / merge` (job 143039316770) ended
# `failure`, its steps 10 and 14 failed on lines that name that lost leg.
ft=143039316770
merge_case() {
  fresh
  called_tree
  run_jobs jobs-46755306161.json "${1:-.}"
  serve 143030674554
  serve $ft
}

echo "case: class: CL9b the merge job after a lost shard is outside"
merge_case
expect 'dispatch-browser / merge' CL9b outside

echo "case: class: a merge job after a lost dashboard is outside"
# Stated mutations of F-t's run: `dispatch-browser / dashboard` is F-b's record, its answers served
# under the dashboard's id; every leg that needs it is `skipped`; the merge job's steps 8, 10 and
# 14 concluded `failure`, step 8's segment ends on the merge step's line and an exit-code line, and
# the lines of steps 10 and 14 are reading one's and the verdict's for a lost dashboard.
merge_case "map(if .name == \"dispatch-browser / dashboard\" then $(record 143030674554 '.id = 143029640744 | .name = "dispatch-browser / dashboard"')
  elif (.name | test(\"^dispatch-browser / (shard|alone|multiprocess|embedder|visual)\")) then .conclusion = \"skipped\" | .steps = []
  elif .id == $ft then .steps |= map(if .number == 8 then .conclusion = \"failure\" else . end) else . end)"
serve 143030674554 143029640744
annotate $ft 'dispatch-browser ended failure, but changes selected it (needs.changes.outputs.dispatch_browser is true); a selected job must succeed, and this one failed: its log says what broke' \
  'Process completed with exit code 1.' 'no leg uploaded a blob report, so there is nothing to merge; the reading below names the legs that owed one' \
  'Process completed with exit code 1.' "this run's jobs hold no shard or alone leg, so there is nothing to hold the merged report against" \
  'Process completed with exit code 1.' "the dashboard job's result is failure, and every job that runs rows serves what that job built: only success is a run of this workflow"
log_lines $ft "NR == 3854 { print \"2026-12-01T22:18:32.2990000Z ##[error]no leg uploaded a blob report, so there is nothing to merge; the reading below names the legs that owed one\"; print \"2026-12-01T22:18:32.2991000Z ##[error]Process completed with exit code 1.\" }
  NR == 3894 { print substr(\$0, 1, 29) \"##[error]this run's jobs hold no shard or alone leg, so there is nothing to hold the merged report against\"; next }
  NR == 3928 { print substr(\$0, 1, 29) \"##[error]the dashboard job's result is failure, and every job that runs rows serves what that job built: only success is a run of this workflow\"; next } { print }"
cp "$stand_in/logs/$ft" "$work/lost-dashboard.log"
cp "$stand_in/annotations/$ft.json" "$work/lost-dashboard.annotations"
cp "$work/jobs.json" "$work/lost-dashboard.jobs"
expect 'dispatch-browser / merge' CL9b outside

echo "case: class: a merge job whose legs were all skipped with no lost producer is a failure"
# The same log, with `dispatch-browser / dashboard` `success`.
fresh
called_tree
jq -c "map(if .name == \"dispatch-browser / dashboard\" then .conclusion = \"success\" | .steps |= map(.conclusion = \"success\") else . end)" \
  "$work/lost-dashboard.jobs" > "$work/jobs.json"
cp "$work/lost-dashboard.log" "$stand_in/logs/$ft"
cp "$work/lost-dashboard.annotations" "$stand_in/annotations/$ft.json"
expect 'dispatch-browser / merge' CL10 failure

echo "case: class: a merge job that also reports a failed row is a failure"
# Stated mutation: the verdict's failed-row line in step 14's segment, and its annotation.
merge_case
log_lines $ft 'NR == 3929 { print "2026-12-01T22:18:39.4812500Z ##[error]the merged report holds 1 failed rows; reading three above says which legs they came from" } { print }'
jq '. + [{annotation_level: "failure", message: "the merged report holds 1 failed rows; reading three above says which legs they came from"}]' \
  "$fixtures/annotations-$ft.json" > "$stand_in/annotations/$ft.json"
expect 'dispatch-browser / merge' CL10 failure

echo "case: class: a merge job whose failed step wrote no lost-leg line is a failure"
# Stated mutation: line 3894 taken out; step 10 keeps its exit-code line and its `failure`.
merge_case
log_lines $ft 'NR != 3894'
expect 'dispatch-browser / merge' CL10 failure

echo "case: class: a merge job with another failed step that wrote only an exit-code line is a failure"
# Stated mutations: step 11, "Reading two, the flake rate", concluded `failure`, and a third
# exit-code line closes its segment.
merge_case "map(if .id == $ft then .steps |= map(if .number == 11 then .conclusion = \"failure\" else . end) else . end)"
log_lines $ft 'NR == 3904 { print "2026-12-01T22:18:39.1440000Z ##[error]Process completed with exit code 1." } { print }'
expect 'dispatch-browser / merge' CL10 failure

echo "case: class: a merge job whose shard failed on its own is a failure"
# Stated mutation: shard (3) is F-h's failed record.
merge_case "map(if .id == 143030674554 then $(record 143634541770 '.name = "dispatch-browser / shard (3)" | .run_id = 46755306161') else . end)"
serve 143634541770
expect 'dispatch-browser / merge' CL10 failure

echo "case: class: a merge job that names a leg that succeeded is a failure"
# Stated mutation: reading one names shard-2, which succeeded, in line 3894 and its annotation.
merge_case
log_lines $ft 'NR == 3894 { print substr($0, 1, 29) "##[error]no blob report arrived from: shard-2; the merged report is short of those legs'"'"' rows"; next } { print }'
jq 'map(if .message | startswith("no blob report arrived from") then .message = "no blob report arrived from: shard-2; the merged report is short of those legs'"'"' rows" else . end)' \
  "$fixtures/annotations-$ft.json" > "$stand_in/annotations/$ft.json"
expect 'dispatch-browser / merge' CL10 failure

echo "case: class: a merge job whose log answers 404 is a failure"
merge_case
rm "$stand_in/logs/$ft"
cp "$fixtures/job-140956701409.log.answer" "$stand_in/logs/$ft.answer"
expect 'dispatch-browser / merge' CL10 failure

echo "case: class: a merge job whose log read is refused at every attempt is no class"
merge_case
touch "$stand_in/logs/$ft.refused"
expect_none 'dispatch-browser / merge' "GitHub refused the log of job $ft at every attempt"

echo "case: classify: an unknown name exits 1"
fresh
fi_run
expect_none 'no such job' 'the jobs file lists no one job named no such job'

echo "case: classify: a job not ended exits 1"
fresh
fi_run "map(if .id == $fa then .status = \"queued\" | .conclusion = null else . end)"
expect_none "$tests_entry" "$tests_entry has not ended"

echo "case: classify: a refused log read writes nothing and exits 1"
fresh
fi_run
serve $fa
touch "$stand_in/logs/$fa.refused"
expect_none "$tests_entry" "GitHub refused the log of job $fa at every attempt"

echo "case: classify: a refused annotations read writes nothing and exits 1"
fresh
fi_run
serve $fa
touch "$stand_in/annotations/$fa.refused"
expect_none "$tests_entry" "GitHub refused the annotations of job $fa at every attempt"

echo "case: classify: a jobs file that is no array exits 1"
fresh
echo '{"jobs": []}' > "$work/jobs.json"
expect_none "$tests_entry" 'holds no JSON array of a run'

echo "case: classify: a usage error exits 2"
fresh
set +e
usage=$("$script_dir/ci-ok-replace.sh" classify "$work/jobs.json" 2>&1)
usage_status=$?
set -e
check "exits 2" "$(is "$usage_status" 2)"
check "names the usage" "$(contains "$usage" 'usage: ci-ok-replace.sh classify <jobs file> <producer job name>')"

echo "case: classify: three calls that share one cache at the same moment each class the job"
# F-a as captured (CL7), as $tests_entry, classed by three calls of `classify` started together on
# one RUNNER_SHUTDOWN_CACHE. A stand-in mv first on their PATH holds each move onto a job's
# annotations in that cache until all three calls have written theirs, then lets the three go
# together: the widest overlap of three writers of one file, which a race of timings would give
# only by luck. Every other move is the real mv's at once.
fresh
fi_run
serve $fa
held=$work/held
rm -rf "$held"
mkdir -p "$held/bin"
mkfifo "$held/arrived"
real_mv=$(type -P mv)
cat > "$held/bin/mv" <<'MV'
#!/usr/bin/env bash
# The stand-in mv: a move onto `<id>.annotations.json` in $HELD_CACHE opens a fifo of its own, says
# its pid on $HELD/arrived and waits on that fifo, for 60 s at most, before it moves; then, as every
# other move does, it is the real mv ($REAL_MV).
if [[ ${*: -1} == "$HELD_CACHE"/*.annotations.json ]]; then
  mkfifo "$HELD/$$"
  exec 5<> "$HELD/$$"
  echo "$$" 1<> "$HELD/arrived"
  read -r -t 60 _ <&5 || true
fi
exec "$REAL_MV" "$@"
MV
chmod +x "$held/bin/mv"
exec 4<> "$held/arrived"
callers=()
for i in 1 2 3; do
  (
    set +e
    PATH="$held/bin:$work/bin:$PATH" HELD=$held HELD_CACHE=$held/cache REAL_MV=$real_mv RUNNER_SHUTDOWN_CACHE=$held/cache \
      STAND_IN=$stand_in GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 CI_OK_WORKFLOW=$workflow \
      "$script_dir/ci-ok-replace.sh" classify "$work/jobs.json" "$tests_entry" > "$held/out.$i" 2> "$held/err.$i"
    echo "$?" > "$held/status.$i"
  ) &
  callers+=("$!")
done
arrived=()
for i in 1 2 3; do
  if read -r -t 60 pid <&4; then arrived+=("$pid"); fi
done
for pid in "${arrived[@]}"; do printf 'go\n' 1<> "$held/$pid"; done
wait "${callers[@]}"
exec 4<&-
check "all three calls wrote the job's annotations before any moved them into place" "$(is "${#arrived[@]}" 3)"
for i in 1 2 3; do
  check "call $i prints \"$tests_entry<tab>outside\"" "$(is "$(cat "$held/out.$i")" "$(printf '%s\toutside' "$tests_entry")")"
  check "and exits 0" "$(is "$(cat "$held/status.$i")" 0)"
  check "its class line names CL7" "$(has_line "$(cat "$held/err.$i")" "ci-ok-replace: $tests_entry: CL7 (outside)")"
done
check "the cache holds the job's annotations and its log, and no file of one call's own" \
  "$(is "$(cd "$held/cache" && find . -type f | sort | tr '\n' ' ')" "./$fa.annotations.json ./$fa.log ")"

# The inventories. The reader of the workflow files, sourced, gives each job's names and limit; a
# job that a cancel ended before it ran, with no annotation, is CL7 when its name has one limit.
replace_scratch=$work/reader
mkdir "$replace_scratch"
# shellcheck source=.github/scripts/ci-ok-replace.sh
source "$script_dir/ci-ok-replace.sh"
inventory=$(replace_inventory)

# waits <consumer> <step> <producer>: replace_waits_for of the sourced script, on the case's
# workflow files, read into a scratch directory of the call's own, with the stand-in GitHub first
# on PATH, so a call it made would show in the case's calls.
waits() {
  (
    replace_scratch=$(mktemp -d "$work/reader.XXXXXX")
    export CI_OK_WORKFLOW=$workflow PATH="$work/bin:$PATH" STAND_IN=$stand_in
    replace_waits_for "$@"
  )
}

echo "case: source: replace_waits_for reads a wait off the workflow files alone"
fresh
called_tree
check "a job of the scratch tree with no wait step waits for no producer" \
  "$(is "$(waits 'tool-fallback / tool-fallback' "$wait_step" 'ci-images / ci-images')" false)"
fresh
fallback_tree ci-images 'tool-fallback: [ci-images]'
check "a fallback's wait step that names ci-images, which the map lists, waits for it" \
  "$(is "$(waits 'tool-fallback / tool-fallback' "$wait_step" 'ci-images / ci-images')" true)"
check "another of its steps does not" \
  "$(is "$(waits 'tool-fallback / tool-fallback' 'Refuse a draft pull request' 'ci-images / ci-images')" false)"
check "it read nothing of GitHub" "$(is "$(wc -l < "$stand_in/calls")" 0)"
fresh
fallback_tree ci-images 'tool-fallback-arm: [ci-images]'
check "nor does the wait step where the map does not list ci-images for it" \
  "$(is "$(waits 'tool-fallback / tool-fallback' "$wait_step" 'ci-images / ci-images')" false)"
check "reading nothing of GitHub" "$(is "$(wc -l < "$stand_in/calls")" 0)"
fresh
browser_tree
check "a shard's wait step waits for its dashboard, with no map" \
  "$(is "$(waits 'dispatch-browser / shard (1)' "$wait_step" 'dispatch-browser / dashboard')" true)"
check "and not for a sibling leg" \
  "$(is "$(waits 'dispatch-browser / shard (1)' "$wait_step" 'dispatch-browser / shard (2)')" false)"
check "nor reads it anything of GitHub for a shard" "$(is "$(wc -l < "$stand_in/calls")" 0)"

echo "case: source: replace_producer names the producer of a consumer's marker"
fresh
annotate 7 'Process completed with exit code 1.' "$(marker_of 'ci-images / ci-images')"
named=$(PATH="$work/bin:$PATH" STAND_IN=$stand_in GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 \
  RUNNER_SHUTDOWN_CACHE=$work/producer-cache replace_producer '{"id": 7}')
check "it names ci-images / ci-images" "$(is "$named" 'ci-images / ci-images')"
annotate 8 'Process completed with exit code 1.'
named=$(PATH="$work/bin:$PATH" STAND_IN=$stand_in GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 \
  RUNNER_SHUTDOWN_CACHE=$work/producer-cache replace_producer '{"id": 8}')
check "and nothing for a job with no marker" "$(is "$named" "")"

# epoch <time>: the time's epoch seconds, for a <now>.
epoch() { jq -n --arg time "$1" '$time | fromdateiso8601'; }

echo "case: source: the cancel moment and the run time of a job, with and without <now>"
check "a job with no cancelled step and no end has no cancel moment" \
  "$(is "$(replace_cancel_moment '{"steps": [{"number": 1, "conclusion": "success"}]}')" "")"
check "<now> stands for the end of a job still running" \
  "$(is "$(replace_cancel_moment '{"steps": []}' "$(epoch 2026-12-04T10:00:30Z)")" "$(epoch 2026-12-04T10:00:30Z)")"
check "and its run time runs from its start to <now>" \
  "$(is "$(replace_run_seconds '{"started_at": "2026-12-04T10:00:00Z", "steps": []}' "$(epoch 2026-12-04T10:00:30Z)")" 30)"
check "a cancelled step's end comes before <now>" \
  "$(is "$(replace_run_seconds '{"started_at": "2026-12-04T10:00:00Z", "steps": [{"number": 2, "conclusion": "cancelled", "completed_at": "2026-12-04T10:00:12Z"}]}' "$(epoch 2026-12-04T10:00:30Z)")" 12)"

echo "case: source: replace_failed_before_cancel counts a failed step it cannot place after the cancel"
check "a failed step with no time, in a job with no cancel moment, counts" \
  "$(is "$(replace_failed_before_cancel '{"steps": [{"number": 1, "conclusion": "failure"}]}')" true)"
check "a failed step with no start counts against the job's end" \
  "$(is "$(replace_failed_before_cancel '{"completed_at": "2026-12-04T10:00:09Z", "steps": [{"number": 2, "conclusion": "failure"}]}')" true)"
check "a failed step with a start counts in a job with no cancel moment" \
  "$(is "$(replace_failed_before_cancel '{"steps": [{"number": 2, "conclusion": "failure", "started_at": "2026-12-04T10:00:05Z"}]}')" true)"
check "a failed step that started in the second of the job's end is cleanup (control)" \
  "$(is "$(replace_failed_before_cancel '{"completed_at": "2026-12-04T10:00:09Z", "steps": [{"number": 2, "conclusion": "failure", "started_at": "2026-12-04T10:00:09Z"}]}')" false)"
check "a failed step that started before <now> counts in a job still running" \
  "$(is "$(replace_failed_before_cancel '{"steps": [{"number": 2, "conclusion": "failure", "started_at": "2026-12-04T10:00:09Z"}]}' "$(epoch 2026-12-04T10:00:10Z)")" true)"
check "and one that started at <now> does not (control)" \
  "$(is "$(replace_failed_before_cancel '{"steps": [{"number": 2, "conclusion": "failure", "started_at": "2026-12-04T10:00:09Z"}]}' "$(epoch 2026-12-04T10:00:09Z)")" false)"
check "a failed step numbered after the cancelled one is cleanup, its times unknown (control)" \
  "$(is "$(replace_failed_before_cancel '{"steps": [{"number": 3, "conclusion": "cancelled", "completed_at": "2026-12-04T10:00:09Z"}, {"number": 4, "conclusion": "failure"}]}')" false)"
check "F-a's step 95, after its cancelled step 74, is cleanup (control)" \
  "$(is "$(replace_failed_before_cancel "$(record $fa '.steps |= map(if .number == 95 then .conclusion = "failure" else . end)')")" false)"
check "F-s's step 3, before its cancelled step 4 in the same second, counts" \
  "$(is "$(replace_failed_before_cancel "$(record $fs '.steps |= map(if .number == 4 then .conclusion = "cancelled" else . end)')")" true)"
check "a failed step with no number beside a cancelled step counts by its unknown start" \
  "$(is "$(replace_failed_before_cancel '{"steps": [{"number": 3, "conclusion": "cancelled", "completed_at": "2026-12-04T10:00:09Z"}, {"conclusion": "failure"}]}')" true)"

# The names the inventories of limits class: the first name each job the reader keeps renders; an
# entry of each matrix whose entries changes' plan gives (entry_names, as the plan names them:
# `<architecture>-<n>` for shard, a browser job for browser, lint for lint); and each name of the
# whole run F-i, run 47251097814, that the reader does not leave out and that is of no job this
# router removes or remakes. F-i ran on the router before this one, whose jobs of `removed` this
# router dropped (cancel-started's cancel is a step of changes, ci-images' copy another, and every
# test runs in an entry of shard, browser or lint), and whose lint, a caller of a workflow file
# there, is a matrix job here (`remade`): their names in F-i are passed over.
removed=(airlock-lean broker-client broker-multiprocess browser-image cancel-started ci-filters
  ci-images claude-envoy conflicts-script contracts daemon-go dispatch-browser dispatch-browser-pr
  dispatch-memory dispatch-multiprocess dispatch-references dispatch-two-builds dispatch-ui docs
  envoy-client envoy-e2e-local envoy-go envoy-go-build envoy-go-checks envoy-go-claim-model
  envoy-go-race envoy-go-race-api envoy-go-race-docs envoy-infra-build envoy-infra-go envoy-refill
  envoy-session-stall envoy-smoke listener-server-change merge-window-image pi-envoy pi-legion
  pi-legion-build pi-shared plugin-pack private-names-port proof-sdk-offline sessions-script
  step-models-chain test test-fixtures text-checks tool-fallback tool-fallback-arm tooling-checks
  typecheck worker-image)
remade=(lint)
entry_names=('shard (x86-64-1)' 'shard (arm64-2)' 'browser (alone)' 'browser (visual)' 'lint (lint)')
mapfile -t first_names < <(jq -r '.defs[] | select(.left_out | not) | .rendered[0]' "$inventory")
mapfile -t run_names < <(jq -r --slurpfile inventory "$inventory" --args '
  ($inventory[0].defs | map(select(.left_out) | .names[]) | unique) as $left_out
  | .[].name | select(. as $name | ($left_out | index($name) | not)
      and ($ARGS.positional | any(. as $id | $name == $id or ($name | startswith($id + " / "))) | not))' \
  "${removed[@]}" "${remade[@]}" < "$fixtures/$fi_jobs")

# Each of those names classed once, by the real classify, as a job a cancel ended before it ran:
# no runner, no step, `started_at` equal to `created_at`, and no annotation. Four workers run at a
# time, each on 40 names: it sources ci-ok-replace.sh once, so it reads the workflow files once,
# and runs its classify for each name in a subshell with the options, scratch directory and cache
# of reads that `ci-ok-replace.sh classify` runs with, writing one line,
# `<name>\t<exit status>\t<stdout>`, to $work/never-ran. Each name has a job id of its own, so no
# cached read of one is another's.
cat > "$work/bin/classify-many" <<'MANY'
#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit
script=$1 jobs=$2
shift 2
replace_scratch=$(mktemp -d)
trap 'rm -rf "$replace_scratch"' EXIT
export RUNNER_SHUTDOWN_CACHE=$replace_scratch/cache
# shellcheck source=/dev/null
source "$script"
for name in "$@"; do
  set +e
  out=$(set -e; replace_classify "$jobs" "$name" 2> /dev/null)
  status=$?
  set -e
  printf '%s\t%s\t%s\n' "$name" "$status" "$out"
done
MANY
chmod +x "$work/bin/classify-many"
fresh
printf '%s\n' "${first_names[@]}" "${entry_names[@]}" "${run_names[@]}" | sort -u |
  jq -R -s -c 'split("\n") | map(select(. != "")) | to_entries | map({id: (.key + 1), run_id: 1, name: .value,
    status: "completed", conclusion: "cancelled", created_at: "2026-12-04T10:00:00Z", started_at: "2026-12-04T10:00:00Z",
    completed_at: "2026-12-04T10:01:00Z", runner_name: "", steps: []})' > "$work/never-ran.json"
jq -r '.[].name' "$work/never-ran.json" | tr '\n' '\0' |
  PATH="$work/bin:$PATH" STAND_IN=$stand_in GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 CI_OK_WORKFLOW=$checkout_workflow \
  xargs -0 -n 40 -P 4 classify-many "$script_dir/ci-ok-replace.sh" "$work/never-ran.json" > "$work/never-ran"

# unlimited <name>...: those of the names that classify did not class as CL7, `<name>\toutside`
# with exit status 0, among the jobs above.
unlimited() {
  local name
  for name in "$@"; do
    grep -q -x -F -- "$(printf '%s\t0\t%s\toutside' "$name" "$name")" "$work/never-ran" || printf '%s\n' "$name"
  done
}

# alone_jobs <inventory>: each job the reader keeps that renders no name, has no one limit, or has
# a name, or a name its template renders (with `x86-64-1` for the value), that leads to another job
# too, as `<caller or ci.yaml> <id>`.
alone_jobs() {
  jq -r "$_replace_lookup_jq"'. as $i | range(0; .defs | length) as $at | .defs[$at] | select(.left_out | not)
    | select((.rendered | length) == 0 or (.limit | type) != "number"
      or any(.names[]; ($i.by_name[.] // []) != [$at])
      or any(.templates[]; (.pre + "x86-64-1" + .post) as $n | ($i | replace_at($n)) != [$at]))
    | "\(.caller // "ci.yaml") \(.id)"' "$1"
}

# on_tree <function> <argument>...: that function of the sourced script on the case's workflow
# files, read into a scratch directory of the call's own.
on_tree() {
  (
    replace_scratch=$(mktemp -d "$work/reader.XXXXXX")
    export CI_OK_WORKFLOW=$workflow
    "$@"
  )
}

echo "case: inventory: every job definition has one limit"
# The reader, sourced: every job it keeps, of ci.yaml and of each file ci.yaml calls (none).
alone=$(alone_jobs "$inventory")
check "every job the reader keeps renders names, each of which leads back to it alone, and one limit${alone:+: not $alone}" "$(is "$alone" "")"
check "it reads ci.yaml and every file it calls" "$(is "$(jq '[.defs[] | select(.caller != null) | .file] | unique | length' "$inventory")" \
  "$(yq -o=json '.' "$checkout_workflow" | jq '[.jobs[] | select(.uses != null) | .uses] | unique | length')")"
check "shard, browser and lint take their entries from changes' plan, a matrix that is no literal one" \
  "$(is "$(yq '[.jobs.shard, .jobs.browser, .jobs.lint] | map(.strategy.matrix.entry | tag) | join(" ")' "$checkout_workflow")" '!!str !!str !!str')"
for job in shard browser lint; do
  limit=$(yq ".jobs.$job.\"timeout-minutes\"" "$checkout_workflow")
  for entry in "${entry_names[@]}"; do
    [[ $entry == "$job ("* ]] || continue
    check "an entry of $job renders from its template: $entry has $job's $limit minutes" "$(is "$(replace_limit "$entry")" "$limit")"
    check "and leads back to $job alone" "$(is "$(replace_def "$entry" | jq -r '.id')" "$job")"
  done
done
check "the whole name text of such a job is a name of it" "$(is "$(replace_limit 'shard (${{ matrix.entry.entry }})')" 60)"
check "and so is its bare id" "$(is "$(replace_limit browser)" 60)"
check "a name of no template's shape has no limit" "$(is "$(replace_limit 'shard x86-64-1')" "")"
check "a name of one expression renders as each name it can take" "$(is "$(replace_limit 'pr-title (schedule)')" 10)"
check "a name that no job renders has no limit" "$(is "$(replace_limit no-such-job)" "")"
check "a job that CI_OK_EXEMPT names, but pr-title, has no limit" "$(is "$(replace_limit ci-ok)" "")"
missing=$(unlimited "${first_names[@]}")
check "classify finds one limit for each of the ${#first_names[@]} jobs${missing:+, but not for: $missing}" "$(is "$missing" "")"
missing=$(unlimited "${entry_names[@]}")
check "and for each of the ${#entry_names[@]} entries${missing:+, but not for: $missing}" "$(is "$missing" "")"

echo "case: inventory: a name two jobs render has no limit, by their names or their templates"
# Stated mutations: a copy of ci.yaml that adds two jobs: shard-again, shard's own definition with
# a limit of 45 minutes, whose template renders each name shard's does; and browser-alone, whose
# name is `browser (alone)`, which browser's template renders, and whose limit is 20 minutes.
fresh
tree
yq -i '.jobs["shard-again"] = .jobs.shard | .jobs["shard-again"]["timeout-minutes"] = 45
  | .jobs["browser-alone"] = {"name": "browser (alone)", "runs-on": "ubuntu-24.04", "timeout-minutes": 20, "steps": [{"run": "true"}]}' "$workflow"
check "the copy holds shard at 60 minutes and shard-again, of shard's name, at 45" \
  "$(is "$(yq '[.jobs.shard."timeout-minutes", .jobs["shard-again"]."timeout-minutes", .jobs["shard-again"].name == .jobs.shard.name] | join(" ")' "$workflow")" '60 45 true')"
check "a name two templates render with two limits has no limit" "$(is "$(on_tree replace_limit 'shard (x86-64-1)')" "")"
check "and leads to no one definition" "$(is "$(on_tree replace_def 'shard (x86-64-1)')" "")"
check "nor has a name that a template and a job's own name render with two limits" "$(is "$(on_tree replace_limit 'browser (alone)')" "")"
check "a name the template alone renders keeps its job's limit" "$(is "$(on_tree replace_limit 'browser (visual)')" 60)"
check "and lint's entries keep lint's" "$(is "$(on_tree replace_limit 'lint (lint)')" 30)"

echo "case: inventory: the jobs of a called file, on the scratch tree"
# The reader's rules for a called file's jobs, read off the scratch tree (called_tree), since this
# router calls no workflow file.
fresh
called_tree
called_inventory=$(on_tree replace_inventory)
alone=$(alone_jobs "$called_inventory")
check "every job of the tree renders names, each of which leads back to it alone, and one limit${alone:+: not $alone}" "$(is "$alone" "")"
check "it reads ci.yaml and every file it calls" "$(is "$(jq '[.defs[] | select(.caller != null) | .file] | unique | length' "$called_inventory")" 7)"
check "a named matrix leg renders with its values" "$(is "$(on_tree replace_limit 'envoy-go-race / envoy-go-race (leg 6)')" 105)"
check "dispatch-browser.yaml's shard job, a literal matrix, has no name of its own" \
  "$(is "$(yq '[(.jobs.shard | has("name")), (.jobs.shard.strategy.matrix.shard | tag)] | join(" ")' "$work/tree/.github/workflows/dispatch-browser.yaml")" 'false !!seq')"
check "a leg with no name renders as <id> (<values>), with that job's limit" \
  "$(is "$(on_tree replace_limit 'dispatch-browser / shard (3)')" "$(yq '.jobs.shard."timeout-minutes"' "$work/tree/.github/workflows/dispatch-browser.yaml")")"

echo "case: class: the limit reader leaves out the verdict jobs"
# Stated mutation: a copy of ci.yaml that adds a second verdict job, ci-ok-merge-group, whose name
# renders `ci-ok` and whose limit is 359 minutes. The reader leaves it out, as it leaves out the
# jobs CI_OK_EXEMPT names but pr-title, so no name leads to two definitions, and pr-title keeps its
# own limit.
fresh
tree
yq -i '.jobs["ci-ok-merge-group"] = {"name": "ci-ok", "runs-on": "ubuntu-24.04", "timeout-minutes": 359,
  "steps": [{"run": "true"}]}' "$workflow"
verdict_jobs=$(
  replace_scratch=$(mktemp -d "$work/reader.XXXXXX")
  export CI_OK_WORKFLOW=$workflow
  inv=$(replace_inventory)
  alone_jobs "$inv"
  printf 'left out: %s\n' "$(jq -r '[.defs[] | select(.id == "ci-ok-merge-group") | .left_out] | map(tostring) | join(",")' "$inv")"
  printf 'pr-title: %s\n' "$(replace_limit pr-title)"
  printf 'ci-ok: %s\n' "$(replace_limit ci-ok)"
)
check "the copy holds the second verdict job" "$(is "$(yq '.jobs["ci-ok-merge-group"]."timeout-minutes"' "$workflow")" 359)"
check "the reader leaves ci-ok-merge-group out" "$(has_line "$verdict_jobs" 'left out: true')"
check "every job it keeps still renders names that lead back to it alone, with one limit" \
  "$(is "$(grep -v -E '^(left out|pr-title|ci-ok): ' <<<"$verdict_jobs")" "")"
check "pr-title still maps to its own 10 minutes" "$(has_line "$verdict_jobs" 'pr-title: 10')"
check "ci-ok maps to no limit" "$(has_line "$verdict_jobs" 'ci-ok: ')"

echo "case: inventory: every job of a whole run has one limit"
# F-i, run 47251097814, against the head's workflow files. The jobs this router removes, whose
# names F-i holds and the head does not: a name of that list is passed over only when the head
# defines no such job, so the list hides no live job; and lint, which the head remakes as a matrix
# job that calls no file, so no name of F-i under it leads to a job of the head.
for name in "${removed[@]}"; do
  check "the head defines no job $name, which this router removes" \
    "$(is "$(jq -r --arg name "$name" '.ci_jobs | index($name) != null' "$inventory")" false)"
done
for name in "${remade[@]}"; do
  check "no name of F-i under $name, which the head remakes as a matrix job, leads to a job of the head" \
    "$(is "$(jq -r --arg id "$name" --slurpfile inventory "$inventory" "$_replace_lookup_jq"'
      $inventory[0] as $i | .[].name | select(. == $id or startswith($id + " / "))
      | select(. as $n | ($i | replace_at($n)) | length > 0)' "$fixtures/$fi_jobs")" "")"
done
missing=$(unlimited "${run_names[@]}")
check "classify finds one limit for each of F-i's ${#run_names[@]} names${missing:+, but not for: $missing}" "$(is "$missing" "")"
check "among them pr-title, changes and priority-conflicts, the jobs of F-i the head keeps" \
  "$(is "$(printf '%s\n' "${run_names[@]}" | grep -c -x -e 'pr-title' -e changes -e priority-conflicts)" 3)"

echo "case: inventory: every job of a called file has its instances"
unexpanded=$(jq -r '[.defs[] | select(.caller != null and .instances == null) | "\(.file) \(.id)"] | unique[]' "$inventory")
check "every job of a called file of the head has one instance, or one for each leg of its literal matrix${unexpanded:+; none for: $unexpanded}" "$(is "$unexpanded" "")"
unexpanded=$(jq -r '[.defs[] | select(.caller != null and .instances == null) | "\(.file) \(.id)"] | unique[]' "$called_inventory")
check "and so has every job of a called file of the scratch tree${unexpanded:+; none for: $unexpanded}" "$(is "$unexpanded" "")"
instances() { jq -r --arg file "./.github/workflows/$1" --arg id "$2" 'first(.defs[] | select(.file == $file and .id == $id) | .instances | length)' "$called_inventory"; }
check "dispatch-browser.yaml's shard has six" "$(is "$(instances dispatch-browser.yaml shard)" 6)"
check "dispatch-browser.yaml's alone has four" "$(is "$(instances dispatch-browser.yaml alone)" 4)"
check "ci-job-envoy-go-race.yaml's legs job has six" "$(is "$(instances ci-job-envoy-go-race.yaml envoy-go-race-legs)" 6)"
check "dispatch-browser.yaml's merge has one" "$(is "$(instances dispatch-browser.yaml merge)" 1)"

echo "case: inventory: no job-level concurrency group starts ci-"
groups=$(jq -r '[.defs[] | select(.group != null) | "\(.file) \(.id)\t\(.group)"] | unique[]' "$inventory")
check "none of the head's job-level groups starts ci-" "$(is "$(cut -f2 <<<"$groups" | grep -c '^ci-' || true)" 0)"
groups=$(jq -r '[.defs[] | select(.group != null) | "\(.file) \(.id)\t\(.group)"] | unique[]' "$called_inventory")
check "the reader reads the job-level groups of the scratch tree's browser-image.yaml and worker-image.yaml" \
  "$(is "$(cut -f1 <<<"$groups" | sort -u | tr '\n' ' ')" './.github/workflows/browser-image.yaml build ./.github/workflows/worker-image.yaml build ')"
check "none of them starts ci-" "$(is "$(cut -f2 <<<"$groups" | grep -c '^ci-' || true)" 0)"

echo "case: inventory: the jobs that run after a failed need are dispatch-browser's merge alone"
after=$(jq -r '[.defs[] | select(.caller != null and .after_failed_need) | "\(.file) \(.id)"] | unique[]' "$inventory")
check "no job of a called file of the head runs after a failed need, as the head calls no file${after:+: $after}" "$(is "$after" "")"
after=$(jq -r '[.defs[] | select(.caller != null and .after_failed_need) | "\(.file) \(.id)"] | unique[]' "$called_inventory")
check "the jobs of the scratch tree's called files that run after a failed need are: ${after//$'\n'/, }" \
  "$(is "$after" './.github/workflows/dispatch-browser.yaml merge')"

echo "case: inventory: every ::error:: text of the merge job's scripts is a form of CL9b or a failure"
# Each text as dispatch-browser-verdict.sh, dispatch-browser-reading-rows.sh and
# dispatch-browser-merge-reports.sh of the router before this one wrote it, up to the end of its
# first quoted string; this router has none of the three, so no text is read off them. The forms
# are those of CL9b, which its cases above class outside; each failure is classed CL10 below, on
# the scratch tree, as the one error line of F-t's step 14 and its annotation (stated mutations of
# log line 3928 and of the annotation that holds that line as captured).
forms=('no blob report arrived from: $missing; $said'
  "this run's jobs hold no shard or alone leg, so there is nothing to"
  "the \${pair%%:*} job's result is \${pair#*:}, which is neither success nor skipped"
  "the dashboard job's result is \${2:-<none>}, and every job that runs rows"
  'no leg uploaded a blob report, so there is nothing to merge;')
failures=('dispatch-browser-verdict.sh takes the results of the six jobs it reports on:'
  'the merged report holds $unexpected failed rows;'
  "dispatch-browser-reading-rows.sh takes the blob download's conclusion, the"
  "the download of the legs' blob reports failed, so this job read no blob"
  'the step \"$step\" $ended, so this job made no merged report: the step'
  "jq could not sum the stats of the merged report \$report (jq's own message is"
  "the merged report's stats sum to '\$merged', not a whole number of rows,"
  "every leg's blob report is present, but this job read no row count of:"
  'the merged report holds $merged rows and the legs printed'
  'merge-reports wrote no JSON report (it exited $status), so the legs'"'")
check "no text is both" "$(is "$(comm -12 <(printf '%s\n' "${forms[@]}" | sort -u) <(printf '%s\n' "${failures[@]}" | sort -u))" "")"
step14=$(sed -n '3928s/^[^ ]* ##\[error\]//p' "$fixtures/job-$ft.log")
check "F-t's merge job files step 14's error line as one of its annotations" \
  "$(is "$(jq --arg line "$step14" '[.[] | select(.message == $line)] | length' "$fixtures/annotations-$ft.json")" 1)"
for text in "${failures[@]}"; do
  merge_case
  line=${text//\\\"/\"}
  awk -v text="$line" 'NR == 3928 { print substr($0, 1, 29) "##[error]" text; next } { print }' "$fixtures/job-$ft.log" > "$stand_in/logs/$ft"
  jq --arg old "$step14" --arg new "$line" 'map(if .message == $old then .message = $new else . end)' \
    "$fixtures/annotations-$ft.json" > "$stand_in/annotations/$ft.json"
  run_classify 'dispatch-browser / merge'
  check "a failed step that wrote \"$line\" is a failure" "$(is "$out $status" "$(printf 'dispatch-browser / merge\tfailure') 0")"
  check "its class line names CL10" "$(has_line "$err" 'ci-ok-replace: dispatch-browser / merge: CL10 (failure)')"
done

echo "case: inventory: every class of the table has a case"
table=$(sed -n '/^# The rule\./,/^# The run time/p' "$script_dir/ci-ok-replace.sh" | grep -o -E '^#   CL[0-9]+[bc]? ' | tr -d '# ' | sort -u)
check "the table of ci-ok-replace.sh holds rows" "$(is "$(wc -l <<<"$table")" 13)"
uncovered=$(comm -23 <(printf '%s\n' "$table") <(sort -u "$rows"))
check "each row has a case that classify classed on it${uncovered:+; none for: $uncovered}" "$(is "$uncovered" "")"

summary "ci-ok-replace.sh classes each ended job of a run by its one rule, and its inventories hold"
