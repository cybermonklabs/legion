#!/usr/bin/env bash
# Tests for `go_cpu_record.py`, the reader of the envoy-go jobs' wall times over several runs of
# one commit and of the factors that may account for their spread. `spread` refuses fewer than
# five runs, runs of more than one commit and a run whose attempt is not 1; otherwise it prints,
# for each counted job, its successful job-runs' n, min, median and max and the spread (max −
# min) ÷ median, with the job ids of its min and its max, then each job-run's id, conclusion and
# wall, `completed_at − started_at`, and exits 1 naming each job with fewer than five successful
# job-runs. `factors` prints one row per job-run with the factors the jobs API, the job's log and
# the CPU rows of its artifact give, UNKNOWN where they give none, and the decision rule's
# statistics and verdict for each branch. `cpu` prints each Go job's CPU seconds by package from
# the rows of its artifact, and holds the job's total to its log's `go-cpu job:` line; `coverage`
# holds each package a Go job's events show running a test binary to having a row. `rule` runs
# the decision rule over a table given as a file, and `postgres-packages` splits the package
# directories under a root into those whose tests use Postgres and the others.
# `cpu --by-invocation` matches each binary's row to its test invocation; `gain` compares
# job and invocation walls with a reference. `roundtrips` matches those invocations to Postgres
# timing and checks the delay controls. `kept` compares Go executions and shell verdicts across
# runs, and `bars` checks the time limits for packages and leaf tests.
#
# The reader reads GitHub only through gh. Here gh is a stand-in on PATH that answers `gh api`
# from fixture files by the URL's path and query, `gh run download <run> -R
# cybermonklabs/legion -n <name> -D <dir>` by copying the fixture artifact of that name into
# <dir>, and `gh run download <run> -R cybermonklabs/legion -p 'bazel-bep-*' -D <dir>` by copying
# each fixture artifact whose name starts bazel-bep- into a directory of its own name under <dir>,
# as gh does for a pattern, and logs each call. A log read without --allow-escape-sequences gets
# the refusal gh itself prints for a job log, and a download that no fixture artifact answers gets
# gh's `no artifact matches any of the names or patterns provided` and exit 1 (both read from the
# real gh 2.98.0); any call that is not one of the reader's five reads is refused with exit 1 and
# a message, so an unexpected call fails the case that made it. Nothing here reaches the network.
#
# The fixtures under testdata/go-cpu/ were captured from runs of ci.yaml on 2026-11-28:
#
#   run-<id>.json
#       gh api repos/cybermonklabs/legion/actions/runs/<id> | jq -c '{id, name, head_sha,
#       head_branch, event, status, conclusion, run_attempt, created_at, run_started_at,
#       updated_at}'
#     for INFRA-5794's six runs 46040397906, 46040403701, 46040410283, 46040421210, 46040426159
#     and 46040431439 (head 09bf0bc6aa0a, attempt 1); for run 46084080784, a merge-group run of
#     main's 91e57a4886cb; and for run 46131638614, this pull request's first CI run (head
#     3f0944fad455, attempt 1), whose Go jobs kept the first CPU record.
#   jobs-<id>-p<n>.json
#       gh api 'repos/cybermonklabs/legion/actions/runs/<id>/attempts/1/jobs?per_page=100&page=<n>'
#       | jq -c '{total_count, jobs: [.jobs[] | {id, run_id, run_attempt, name, status,
#       conclusion, created_at, started_at, completed_at, runner_name} + (if (.name |
#       test("^envoy-go / |^envoy-go-checks / ")) then {steps: [.steps[]? | {name, number,
#       status, conclusion, started_at, completed_at}]} else {steps: []} end)]}'
#     For each of the six runs, the fixtures hold 111 jobs: 100 on page 1 and 11 on page 2.
#     Run 46131638614's 68 jobs fit on one captured page.
#     The stand-in serves the captured jobs 30 to a page, as the reader asks: four pages for
#     each of the six runs and three for run 46131638614.
#     The fixtures still hold `envoy-go / envoy-go`; the reader ignores it.
#     Only the envoy-go lane's jobs keep their steps, to keep the fixtures small; every other job
#     has an empty list. Run 46084080784's jobs are not kept: `spread` refuses its set before it
#     reads any run's jobs.
#   log-<job id>.excerpt.txt
#       gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<job id>/logs
#       | tr -d '\033' | grep -E '^.{29}(go-cpu |Region: |Worker ID: |Version: |Image: |Cache hit
#       for restore-key: |Cache restored from key: |Cache not found for input keys|Cache Size: )'
#     (the grep's pattern is one line), the lines the reader parses, for job 140647302858, leg 2
#     of run 46040397906 (Region centralus, a restore-key hit of the build cache), and for job
#     140585658657, a probe job of another workflow's run (Region northcentralus), which restores
#     no cache, so its excerpt holds the Set up job lines alone. Neither job printed a `go-cpu`
#     line: both ran before the CPU record. And for six jobs of run 46131638614: leg 5
#     (140938293835), leg 2 (140938293813), the skip counter (140938293829), alone (140938293806),
#     race-impossible (140938293848), which go-cpu.test.sh's R4 reads, and envoy-go-checks
#     (140938293854), which prints a runner and a usage line and no job line. The job line of each
#     of the first four is rewritten by hand to the sums of the rows its artifact below keeps
#     (binaries, nested, runs, user, sys, cpu and wall, added up as go-cpu-runner.py's job line
#     adds them), so that a job's total in its log is that of its cut artifact; their real cpu= are
#     138.39, 270.29, 13.59 and 84.10. Every other line is as captured.
#   log-miss.hand-made.txt
#     written by hand, not captured: the Set up job lines and the line actions/cache prints when
#     it finds no entry for any of its keys, since neither captured job missed.
#   go-test-events-<job id>/
#       gh run download 46131638614 -R cybermonklabs/legion -n go-test-events-<job id> -D <dir>
#     the artifacts of the same four Go jobs of run 46131638614, cut: cpu/runner/ whole but for
#     sampler.pid, which the repository's .gitignore keeps out (*.pid) and nothing here reads, and
#     of the rows in cpu/ those whose ids end in these pids, each class the job holds:
#       leg 5          3113 (run) and the test rows of internal/pgmigrate (3560), loadtest (3620),
#                      internal/pglisten (10448), internal/dispatch/asof (10675) and
#                      internal/testpg/testdb (12085), whose tests use Postgres, and of
#                      internal/testnats (3553), internal/cistore (3629), clitest (5951) and
#                      internal/bus/kvrecords (11099), whose tests do not
#       leg 2          3110 (run), the test row of cmd/cipher (3615) with its two nested rows
#                      (24090 and 24174), the run's only nested rows, and that of
#                      internal/cipher/api (3652)
#       skip counter   9040 (list) and 7905 (outside), both of internal/dispatch/api, 2963 (run),
#                      and the test rows of internal/cipher/api (3135 and 3574), cmd/cipher
#                      (3134), cmd/dispatch-route-adopt (17229) and internal/dispatch/api (4523),
#                      a control run of the database-skips harness, which keeps no events
#       alone          3218 (run) and the test rows of cmd/cipher (3508), internal/cistore (4571),
#                      internal/cipher/natscallout (6072) and internal/dispatch/docs (7153)
#     Run 46131638614 kept no events, so beside cpu/ each holds the events of the same job of
#     INFRA-6313's run 46131305951, whose jobs ran the same packages:
#       gh run download 46131305951 -R cybermonklabs/legion -n go-test-events-<job id> -D <dir>
#     for leg 5 (140937008585), leg 2 (140937008517), the skip counter (140937008472) and alone
#     (140937008441), each file under its own name, cut to the packages of the rows kept: of each,
#     its package-level events and those of the first two top-level tests it ran, with their
#     subtests, but for the tests' outputs, which say nothing of the package and which no case
#     reads; and each build event of the package's
#     test binary (alone's internal/dispatch/docs.test prints one and still runs). Leg 5's keeps
#     internal/testpg, a package with no test files, too. Its hand-made-build-failed.jsonl is
#     written by hand, not captured: internal/webhook failing to build, in the shapes go 1.27.3's
#     `go test -json` printed for a package that failed to build here, since no captured run failed
#     to build one; the file its compiler error names, handmade.go, is no file of the repository.
#   lscpu-140585658657.txt, raw-runner-facts-140938293854.txt, cpu-stat-140938293848/
#     read by go-cpu.test.sh alone, whose header says how each was captured.
#
# The stand-in serves the first excerpt as its own job's log, the second as the log of leg 2 of
# run 46040403701 and the hand-made one as that of leg 2 of run 46040410283, so that one set of
# runs holds all three, and answers every other job's log as gh answers a log GitHub does not
# hold, `gh: Not Found (HTTP 404)`. It serves run 46131638614's excerpts as their own jobs' logs,
# and its artifacts as their own; INFRA-5794's runs have none.
#
# The cases of `cpu` (P1-P4) and `coverage` (C1-C4) read run 46131638614 with its jobs page cut to
# the four Go jobs whose artifacts are kept, so that every Go job it holds has one, and P2 reads
# it whole. F3 and the applied F5 read it as one of five runs of its commit, since `factors`
# refuses fewer: the other four, 9000000001 to 9000000004, are made up here as copies of it, each
# job id raised by 10^12 for each place the run stands after the first, and each serves leg 5's
# artifact as its own. The copy in the second run has the wall_s of its rows of the Postgres
# packages raised by half, by hand and their CPU left as it was, as a wait on Postgres would.
# These cases use a fixture with five Postgres packages and four others in leg 5.
# F5's package check and the roundtrips and invocation CPU cases use a separate fixture below.
# The graph cases G1-G3 read run 94001, made up here, not captured: two test legs of test-arm64,
# each with the step that keeps its evidence, and their bazel-bep-* artifacts as
# .github/scripts/ci-leg.sh lays them out: leg 1's ordinary and fresh Go ledgers, holding a go_test
# and a service-wrapped Go test executed with their test2json events, a reused go_test and a shell
# service test that is no Go result; and leg 2, a validated empty part.
#
# The roundtrips cases serve separate jobs pages for `jobs?filter=all&per_page=30&page=<n>`.
# roundtrips-walls.hand-made.tsv supplies the invocation, plain, half-delay and both full-delay
# package walls (s), and plain localhost load (µs) for the constructed leg-2 artifacts.
# The constructed runs use the delay lines from the captured race-impossible logs.
#
# roundtrips-captured.tar.xz holds the nine instrumented runs of 66fc8ed92b9e, all with
# every-job=true (ids and modes in R5). The pages keep every attempt of the nine Go jobs and
# the old aggregator, which the reader ignores, and only the chosen execution's steps.
# From each downloaded go-test-events-<id> artifact, the archive keeps selected test/outside
# CPU rows, their package events, and each invocation's first and last timed event (time and
# action only if the package is not kept); the default skip counter keeps one nested control excerpt.
# The serial, batch, sleep and mixed bursts are whole. Concurrent keeps nearest ranks at 2.5%
# intervals, including p50 and p90. Load keeps every 25th point within 15 s of a kept CPU window,
# both neighbors of an empty window, short windows whole and nearest ranks at 2.5% intervals
# plus ERR in long windows. The default leg 2, race and skip counter keep whole load windows.
# Logs keep only the delay lines; the 500us request's 499us spelling is as captured.
# go-test-events-143392737792 (artifact 15592459726) and go-test-events-143385521417 are from
# runs 46861406433 and 46858948632, respectively, via gh run download by artifact name.
# They predate the probe and are unchanged (the ignored sampler.pid is not tracked).
# jobs-skip-history.excerpt.json keeps the relevant steps' start and end from `gh api
# repos/cybermonklabs/legion/actions/jobs/<job id>` of those two successful jobs.
#
# The K cases use the same whole CPU rows and top-level events of jobs 143392737792 and
# 143385521417. `jobs-46861406433-p1.json` and `jobs-46858948632-p1.json` are the runs' complete
# jobs pages from `jobs?filter=latest&per_page=100&page=1`, trimmed to the fields listed above.
# The fixture run 46936024858's `jobs?filter=latest` returned no jobs while its rerun was queued.
# Its `jobs?filter=all` pages listed exactly one attempt of each captured job, both successful:
# skip counter 143658482325 and race-impossible 143658482553. Its envoy-go excerpt keeps those
# jobs and the skip counter's steps. `gh run download` as above kept skip's CPU rows and
# `controls/database-skips.test.sh/` whole and race's two API CPU rows. Both keep just the first
# and last timed events and package ends of their relevant top-level events files, and no pg/.
# The two historical and two fixture-run log excerpts keep only `go-cpu job:`.
#
# `kept-jobs.excerpt.json`: fields from `gh api --paginate .../jobs?filter=latest&per_page=30`
# and `.../attempts/1/jobs?per_page=30`, selected to the jobs below and their upload/pool steps.
# Each source job and its latest attempt concluded `success`. A failed-jobs rerun reports
# carried-over jobs under new ids without rerunning them; those artifacts keep the original ids.
# `kept-go-test-events-<job>/`: `gh run download` as above, keeping named top-level JSONL files
# and dropping output events and unrelated packages/tests. It reuses 143658482325's whole
# `controls/` from the K fixture above. In both skip counter captures' `controls/` trees, the
# `output` events of a test (a `Test` field) whose text cites a `_test.go` file by a line number
# are dropped. That cut served only a text check of .github that no longer exists; no case reads
# a test's own output, so a re-capture may keep them.
#   46936024858, attempt 1: leg 2 143658482392 (two proxy tests, both protocols, and a cmd/cipher
#     test); race-api leg 1
#     143658483116 (as-of message test); race-docs leg 1 143658483115 (one test);
#     race leg 6 143658484030 (one test in each of its three forced-order files);
#     skip counter 143658482325 (one backend-count test); natslive 143658482497
#     (internal/testnats); dispatch-memory 143658483479 (a pass and a skip);
#     race-impossible 143658482553 (both API invocations).
#   46936033300, attempt 1: race-docs leg 1 143658822814, race leg 6 143658823241 and skip
#     counter 143658820420, cut like their partners.
#   46936033300, attempt 2: leg 2 143701407113, race-api leg 1 143701409640 and natslive
#     143701406261, cut like their partners. API route cases hold different real message UUIDs.
#   46921923837 and 46937290789, attempt 1: dispatch-two-builds-same 143608306400 and
#     dispatch-two-builds 143670203053, respectively (cmd/dispatch, the same-build pair).
# `log-<job>.kept.excerpt.txt`: `gh api --allow-escape-sequences .../jobs/<job>/logs` as above:
#   both natslive jobs' callout step header and six verdicts; both skip counters' harness and
#   backend-count step headers and verdicts; both race leg 6 jobs' forced-order harness header and
#   verdicts; 46936024858's attempt-2 `test` job 143703254466, only the `go_cpu_record.test.sh`
#   and `ci-router-outputs.test.sh` pool group boundaries, case headings and verdict lines.
#   The graph heads and bases of the K cases (graph_head) are made here from these excerpts, not
#   captured: a test leg's artifact as .github/scripts/leg-evidence.sh lays it out, with an
#   ordinary/bep.json of the fields kept reads, and as each target's test.log the verdicts of the
#   captured log, with no timestamp.
#
# `bars` reuses the leg 2 and leg 5 events above (228.322 s package pass and `[no test files]`
# package skip), and the `kept` capture of the as-of message test in job 143658483116.
#
# Everything is written under $TMPDIR (mktemp -d honours it), never /tmp by name.
#
# Run from anywhere: .github/scripts/go_cpu_record.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
reader="$script_dir/go_cpu_record.py"
fixtures="$script_dir/testdata/go-cpu"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

six=(46040397906 46040403701 46040410283 46040421210 46040426159 46040431439)
sha=09bf0bc6aa0aaa1a1d208260d5d6447196db1d38
leg1="envoy-go / envoy-go (leg 1)"
leg2="envoy-go / envoy-go (leg 2)"
leg4="envoy-go / envoy-go (leg 4)"
checks="envoy-go-checks / envoy-go-checks-share"
skips="envoy-go / envoy-go (skip counter share)"

mkdir -p "$work/bin"
cat > "$work/bin/gh" << 'EOF'
#!/usr/bin/env bash
# A stand-in for gh: answers the reader's five reads, a run, a page of its jobs, a job log, an
# artifact download by name and the test legs' artifacts (with the targets job's ci-targets) by
# pattern, from the files under $GH_FIXTURE, logs each call to $GH_CALLS, and refuses every other
# call with exit 1.
set -euo pipefail
printf '%s\n' "$*" >> "$GH_CALLS"
refuse() {
  echo "stand-in gh: no answer for: $*" >&2
  exit 1
}
if [[ ${1:-} == run && ${2:-} == download ]]; then
  # gh run download <run> -R cybermonklabs/legion -n <name> -D <dir> puts the artifact's files
  # into <dir> itself; with -p patterns (coverage gives -p 'bazel-bep-*' -p ci-targets, kept the
  # first alone) each matching artifact's go into <dir>/<its name>.
  [[ $3 =~ ^[0-9]+$ && $4 == -R && $5 == cybermonklabs/legion && ${*: -2:1} == -D ]] || refuse "$@"
  into=${*: -1}
  if [[ $# -eq 9 && $6 == -n ]]; then
    if [[ ! -d $GH_FIXTURE/artifacts/$7 ]]; then
      echo "no artifact matches any of the names or patterns provided" >&2
      exit 1
    fi
    mkdir -p "$into"
    cp -R "$GH_FIXTURE/artifacts/$7/." "$into/"
    exit 0
  fi
  [[ ( $# -eq 9 && $6 == -p && $7 == 'bazel-bep-*' ) ||
     ( $# -eq 11 && $6 == -p && $7 == 'bazel-bep-*' && $8 == -p && $9 == ci-targets ) ]] || refuse "$@"
  found=false
  for artifact in "$GH_FIXTURE"/artifacts/bazel-bep-* "$GH_FIXTURE"/artifacts/ci-targets; do
    [[ -d $artifact ]] || continue
    [[ ${artifact##*/} != ci-targets || $# -eq 11 ]] || continue
    mkdir -p "$into/${artifact##*/}"
    cp -R "$artifact/." "$into/${artifact##*/}/"
    found=true
  done
  $found && exit 0
  echo "no artifact matches any of the names or patterns provided" >&2
  exit 1
fi
[[ ${1:-} == api ]] || refuse "$@"
escapes=false
endpoint=""
for word in "${@:2}"; do
  case "$word" in
    --allow-escape-sequences) escapes=true ;;
    -*) refuse "$@" ;;
    *)
      [[ -z $endpoint ]] || refuse "$@"
      endpoint=$word
      ;;
  esac
done
base='^repos/cybermonklabs/legion/actions/'
run_path="${base}runs/([0-9]+)\$"
jobs_path="${base}runs/([0-9]+)/attempts/1/jobs[?]per_page=30&page=([0-9]+)\$"
all_path="${base}runs/([0-9]+)/jobs[?]filter=all&per_page=30&page=([0-9]+)\$"
log_path="${base}jobs/([0-9]+)/logs\$"
art_path="${base}runs/([0-9]+)/artifacts[?]per_page=100&page=([0-9]+)\$"
if [[ $endpoint =~ $run_path ]]; then
  file="$GH_FIXTURE/run-${BASH_REMATCH[1]}.json"
elif [[ $endpoint =~ $jobs_path || $endpoint =~ $all_path ]]; then
  run=${BASH_REMATCH[1]} page=${BASH_REMATCH[2]} captured=()
  # Attempt-1 captures of runs that never reran also supply their all-attempt jobs.
  file="$GH_FIXTURE/jobs-$run-all-p$page.json"
  if [[ $endpoint =~ $all_path && -f $GH_FIXTURE/jobs-$run-all-p1.json ]]; then
    [[ -f $file ]] || refuse "$@"
    cat "$file"
    exit 0
  fi
  while [[ -f $GH_FIXTURE/jobs-$run-p$((${#captured[@]} + 1)).json ]]; do
    captured+=("$GH_FIXTURE/jobs-$run-p$((${#captured[@]} + 1)).json")
  done
  if [[ ${#captured[@]} -eq 0 ]]; then
    echo "gh: Not Found (HTTP 404)" >&2
    exit 1
  fi
  jq -c -s --argjson page "$page" '{total_count: .[0].total_count, jobs: ([.[].jobs[]] | .[($page - 1) * 30:$page * 30])}' "${captured[@]}"
  exit 0
elif [[ $endpoint =~ $log_path ]]; then
  if ! $escapes; then
    echo "the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway" >&2
    exit 1
  fi
  file="$GH_FIXTURE/logs/${BASH_REMATCH[1]}.txt"
elif [[ $endpoint =~ $art_path ]]; then
  # The list of a run's artifacts, one page: artifacts-<run>-p<page>.json.
  file="$GH_FIXTURE/artifacts-${BASH_REMATCH[1]}-p${BASH_REMATCH[2]}.json"
else
  refuse "$@"
fi
if [[ ! -f $file ]]; then
  echo "gh: Not Found (HTTP 404)" >&2
  exit 1
fi
cat "$file"
EOF
chmod +x "$work/bin/gh"

# fixture <dir>: a directory the stand-in serves: every run and jobs fixture, and the three logs
# under the job ids the header names.
fixture() {
  mkdir -p "$1/logs"
  cp "$fixtures"/run-*.json "$fixtures"/jobs-*.json "$1"/
  cp "$fixtures/log-140647302858.excerpt.txt" "$1/logs/140647302858.txt"
  cp "$fixtures/log-140585658657.excerpt.txt" "$1/logs/$northcentral.txt"
  cp "$fixtures/log-miss.hand-made.txt" "$1/logs/$miss.txt"
}

# leg2_of <run id>: the job id of leg 2 in that run's jobs fixture.
leg2_of() { jq -r --arg name "$leg2" '.jobs[] | select(.name == $name) | .id' "$fixtures/jobs-$1"-p*.json; }

# fixture_wall <job id>: completed_at − started_at of that job in the jobs fixtures, in seconds.
fixture_wall() {
  jq -r --argjson id "$1" '.jobs[] | select(.id == $id) | (.completed_at | fromdate) - (.started_at | fromdate)' "$fixtures"/jobs-*.json
}

# fixture_step <job id> <step name prefix>: completed_at − started_at of that job's first step
# whose name starts so, in seconds.
fixture_step() {
  jq -r --argjson id "$1" --arg prefix "$2" '.jobs[] | select(.id == $id) | [.steps[] | select(.name | startswith($prefix))][0] | (.completed_at | fromdate) - (.started_at | fromdate)' "$fixtures"/jobs-*.json
}

northcentral=$(leg2_of 46040403701)
miss=$(leg2_of 46040410283)
fixture "$work/fixture"

run1=46131638614
leg5="envoy-go / envoy-go (leg 5)"
alone="envoy-go / envoy-go (alone share)"
leg5_job=140938293835
leg2_job=140938293813
skips_job=140938293829
alone_job=140938293806
checks_job=140938293854
kept=("$leg5_job" "$leg2_job" "$skips_job" "$alone_job")

# run1_fixture <dir>: a directory the stand-in serves run 46131638614 from, as the header says:
# its run, its jobs page cut to the four Go jobs whose artifacts are kept, the excerpts of those
# four and of envoy-go-checks as their jobs' logs, and the four artifacts.
run1_fixture() {
  mkdir -p "$1/logs" "$1/artifacts"
  cp "$fixtures/run-$run1.json" "$1/"
  jq -c --argjson kept "[$(IFS=,; echo "${kept[*]}")]" \
    '.jobs |= map(select((.name | startswith("envoy-go / envoy-go (") | not) or (.id as $id | any($kept[]; . == $id)))) | .total_count = (.jobs | length)' \
    "$fixtures/jobs-$run1-p1.json" > "$1/jobs-$run1-p1.json"
  for job in "${kept[@]}" "$checks_job"; do
    cp "$fixtures/log-$job.excerpt.txt" "$1/logs/$job.txt"
  done
  for job in "${kept[@]}"; do
    cp -R "$fixtures/go-test-events-$job" "$1/artifacts/"
  done
}
run1_fixture "$work/run1"

# Each of these five Postgres packages reaches storetest through a local bridge.
# The factors ratios therefore check that indirect imports count as well as direct imports.
module="$work/module"
modpath=github.com/sjawhar/envoy
postgres=(internal/pgmigrate loadtest internal/pglisten internal/dispatch/asof internal/testpg/testdb)
mkdir -p "$module"
printf 'module %s\n\ngo 1.27.3\n' "$modpath" > "$module/go.mod"
for package in "${postgres[@]}" internal/testnats internal/cistore clitest internal/bus/kvrecords; do
  mkdir -p "$module/$package"
  printf 'package p\n\nimport "testing"\n\nfunc TestP(t *testing.T) {}\n' > "$module/$package/p_test.go"
done
for package in "${postgres[@]}"; do
  printf 'package p\n\nimport _ "github.com/sjawhar/envoy/internal/pgbridge"\n' > "$module/$package/db_test.go"
done
mkdir -p "$module/internal/pgbridge"
printf 'package pgbridge\n\nimport _ "github.com/sjawhar/envoy/internal/dispatch/store/storetest"\n' > "$module/internal/pgbridge/pgbridge.go"

# The five runs of F3 and the applied F5, as the header says: run 46131638614 with its whole jobs
# page, its logs and its artifacts, and four made-up copies of it, each with leg 5's artifact.
five=("$run1" 9000000001 9000000002 9000000003 9000000004)
copy_shift=1000000000000
mkdir -p "$work/five/logs" "$work/five/artifacts"
for k in "${!five[@]}"; do
  jq -c --argjson run "${five[$k]}" '.id = $run' "$fixtures/run-$run1.json" > "$work/five/run-${five[$k]}.json"
  jq -c --argjson run "${five[$k]}" --argjson shift "$((k * copy_shift))" '.jobs |= map(.id += $shift | .run_id = $run)' \
    "$fixtures/jobs-$run1-p1.json" > "$work/five/jobs-${five[$k]}-p1.json"
  cp -R "$fixtures/go-test-events-$leg5_job" "$work/five/artifacts/go-test-events-$((leg5_job + k * copy_shift))"
done
for job in "${kept[@]}" "$checks_job"; do
  cp "$fixtures/log-$job.excerpt.txt" "$work/five/logs/$job.txt"
done
for job in "$leg2_job" "$skips_job" "$alone_job"; do
  cp -R "$fixtures/go-test-events-$job" "$work/five/artifacts/"
done
# The second run's leg 5 waits on Postgres: each row of a Postgres package takes half as long
# again on the wall, for the same CPU.
for row in "$work/five/artifacts/go-test-events-$((leg5_job + copy_shift))"/cpu/*.json; do
  cwd=$(jq -r .cwd "$row")
  if [[ " ${postgres[*]} " == *" ${cwd#packages/envoy/} "* ]]; then
    jq -c '.wall_s *= 1.5' "$row" > "$row.scaled"
    mv "$row.scaled" "$row"
  fi
done

# read_with <fixture dir> <argument>...: runs the reader with the stand-in gh serving <fixture
# dir> and TMPDIR an empty directory of its own; sets out (its stdout), err (its stderr), status,
# calls (the gh calls it made, one a line) and left (what it left in its TMPDIR).
read_with() {
  local dir=$1
  shift
  rm -rf "$work/tmp"
  mkdir -p "$work/tmp"
  : > "$work/calls"
  status=0
  out=$(TMPDIR="$work/tmp" GH_FIXTURE="$dir" GH_CALLS="$work/calls" PATH="$work/bin:$PATH" "$reader" "$@" 2> "$work/err") || status=$?
  err=$(< "$work/err")
  calls=$(< "$work/calls")
  left=$(ls -A "$work/tmp")
}

# read_run <argument>...: read_with over the fixtures as the header says.
read_run() { read_with "$work/fixture" "$@"; }

# pick <title> <column>=<value> <column>...: from the table of $out whose title line starts
# `== <title>`, the rows whose <column> is <value>, each as its values of the other columns,
# tab-separated. A missing table or column prints as such, so it fails the check that reads it
# rather than ending this script.
pick() {
  python3 -c '
import sys

title, (key, value), columns = sys.argv[1], sys.argv[2].split("=", 1), sys.argv[3:]
lines = sys.stdin.read().split("\n")
starts = [i for i, line in enumerate(lines) if line.startswith("== " + title)]
if not starts:
    print("no table " + title)
    sys.exit(0)
header = lines[starts[0] + 1].split("\t")
for line in lines[starts[0] + 2:]:
    if not line:
        break
    row = dict(zip(header, line.split("\t")))
    if row.get(key) == value:
        print("\t".join(row.get(c, "no column " + c) for c in columns))
' "$@" <<< "$out"
}

# count_calls <regex>: how many of $calls match <regex>.
count_calls() { grep -c -- "$1" <<< "$calls" || true; }

echo "case S1: spread refuses fewer than five runs, and a run given twice"
read_run spread --runs "${six[@]:0:4}"
check "four runs exit 2" "$(is "$status" 2)"
check "saying it needs five" "$(contains "$err" 'at least five runs')"
check "before any call to gh" "$(is "$calls" "")"
read_run spread --runs "${six[@]:0:4}" 46040397906
check "five ids, one of them twice, exit 2 naming it" "$(is "$status:$(contains "$err" 'given more than once: 46040397906')" 2:true)"

echo "case S2: spread refuses five of INFRA-5794's runs beside a run of another commit"
read_run spread --runs "${six[@]:0:5}" 46084080784
check "it exits 2" "$(is "$status" 2)"
check "naming 46084080784 and its sha" "$(contains "$err" '46084080784 91e57a4886cb323c388287c9184e7e02f2cb1a9a')"
check "and each other run with its own" "$(is "$(grep -c " $sha" <<< "$err")" 5)"
check "having read no run's jobs" "$(is "$(count_calls /jobs)" 0)"

echo "case S3: spread refuses a run whose run_attempt is not 1"
mkdir -p "$work/attempt2"
fixture "$work/attempt2"
jq -c '.run_attempt = 2' "$fixtures/run-46040431439.json" > "$work/attempt2/run-46040431439.json"
read_with "$work/attempt2" spread --runs "${six[@]}"
check "it exits 2" "$(is "$status" 2)"
check "naming the run and its attempt" "$(contains "$err" 'run 46040431439 is attempt 2')"
check "having read no run's jobs" "$(is "$(count_calls /jobs)" 0)"
read_run spread --runs "${six[@]:0:5}" 1
check "and a run gh cannot read exits 2 with gh's reason" "$(is "$status:$(contains "$err" 'actions/runs/1 exited 1: gh: Not Found (HTTP 404)')" 2:true)"

echo "case S4: spread over INFRA-5794's six runs"
read_run spread --runs "${six[@]}"
check "leg 1: 6 job-runs, 713, 715 and 732 s, 2.7 %" "$(is "$(pick spread "job=$leg1" n min_s median_s max_s spread)" $'6\t713\t715\t732\t2.7 %')"
check "leg 4: 302, 328 and 348 s, 14.0 %" "$(is "$(pick spread "job=$leg4" n min_s median_s max_s spread)" $'6\t302\t328\t348\t14.0 %')"
check "envoy-go-checks: 403, 525.5 and 650 s, 47.0 %" "$(is "$(pick spread "job=$checks" n min_s median_s max_s spread)" $'6\t403\t525.5\t650\t47.0 %')"
check "with the job ids of each one's min and max" "$(is "$(pick spread "job=$leg1" min_job max_job)|$(pick spread "job=$leg4" min_job max_job)|$(pick spread "job=$checks" min_job max_job)" $'140647678558\t140646999944|140647678439\t140646999777|140646999273\t140647677367')"
min4=$(pick spread "job=$leg4" min_job)
check "leg 4's min job-run is listed with its wall, which is completed_at − started_at of its job id in the fixture" "$(is "$(pick job-runs "id=$min4" job conclusion wall_s)" "$leg4"$'\tsuccess\t'"$(fixture_wall "$min4")")"
check "every job-run listed: the 10 counted jobs of each of the six runs" "$(is "$(pick job-runs "conclusion=success" id | wc -l):$(pick job-runs "conclusion=failure" id | wc -l)" 54:6)"
spread_ids=$(pick job-runs "conclusion=success" id && pick job-runs "conclusion=failure" id)

echo "case S5: the skip counter has no spread, and spread exits 1 naming only that job"
check "the skip counter: no successful job-run and no spread, six failures" "$(is "$(pick spread "job=$skips" n min_s median_s max_s spread min_job max_job not_counted)" $'0\t-\t-\t-\t-\t-\t-\tfailure 6')"
check "each of its six job-runs is listed with its conclusion" "$(is "$(pick job-runs "job=$skips" conclusion | uniq -c | tr -s ' ')" ' 6 failure')"
check "it read pages 1 to 4 of each run's jobs, 30 to a page, once each, and no fifth" "$(is "$(sed -n '\|/jobs|p' <<< "$calls" | sort)" "$(for run in "${six[@]}"; do for page in 1 2 3 4; do echo "api repos/cybermonklabs/legion/actions/runs/$run/attempts/1/jobs?per_page=30&page=$page"; done; done | sort)")"
check "it exits 1" "$(is "$status" 1)"
check "it names only the skip counter, not the former aggregator" \
  "$(is "$err" "go_cpu_record.py spread: fewer than five successful job-runs, too few for a spread to compare a change against: $skips (0)")"

read_run factors --runs "${six[@]}" --root "$module"
factors_status=$status

echo "case F1: factors reads the Region, the Worker ID and the image's Version from the captured log excerpts"
check "it exits 0" "$(is "$factors_status" 0)"
check "job 140647302858: centralus, its worker, and the image's version, not the provisioner's" "$(is "$(pick factors id=140647302858 region worker_id image_version)" $'centralus\t{027fb59d-b96c-4b46-b497-4a79a1bd0697}\t20261122.193.1')"
check "the job served 140585658657's excerpt: northcentralus and that job's worker" "$(is "$(pick factors "id=$northcentral" region worker_id image_version)" $'northcentralus\t{a8b9f97e-0d1a-44af-b46a-762737943959}\t20261122.193.1')"
check "a job whose log gh does not have: each of its log's factors UNKNOWN" "$(is "$(pick factors id=140647302735 region worker_id image_version model cpus probe_one busy postgres_cpu cache_kind)" $'UNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN')"
check "job 140647302858's wall and d: 448 s over leg 2's median of 459 s, less 1" "$(is "$(pick factors id=140647302858 conclusion wall_s d)" $'success\t448\t-0.0240')"
check "its queue time: its started_at less its run's created_at, 17:23:04 less 17:15:33" "$(is "$(pick factors id=140647302858 queue_s)" 451)"
check "it read the log of each of the 60 counted job-runs, each with --allow-escape-sequences" "$(is "$(count_calls '^api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/[0-9]*/logs$'):$(count_calls /logs)" 60:60)"
check "and of no other job" "$(is "$(sed -n 's|.*/actions/jobs/\([0-9]*\)/logs$|\1|p' <<< "$calls" | sort)" "$(sort <<< "$spread_ids")")"
check "it says which logs it could not read, and why" "$(is "$(pick 'logs not read' id=140647302735 why)" 'gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/140647302735/logs exited 1: gh: Not Found (HTTP 404)')"
check "and leaves nothing in its temporary directory" "$(is "$left" "")"
check "the stand-in refuses a log read without --allow-escape-sequences with gh's message" "$(is "$(GH_FIXTURE="$work/fixture" GH_CALLS="$work/calls" "$work/bin/gh" api repos/cybermonklabs/legion/actions/jobs/140647302858/logs 2>&1 > /dev/null || echo "exit $?")" $'the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway\nexit 1')"

echo "case F2: the restored cache key and whether it hit, and the restore step's seconds"
check "job 140647302858: a restore-key hit, and the key it restored" "$(is "$(pick factors id=140647302858 cache_kind cache_key)" $'restore-key\tgo-envoy-test-Linux-ARM64-go1.27.3-141e0e3ae129e2d89ae28522473caf17c5242170')"
check "the hand-made log: a miss, which restored no key" "$(is "$(pick factors "id=$miss" cache_kind cache_key)" $'miss\tnone')"
check "the probe job's excerpt, which restored no cache: UNKNOWN" "$(is "$(pick factors "id=$northcentral" cache_kind cache_key)" $'UNKNOWN\tUNKNOWN')"
check "the restore step's seconds are those of the jobs fixture's Run actions/cache/restore step" "$(is "$(pick factors id=140647302858 cache_restore_s)" "$(fixture_step 140647302858 'Run actions/cache/restore')")"
check "the region's statistic over all job-runs leaves out the 57 whose log gave none" "$(is "$(pick 'statistics: all job-runs, whole wall, Spearman' factor=region n left_out values)" $'3\t57\t2')"
check "and over the successful ones, the 51 of 54" "$(is "$(pick 'statistics: successful job-runs, whole wall, Spearman' factor=region n left_out)" $'3\t51')"
check "every branch has its statistics and a verdict" "$(is "$(grep -c '^== statistics: ' <<< "$out"):$(grep -c '^cause: ' <<< "$out")" 8:8)"
check "a Go job-run whose artifact gh does not have: each of its six per-package ratios UNKNOWN" "$(is "$(pick factors id=140647302858 package_cpu package_wall postgres_package_cpu postgres_package_wall other_package_cpu other_package_wall)" $'UNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN')"
check "and it is listed under artifacts not read, with what gh said" "$(is "$(pick 'artifacts not read' id=140647302858 why)" 'no artifact go-test-events-140647302858')"
six_pages=()
for run in "${six[@]}"; do
  six_pages+=("$fixtures/jobs-$run"-p*.json)
done
go_ran=$(jq -r '.jobs[] | select((.name | startswith("envoy-go / envoy-go (")) and .conclusion != "skipped") | .id' "${six_pages[@]}" | sort)
check "it downloaded, by its name, the artifact of each Go job-run that ran, and of no other job" "$(is "$(sed -n 's|^run download [0-9]* -R cybermonklabs/legion -n go-test-events-\([0-9]*\) -D .*|\1|p' <<< "$calls" | sort)" "$go_ran")"
check "each into its temporary directory, which it leaves empty, and read no list of artifacts" "$(is "$(count_calls "^run download [0-9]* -R cybermonklabs/legion -n go-test-events-[0-9]* -D $work/tmp/"):$(count_calls /artifacts):$left" "$(wc -l <<< "$go_ran"):0:")"

echo "case F3: factors reads the go-cpu runner: and go-cpu usage: lines of run 46131638614's logs"
read_with "$work/five" factors --runs "${five[@]}" --root "$module"
five_out=$out
check "factors over the five runs of its commit exits 0" "$(is "$status" 0)"
check "leg 5's excerpt prints these runner and usage lines, between which its job line stands" "$(is "$(cut -c30- "$fixtures/log-$leg5_job.excerpt.txt" | grep -c '^go-cpu ' || true):$(contains "$(< "$fixtures/log-$leg5_job.excerpt.txt")" ' probe_one=2162.6 probe_all=8345.8 .* model="Neoverse-N2"$'):$(contains "$(< "$fixtures/log-$leg5_job.excerpt.txt")" 'go-cpu usage: busy=267.43 user=180.49 sys=86.94 iowait=4.52 steal=0.00 idle=233.64 new_cache_entries=596 postgres_cpu=45.31$')" 3:true:true)"
check "leg 5: the runner line's model, cpus and probes, and the usage line's busy, steal, iowait, new cache entries and Postgres CPU" "$(is "$(pick factors "id=$leg5_job" model cpus probe_one probe_all busy steal iowait new_cache_entries postgres_cpu)" $'Neoverse-N2\t4\t2162.6\t8345.8\t267.43\t0\t4.52\t596\t45.31')"
check "the skip counter's, from its own lines" "$(is "$(pick factors "id=$skips_job" model cpus probe_one probe_all busy steal iowait new_cache_entries postgres_cpu)" $'Neoverse-N2\t4\t2162.9\t7119.6\t391.05\t0\t2.29\t4826\t2.99')"
check "alone's" "$(is "$(pick factors "id=$alone_job" model cpus probe_one probe_all busy steal iowait new_cache_entries postgres_cpu)" $'Neoverse-N2\t4\t2163.1\t8340.6\t255.06\t0\t4.02\t556\t123.82')"
check "envoy-go-checks, whose log prints no job line and a usage line without the cache entries and the Postgres CPU: its x64 model, spaces and all, and those two UNKNOWN" "$(is "$(grep -c 'go-cpu job:' "$fixtures/log-$checks_job.excerpt.txt" || true):$(pick factors "id=$checks_job" model cpus probe_one probe_all busy steal iowait new_cache_entries postgres_cpu)" $'0:INTEL(R) XEON(R) PLATINUM 8573C\t4\t1456.1\t3362.7\t1844.79\t0\t8.34\tUNKNOWN\tUNKNOWN')"
check "and leg 5's Set up job and cache lines: centralus, its worker, the arm image's version, a restore-key hit" "$(is "$(pick factors "id=$leg5_job" region worker_id image_version cache_kind)" $'centralus\t{ee44a854-d24c-4e46-9847-038119c94e44}\t20261122.193.1\trestore-key')"

echo "case F4: the decision rule over tables built by hand"
# A: d rises as probe falls, image has one value and worker a value for each job-run. The bar is
# half the median spread: 0.1.
cat > "$work/a.json" << 'EOF'
{"median_spread": 0.2, "rows": [
  {"d": -0.10, "probe": 1300, "image": "v1", "worker": "w1"},
  {"d": -0.05, "probe": 1250, "image": "v1", "worker": "w2"},
  {"d": 0.00, "probe": 1200, "image": "v1", "worker": "w3"},
  {"d": 0.05, "probe": 1150, "image": "v1", "worker": "w4"},
  {"d": 0.10, "probe": 1100, "image": "v1", "worker": "w5"},
  {"d": 0.15, "probe": 1050, "image": null, "worker": "w6"}
]}
EOF
read_run rule --table "$work/a.json"
check "a numeric factor that tracks d is named with its rho and effect" "$(contains "$out" '^cause: probe (rho=-1.000, effect=-0.2500)$')"
check "a factor of one value is excluded with that value, its unknown row left out" "$(is "$(pick statistics factor=image n left_out meets note)" $'5\t1\texcluded\tone value: v1')"
check "a factor of one job-run a value is not named" "$(is "$(pick statistics factor=worker statistic value meets note)" $'eta2\t1.000\tno\ta value with one job-run')"
check "it exits 0, and called no gh" "$(is "$status:$calls" 0:)"

# B: d is low in region a and high in region b; zone's third value has one job-run.
cat > "$work/b.json" << 'EOF'
{"median_spread": 0.2, "rows": [
  {"d": -0.12, "region": "a", "zone": "x"},
  {"d": -0.10, "region": "a", "zone": "x"},
  {"d": -0.08, "region": "a", "zone": "x"},
  {"d": 0.08, "region": "b", "zone": "y"},
  {"d": 0.10, "region": "b", "zone": "y"},
  {"d": 0.12, "region": "b", "zone": "z"}
]}
EOF
read_run rule --table "$work/b.json"
check "a categorical factor with eta2 at least 0.5 and two job-runs a value is named" "$(contains "$out" '^cause: region (eta2=0.974, effect=0.2000)$')"
check "one with a value of a single job-run is not, though its eta2 is higher" "$(is "$(pick statistics factor=zone value meets note)" $'0.984\tno\ta value with one job-run')"

# C: noise and region do not track d, and steady tracks it but by less than the bar, half of a
# median spread of 1.0.
cat > "$work/c.json" << 'EOF'
{"median_spread": 1.0, "rows": [
  {"d": -0.10, "noise": 3, "region": "a", "steady": 5.0},
  {"d": -0.06, "noise": 1, "region": "b", "steady": 5.2},
  {"d": -0.02, "noise": 2, "region": "a", "steady": 5.4},
  {"d": 0.02, "noise": 3, "region": "b", "steady": 5.6},
  {"d": 0.06, "noise": 1, "region": "a", "steady": 5.8},
  {"d": 0.10, "noise": 2, "region": "b", "steady": 6.0}
]}
EOF
read_run rule --table "$work/c.json"
check "where no factor meets its bar: cause: not separated" "$(contains "$out" '^cause: not separated$')"
check "steady's rho is 1.000, and its effect of 0.2000 is under the bar of 0.5" "$(is "$(pick statistics factor=steady value effect meets note)" $'1.000\t0.2000\tno\teffect under the bar')"
read_run rule --table "$work/c.json" --method pearson
check "with Pearson in place of Spearman, the same" "$(contains "$out" '^cause: not separated$')"
check "the Pearson branch names its statistic r" "$(is "$(pick statistics factor=steady statistic value)" $'r\t1.000')"

# D: probe and region both meet their bars, probe with the larger effect.
cat > "$work/d.json" << 'EOF'
{"median_spread": 0.2, "rows": [
  {"d": -0.10, "probe": 1300, "region": "a"},
  {"d": -0.08, "probe": 1280, "region": "a"},
  {"d": -0.06, "probe": 1260, "region": "a"},
  {"d": 0.06, "probe": 1060, "region": "b"},
  {"d": 0.08, "probe": 1040, "region": "b"},
  {"d": 0.10, "probe": 1020, "region": "b"}
]}
EOF
read_run rule --table "$work/d.json"
check "where two meet, each is printed with its numbers" "$(is "$(grep '^meets: ' <<< "$out")" $'meets: probe (rho=-1.000, effect=-0.1884)\nmeets: region (eta2=0.960, effect=0.1600)')"
check "the one of the larger effect is the cause" "$(contains "$out" '^cause: probe (rho=-1.000, effect=-0.1884)$')"
check "and its statistic within each value of the second" "$(is "$(grep '^within ' <<< "$out")" $'within region=a (n=3): probe rho=-1.000\nwithin region=b (n=3): probe rho=-1.000')"

echo "case F5: the package directories whose tests use Postgres, and the others"
tree="$work/envoy"
mkdir -p "$tree/store" "$tree/broker" "$tree/comment" "$tree/lookalike" "$tree/aliased" "$tree/plain" "$tree/testdata/ignored" "$tree/nested"
printf 'module github.com/cybermonklabs/legion/packages/envoy\n\ngo 1.27.3\n' > "$tree/go.mod"
cat > "$tree/store/store_test.go" << 'EOF'
package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestStore(t *testing.T) { storetest.Open(t) }
EOF
cat > "$tree/broker/broker_test.go" << 'EOF'
package broker

import (
	"os"
	"testing"
)

func TestBroker(t *testing.T) { _ = os.Getenv("BROKER_TEST_DATABASE_URL") }
EOF
cat > "$tree/comment/comment.go" << 'EOF'
// Package comment is read by tests elsewhere that set DISPATCH_TEST_DATABASE_URL.
package comment
EOF
cat > "$tree/comment/comment_test.go" << 'EOF'
package comment

import "testing"

func TestComment(t *testing.T) {}
EOF
cat > "$tree/lookalike/lookalike_test.go" << 'EOF'
package lookalike

import (
	// "example.com/storetest" was this test's import once; a comment is no import.
	"example.com/other/notstoretest"
)

var _ = notstoretest.X
EOF
cat > "$tree/aliased/aliased_test.go" << 'EOF'
package aliased

import (
	"testing"

	pg "github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

func TestAliased(t *testing.T) { pg.Open(t) }
EOF
cat > "$tree/plain/plain.go" << 'EOF'
package plain
EOF
cat > "$tree/testdata/ignored/ignored_test.go" << 'EOF'
package ignored

import "example.com/storetest"
EOF
printf 'module example.com/nested\n\ngo 1.27.3\n' > "$tree/nested/go.mod"
cat > "$tree/nested/nested_test.go" << 'EOF'
package nested

import "example.com/storetest"
EOF
read_run postgres-packages --root "$tree"
check "a package whose test imports storetest uses Postgres" "$(is "$(pick packages package=store postgres why)" $'yes\tstore/store_test.go imports github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest')"
check "so does one whose test names BROKER_TEST_DATABASE_URL" "$(is "$(pick packages package=broker postgres why)" $'yes\tbroker/broker_test.go names BROKER_TEST_DATABASE_URL')"
check "and one whose test imports testpg/testdb under another name" "$(is "$(pick packages package=aliased postgres)" yes)"
check "a package that names the variable only in a comment of a file that is no test does not" "$(is "$(pick packages package=comment postgres)" no)"
check "nor one whose import only ends in the same letters, under a comment that names storetest" "$(is "$(pick packages package=lookalike postgres)" no)"
check "nor one with no test file" "$(is "$(pick packages package=plain postgres)" no)"
check "and a directory go ignores, testdata, is no package" "$(is "$(pick packages package=testdata/ignored postgres)" "")"
check "nor is a nested module, a directory with its own go.mod, which go test ./... here does not walk" "$(is "$(pick packages package=nested postgres)" "")"
check "it exits 0" "$(is "$status" 0)"

echo "case F5 closure: test imports reach a Postgres harness through the module's own non-test files"
closure="$work/closure"
mkdir -p "$closure"/{indirect,hook,internal/storetest,plain,testonly,variable,varbridge,nested}
printf 'module example.com/closure\n\ngo 1.27.3\n' > "$closure/go.mod"
printf 'package indirect\nimport _ "example.com/closure/hook"\n' > "$closure/indirect/indirect_test.go"
printf 'package hook\nimport _ "example.com/closure/internal/storetest"\n' > "$closure/hook/hook.go"
printf 'package storetest\n' > "$closure/internal/storetest/storetest.go"
cat > "$closure/plain/plain_test.go" << 'EOF'
package plain

import (
	_ "example.com/closure/testonly"
	_ "example.com/closure-other/hook"
	_ "example.com/closure/nested"
)
EOF
printf 'package testonly\n// This package does not use BROKER_TEST_DATABASE_URL.\n' > "$closure/testonly/testonly.go"
cat >> "$closure/testonly/testonly.go" << 'EOF'
const example = `package example
import "example.com/closure/internal/storetest"`
EOF
printf 'package testonly\nimport _ "example.com/closure/internal/storetest"\n' > "$closure/testonly/testonly_test.go"
printf '//go:build ignore\n\npackage testonly\nimport _ "example.com/closure/internal/storetest"\n' > "$closure/testonly/ignored.go"
printf 'module example.com/closure/nested\n\ngo 1.27.3\n' > "$closure/nested/go.mod"
printf 'package nested\nimport _ "example.com/closure/internal/storetest"\n' > "$closure/nested/nested.go"
printf 'package variable\nimport _ "example.com/closure/varbridge"\n' > "$closure/variable/variable_test.go"
printf 'package varbridge\nconst dsn = "DISPATCH_TEST_DATABASE_URL"\n' > "$closure/varbridge/varbridge.go"
for package in own external no_tests; do
  mkdir -p "$closure/$package"
done
printf 'package own\nimport _ "example.com/closure/hook"\n' > "$closure/own/own.go"
printf 'package own\n' > "$closure/own/own_test.go"
printf 'package external\nimport _ "example.com/closure/internal/storetest"\n' > "$closure/external/external.go"
printf 'package external_test\n' > "$closure/external/external_test.go"
printf 'package no_tests\nimport _ "example.com/closure/internal/storetest"\n' > "$closure/no_tests/no_tests.go"
read_run postgres-packages --root "$closure"
check "it exits 0" "$(is "$status" 0)"
check "the indirect package shows every edge to the harness" "$(is "$(pick packages package=indirect postgres why)" $'yes\tindirect/indirect_test.go imports example.com/closure/hook, which imports example.com/closure/internal/storetest')"
check "only real non-test imports of this module are followed" "$(is "$(pick packages package=plain postgres why)" $'no\t-')"
check "a dependency naming a database variable shows the edge and the file" "$(is "$(pick packages package=variable postgres why)" $'yes\tvariable/variable_test.go imports example.com/closure/varbridge, whose varbridge/varbridge.go names DISPATCH_TEST_DATABASE_URL')"
check "an in-package test reaches Postgres through its own non-test imports" \
  "$(is "$(pick packages package=own postgres why)" $'yes\town/own.go imports example.com/closure/hook, which imports example.com/closure/internal/storetest')"
check "an external test also links the package's non-test files" \
  "$(is "$(pick packages package=external postgres why)" $'yes\texternal/external.go imports example.com/closure/internal/storetest')"
check "a Postgres import in a package with no test file does not count" \
  "$(is "$(pick packages package=no_tests postgres why)" $'no\t-')"

# Keep the package paths and import edges of the captured rows without reading the live module.
captured_module="$work/captured-module"
mkdir -p "$captured_module"
cp "$module/go.mod" "$captured_module/go.mod"
capture_source() {
  local file=$1 target=${2:-}
  local package=${file%/*}
  mkdir -p "$captured_module/$package"
  {
    printf 'package fixture\n'
    if [[ -n $target ]]; then
      printf '\nimport _ "%s/%s"\n' "$modpath" "$target"
    fi
  } > "$captured_module/$file"
}
for file in cmd/cipher/pod_concurrent_e2e_test.go cmd/cipherd/account_powers_test.go \
  internal/cipher/api/api_test.go internal/cipher/natscallout/hold_budget_test.go \
  internal/cipher/requests/airlock_test.go internal/cipher/ciphertest/ciphertest.go \
  internal/holdrecord/holdrecordtest/holdrecordtest.go; do
  capture_source "$file" internal/cipher/store/storetest
done
for file in internal/dispatch/api/agent_activity_test.go internal/dispatch/architecture/importer_record_test.go \
  internal/dispatch/legion/intake_test.go internal/dispatch/legionfacts/changes_test.go \
  internal/dispatch/outbox/answer_parties_test.go; do
  capture_source "$file" internal/dispatch/store/storetest
done
capture_source internal/cipher/helper/contract_brokercall_test.go internal/cipher/ciphertest
capture_source internal/holdrecord/journal_clock_test.go internal/holdrecord/holdrecordtest
for package in cmd/dispatch-route-adopt internal/cipherclient internal/fold; do
  capture_source "$package/plain_test.go"
done

# read_captured <fixture records> <command> <arguments>...: use the captured rows' source fixture.
read_captured() {
  local records=$1 command=$2
  shift 2
  read_with "$records" "$command" --root "$captured_module" "$@"
}

echo "case F5 fixture: the cipher helper's tests reach Postgres through ciphertest"
read_run postgres-packages --root "$captured_module"
check "it exits 0" "$(is "$status" 0)"
check "the helper shows its path to the broker harness" "$(contains "$(pick packages package=internal/cipher/helper postgres why)" $'^yes\tinternal/cipher/helper/[^ ][^ ]*_test[.]go imports github[.]com/sjawhar/envoy/internal/cipher/ciphertest, which imports github[.]com/sjawhar/envoy/internal/cipher/store/storetest$')"

echo "case F5 applied: the per-package ratios over five runs of leg 5, whose second waits on Postgres"
out=$five_out
# ratios <job id>: that job-run's six per-package ratios, in the order the factors table prints them.
ratios() { pick factors "id=$1" package_cpu package_wall postgres_package_cpu postgres_package_wall other_package_cpu other_package_wall; }
check "the second run's leg 5: its Postgres packages' wall ratio 1.5 and CPU ratio 1, its other packages' both 1, and over all nine, five of them Postgres ones, CPU 1 and wall 1.5" "$(is "$(ratios $((leg5_job + copy_shift)))" $'1.0000\t1.5000\t1.0000\t1.5000\t1.0000\t1.0000')"
check "each other run's leg 5, whose packages' seconds are each package's median: every ratio 1" "$(is "$(for k in 0 2 3 4; do ratios $((leg5_job + k * copy_shift)); done | sort -u)" $'1.0000\t1.0000\t1.0000\t1.0000\t1.0000\t1.0000')"
check "leg 2 of run 46131638614, whose packages have no directory under --root: its ratios over all its packages, and none in either group" "$(is "$(ratios "$leg2_job")" $'1.0000\t1.0000\tUNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN')"
check "leg 2 of the second run, which kept no artifact: every ratio UNKNOWN, and listed under artifacts not read" "$(is "$(ratios $((leg2_job + copy_shift))):$(pick 'artifacts not read' "id=$((leg2_job + copy_shift))" why)" $'UNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN\tUNKNOWN:no artifact go-test-events-'"$((leg2_job + copy_shift))")"
check "envoy-go-checks, which keeps no artifact, is not listed there" "$(is "$(pick 'artifacts not read' "id=$checks_job" why)" "")"
check "postgres_package_wall is a numeric factor of the decision rule, which the five leg 5 job-runs give" "$(is "$(pick 'statistics: all job-runs, whole wall, Spearman' factor=postgres_package_wall kind n)" $'numeric\t5')"

echo "case P1: cpu sums each package's test rows, its own CPU and its children's apart, leaves nested rows out and lists the others apart"
read_with "$work/run1" cpu --run "$run1" --root "$module"
p1_out=$out
check "it exits 0, and prints nothing on stderr" "$(is "$status:$err" 0:)"
check "the skip counter's ./internal/cipher/api: its two test rows' user_s + sys_s, self, children and wall_s added up" "$(is "$(pick "packages: $skips" package=./internal/cipher/api import_path cpu_s self_s children_s wall_s binaries)" $'github.com/sjawhar/envoy/internal/cipher/api\t0.23\t0.21\t0.00\t0.44\t2')"
check "leg 5's ./clitest, whose CPU is nearly all its children's" "$(is "$(pick "packages: $leg5" package=./clitest import_path cpu_s self_s children_s wall_s binaries)" $'github.com/sjawhar/envoy/clitest\t3.06\t0.08\t2.95\t15.20\t1')"
check "leg 2's ./cmd/cipher: its test row's numbers alone, without the two nested rows under it" "$(is "$(pick "packages: $leg2" package=./cmd/cipher cpu_s self_s children_s wall_s binaries)" $'45.43\t14.27\t31.14\t421.49\t1')"
check "which are counted apart" "$(is "$(pick 'cpu: run' "job=$leg2" test nested)" $'2\t2')"
check "the skip counter's run row is listed apart and out of the total, its list and outside rows apart and in it" "$(is "$(pick "rows apart: $skips" class=run cwd binary cpu_s in_total)|$(pick "rows apart: $skips" class=list binary cpu_s in_total)|$(pick "rows apart: $skips" class=outside cwd cpu_s in_total)" $'packages/envoy\tconnections\t0.01\tno|api.test\t0.06\tyes|/tmp/tmp.gFUlrwAyhK/tree/packages/envoy/internal/dispatch/api\t0.06\tyes')"
check "the skip counter: five test rows, a list, an outside and a run row, and 12.32 s, as its log says" "$(is "$(pick 'cpu: run' "job=$skips" id test list outside run nested bad cpu_s log_cpu_s verdict)" "$skips_job"$'\t5\t1\t1\t1\t0\t0\t12.32\t12.32\tagrees')"
check "a Go job the cut page does not hold is listed as absent" "$(is "$(pick 'cpu: run' "job=$leg1" id verdict)" $'-\tabsent')"
check "it downloaded each of the four artifacts once, by its name, read each one's log, and read no list of artifacts" "$(is "$(count_calls '^run download '):$(count_calls '^api --allow-escape-sequences .*/logs$'):$(count_calls /artifacts)" 4:4:0)"
check "and it leaves no download behind" "$(is "$left" "")"

echo "case P2: a Go job with no artifact, and one whose artifact holds no row, print UNKNOWN and exit 1"
cp -R "$work/run1" "$work/p2"
cp "$fixtures/jobs-$run1-p1.json" "$work/p2/"
rm "$work/p2/artifacts/go-test-events-$alone_job"/cpu/*.json
read_with "$work/p2" cpu --run "$run1" --root "$module"
check "over the whole jobs page and alone's artifact without its rows, cpu exits 1" "$(is "$status" 1)"
check "leg 1, whose artifact gh does not have: UNKNOWN, with what gh said" "$(is "$(pick 'cpu: run' "job=$leg1" cpu_s verdict)" $'UNKNOWN\tUNKNOWN: no artifact go-test-events-140938293923')"
check "alone, whose artifact holds cpu/runner/ and no row: UNKNOWN" "$(is "$(pick 'cpu: run' "job=$alone" cpu_s verdict)" $'UNKNOWN\tUNKNOWN: no row in the cpu/ of artifact go-test-events-'"$alone_job")"
check "stderr names each of the six: legs 1, 3 and 4, race-impossible, natslive and alone" "$(is "$(grep -c '^go_cpu_record.py cpu: .*: UNKNOWN: ' <<< "$err"):$(contains "$err" "^go_cpu_record.py cpu: $alone ($alone_job): UNKNOWN: ")" 6:true)"
check "the jobs that have rows are printed still, and agree" "$(is "$(pick 'cpu: run' "job=$leg5" verdict)" agrees)"
check "and it leaves no download behind" "$(is "$left" "")"

echo "case P3: each job's total is its log's cpu=, and with one row fewer it is not"
out=$p1_out
# logged <job id>: the cpu= of that job's excerpt's go-cpu job: line.
logged() { sed -n 's/.* go-cpu job: .* cpu=\([^ ]*\) .*/\1/p' "$fixtures/log-$1.excerpt.txt"; }
check "each of the four jobs' total is its log's cpu=, and agrees" "$(is "$(for job in "${kept[@]}"; do pick 'cpu: run' "id=$job" cpu_s log_cpu_s verdict; done)" "$(for job in "${kept[@]}"; do printf '%s\t%s\tagrees\n' "$(logged "$job")" "$(logged "$job")"; done)")"
check "leg 5's is 124.42" "$(is "$(pick 'cpu: run' "job=$leg5" cpu_s)" 124.42)"
cp -R "$work/run1" "$work/p3"
rm "$work/p3/artifacts/go-test-events-$leg5_job"/cpu/*-3560.json
read_with "$work/p3" cpu --run "$run1" --root "$module"
check "without leg 5's row of internal/pgmigrate, 97.89 s, cpu exits 1" "$(is "$status" 1)"
check "naming leg 5, its total and its log's, and no other job" "$(is "$err" "go_cpu_record.py cpu: $leg5 ($leg5_job): differs: 26.53 here, 124.42 in its log")"

echo "case P4: cpu reads the artifact as it is laid out: rows in cpu/, the runner's files in cpu/runner/, events beside cpu/"
out=$p1_out
check "leg 5's ten files in cpu/ are its rows, nine test and one run, and none of the files in cpu/runner/ counts, as a row or as a file that is no row" "$(is "$(find "$fixtures/go-test-events-$leg5_job/cpu" -maxdepth 1 -name '*.json' | wc -l):$(pick 'cpu: run' "job=$leg5" test run bad)" $'10:9\t1\t0')"
lacking=""
for job in "${kept[@]}"; do
  if [ ! -s "$fixtures/go-test-events-$job/cpu/runner/stat-start.txt" ] || ! compgen -G "$fixtures/go-test-events-$job/*.jsonl" > /dev/null; then
    lacking+="$job "
  fi
done
check "each kept artifact holds the runner's files in cpu/runner/ and events beside cpu/" "$(is "$lacking" "")"
cp -R "$work/run1" "$work/p4"
for job in "${kept[@]}"; do
  rm -r "$work/p4/artifacts/go-test-events-$job/cpu/runner" "$work/p4/artifacts/go-test-events-$job"/*.jsonl
done
read_with "$work/p4" cpu --run "$run1" --root "$module"
check "with cpu/runner/ and the events taken out of every artifact, cpu prints the same" "$(is "$status:$out" "0:$p1_out")"
cp -R "$work/run1" "$work/p4-bad"
printf '{"v": 1, "id": "1-1",' > "$work/p4-bad/artifacts/go-test-events-$leg5_job/cpu/1-1.json"
# A row the wrapper is still writing, under the dot name it renames into place, is no row yet.
jq -c '.user_s = 100' "$fixtures/go-test-events-$leg5_job/cpu/1795859065694326460-3113.json" | jq -c '.binary = "x.test"' > "$work/p4-bad/artifacts/go-test-events-$leg5_job/cpu/.2-2.json"
read_with "$work/p4-bad" cpu --run "$run1" --root "$module"
check "a file in cpu/ that is no row counts as bad, and a dot file is skipped, so the total and its agreement stand" "$(is "$status:$(pick 'cpu: run' "job=$leg5" test bad cpu_s verdict)" $'0:9\t1\t124.42\tagrees')"

echo "case C1: coverage passes when each package the events show running a test binary has a test row"
read_with "$work/run1" coverage --run "$run1" --root "$module"
c1_out=$out
check "it exits 0, and prints nothing on stderr" "$(is "$status:$err" 0:)"
check "each of the four jobs is covered" "$(is "$(for job in "${kept[@]}"; do pick 'coverage: run' "id=$job" verdict; done | sort -u)" covered)"
check "leg 5: two events files, nine packages that ran a test binary, nine covered" "$(is "$(pick 'coverage: run' "job=$leg5" events_files bad_lines ran covered missing)" $'2\t0\t9\t9\t0')"
check "its internal/pgmigrate, with its one row" "$(is "$(pick "coverage: $leg5" package=github.com/sjawhar/envoy/internal/pgmigrate events rows verdict)" $'ran a test binary\t1\tcovered')"
check "the skip counter's internal/cipher/api, with its two" "$(is "$(pick "coverage: $skips" package=github.com/sjawhar/envoy/internal/cipher/api events rows verdict)" $'ran a test binary\t2\tcovered')"
check "alone's internal/dispatch/docs, whose test binary's build printed a line, ran one all the same" "$(is "$(pick "coverage: $alone" package=github.com/sjawhar/envoy/internal/dispatch/docs events rows verdict)" $'ran a test binary\t1\tcovered')"
check "and it leaves no download behind" "$(is "$left" "")"

echo "case C2: the same with one package's rows removed exits 1 naming that job and package (the negative control of check c-cpu-record)"
cp -R "$work/run1" "$work/c2"
rm "$work/c2/artifacts/go-test-events-$leg5_job"/cpu/*-5951.json
read_with "$work/c2" coverage --run "$run1" --root "$module"
check "without leg 5's row of clitest, coverage exits 1" "$(is "$status" 1)"
check "naming leg 5 and github.com/sjawhar/envoy/clitest, and nothing else" "$(is "$err" "go_cpu_record.py coverage: $leg5 ($leg5_job): github.com/sjawhar/envoy/clitest ran a test binary, and no test or outside row is of it")"
check "whose line in leg 5's table is MISSING" "$(is "$(pick "coverage: $leg5" package=github.com/sjawhar/envoy/clitest events rows verdict)" $'ran a test binary\t0\tMISSING')"
check "and the other jobs are covered still" "$(is "$(pick 'coverage: run' "job=$skips" verdict)" covered)"

echo "case C3: a package with no test files and one that failed to build need no row"
out=$c1_out
check "leg 5's internal/testpg, which has no test files" "$(is "$(pick "coverage: $leg5" package=github.com/sjawhar/envoy/internal/testpg events rows verdict)" $'no test files\t0\tneeds no row')"
check "the hand-made internal/webhook, which failed to build" "$(is "$(pick "coverage: $leg5" package=github.com/sjawhar/envoy/internal/webhook events rows verdict)" $'failed to build\t0\tneeds no row')"
# events_as <dir> <file> <jq filter>: a copy of run 46131638614's fixture in <dir> whose leg 5
# events file <file> is rewritten by <jq filter>, one event a line.
events_as() {
  cp -R "$work/run1" "$1"
  jq -c "$3" "$fixtures/go-test-events-$leg5_job/$2" > "$1/artifacts/go-test-events-$leg5_job/$2"
}
events_as "$work/c3-built" hand-made-build-failed.jsonl 'del(.FailedBuild) | if has("Output") then .Output |= sub(" \\[build failed\\]"; "") else . end'
read_with "$work/c3-built" coverage --run "$run1" --root "$module"
check "the control: without FailedBuild and [build failed], its fail says it ran one, and coverage exits 1 naming it" "$(is "$status:$(contains "$err" "github.com/sjawhar/envoy/internal/webhook ran a test binary")" 1:true)"
events_as "$work/c3-setup" hand-made-build-failed.jsonl 'del(.FailedBuild) | if has("Output") then .Output |= sub("build failed"; "setup failed") else . end'
read_with "$work/c3-setup" coverage --run "$run1" --root "$module"
check "with [setup failed] in their place it needs no row again" "$(is "$status:$(pick "coverage: $leg5" package=github.com/sjawhar/envoy/internal/webhook events verdict)" $'0:failed to build\tneeds no row')"
events_as "$work/c3-pass" database-skips-3q1NYF.jsonl 'if .Package == "github.com/sjawhar/envoy/internal/testpg" and .Action == "skip" then .Action = "pass" else . end'
read_with "$work/c3-pass" coverage --run "$run1" --root "$module"
check "and a package-level pass whose output says [no test files] needs none either" "$(is "$status:$(pick "coverage: $leg5" package=github.com/sjawhar/envoy/internal/testpg events verdict)" $'0:no test files\tneeds no row')"

echo "case C4: list, run, nested and outside rows need no event, and a job with rows and no events is UNKNOWN"
out=$c1_out
check "the skip counter's list and outside rows of internal/dispatch/api, and its test row of a control run, have no events, and need none" "$(is "$(pick "coverage: $skips" package=github.com/sjawhar/envoy/internal/dispatch/api verdict):$(pick 'coverage: run' "job=$skips" verdict)" :covered)"
check "nor do leg 2's nested rows, or any job's run row, of the module's root" "$(is "$(pick "coverage: $leg2" package=github.com/sjawhar/envoy verdict):$(pick 'coverage: run' "job=$leg2" verdict)" :covered)"
cp -R "$work/run1" "$work/c4"
rm "$work/c4/artifacts/go-test-events-$alone_job"/*.jsonl
read_with "$work/c4" coverage --run "$run1" --root "$module"
check "without alone's events, coverage exits 1" "$(is "$status" 1)"
check "printing alone UNKNOWN, and naming it alone on stderr" "$(is "$(pick 'coverage: run' "job=$alone" verdict)|$err" "UNKNOWN: no events: no *.jsonl beside the cpu/ of artifact go-test-events-$alone_job|go_cpu_record.py coverage: $alone ($alone_job): UNKNOWN: no events: no *.jsonl beside the cpu/ of artifact go-test-events-$alone_job")"

echo "case F6: factors refuses a --root that holds no module, as cpu and coverage do, and prints no cause"
# A --root that is not the module's directory (the repository's root, say) gives no package a
# Postgres verdict, so every Postgres and other package ratio would be UNKNOWN and the rule would
# drop those factors from its decision without a word; the reader's usage says such a --root
# exits 2.
noroot="$work/noroot"
mkdir -p "$noroot/internal/x"
read_with "$work/five" factors --runs "${five[@]}" --root "$noroot"
check "factors with a --root that holds no go.mod exits 2" "$(is "$status" 2)"
check "naming that --root" "$(contains "$err" "$noroot")"
check "and prints no decision" "$(is "$(grep -c '^cause: ' <<< "$out" || true)" 0)"

echo "case R0 Bazel events: an invocation's window is its test binary's own CPU rows"
# A Go job's Bazel step, before the graph-only cut, wrote each Go target's events after it ran,
# with no Time, so its window comes from the CPU rows go-cpu-exec recorded while the binary ran:
# the rows whose -test.run selects the file's tests, else the whole-package rows. Two targets of
# one package that ran at once keep their rows.
bazel_art="$work/bazel-events"
mkdir -p "$bazel_art/cpu"
bazel_event() { # bazel_event <file> <package> <test>...
  local file=$1 package=$2 test
  shift 2
  for test in "$@"; do
    printf '{"Action":"run","Package":"%s","Test":"%s"}\n{"Action":"pass","Package":"%s","Test":"%s"}\n' \
      "$package" "$test" "$package" "$test"
  done > "$bazel_art/$file.jsonl"
  printf '{"Action":"pass","Package":"%s","Elapsed":1}\n' "$package" >> "$bazel_art/$file.jsonl"
}
bazel_row() { # bazel_row <id> <start> <wall> <cwd> [-test.run regex]
  local args='[]'
  [[ -z ${5:-} ]] || args=$(jq -cn --arg run "$5" '["-test.run", $run]')
  jq -cn --arg id "$1" --argjson start "$2" --argjson wall "$3" --arg cwd "$4" --argjson args "$args" \
    '{v:1, id:$id, parent:null, binary:"api.test", start:$start, wall_s:$wall, cwd:$cwd, args:$args,
      user_s:1, sys_s:0.5, self_user_s:0, self_sys_s:0, children_user_s:0, children_sys_s:0, exit:0}' \
    > "$bazel_art/cpu/$1.json"
}
api_pkg=github.com/sjawhar/envoy/internal/dispatch/api
bazel_event bazel-legs-1-packages-envoy-internal-dispatch-api-api_test "$api_pkg" TestA TestB
bazel_event bazel-legs-1-packages-envoy-internal-dispatch-api-api_part_test "$api_pkg" TestSlow
bazel_row whole 1796427000.5 30 packages/envoy/internal/dispatch/api
bazel_row part 1796427010.25 5 packages/envoy/internal/dispatch/api '^(TestSlow)$'
bazel_windows=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 -c '
import json
import sys
from pathlib import Path

import go_cpu_record as r

art = Path(sys.argv[1])
invs = r.artifact_invocations(art)
for inv in invs:
    print("window", inv.name, inv.first_ns, inv.last_ns, ",".join(sorted(inv.rows)), sep="\t")
rows = [("test", json.loads(p.read_text())) for p in sorted((art / "cpu").glob("*.json"))]
entry = {"name": r.GO_JOBS[0], "job": {"steps": []}}
for row in r.invocation_rows(entry, rows, invs, "github.com/sjawhar/envoy", None):
    print("row", row.row_id, row.invocation, sep="\t")
' "$bazel_art" 2>&1)
check "the whole-package file's window is its unfiltered row's start and end" \
  "$(contains "$bazel_windows" $'^window\tbazel-legs-1-packages-envoy-internal-dispatch-api-api_test\t1796427000500000000\t1796427030500000000\twhole$')"
check "the part's file takes the row whose -test.run selects its tests" \
  "$(contains "$bazel_windows" $'^window\tbazel-legs-1-packages-envoy-internal-dispatch-api-api_part_test\t1796427010250000000\t1796427015250000000\tpart$')"
check "each row reads under its own file though their times overlap" \
  "$(is "$(grep '^row' <<< "$bazel_windows" | sort)" \
    $'row\tpart\tbazel-legs-1-packages-envoy-internal-dispatch-api-api_part_test\nrow\twhole\tbazel-legs-1-packages-envoy-internal-dispatch-api-api_test')"

echo "case R1: roundtrips selects executions, and keeps invocation, service and exact window"
rt="$work/roundtrips"
captured="$work/roundtrips-captured"
mkdir "$captured"
python3 -m tarfile --filter data -e "$fixtures/roundtrips-captured.tar.xz" "$captured"
rt_names=("envoy-go (leg 1)" "envoy-go (leg 2)" "envoy-go (leg 3)" "envoy-go (leg 4)" "envoy-go (leg 5)"
  "envoy-go (alone share)" "envoy-go (race-impossible share)" "envoy-go (skip counter share)" "envoy-go (natslive share)")
race="envoy-go / envoy-go (race-impossible share)"
helper="$leg2:half-bound:internal/cipher/helper"
api=internal/dispatch/api
default_inv=race-impossible-internal-dispatch-api
stat_inv="$default_inv-pg-stat"
default_key="$race:$default_inv:$api"
pg_stat="$race:$stat_inv:$api"
control1="$skips:control:$api:test:1"
control2="$skips:control:$api:test:2"
outside1="$skips:control:$api:outside:1"
skip_b=143392737792
skip_shared=143385521417
skip_h=143658482325
race_id=143658482553
first_control=1796207604344669754-4937
second_control=1796207639391885173-5121
route_cpu=1796207787269220657-36569
api_cpu=1796235115901761990-4018
stat_cpu=1796235205626365009-9098
solo="$alone:solo:internal/cipher/helper"
rt_start=1796207600
rt_time=2026-12-02T10:33:20

# rt_binary <artifact> <invocation> <package> <offset-s> <Elapsed> <cpu wall> [test.run].
# The offset is within the minute of rt_time. Nonzero suffixes on the event time mimic Go's
# nanoseconds; .start and .wall_s match the wrapper's microsecond fields.
rt_binary() {
  local art=$1 invocation=$2 package=$3 offset=$4 elapsed=$5 cpu_wall=$6 selector=${7:-}
  local id=$((rt_start + offset)) ts start
  start=$id
  # The artifact CPU start is after test2json starts the invocation.
  [[ $invocation == control ]] || start=$id.000001
  printf -v ts '%s:%02d' "${rt_time%:*}" "$((20 + offset))"
  jq -nc --arg id "$id-900" --arg pkg "$package" --arg selector "$selector" --argjson start "$start" \
    --argjson wall "$cpu_wall" '{v:1,id:$id,cwd:("packages/envoy/"+$pkg),binary:("pkg.test"),
      args:(if $selector == "" then [] else ["-test.run="+$selector] end),start:$start,wall_s:$wall,
      user_s:1.25,sys_s:0.25,parent:null}' > "$art/cpu/$id-900.json"
  if [[ $invocation != control ]]; then
    jq -nc --arg package "$modpath/$package" --arg time "$ts" --argjson elapsed "$elapsed" \
      '{Time:($time+".000000001Z"),Action:"start",Package:$package},
       {Time:($time+".999999999Z"),Action:"pass",Package:$package,Elapsed:$elapsed}' \
      > "$art/$invocation.jsonl"
  fi
}

rt_load() {
  local file=$1 at=$2 localhost=$3 container=${4:-200}
  printf '%s\tload\tlocalhost\tsample\t%s\n%s\tload\tcontainer\tsample\t%s\n' \
    "$at" "$localhost" "$at" "$container" >> "$file"
}

rt_probe() {
  local inc=$3 mixed=$4 file="$1/pg/roundtrips-$2.tsv" path kind idle hop
  for path in localhost container; do
    idle=1000
    [[ $path == localhost ]] || idle=800
    for kind in idle delayed; do
      hop=0
      if [[ $kind == delayed ]]; then
        (( inc > 0 )) || continue
        hop=$inc
      fi
      printf '%s\t%s\t%s\t%s\t%s\n' \
        "$((rt_start-20)).000000" "$kind" "$path" serial "$((idle+hop))" \
        "$((rt_start-20)).000000" "$kind" "$path" serial "$((idle+hop-100))" \
        "$((rt_start-20)).000000" "$kind" "$path" serial "$((idle+hop+100))" \
        "$((rt_start-20)).000000" "$kind" "$path" serial "$((idle+hop))" \
        "$((rt_start-19)).000000" "$kind" "$path" concurrent "$((idle+hop))" \
        "$((rt_start-18)).000000" "$kind" "$path" batch "$((idle+hop/100))" \
        "$((rt_start-17)).000000" "$kind" "$path" sleep 1000000 >> "$file"
      if (( mixed )); then
        # 5 ms at zero delay, a delay-bound 6 ms and 11 ms under the two delays.
        printf '%s\t%s\t%s\tmixed\t%s\n' "$((rt_start-16)).000000" "$kind" "$path" \
          "$((hop == 0 ? 5000 : 1000 + hop * 10))" >> "$file"
      fi
    done
  done
}

# rt_job <run> <index>: run and job ids do not collide across copies. Leg 2 was rerun.
rt_job() { echo "$(( $1 * 100 + $2 + ($2 == 1 ? 20 : 0) ))"; }

rt_run() {
  local run=$1 mode=$2 replicate=$3 i id art inc=0 delay_log= sample plain half full1 full2
  local invocation offset=0 wall load package at with_mixed=0
  [[ $mode == default ]] || with_mixed=1
  case $mode in
    delay-0.5ms) inc=500 delay_log="$captured/logs/143658548202.txt" ;;
    delay-1ms) inc=1000 delay_log="$captured/logs/143658663258.txt" ;;
  esac
  jq -nc --argjson id "$run" --arg sha "$sha" \
    '{id:$id,head_sha:$sha,run_attempt:2,created_at:"2026-12-02T10:30:00Z"}' > "$rt/run-$run.json"
  for i in "${!rt_names[@]}"; do
    id=$(rt_job "$run" "$i")
    jq -nc --arg name "envoy-go / ${rt_names[i]}" --argjson id "$id" --argjson run "$run" --argjson i "$i" \
      '{id:$id,run_id:$run,run_attempt:(if $i == 1 then 2 else 1 end),name:$name,status:"completed",
        conclusion:"success",started_at:"2026-12-02T10:30:00Z",completed_at:"2026-12-02T10:38:00Z",
        steps: (if $i == 7 then [{name:"Test the database skip counter",
          started_at:"2026-12-02T10:33:19Z",completed_at:"2026-12-02T10:33:55Z"}] else [] end)}'
  done | jq -cs '.[0] as $leg1 | .[1] as $leg2 |
    [($leg1 | .id += 40 | .run_attempt = 2),
     ($leg2 | .id -= 20 | .run_attempt=1 | .conclusion="failure" |
      .started_at="2026-12-02T10:10:00Z" | .completed_at="2026-12-02T10:11:00Z")] + . |
    {total_count:length,jobs:.}' > "$rt/jobs-$run-all-p1.json"
  for i in "${!rt_names[@]}"; do
    id=$(rt_job "$run" "$i")
    art="$rt/artifacts/go-test-events-$id"
    mkdir -p "$art"/{cpu,pg}
    printf '%s\n' "$mode" > "$art/pg/mode.txt"
    : > "$art/pg/services.tsv"
    rt_probe "$art" postgres "$inc" "$((with_mixed && i != 5))"
    if (( inc > 0 )); then
      grep -F 'service=postgres ' "$delay_log" > "$rt/logs/$id.txt"
    fi
    case $i in
      1)
        while IFS=$'\t' read -r invocation plain half full1 full2 load || [[ -n $invocation ]]; do
          case $mode in
            delay-0.5ms) wall=$half ;;
            delay-1ms) if ((replicate == 1)); then wall=$full1; else wall=$full2; fi ;;
            *) wall=$plain ;;
          esac
          rt_binary "$art" "$invocation" internal/cipher/helper "$offset" "$wall" "$((offset == 0 ? 2 : 1))"
          sample=$((load+inc))
          [[ $invocation != zero-divisor ]] || sample=$load
          rt_load "$art/pg/roundtrips-postgres.tsv" "$((rt_start+offset)).000001" "$sample"
          if (( offset == 0 )); then
            for at in 000000 500000 800000 900000; do
              load=$sample
              case $at in
                000000) load=99000 ;;
                800000) load=ERR ;;
                900000) load=$((sample+100)) ;;
              esac
              rt_load "$art/pg/roundtrips-postgres.tsv" "$rt_start.$at" "$load"
            done
            rt_load "$art/pg/roundtrips-postgres.tsv" "$((rt_start+2)).000001" "$((sample+200))"
            rt_load "$art/pg/roundtrips-postgres.tsv" "$((rt_start+2)).000002" 99000
          fi
          offset=$((offset+4))
        done < "$fixtures/roundtrips-walls.hand-made.tsv"
        rt_binary "$art" same-service internal/cipher/api 1 "$((10+inc/500))" 3
        rt_binary "$art" not-postgres internal/fold 2 10 1
        ;;
      5)
        rt_binary "$art" solo internal/cipher/helper 0 "$((10+inc/100))" 1
        if [[ $mode == sample-alone ]]; then rt_load "$art/pg/roundtrips-postgres.tsv" "$rt_start.100000" 1750; fi
        ;;
      6)
        printf '%s\t%s\n' "$stat_inv" pg-stat-statements > "$art/pg/services.tsv"
        rt_probe "$art" pg-stat-statements "$inc" "$with_mixed"
        if (( inc > 0 )); then
          grep -F 'service=pg-stat-statements ' "$delay_log" >> "$rt/logs/$id.txt"
        fi
        rt_binary "$art" "$default_inv" "$api" 0 10 1
        rt_binary "$art" "$stat_inv" "$api" 5 10 1
        rt_load "$art/pg/roundtrips-postgres.tsv" "$rt_start.100000" "$((500+inc))"
        rt_load "$art/pg/roundtrips-pg-stat-statements.tsv" "$((rt_start+5)).100000" "$((3100+inc))"
        ;;
      7)
        rt_binary "$art" control internal/dispatch/api 0 10 0.046 '^TestFirst$'
        rt_binary "$art" control internal/dispatch/api 4 10 0.046 '^TestSecond$'
        jq -c --argjson start "$((rt_start+8))" '.start=$start | .cwd=("/tmp/tree/"+.cwd) | .args=["-test.list=."]' \
          "$art/cpu/$((rt_start+4))-900.json" > "$art/cpu/$((rt_start+8))-901.json"
        for offset in 0 4 8; do
          rt_load "$art/pg/roundtrips-postgres.tsv" "$((rt_start+offset-1)).990000" "$((500+inc))"
          rt_load "$art/pg/roundtrips-postgres.tsv" "$((rt_start+offset)).200000" "$((600+inc))"
        done
        ;;
      *)
        package=internal/cipher/helper
        case $i in
          2) package=internal/dispatch/legion ;;
          4) package=internal/dispatch/legionfacts ;;
        esac
        rt_binary "$art" same "$package" 0 10 1
        rt_load "$art/pg/roundtrips-postgres.tsv" "$rt_start.500000" "$((500+inc))"
        ;;
    esac
  done
}

mkdir -p "$rt"/{artifacts,logs}
rt_run 91001 plain 1
rt_run 91002 plain 2
rt_run 91003 delay-1ms 1
rt_run 91004 delay-1ms 2
rt_run 91005 delay-0.5ms 1
rt_run 91006 delay-0.5ms 2
rt_run 91007 sample-alone 1
rt_run 91008 sample-alone 2
rt_run 91009 default 1
full=(--runs 91001 91002 --delay-runs 91003 91004 --half-delay-runs 91005 91006)

# This package spends exactly half the wall in its roundtrips row making clones.
clone_art="$rt/artifacts/go-test-events-$(rt_job 91001 6)"
clone_events="$work/storetest-clones.hand-made.jsonl"
jq -cs --arg summary $'storetest clones: n=12 wait_s=1.250 wait_max_s=0.500 create_s=7.750 create_max_s=1.000 open_s=0.875 in_progress_s=5.000 tests_s=6.000\n' \
  '.[0], (.[0] | .Action="output" | .Time |= sub("000000001Z"; "900000000Z") | .Output=$summary), .[1]' \
  "$clone_art/$default_inv.jsonl" > "$clone_events"
cp "$clone_events" "$clone_art/$default_inv.jsonl"

read_captured "$rt" roundtrips --runs 91001
check "one plain run exits 0, prints no error and removes downloads" "$(is "$status:$err:$left" 0::)"
check "leg 2 uses the real rerun job; the carried-over leg 1 uses the original job and artifact" \
  "$(is "$(pick 'roundtrips jobs' "job=$leg2" id attempt conclusion)|$(pick 'roundtrips jobs' "job=$leg1" id attempt)" \
    $'9100121\t2\tsuccess|9100100\t1')"
check "only jobs?filter=all is read, and neither the failed nor the carried-over artifact is requested" \
  "$(is "$(count_calls '/jobs[?]filter=all&per_page=30&page=1$'):$(count_calls /attempts/):$(count_calls 'go-test-events-91001\(01\|40\)')" 1:0:0)"
check "a run without the former aggregator exits 0 and lists all nine jobs" \
  "$(is "$status:$(pick 'roundtrips jobs' run=91001 job)" "0:$(printf 'envoy-go / %s\n' "${rt_names[@]}")")"
check "the indirect cipher helper counts, wall is Elapsed, CPU is user plus system, and no non-Postgres package is listed" \
  "$(is "$(pick 'roundtrips rows' "key=$helper" wall_s cpu_s start end shared)|$(pick 'roundtrips rows' package=internal/fold key)" \
    $'10\t1.5\t1796207600.000001\t1796207602.000001\tshared|')"
check "the p50/p90 exclude samples one microsecond past each end, include the ends, and count ERR; idle is by path" \
  "$(is "$(pick 'roundtrips rows' "key=$helper" localhost_n localhost_errors localhost_p50_us localhost_p90_us localhost_idle_us container_idle_us)" \
    $'4\t1\t700\t900\t1000\t800')"
check "race-impossible's port-5433 invocation reads its own service" \
  "$(is "$(pick 'roundtrips rows' "key=$pg_stat" service localhost_p50_us)" $'pg-stat-statements\t3100')"
clone_columns=(clones_n clones_wait_s clones_create_s clones_open_s clones_in_progress_s mostly_clones)
check "clone figures belong to the package invocation and half its row wall counts as mostly clones" \
  "$(is "$(pick 'roundtrips rows' "key=$default_key" "${clone_columns[@]}")" \
    $'12\t1.25\t7.75\t0.875\t5\tyes')"
check "a second invocation of the same package with no summary has no clone figures" \
  "$(is "$(pick 'roundtrips rows' "key=$pg_stat" "${clone_columns[@]}")" $'-\t-\t-\t-\t-\t-')"
check "alone without its sampler reads not sampled" \
  "$(is "$(pick 'roundtrips rows' "key=$solo" localhost_sampling verdict)" $'not sampled (alone)\tnot judged')"
check "the first two API controls retain separate selectors, and an outside list has no -test.run" \
  "$(is "$(pick 'roundtrips rows' "key=$control1" test_run)|$(pick 'roundtrips rows' "key=$control2" test_run)|$(pick 'roundtrips rows' "key=$outside1" test_run)" \
    '^TestFirst$|^TestSecond$|-')"
check "a short control keeps its CPU window and the before/after sample times" \
  "$(is "$(pick 'roundtrips rows' "key=$control1" start end wall_s localhost_sampling localhost_bracket)" \
    $'1796207600.000000\t1796207600.046000\t0.046\tbracketed\t1796207599.990000,1796207600.200000')"

read_captured "$rt" roundtrips --runs 91009
check "one default run passes" "$(is "$status" 0)"
read_captured "$rt" roundtrips "${full[@]}" --alone-runs 91007 91008
check "the eight hand-made runs pass with plain, half-delay, full-delay and alone arms" "$(is "$status:$err" 0:)"
verdict() { pick 'roundtrips estimates' "key=$leg2:$1:internal/cipher/helper" N bound_s estimate_s verdict t3; }
check "half the wall names; 0.49 of wall does not" \
  "$(is "$(verdict half-bound)|$(verdict below-half)" $'5000\t5\t3.5\tnamed\tno|4900\t4.9\t3.43\t-\tno')"
check "overlapping wall arms refuse to name even with a bound of 0.9" \
  "$(is "$(verdict overlap)" $'9000\t9\t6.3\tinsufficient evidence\tno')"
check "10, 13.5, 18 s is not binding; 10, 14.5, 19 s is" \
  "$(is "$(verdict slack)|$(verdict binding)" \
    $'8000\t8\t5.6\tinsufficient evidence (not binding at 0 ms)\tno|9000\t9\t6.3\tnamed\tno')"
check "the nominal fixtures' serial totals give mean growth of 500 and 1000 us per trip" \
  "$(is "$(pick 'roundtrips estimates' "key=$leg2:binding:internal/cipher/helper" half_added_us full_added_us)" \
    $'500\t1000')"
check "the example load wait stays outside T3; the 16 s estimate enters T3; both shares low names nothing" \
  "$(is "$(verdict load-under-ten)|$(verdict load-over-ten)|$(verdict both-under-half)" \
    $'1000\t1\t6\tload wait, not proven\tno|4000\t4\t16\tload wait, not proven\tyes|1000\t1\t4\t-\tno')"
check "a zero measured divisor is insufficient evidence, not zero round trips" \
  "$(is "$(pick 'roundtrips estimates' "key=$leg2:zero-divisor:internal/cipher/helper" verdict)" 'insufficient evidence')"
check "alone's N is idle-added; its estimate and hop under load use the sample-alone arms" \
  "$(is "$(pick 'roundtrips estimates' "key=$solo" N basis bound_s estimate_s)|$(pick 'roundtrips hops' "id=$(rt_job 91007 5)" load_us)" \
    $'10000\tidle-added\t10\t17.5|1550')"
check "each held-out even chain binds and each mixed control does not" \
  "$(is "$(pick 'roundtrips method' check=chain-binding result | sort -u)|$(pick 'roundtrips method' check=mixed-not-binding result | sort -u)" 'holds|holds')"

# With both runs, below-half has N above 5,000 and binding has a 10 s intercept.
# Without the guarded run, below-half loses its bound and binding misses the plain wall.
guard_job=$(rt_job 91004 1)
guard_leg1=$(rt_job 91004 0)
for run in 91003 91004; do
  art="$rt/artifacts/go-test-events-$(rt_job "$run" 1)"
  events="$art/binding.jsonl"
  elapsed=18
  [[ $run != 91004 ]] || elapsed=20
  mv "$events" "$work/guard-binding-$run"
  jq -c --argjson elapsed "$elapsed" 'if .Action == "pass" then .Elapsed=$elapsed else . end' \
    "$work/guard-binding-$run" > "$events"
done
probe="$rt/artifacts/go-test-events-$guard_job/pg/roundtrips-postgres.tsv"
mv "$probe" "$work/guard-load"
awk -F '\t' -v OFS='\t' -v at="$((rt_start+4)).000001" \
  '$1 == at && $2 == "load" && $3 == "localhost" { $5 -= 100 } { print }' "$work/guard-load" > "$probe"
read_captured "$rt" roundtrips "${full[@]}" --guard-job "$guard_job" --guard-job "$guard_leg1"
check "a row both full-delay arms name remains named, and each guard applies to its own job name" \
  "$(is "$status:$(verdict half-bound)|$(pick 'roundtrips guarded estimates' "key=$helper" guard_job full_delay_arm N bound_s)|$(pick 'roundtrips guarded estimates' "key=$leg1:same:internal/cipher/helper" guard_job | sort -u)" \
    "0:"$'5000\t5\t3.5\tnamed\tno|'"$guard_job"$'\tall\t5000\t5\n'"$guard_job"$'\twithout guarded job\t5000\t5|'"$guard_leg1")"
check "a row that loses its half-wall bound without the guarded job is not named" \
  "$(is "$(verdict below-half)|$(pick 'roundtrips guarded estimates' "key=$leg2:below-half:internal/cipher/helper" N bound_s)" \
    $'5157.894737\t5.157894737\t3.610526316\tinsufficient evidence (slow delay-1ms job-run)\tno|5157.894737\t5.157894737\n4900\t4.9')"
check "the guard refits without the slow job: a row whose bound passes but whose binding fails is not named" \
  "$(is "$(verdict binding)|$(pick 'roundtrips guarded estimates' "key=$leg2:binding:internal/cipher/helper" N bound_s full_wall_s full_added_us line_at_zero_s range_s)" \
    $'9000\t9\t6.3\tinsufficient evidence (slow delay-1ms job-run)\tno|9000\t9\t19\t1000\t10\t2\n8000\t8\t18\t1000\t11\t0')"
mv "$work/guard-load" "$probe"
for run in 91003 91004; do
  art="$rt/artifacts/go-test-events-$(rt_job "$run" 1)"
  mv "$work/guard-binding-$run" "$art/binding.jsonl"
done

read_captured "$rt" roundtrips "${full[@]}"
check "without an alone arm its estimate is not sampled, but the bound remains" \
  "$(is "$status:$(pick 'roundtrips estimates' "key=$solo" N basis bound_s estimate_s)" $'0:10000\tidle-added\t10\tnot sampled (alone)')"
read_captured "$rt" roundtrips --runs 91001 91002 --delay-runs 91003 91004
check "without a half-delay arm all estimates are not judged" \
  "$(is "$status:$(pick 'roundtrips estimates' basis=load-added verdict | sort -u):$(pick 'roundtrips estimates' basis=idle-added verdict | sort -u)" \
    '0:not judged:not judged')"

# This package wall is 10 s plus 9,000 times the measured mean growth per trip.
# Treating 525 and 1,020 us as 500 and 1,000 us would put its intercept at 10.27 s.
# Let odd growth be 80% of the whole-burst mean growth and even growth 120%.
# Raise the delayed runs' own idle burst without changing the plain arm's idle baseline.
for run in 91003 91004 91005 91006; do
  art="$rt/artifacts/go-test-events-$(rt_job "$run" 1)"
  probe="$art/pg/roundtrips-postgres.tsv"
  events="$art/binding.jsonl"
  case $run in
    91003) growth=1010; concurrent=2005; elapsed=19.18 ;;
    91004) growth=1030; concurrent=2025; elapsed=19.18 ;;
    91005) growth=515; concurrent=1510; elapsed=14.725 ;;
    91006) growth=535; concurrent=1530; elapsed=14.725 ;;
  esac
  nominal=1000
  [[ $run -lt 91005 ]] || nominal=500
  mv "$probe" "$work/binding-$run.tsv"
  mv "$events" "$work/binding-$run.jsonl"
  awk -F '\t' -v OFS='\t' -v growth="$growth" -v nominal="$nominal" -v concurrent="$concurrent" '
    $3 == "localhost" && $4 == "serial" {
      if ($2 == "idle") $5 += 40
      if ($2 == "delayed") $5 += (++trip % 2 ? 4 : 6) * growth / 5 - nominal
    }
    $2 == "delayed" && $3 == "localhost" && $4 == "concurrent" { $5 = concurrent }
    { print }
  ' "$work/binding-$run.tsv" > "$probe"
  jq -c --argjson elapsed "$elapsed" 'if .Action == "pass" then .Elapsed=$elapsed else . end' \
    "$work/binding-$run.jsonl" > "$events"
done
read_captured "$rt" roundtrips "${full[@]}"
check "the package binds at the serial mean growth of 525 and 1020 us, not at the nominal delay" \
  "$(is "$status:$(pick 'roundtrips estimates' "key=$leg2:binding:internal/cipher/helper" half_added_us full_added_us verdict)" \
    $'0:525\t1020\tnamed')"
leg2_localhost="$leg2 / postgres / localhost"
check "the even chain binds on odd mean growth while mixed uses the full serial mean growth" \
  "$(is "$(pick 'roundtrips method' "where=$leg2_localhost" check figures result)" \
    $'chain-binding\thalf_added_ms_per_trip=0.42 full_added_ms_per_trip=0.816 plain_ms=1.9 half_ms=3.16 full_ms=4.348 line_at_zero_ms=1.9 range_ms=0.048\tholds\nmixed-not-binding\thalf_added_ms_per_trip=0.525 full_added_ms_per_trip=1.02 plain_ms=5 half_ms=6 full_ms=11 line_at_zero_ms=0.696969697 range_ms=0 plain_max_ms=5 full_min_ms=11\tholds')"
for run in 91003 91004 91005 91006; do
  art="$rt/artifacts/go-test-events-$(rt_job "$run" 1)"
  mv "$work/binding-$run.tsv" "$art/pg/roundtrips-postgres.tsv"
  mv "$work/binding-$run.jsonl" "$art/binding.jsonl"
done

# A fixed 2.5 ms wait beside the even chain outlasts it only in the plain arm.
for run in 91001 91002; do
  probe="$rt/artifacts/go-test-events-$(rt_job "$run" 1)/pg/roundtrips-postgres.tsv"
  mv "$probe" "$work/chain-wait-$run.tsv"
  awk -F '\t' -v OFS='\t' '$2 == "idle" && $3 == "localhost" && $4 == "serial" && ++trip % 2 == 0 { $5 += 300 } { print }' \
    "$work/chain-wait-$run.tsv" > "$probe"
done
read_captured "$rt" roundtrips "${full[@]}"
check "a fixed wait outlasting the plain even chain fails its binding check" \
  "$(is "$status:$(pick 'roundtrips method' "where=$leg2_localhost" check figures result | grep -F $'chain-binding\t')" \
    $'1:chain-binding\thalf_added_ms_per_trip=0.5 full_added_ms_per_trip=1 plain_ms=2.5 half_ms=2.9 full_ms=3.9 line_at_zero_ms=1.9 range_ms=0\tfails')"
for run in 91001 91002; do
  mv "$work/chain-wait-$run.tsv" "$rt/artifacts/go-test-events-$(rt_job "$run" 1)/pg/roundtrips-postgres.tsv"
done

rt_refuses() {
  local reason=$1
  shift
  read_captured "$rt" roundtrips "$@"
  check "$reason is refused on stderr before any table" "$(is "$status:$(contains "$err" "$reason"):$out" 1:true:)"
}
echo "case R2: invalid inputs, inventories and calibration"
rt_refuses 'two runs needed' --runs 91001 --delay-runs 91003 91004 --half-delay-runs 91005 91006
rt_refuses 'run ids given more than once' --runs 91001 91001
rt_refuses 'not allowed in --delay-runs' --runs 91001 --delay-runs 91005
rt_refuses 'not allowed in --alone-runs' --runs 91001 --alone-runs 91002
rt_refuses 'different modes' --runs 91001 91007
rt_refuses 'not allowed in --runs' --runs 91003
plain_job=$(rt_job 91001 1)
rt_refuses "--guard-job $plain_job: no such job in --delay-runs" "${full[@]}" --guard-job "$plain_job"
read_captured "$rt" roundtrips --runs 91001 --guard-job not-a-job
check "an invalid guard job id exits 2 before downloading anything" \
  "$(is "$status:$calls:$(contains "$err" "argument --guard-job: 'not-a-job' is no job id")" 2::true)"
cp "$rt/run-91003.json" "$work/other-sha"
jq -c '.head_sha = "other"' "$work/other-sha" > "$rt/run-91003.json"
rt_refuses 'head SHA' --runs 91001 --delay-runs 91003
mv "$work/other-sha" "$rt/run-91003.json"

for i in 5 6; do
  job=$(rt_job 91003 "$i")
  log="$rt/logs/$job.txt"
  mv "$log" "$work/with-delay"
  service=postgres
  [[ $i == 5 ]] || service=pg-stat-statements
  sed "/service=$service /d" "$work/with-delay" > "$log"
  rt_refuses "no netem delay 1ms for $service" --runs 91001 --delay-runs 91003
  mv "$work/with-delay" "$log"
done
page="$rt/jobs-91001-all-p1.json"
mv "$page" "$work/with-natslive"
jq -c '.jobs |= map(select(.name | endswith("(natslive share)") | not)) | .total_count -= 1' "$work/with-natslive" > "$page"
rt_refuses 'missing envoy-go / envoy-go (natslive share)' --runs 91001
mv "$work/with-natslive" "$page"
cp "$page" "$work/one-page"
jq -c '.jobs[:-1] as $jobs | {total_count:31,jobs:($jobs+[range(($jobs|length);30)|{id:.,name:("unrelated "+tostring)}])}' \
  "$work/one-page" > "$page"
jq -c '{total_count:31,jobs:[.jobs[-1]]}' "$work/one-page" > "$rt/jobs-91001-all-p2.json"
read_captured "$rt" roundtrips --runs 91001
check "all-attempt jobs finds natslive on the second page and reads no third page" \
  "$(is "$status:$(count_calls '/jobs[?]filter=all&per_page=30&page=[12]$'):$(count_calls '/jobs[?]filter=all&per_page=30&page=3$')" 0:2:0)"
rm "$rt/jobs-91001-all-p2.json"
mv "$work/one-page" "$page"

art="$rt/artifacts/go-test-events-$(rt_job 91001 1)"
cp "$art/half-bound.jsonl" "$art/duplicate.jsonl"
rt_refuses 'CPU row .*multiple invocation windows' --runs 91001
rm "$art/duplicate.jsonl"
mv "$art/cpu/$rt_start-900.json" "$work/removed-helper"
rt_refuses 'half-bound:internal/cipher/helper.*no CPU row' --runs 91001
mv "$work/removed-helper" "$art/cpu/$rt_start-900.json"
race_art="$rt/artifacts/go-test-events-$(rt_job 91001 6)"
mv "$race_art/cpu/$((rt_start+5))-900.json" "$work/removed-pg-stat"
mv "$race_art/race-impossible-internal-dispatch-api-pg-stat.jsonl" "$work/removed-invocation"
rt_refuses 'race-impossible-internal-dispatch-api-pg-stat.*no CPU row' --runs 91001
mv "$work/removed-pg-stat" "$race_art/cpu/$((rt_start+5))-900.json"
mv "$work/removed-invocation" "$race_art/race-impossible-internal-dispatch-api-pg-stat.jsonl"
# A Bazel run's pg-stat events are the file bazel-test writes for api_pg_stat_test: in the
# race-impossible unit now, under its first run, shard and attempt (-1-0-1); in that unit with no
# such suffix before; and in a unit of its own (pg-stat) before that. The race job's probe declares
# that name: it reads on the same service.
for bazel_stat_inv in bazel-race-impossible-1-packages-envoy-internal-dispatch-api-api_pg_stat_test-1-0-1 \
  bazel-race-impossible-1-packages-envoy-internal-dispatch-api-api_pg_stat_test \
  bazel-pg-stat-1-packages-envoy-internal-dispatch-api-api_pg_stat_test; do
  mv "$race_art/$stat_inv.jsonl" "$race_art/$bazel_stat_inv.jsonl"
  cp "$race_art/pg/services.tsv" "$work/stat-services"
  printf '%s\t%s\n' "$bazel_stat_inv" pg-stat-statements > "$race_art/pg/services.tsv"
  read_captured "$rt" roundtrips --runs 91001
  check "a Bazel run's pg-stat invocation, declared under its own name ($bazel_stat_inv), reads its own service" \
    "$(is "$status:$(pick 'roundtrips rows' "key=$race:$bazel_stat_inv:$api" service localhost_p50_us)" $'0:pg-stat-statements\t3100')"
  mv "$race_art/$bazel_stat_inv.jsonl" "$race_art/$stat_inv.jsonl"
  mv "$work/stat-services" "$race_art/pg/services.tsv"
done

printf '%s\t%s\n' half-bound private > "$art/pg/services.tsv"
rt_load "$art/pg/roundtrips-private.tsv" "$rt_start.100000" 7200 4800
sed '/load/d' "$art/pg/roundtrips-postgres.tsv" >> "$art/pg/roundtrips-private.tsv"
read_captured "$rt" roundtrips --runs 91001
check "the declared second service uses its own samples and does not share with another service" \
  "$(is "$status:$(pick 'roundtrips rows' "key=$helper" service localhost_p50_us shared)" $'0:private\t7200\talone')"
rm "$art/pg/roundtrips-private.tsv"
rt_refuses 'roundtrips-private.tsv' --runs 91001
: > "$art/pg/services.tsv"

skip_art="$rt/artifacts/go-test-events-$(rt_job 91001 7)"
mv "$skip_art/pg/roundtrips-postgres.tsv" "$work/with-load"
sed '/load/d' "$work/with-load" > "$skip_art/pg/roundtrips-postgres.tsv"
rt_load "$skip_art/pg/roundtrips-postgres.tsv" 1796207580.000000 500
rt_refuses 'control:internal/dispatch/api:test:1.*UNKNOWN' --runs 91001
rt_load "$skip_art/pg/roundtrips-postgres.tsv" 1796207600.200000 600
read_captured "$rt" roundtrips --runs 91001
check "with a sample within 10 s, the bracket gives both neighbors' times even if one is farther away" \
  "$(is "$status:$(pick 'roundtrips rows' "key=$control1" localhost_sampling localhost_bracket)" \
    $'0:bracketed\t1796207580.000000,1796207600.200000')"
mv "$work/with-load" "$skip_art/pg/roundtrips-postgres.tsv"
mv "$skip_art" "$work/synthetic-skip"
cp -R "$fixtures/go-test-events-$skip_b" "$skip_art"
rt_refuses 'skip counter.*no pg/' --runs 91001
rm -r "$skip_art"
mv "$work/synthetic-skip" "$skip_art"
control="$rt/artifacts/go-test-events-$(rt_job 91002 7)/cpu/$((rt_start+4))-900.json"
mv "$control" "$work/missing-control"
rt_refuses 'row inventory differs:.*control:internal/dispatch/api:test:2' --runs 91001 91002
mv "$work/missing-control" "$control"

probe="$rt/artifacts/go-test-events-$(rt_job 91003 5)/pg/roundtrips-postgres.tsv"
mv "$probe" "$work/with-delayed"
sed '/delayed/d' "$work/with-delayed" > "$probe"
rt_refuses 'alone.*no delayed burst' --runs 91001 --delay-runs 91003
mv "$work/with-delayed" "$probe"

art="$rt/artifacts/go-test-events-$(rt_job 91003 0)"
probe="$art/pg/roundtrips-postgres.tsv"
mv "$probe" "$work/valid-tsv"
sed $'s/delayed\tlocalhost\tconcurrent\t2000/delayed\tlocalhost\tconcurrent\t1000/' "$work/valid-tsv" > "$probe"
read_captured "$rt" roundtrips "${full[@]}"
check "a bad concurrent calibration invalidates the method and every verdict" \
  "$(is "$status:$(pick 'roundtrips method' check=concurrent-delay result | sort -u | paste -sd ,):$(pick 'roundtrips estimates' basis=load-added verdict | sort -u)" \
    '1:fails,holds:method invalid')"
mv "$work/valid-tsv" "$probe"

# Give the alone job 1,000 serial trips on each path without changing another job's probes.
for run in 91003 91004; do
  probe="$rt/artifacts/go-test-events-$(rt_job "$run" 5)/pg/roundtrips-postgres.tsv"
  localhost_growth=9900
  container_growth=10100
  serial_shift=0
  if [[ $run == 91004 ]]; then
    localhost_growth=6462
    container_growth=10000
    serial_shift=19
  fi
  mv "$probe" "$work/batch-$run.tsv"
  awk -F '\t' -v OFS='\t' -v localhost="$localhost_growth" -v container="$container_growth" -v shift="$serial_shift" '
    $4 == "serial" {
      if ($2 == "delayed" && $3 == "localhost") $5 += shift
      for (i = 0; i < 250; ++i) print
      next
    }
    $2 == "delayed" && $4 == "batch" { $5 = ($3 == "localhost" ? 1000 + localhost : 800 + container) }
    { print }
  ' "$work/batch-$run.tsv" > "$probe"
done
read_captured "$rt" roundtrips "${full[@]}"
check "batch growth of 0.99% holds, 1.01% fails, 6,462 us of 1,019,000 us holds, and exactly 1% holds" \
  "$(is "$status:$(for run in 91003 91004; do
    for path in localhost container; do
      pick 'roundtrips method' "where=$alone ($(rt_job "$run" 5)) / postgres / $path" check figures result |
        grep -F $'batch-delay\t' | cut -f2-
    done
  done)" $'1:idle_us=1000 delayed_us=10900 growth_us=9900 serial_growth_us=1000000 bound_us=10000\tholds\nidle_us=800 delayed_us=10900 growth_us=10100 serial_growth_us=1000000 bound_us=10000\tfails\nidle_us=1000 delayed_us=7462 growth_us=6462 serial_growth_us=1019000 bound_us=10190\tholds\nidle_us=800 delayed_us=10800 growth_us=10000 serial_growth_us=1000000 bound_us=10000\tholds')"
for run in 91003 91004; do
  probe="$rt/artifacts/go-test-events-$(rt_job "$run" 5)/pg/roundtrips-postgres.tsv"
  mv "$work/batch-$run.tsv" "$probe"
done

# Plain localhost sleeps are 1,000,000 and 1,000,200 us.
for run in 91002 91003 91004 91005 91006; do
  probe="$rt/artifacts/go-test-events-$(rt_job "$run" 0)/pg/roundtrips-postgres.tsv"
  kind=delayed
  case $run in
    91002) kind=idle; slept=1000200 ;;
    91003) slept=1005100 ;; # 4.9 ms longer
    91004) slept=1005300 ;; # 5.1 ms longer
    91005) slept=999900 ;;  # shorter than both
    91006) slept=1005200 ;; # exactly 5 ms longer
  esac
  mv "$probe" "$work/sleep-$run.tsv"
  sed -E "/$kind"$'\tlocalhost\tsleep\t'"/s/1000000$/$slept/" "$work/sleep-$run.tsv" > "$probe"
done
read_captured "$rt" roundtrips "${full[@]}"
check "a sleep 4.9 ms longer holds; 5.1 ms and 5 ms fail; a shorter sleep holds" \
  "$(is "$status:$(for run in 91003 91004 91005 91006; do
    pick 'roundtrips method' "where=$leg1 ($(rt_job "$run" 0)) / postgres / localhost" check figures result |
      grep -F $'sleep-delay\t' | cut -f2-
  done)" $'1:delayed_us=1005100 plain_max_us=1000200 extra_bound_us=5000\tholds\ndelayed_us=1005300 plain_max_us=1000200 extra_bound_us=5000\tfails\ndelayed_us=999900 plain_max_us=1000200 extra_bound_us=5000\tholds\ndelayed_us=1005200 plain_max_us=1000200 extra_bound_us=5000\tfails')"
for run in 91002 91003 91004 91005 91006; do
  probe="$rt/artifacts/go-test-events-$(rt_job "$run" 0)/pg/roundtrips-postgres.tsv"
  mv "$work/sleep-$run.tsv" "$probe"
done

for run in 91003 91004 91005 91006; do
  events="$rt/artifacts/go-test-events-$(rt_job "$run" 2)/same.jsonl"
  mv "$events" "$rt/legion-$run"
  elapsed=15
  [[ $run == 91003 || $run == 91004 ]] || elapsed=12.5
  jq -c --argjson elapsed "$elapsed" 'if .Action == "pass" then .Elapsed=$elapsed else . end' \
    "$rt/legion-$run" > "$events"
done
read_captured "$rt" roundtrips "${full[@]}"
check "naming the NATS negative control invalidates every verdict, even with the calibrations intact" \
  "$(is "$status:$(pick 'roundtrips method' check=negative-control result | sort | paste -sd ,):$(pick 'roundtrips estimates' basis=load-added verdict | sort -u)" \
    '1:fails,holds:method invalid')"
for run in 91003 91004 91005 91006; do
  mv "$rt/legion-$run" "$rt/artifacts/go-test-events-$(rt_job "$run" 2)/same.jsonl"
done

rt_missing="$work/roundtrips-missing-control"
cp -R "$rt" "$rt_missing"
for run in 91001 91002 91003 91004 91005 91006; do
  art="$rt_missing/artifacts/go-test-events-$(rt_job "$run" 2)"
  # Keep the job's CPU and probe evidence but remove the control from every arm.
  rt_binary "$art" same internal/fold 0 10 1
done
read_captured "$rt_missing" roundtrips "${full[@]}"
check "a missing negative control invalidates the method and names internal/dispatch/legion" \
  "$(is "$status:$(contains "$out" '^method invalid$'):$(pick 'roundtrips method' where=internal/dispatch/legion check figures result)" \
    $'1:true:negative-control\tno estimate rows\tfails')"

echo "case R3: coverage does not read pg/ or controls/"
cp -R "$work/run1" "$work/coverage-rt"
art="$work/coverage-rt/artifacts/go-test-events-$leg5_job"
mkdir -p "$art/pg" "$art/controls/database-skips.test.sh/case"
printf 'not an event\n' > "$art/pg/roundtrips-postgres.tsv"
printf '{"Package":"%s/not-in-the-cpu-rows","Action":"run","Test":"TestMissing"}\n' "$modpath" \
  > "$art/controls/database-skips.test.sh/case/database-skips-a1b2c3.jsonl"
read_with "$work/coverage-rt" coverage --run "$run1" --root "$module"
check "coverage prints precisely the same tables as with neither directory" "$(is "$status:$out" "0:$c1_out")"

echo "case R4: captured pre-probe skip counter matches independently of nested control events"
# Give the ranked-control capture a hand-made probe; the overlapping-step check uses only the
# other capture's CPU rows, events and job steps.
rt_id=$(rt_job 91009 7)
skip_art="$rt/artifacts/go-test-events-$rt_id"
mv "$skip_art" "$work/default-skip"
page="$rt/jobs-91009-all-p1.json"
cp "$page" "$work/default-page"
for old_id in "$skip_b" "$skip_shared"; do
  cp -R "$fixtures/go-test-events-$old_id" "$skip_art"
  if [[ $old_id == "$skip_b" ]]; then
    mkdir "$skip_art/pg"
    printf 'default\n' > "$skip_art/pg/mode.txt"
    rt_probe "$skip_art" postgres 0 0
    jq -c --argjson id "$rt_id" --argjson old "$old_id" --slurpfile history "$fixtures/jobs-skip-history.excerpt.json" \
      '(.jobs[] | select(.id==$id)).steps=($history[0].jobs[] | select(.id==$old).steps)' "$work/default-page" > "$page"
    # Put one load point immediately before and one after each binary's CPU window.
    while read -r start end; do
      printf -v before '%d.%06d' "$(((start-10000)/1000000))" "$(((start-10000)%1000000))"
      printf -v after '%d.%06d' "$(((end+100000)/1000000))" "$(((end+100000)%1000000))"
      rt_load "$skip_art/pg/roundtrips-postgres.tsv" "$before" 500
      rt_load "$skip_art/pg/roundtrips-postgres.tsv" "$after" 600
    done < <(jq -r 'select((.binary | endswith(".test")) and (.args|all(startswith("-test.list")|not))) |
      [(.start*1000000|round), ((.start+.wall_s)*1000000|round)] | @tsv' "$skip_art"/cpu/*.json)
    read_captured "$rt" roundtrips --runs 91009
    check "the captured first and second API controls keep their ranked keys" \
      "$(is "$status:$(pick 'roundtrips rows' "key=$control1" row_id)|$(pick 'roundtrips rows' "key=$control2" row_id)" "0:$first_control|$second_control")"
    check "the first captured API control has the real window; the hand-made samples bracket it" \
      "$(is "$(pick 'roundtrips rows' "key=$control1" start end localhost_sampling localhost_bracket)" \
        $'1796207604.344670\t1796207604.393681\tbracketed\t1796207604.334670,1796207604.493681')"
    check "the backend-count writer's random suffix does not enter the row key" \
      "$(contains "$out" "$skips:backend-count#1:internal/cipher/api")"
    first="$skip_art/cpu/$first_control.json"
    second="$skip_art/cpu/$second_control.json"
    jq -c --slurpfile second "$second" '.start=$second[0].start' "$first" > "$work/swapped-first"
    jq -c --slurpfile first "$first" '.start=$first[0].start' "$second" > "$work/swapped-second"
    mv "$work/swapped-first" "$first"
    mv "$work/swapped-second" "$second"
    read_captured "$rt" roundtrips --runs 91009
    check "swapping those starts reverses the rank-to-row mapping without renaming selectors" \
      "$(is "$status:$(pick 'roundtrips rows' "key=$control1" row_id)|$(pick 'roundtrips rows' "key=$control2" row_id)" \
        "0:$second_control|$first_control")"
  else
    # Invoke the shared matcher on all packages, including the non-Postgres route adopter.
    overlap=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 -c '
import go_cpu_record as r
import json
from pathlib import Path
import sys

artifact, history, root = map(Path, sys.argv[1:])
job = json.loads(history.read_text())["jobs"][1]
binaries = r.invocation_rows({"name":job["name"], "job":job}, r.read_rows(artifact / "cpu")[0],
                             r.artifact_invocations(artifact), r.module_of(root), lambda _: True)
row, = [row for row in binaries if row.package == "cmd/dispatch-route-adopt"]
print(row.key, r.unix_us(row.start), row.wall_s, sep="\t")
' "$skip_art" "$fixtures/jobs-skip-history.excerpt.json" "$captured_module")
    check "events win when two widened job steps both hold the captured route adopter's start" \
      "$(is "$overlap" "$skips:route-adopter:cmd/dispatch-route-adopt"$'\t1796207292.710921\t11.802')"
  fi
  rm -r "$skip_art"
done
mv "$work/default-skip" "$skip_art"
mv "$work/default-page" "$page"

echo "case R5: the instrumented GitHub captures"
default=46936024858
captured_plain=(46936033300 46936041217)
captured_full=(46936068368 46936077108)
captured_half=(46936049283 46936059130)
captured_alone=(46936086666 46936097166)
captured_delay=(--runs "${captured_plain[@]}" --delay-runs "${captured_full[@]}")
captured_judge=("${captured_delay[@]}" --half-delay-runs "${captured_half[@]}")
capture_leg2="$captured/artifacts/go-test-events-143658482392"
capture_skip="$captured/artifacts/go-test-events-$skip_h"
capture_helper="$leg2:database-skips#1:internal/cipher/helper"
capture_solo="$alone:alone-cmd-cipher:cmd/cipher"
first_api=1796235164376027266-4981
second_api=1796235167533844451-5105

read_captured "$captured" roundtrips --runs "$default"
check "the captured default command exits 0" "$(is "$status:$err" 0:)"
check "the carried-over leg 2 reads attempt 1 and the rerun alone reads attempt 2" \
  "$(is "$(pick 'roundtrips jobs' "job=$leg2" id attempt)|$(pick 'roundtrips jobs' "job=$alone" id attempt)" \
    $'143658482392\t1|143703257190\t2')"
check "neither the carried-over id nor the failed alone id is downloaded" \
  "$(is "$(count_calls go-test-events-143703260177):$(count_calls go-test-events-143658482355)" 0:0)"
check "leg 2's captured helper is shared and gives Elapsed, loaded percentiles and idle separately" \
  "$(is "$(pick 'roundtrips rows' "key=$capture_helper" wall_s shared localhost_p50_us localhost_p90_us localhost_idle_us)" \
    $'85.61\tshared\t484\t1694\t155')"
check "leg 2's captured cipherclient CPU row does not use a harness and is not listed" \
  "$(is "$(jq -r .cwd "$capture_leg2/cpu/1796235248404027366-15407.json"):$(pick 'roundtrips rows' package=internal/cipherclient key)" \
    'packages/envoy/internal/cipherclient:')"
check "the captured port-5433 API row reads its own service's 390 and 162 µs p50s" \
  "$(is "$(pick 'roundtrips rows' "key=$pg_stat" service localhost_p50_us container_p50_us)" \
    $'pg-stat-statements\t390\t162')"
check "the captured first short API control prints its window and both neighboring sample times" \
  "$(is "$(pick 'roundtrips rows' "key=$control1" start end localhost_sampling localhost_bracket)" \
    $'1796235164.376027\t1796235164.428611\tbracketed\t1796235164.248898,1796235164.449836')"
api_rank_signature() {
  pick 'roundtrips rows' "key=$control1" row_id test_run
  pick 'roundtrips rows' "key=$control2" row_id test_run
}
signature=$(for file in "$capture_skip/cpu/$first_api.json" "$capture_skip/cpu/$second_api.json"; do
  jq -r '[.id,(.args[]|select(startswith("-test.run="))|ltrimstr("-test.run="))]|@tsv' "$file"
done)
check "the first two captured API test controls keep their exact rank and selector" \
  "$(is "$(api_rank_signature)" "$signature")"
check "the captured outside controls retain all three ranks; the list has no test selector" \
  "$(is "$(for rank in 1 2 3; do pick 'roundtrips rows' "key=$skips:control:internal/dispatch/api:outside:$rank" row_id; done)|$(pick 'roundtrips rows' "key=$skips:control:internal/dispatch/api:outside:3" test_run)" \
    $'1796235237213166282-8841\n1796235257589418033-10178\n1796235260445555127-10244|-')"

capture_variant="$work/captured-controls-swapped"
cp -R "$captured" "$capture_variant"
changed_skip="$capture_variant/artifacts/go-test-events-$skip_h"
jq -c --slurpfile cpu "$capture_skip/cpu/$second_api.json" '.start=$cpu[0].start' \
  "$capture_skip/cpu/$first_api.json" > "$changed_skip/cpu/$first_api.json"
jq -c --slurpfile cpu "$capture_skip/cpu/$first_api.json" '.start=$cpu[0].start' \
  "$capture_skip/cpu/$second_api.json" > "$changed_skip/cpu/$second_api.json"
read_captured "$capture_variant" roundtrips --runs "$default"
check "swapping the two captured starts makes the exact selector check fail" \
  "$(is "$status:$(is "$(api_rank_signature)" "$signature"):$(pick 'roundtrips rows' "key=$control1" row_id)" "0:false:$second_api")"

capture_variant="$work/captured-control-without-samples"
cp -R "$captured" "$capture_variant"
changed_skip="$capture_variant/artifacts/go-test-events-$skip_h"
awk -F '\t' '$2!="load" || $1<1796235154.376027 || $1>1796235174.428611' \
  "$capture_skip/pg/roundtrips-postgres.tsv" > "$changed_skip/pg/roundtrips-postgres.tsv"
read_captured "$capture_variant" roundtrips --runs "$default"
check "erasing the captured first control's neighboring 10 s refuses the run by row key" \
  "$(is "$status:$(contains "$err" "$control1:.*UNKNOWN"):$out" 1:true:)"

read_captured "$captured" coverage --run "$default"
check "coverage also reports the carried-over leg's original artifact id and attempt" \
  "$(is "$status:$(pick 'coverage: run' "job=$leg2" id attempt)" $'0:143658482392\t1')"
with_controls="$status:$out"
capture_variant="$work/captured-without-non-top-level"
cp -R "$captured" "$capture_variant"
changed_skip="$capture_variant/artifacts/go-test-events-$skip_h"
rm -r -- "$changed_skip/controls" "$changed_skip/pg"
read_captured "$capture_variant" coverage --run "$default"
check "coverage ignores the real artifact's nested controls and pg/" \
  "$(is "$with_controls" "0:$out")"

capture_variant="$work/captured-missing-5433"
cp -R "$captured" "$capture_variant"
changed_race="$capture_variant/artifacts/go-test-events-$race_id"
rm "$changed_race/cpu/$stat_cpu.json" "$changed_race/$stat_inv.jsonl"
read_captured "$capture_variant" roundtrips --runs "$default"
check "losing the real 5433 event and CPU record refuses the declared invocation" \
  "$(is "$status:$(contains "$err" 'race-impossible-internal-dispatch-api-pg-stat.*no CPU row'):$out" 1:true:)"

read_captured "$captured" roundtrips --runs "${captured_plain[0]}"
check "the captured plain alone artifact passes and has no sampler" \
  "$(is "$status:$(pick 'roundtrips rows' "key=$capture_solo" localhost_sampling)" '0:not sampled (alone)')"
for service_and_job in 'pg-stat-statements 143658663258' 'postgres 143658663231'; do
  read -r service job <<<"$service_and_job"
  capture_variant="$work/captured-missing-delay-$job"
  cp -R "$captured" "$capture_variant"
  sed "/service=$service /d" "$captured/logs/$job.txt" > "$capture_variant/logs/$job.txt"
  read_captured "$capture_variant" roundtrips --runs "${captured_plain[0]}" --delay-runs "${captured_full[0]}"
  check "removing the captured $job netem line for $service is refused" \
    "$(is "$status:$(contains "$err" "no netem delay 1ms for $service"):$out" 1:true:)"
done

read_captured "$captured" roundtrips "${captured_judge[@]}" --alone-runs "${captured_alone[@]}"
check "the captured plain, half-delay, full-delay and alone runs pass the method checks" \
  "$(is "$status:$err:$(contains "$out" '^method invalid$')" '0::false')"
method_results() {
  pick 'roundtrips method' "check=$1" result | sort | uniq -c | awk '{print $1, $2}' | paste -sd, -
}
check "all sleep and growth controls hold" \
  "$(is "$(for method in sleep-delay serial-delay concurrent-delay batch-delay; do method_results "$method"; done)" \
    $'80 holds\n80 holds\n80 holds\n80 holds')"
check "all 18 mixed controls read not binding and all 18 even chains read binding" \
  "$(is "$(method_results mixed-not-binding)|$(method_results chain-binding)" '18 holds|18 holds')"
check "the captured skip counter chain prints its odd-trip axis and even-trip wall at zero" \
  "$(is "$(pick 'roundtrips method' "where=$skips / postgres / localhost" check figures result |
    grep -F $'chain-binding\t')" \
    $'chain-binding\thalf_added_ms_per_trip=0.498483 full_added_ms_per_trip=0.998221 plain_ms=72.3275 half_ms=321.5835 full_ms=572.082 line_at_zero_ms=71.71408087 range_ms=1.787\tholds')"
check "the real alone row uses the measured idle addition, but its estimate uses the sampled arm" \
  "$(is "$(pick 'roundtrips estimates' "key=$capture_solo" plain_wall_s full_wall_s added_us N basis bound_s estimate_s)" \
    $'7.6915\t8.0795\t998\t388.7775551\tidle-added\t0.05345691383\t0.1584268537')"

read_captured "$captured" roundtrips "${captured_judge[@]}"
check "without the captured alone arm, the idle-added bound still prints, without an estimate" \
  "$(is "$status:$(pick 'roundtrips estimates' "key=$capture_solo" basis bound_s estimate_s)" \
    $'0:idle-added\t0.05345691383\tnot sampled (alone)')"
read_captured "$captured" roundtrips "${captured_delay[@]}" --alone-runs "${captured_alone[@]}"
check "without the captured half-delay arm every row is not judged" \
  "$(is "$status:$(pick 'roundtrips estimates' basis=load-added verdict | sort -u):$(pick 'roundtrips estimates' basis=idle-added verdict | sort -u)" \
    '0:not judged:not judged')"

echo "case K: invocation CPU and gains"
k="$work/k"
mkdir -p "$k"
route="$skips:route-adopter:cmd/dispatch-route-adopt"
outside3="$skips:control:internal/dispatch/api:outside:3"

# One retained artifact per stand-in, with its job times and steps copied from the jobs response.
k_captured() {
  local dir=$1 run=$2 id=$3 page=$4
  mkdir -p "$dir/artifacts" "$dir/logs"
  cp -R "$fixtures/go-test-events-$id" "$dir/artifacts/"
  cp "$fixtures/log-$id.excerpt.txt" "$dir/logs/$id.txt"
  jq -c --argjson id "$id" '{jobs: [.jobs[] | select(.id==$id)], total_count: 1}' \
    "$fixtures/$page" > "$dir/jobs-$run-all-p1.json"
}

# Set a wall in the jobs API, without changing the step timestamps read by the matcher.
k_wall() {
  local dir=$1 run=$2 wall=$3 page="$1/jobs-$2-all-p1.json"
  k_change "$page" --argjson wall "$wall" '.jobs[0] |=
    (.started_at="2026-12-02T00:00:00Z" | .completed_at=(.started_at|fromdateiso8601|.+$wall|todateiso8601))'
}

# k_change <file> <jq arguments>...: replace the file with jq's compact output.
k_change() {
  local path=$1
  shift
  jq -c "$@" "$path" > "$path.new"
  mv "$path.new" "$path"
}

# k_runs <events> <CPU row>: after the events' first event, at its time, a top-level run event for
# each test the row's -test.run=^(A|B|...)$ names.
k_runs() {
  k_change "$1" -s --slurpfile row "$2" '
    ($row[0].args[] | select(startswith("-test.run=^(")) | ltrimstr("-test.run=^(") | rtrimstr(")$") | split("|"))
      as $names | .[0], (.[0] | .Action="run" | .Test=$names[]), .[1:][]'
}

k_job_line() {
  local dir=$1 id=$2 prefix
  prefix=$(cut -d ' ' -f 1 "$dir/logs/$id.txt")
  printf '%s ' "$prefix" > "$dir/logs/$id.txt"
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 -c '
import go_cpu_record as r
import sys
print(r.go_cpu_runner.job_line(sys.argv[1]))
' "$dir/artifacts/go-test-events-$id/cpu" >> "$dir/logs/$id.txt"
}

# Judge absence in a tree that has the existing packages and no probe, without requiring
# CI to fetch an old commit. Only the scratch Git repository is written.
gain_root="$k/root"
mkdir -p "$gain_root/internal/"{testpg,dispatch/api}
cp "$module/go.mod" "$gain_root/go.mod"
printf 'package testpg\n' > "$gain_root/internal/testpg/base.go"
printf 'package api\n' > "$gain_root/internal/dispatch/api/base.go"
git -C "$gain_root" init -q
git -C "$gain_root" add -- internal/testpg/base.go internal/dispatch/api/base.go
gain_base=$(git -C "$gain_root" write-tree)
gain_options=(--base-sha "$gain_base" --root "$gain_root")
k_spreads="$k/spreads.tsv"

echo "case K1: ratios and one-run reference"
for run in 92001 92002 92003 92004 92005 92006 92007; do
  jq -nc --arg name "$leg4" --argjson id "$run" \
    '{total_count:1,jobs:[{name:$name,id:$id,conclusion:"success"}]}' > "$k/jobs-$run-all-p1.json"
done
k_wall "$k" 92001 300
k_wall "$k" 92002 310
k_wall "$k" 92003 268
k_wall "$k" 92004 275
k_wall "$k" 92005 320
k_wall "$k" 92006 345
k_wall "$k" 92007 355
printf '%s\t0.097\tB1\n' "$leg4" > "$k_spreads"
for spec in '268 92003 0 passes' '275 92004 1 fails'; do
  read -r median run exit_code verdict <<< "$spec"
  read_with "$k" gain --rule below --ref-runs 92001 92002 --runs "$run" --spreads "$k_spreads" "${gain_options[@]}"
  check "leg 4 at $median s $verdict below reference 300 and 310 s, at spread 0.097" \
    "$(is "$status:$(pick 'gain: below' "key=$leg4" ref_runs ref_walls_s ref_median_s runs median_s spread_s verdict)" \
      "$exit_code:92001,92002"$'\t300,310\t305\t'"$run"$'\t'"$median"$'\t29.585\t'"$verdict")"
done
for spec in '345 92006 0 passes' '355 92007 1 fails'; do
  read -r median run exit_code verdict <<< "$spec"
  read_with "$k" gain --rule within --ref-runs 92001 92005 --runs "$run" --spreads "$k_spreads" "${gain_options[@]}"
  check "leg 4 at $median s $verdict within reference 300 and 320 s, at spread 0.097" \
    "$(is "$status:$(pick 'gain: within' "key=$leg4" ref_low_s ref_median_s ref_high_s median_s spread_s verdict)" \
      "$exit_code:300"$'\t310\t320\t'"$median"$'\t30.07\t'"$verdict")"
done
read_with "$k" gain --rule below --ref-runs 92001 --runs 92003 --spreads "$k_spreads" "${gain_options[@]}"
check "a one-run reference uses that wall as its median" \
  "$(is "$status:$(pick 'gain: below' "key=$leg4" ref_low_s ref_median_s ref_high_s spread_s verdict)" $'0:300\t300\t300\t29.1\tpasses')"
read_with "$k" gain --rule below --ref-runs 92001 --runs 92003 --spreads "$k_spreads" --rows "$pg_stat" "${gain_options[@]}"
check "a row's job must have a spread line" "$(is "$status:$(contains "$err" "$race: no spread line")" '2:true')"
printf '%s\t51\tB1\n' "$leg4" > "$k_spreads"
read_with "$k" gain --rule below --ref-runs 92001 92002 --runs 92003 --spreads "$k_spreads" "${gain_options[@]}"
check "a spread in seconds is refused" "$(is "$status:$(contains "$err" 'not a number of seconds: 51')" '2:true')"

echo "case K2: two API invocations, their own walls, and both window failures"
race_b="$k/race-b-two-api"
race_h="$k/race-h-only-5433-faster"
k_captured "$race_b" 92101 "$race_id" jobs-46936024858.envoy-go.excerpt.json
k_captured "$race_h" 92102 "$race_id" jobs-46936024858.envoy-go.excerpt.json
race_ref="$race_b/artifacts/go-test-events-$race_id"
race_head="$race_h/artifacts/go-test-events-$race_id"
for dir in "$race_b" "$race_h"; do
  art="$dir/artifacts/go-test-events-$race_id"
  k_change "$art/cpu/$api_cpu.json" '.user_s=7 | .sys_s=1 | .wall_s=85'
  k_change "$art/cpu/$stat_cpu.json" '.user_s=3 | .sys_s=2 | .wall_s=190'
  k_change "$art/$default_inv.jsonl" 'if .Action=="pass" and (has("Test")|not) then .Elapsed=80 else . end'
  k_job_line "$dir" "$race_id"
done
k_change "$race_ref/$stat_inv.jsonl" 'if .Action=="pass" and (has("Test")|not) then .Elapsed=20 else . end'
k_change "$race_head/$stat_inv.jsonl" 'if .Action=="pass" and (has("Test")|not) then .Elapsed=17 else . end'
k_change "$race_head/cpu/$api_cpu.json" '.cwd="/tmp/packages/envoy/tree/packages/envoy/internal/dispatch/api"'
k_wall "$race_b" 92101 300
k_wall "$race_h" 92102 230
for dir in "$race_b" "$race_h"; do
  run=92101
  [[ $dir != "$race_h" ]] || run=92102
  read_captured "$dir" cpu --by-invocation --run "$run"
  title="invocations: $race"
  check "both API CPU and wall pairs stay separate in run $run" \
    "$(is "$status:$(pick "$title" "key=$default_key" cpu_s wall_s):$(pick "$title" "key=$pg_stat" cpu_s wall_s)" \
      $'0:8.000000\t85.000000:5.000000\t190.000000')"
done
check "a matched outside binary is subtotalled separately under the package after the last packages/envoy" \
  "$(is "$(pick "invocation subtotals: $race" "package=$api" test_cpu_s outside_cpu_s control_cpu_s total_cpu_s)" \
    $'5.000000\t8.000000\t0.000000\t13.000000')"
outside="$k/race-row-outside-windows"
cp -R "$race_b" "$outside"
k_change "$outside/artifacts/go-test-events-$race_id/cpu/$api_cpu.json" '.start=1'
read_captured "$outside" cpu --by-invocation --run 92101
check "a CPU row outside both invocation windows exits 1 and is named" \
  "$(is "$status:$(contains "$err" "CPU row $api_cpu: no invocation window holds start")" '1:true')"
# Before the race-impossible step ran Bazel targets, it ran the two API commands at once: here both
# windows run from the default file's first event to the pg-stat file's last, so each holds both
# rows' starts, and each file's top-level run events name the tests of its own command's -test.run.
overlapping="$k/race-overlapping-api-windows"
cp -R "$race_b" "$overlapping"
art="$overlapping/artifacts/go-test-events-$race_id"
stat_end=$(jq -r -s '.[-1].Time' "$art/$stat_inv.jsonl")
jq -c -s '.[0]' "$art/$default_inv.jsonl" > "$art/overlap"
cat "$art/$stat_inv.jsonl" >> "$art/overlap"
mv "$art/overlap" "$art/$stat_inv.jsonl"
k_change "$art/$default_inv.jsonl" --arg end "$stat_end" 'if .Action=="pass" then .Time=$end else . end'
k_runs "$art/$default_inv.jsonl" "$art/cpu/$api_cpu.json"
k_runs "$art/$stat_inv.jsonl" "$art/cpu/$stat_cpu.json"
read_captured "$overlapping" cpu --by-invocation --run 92101
check "CPU rows held by both API windows go to the file whose events ran the tests their -test.run names" \
  "$(is "$status:$(pick "invocations: $race" "row_id=$api_cpu" key):$(pick "invocations: $race" "row_id=$stat_cpu" key)" \
    "0:$default_key:$pg_stat")"
api_first=$(jq -r '.args[] | select(startswith("-test.run=^(")) | ltrimstr("-test.run=^(") | rtrimstr(")$") |
  split("|")[0]' "$race_ref/cpu/$api_cpu.json")
partway="$k/race-overlapping-api-windows-partway"
cp -R "$overlapping" "$partway"
art="$partway/artifacts/go-test-events-$race_id"
k_change "$art/$default_inv.jsonl" --arg test "$api_first" 'select(.Action!="run" or .Test==$test)'
read_captured "$partway" cpu --by-invocation --run 92101
check "a CPU row held by both API windows goes to the file that ran only one of the tests its -test.run names, as a binary that stopped partway" \
  "$(is "$status:$(pick "invocations: $race" "row_id=$api_cpu" key):$(pick "invocations: $race" "row_id=$stat_cpu" key)" \
    "0:$default_key:$pg_stat")"
# Here the pg-stat file starts at the default file's first event, but the default file still ends
# before the stat row starts, as race_b's two commands ran one after the other: only the api row's
# start is in both windows. The pg-stat file's events ran one test of the api row's list beside the
# stat row's own, so only the default file ran no test outside the api row's list.
one_shared="$k/race-overlapping-api-start-one-test-shared"
cp -R "$race_b" "$one_shared"
art="$one_shared/artifacts/go-test-events-$race_id"
jq -c -s '.[0]' "$art/$default_inv.jsonl" > "$art/overlap"
cat "$art/$stat_inv.jsonl" >> "$art/overlap"
mv "$art/overlap" "$art/$stat_inv.jsonl"
k_runs "$art/$default_inv.jsonl" "$art/cpu/$api_cpu.json"
k_runs "$art/$stat_inv.jsonl" "$art/cpu/$stat_cpu.json"
k_change "$art/$stat_inv.jsonl" -s --arg test "$api_first" '.[0], (.[0] | .Action="run" | .Test=$test), .[1:][]'
read_captured "$one_shared" cpu --by-invocation --run 92101
check "a CPU row held by both API windows goes to the file that ran only its tests, though the other ran one of them too" \
  "$(is "$status:$(pick "invocations: $race" "row_id=$api_cpu" key):$(pick "invocations: $race" "row_id=$stat_cpu" key)" \
    "0:$default_key:$pg_stat")"
# The overlapping fixture, but the default file's events ran no test, as a binary that died in
# TestMain, and the pg-stat file's ran only the stat row's tests, all outside the api row's list.
no_tests="$k/race-overlapping-api-windows-no-tests"
cp -R "$overlapping" "$no_tests"
art="$no_tests/artifacts/go-test-events-$race_id"
k_change "$art/$default_inv.jsonl" 'select(.Action!="run" or (has("Test")|not))'
read_captured "$no_tests" cpu --by-invocation --run 92101
check "a CPU row held by two API windows, neither of which ran one or more of its tests and no other (one ran no test), exits 1 naming that cause" \
  "$(is "$status:$(contains "$err" "CPU row $api_cpu: no overlapping invocation window ran one or more of the tests this row's -test.run names and no other")" '1:true')"
same_tests="$k/race-overlapping-api-windows-same-tests"
cp -R "$overlapping" "$same_tests"
art="$same_tests/artifacts/go-test-events-$race_id"
k_change "$art/$stat_inv.jsonl" 'select(.Action!="run")'
k_runs "$art/$stat_inv.jsonl" "$art/cpu/$api_cpu.json"
read_captured "$same_tests" cpu --by-invocation --run 92101
check "a CPU row held by two API windows whose events ran the same tests exits 1 and is named" \
  "$(is "$status:$(contains "$err" "CPU row $api_cpu: multiple invocation windows")" '1:true')"

echo "case K3: skip counter control keys, overlapping steps, and nested control events"
skip_base="$k/skip-base"
skip_second="$k/skip-route-adopter-shared-second"
skip_head="$k/skip-with-nested-control-events"
k_captured "$skip_base" 46861406433 "$skip_b" jobs-46861406433-p1.json
k_captured "$skip_second" 46858948632 "$skip_shared" jobs-46858948632-p1.json
k_captured "$skip_head" 46936024858 "$skip_h" jobs-46936024858.envoy-go.excerpt.json
skip_title="invocations: $skips"
read_captured "$skip_base" cpu --by-invocation --run 46861406433
base_cases=$(pick "$skip_title" invocation=control key test_run)
base_subtotals=$(pick "invocation subtotals: $skips" 'package=<job total>' test_cpu_s outside_cpu_s control_cpu_s total_cpu_s)
check "the B artifact's route adopter is matched and the API control rows keep their exact keys" \
  "$(is "$status:$(pick "$skip_title" "key=$route" row_id):$(pick "$skip_title" "key=$control1" row_id):$(pick "$skip_title" "key=$control2" row_id)" \
    "0:$route_cpu:$first_control:$second_control")"
check "all five API test and three outside controls are keyed independently" \
  "$(is "$(printf '%s\n' "$base_cases" | cut -f 1 | grep -F "$skips:control:$api:")" \
    "$(printf '%s\n' "$control1" "$control2" "$outside1" \
      "$skips:control:$api:test:3" "$skips:control:$api:test:4" \
      "$skips:control:$api:outside:2" "$outside3" "$skips:control:$api:test:5")")"
check "the outside control without -test.run prints a dash and keeps its CPU" \
  "$(is "$(pick "$skip_title" "key=$outside3" row_id test_run cpu_s)" $'1796207724428538261-9999\t-\t0.054170')"
check "the three disjoint CPU subtotals add to 17.169410, leaving list and run rows out" \
  "$(is "$base_subtotals" $'15.830611\t0.000000\t1.338799\t17.169410')"
check "the job total includes list but not run rows and agrees with the log" \
  "$(is "$(pick 'cpu: run' "job=$skips" list run cpu_s log_cpu_s verdict)" $'2\t1\t17.28\t17.28\tagrees')"
skip_missing="$k/skip-route-events-deleted"
cp -R "$skip_base" "$skip_missing"
rm "$skip_missing/artifacts/go-test-events-$skip_b/route-adopter.jsonl"
read_captured "$skip_missing" cpu --by-invocation --run 46861406433
check "deleting the route adopter's events fails and names its CPU row" \
  "$(is "$status:$(contains "$err" "CPU row $route_cpu: no invocation window")" '1:true')"
skip_outside="$k/skip-route-start-outside-events"
cp -R "$skip_base" "$skip_outside"
k_change "$skip_outside/artifacts/go-test-events-$skip_b/cpu/$route_cpu.json" '.start=1796207786.1'
read_captured "$skip_outside" cpu --by-invocation --run 46861406433
check "the route step alone cannot match its row outside the events window" \
  "$(is "$status:$(contains "$err" "CPU row $route_cpu: no invocation window")" '1:true')"
skip_overlap="$k/skip-control-shares-step-second"
cp -R "$skip_base" "$skip_overlap"
k_change "$skip_overlap/artifacts/go-test-events-$skip_b/cpu/$first_control.json" '.start=1796207545.25'
read_captured "$skip_overlap" cpu --by-invocation --run 46861406433
check "an unmatched control in the second shared with another step fails, named" \
  "$(is "$status:$(contains "$err" "CPU row $first_control: no invocation window")" '1:true')"
read_captured "$skip_second" cpu --by-invocation --run 46858948632
check "the other B artifact's route adopter matches events at 10:28:12.71Z despite the shared second" \
  "$(is "$status:$(pick "$skip_title" "key=$route" start)" '0:1796207292.710921')"
read_captured "$skip_head" cpu --by-invocation --run 46936024858
head_cases=$(pick "$skip_title" invocation=control key test_run)
check "nested control events create no invocation, and the control keys match the earlier capture" \
  "$(is "$status:$(sort <<< "$head_cases")" "0:$(sort <<< "$base_cases")")"
head_ids=$(pick "$skip_title" invocation=control row_id)
head_cpu="$skip_head/artifacts/go-test-events-$skip_h/cpu"
check "each skip counter test and outside row appears once across all invocations" \
  "$(is "$(for kind in test outside; do pick "$skip_title" "class=$kind" row_id; done | sort)" \
    "$(jq -r 'select(.parent == null and ((.cwd | startswith("/")) or
      ((.binary | endswith(".test")) and (.args | all(startswith("-test.list") | not))))) | .id' "$head_cpu"/*.json | sort)")"
check "each skip counter control contributes its own CPU and wall exactly once" \
  "$(is "$(pick "$skip_title" invocation=control row_id cpu_s wall_s | sort)" \
    "$(jq -r --arg ids "$head_ids" 'select(.id as $id | $ids|split("\n")|index($id)) |
      [.id,(.user_s+.sys_s),.wall_s]|@tsv' "$head_cpu"/*.json | \
      while IFS=$'\t' read -r id cpu wall; do printf '%s\t%.6f\t%.6f\n' "$id" "$cpu" "$wall"; done | sort)")"

echo "case K4: gains compare a selected invocation or a selected ranked control"
race_pair="$k/race-gain"
mkdir -p "$race_pair/artifacts"
cp "$race_b/jobs-92101-all-p1.json" "$race_h/jobs-92102-all-p1.json" "$race_pair/"
# The stand-in chooses its artifact by job id, so assign the head fixture a distinct id.
cp -R "$race_ref" "$race_pair/artifacts/go-test-events-$race_id"
cp -R "$race_head" "$race_pair/artifacts/go-test-events-92102"
k_change "$race_pair/jobs-92102-all-p1.json" '.jobs[0] |= (.id=92102 | .run_attempt=2) |
  .jobs += [(.jobs[0] | .id=92100 | .run_attempt=1 | .conclusion="failure" |
  .started_at="2026-12-01T10:00:00Z" | .completed_at="2026-12-01T10:10:00Z")] |
  .total_count=(.jobs|length)'
printf '%s\t0.097\tA1\n' "$race" > "$k_spreads"
race_gain=(gain --rule below --ref-runs 92101 --runs 92102 --spreads "$k_spreads" "${gain_options[@]}")
read_with "$race_pair" "${race_gain[@]}" --rows "$pg_stat"
check "only the 5433 Elapsed falls, and 0.097 times its own reference wall 20 is 1.94 s" \
  "$(is "$status:$(pick 'gain: below' "key=$pg_stat" ref_median_s median_s spread_s verdict)" $'0:20\t17\t1.94\tpasses')"
check "gain judges the new execution and never downloads the failed attempt's artifact" \
  "$(is "$(pick 'gain jobs' arm=runs id attempt):$(count_calls go-test-events-92100)" $'92102\t2:0')"
read_with "$race_pair" "${race_gain[@]}" --rows "$default_key"
check "the default API invocation does not get the 5433 gain" \
  "$(is "$status:$(pick 'gain: below' "key=$default_key" ref_median_s median_s spread_s verdict)" $'1:80\t80\t7.76\tfails')"

control_pair="$k/skip-second-control-faster"
cp -R "$skip_base" "$control_pair"
cp "$control_pair/jobs-46861406433-all-p1.json" "$control_pair/jobs-92103-all-p1.json"
k_change "$control_pair/jobs-92103-all-p1.json" '.jobs[0].id=92103'
k_wall "$control_pair" 92103 200
head_control="$control_pair/artifacts/go-test-events-92103"
cp -R "$control_pair/artifacts/go-test-events-$skip_b" "$head_control"
k_change "$head_control/cpu/$second_control.json" '.wall_s=0.02'
printf '%s\t0.097\tA1\n' "$skips" > "$k_spreads"
control_gain=(gain --rule below --ref-runs 46861406433 --runs 92103 --spreads "$k_spreads" "${gain_options[@]}")
read_with "$control_pair" "${control_gain[@]}" --rows "$control2"
check "only API test control rank two passes below, under its exact key" \
  "$(is "$status:$(pick 'gain: below' "key=$control2" ref_median_s median_s verdict)" $'0:0.049689\t0.02\tpasses')"
read_with "$control_pair" "${control_gain[@]}" --rows "$control1"
check "API test control rank one fails below under its own exact key" \
  "$(is "$status:$(pick 'gain: below' "key=$control1" ref_median_s median_s verdict)" $'1:0.049011\t0.049011\tfails')"
control_less="$k/skip-one-control-deleted"
cp -R "$control_pair" "$control_less"
rm "$control_less/artifacts/go-test-events-92103/cpu/$second_control.json"
read_with "$control_less" "${control_gain[@]}" --rows "$control2"
check "removing an API test control refuses the package and prints its class and both counts" \
  "$(is "$status:$(contains "$err" "$api control class test counts reference \[5\], runs \[4\]")" '1:true')"

echo "case K5: moved and new packages, not missing evidence"
printf '%s\t0.097\tA1\n' "$race" > "$k_spreads"
move_pair="$k/race-api-moved-with-another-invocation"
cp -R "$race_pair" "$move_pair"
art="$move_pair/artifacts/go-test-events-92102"
dedicated="$default_inv-dedicated"
moved_key="$race:$dedicated:$api"
mv "$art/$default_inv.jsonl" "$art/$dedicated.jsonl"
k_change "$art/$dedicated.jsonl" 'if .Action=="pass" and (has("Test")|not) then .Elapsed=55 else . end'
printf '%s\tmoved:%s->%s\town service\n' "$api" "$default_inv" "$dedicated" > "$k/changes.tsv"
read_with "$move_pair" "${race_gain[@]}" --rows "$moved_key" --changes "$k/changes.tsv"
check "the moved package compares the named old and new invocations, never the other API invocation" \
  "$(is "$status:$(pick 'gain: below' "key=$moved_key" ref_key ref_median_s median_s verdict)" \
    "0:$default_key"$'\t80\t55\tpasses')"
read_with "$move_pair" "${race_gain[@]}" --rows "$moved_key"
check "without the move the new invocation is missing reference evidence" \
  "$(is "$status:$(contains "$err" "$moved_key: missing evidence: no wall in run(s) 92101")" '1:true')"

new_pair="$k/probe-new-testpg-missing"
cp -R "$race_pair" "$new_pair"
art="$new_pair/artifacts/go-test-events-92102"
for package in internal/testpg/roundtrips internal/testpg; do
  jq -c --arg path "$modpath/$package" '.Package=$path' "$art/$default_inv.jsonl" > "$art/${package##*/}.jsonl"
  jq -c --arg path "$package" '.cwd=("packages/envoy/"+$path)|.id=$path' \
    "$art/cpu/$api_cpu.json" > "$art/cpu/${package##*/}.json"
done
probe_key="$race:roundtrips:internal/testpg/roundtrips"
testpg_key="$race:testpg:internal/testpg"
read_with "$new_pair" "${race_gain[@]}" --rows "$probe_key"
check "a probe package absent from B's tree and from the reference is printed but not judged" \
  "$(is "$status:$(pick 'gain: below' "key=$probe_key" ref_median_s median_s verdict)" $'0:-\t80\tnew at H (absent at B)')"
read_with "$new_pair" "${race_gain[@]}" --rows "$testpg_key"
check "B's existing testpg package with no reference rows fails, naming the run" \
  "$(is "$status:$(contains "$err" "$testpg_key: missing evidence: no wall in run(s) 92101")" '1:true')"

echo "case Kept: compare every base execution against each head run"
kept_root="$work/kept-root"
mkdir -p "$kept_root"/{.github/scripts,cmd/{dispatch,listener},internal/dispatch/{api,docs},internal/testnats/hooktest}
cp "$module/go.mod" "$kept_root/go.mod"
printf 'package p\nfunc TestNeverRun(t *testing.T) {}\n' > "$kept_root/cmd/dispatch/sample_test.go"
for pkg in cmd/listener internal/dispatch/{api,docs} internal/testnats/hooktest; do
  printf 'package p\nfunc TestSourceOnly(t *testing.T) {}\n' > "$kept_root/$pkg/sample_test.go"
done
for harness in go_cpu_record ci-router-outputs; do
  printf '# base\n' > "$kept_root/.github/scripts/$harness.test.sh"
done
git -C "$kept_root" init -q
git -C "$kept_root" add -- .
kept_base=$(git -C "$kept_root" write-tree)
for pkg in cmd/dispatch cmd/listener internal/dispatch/{api,docs} internal/testnats/hooktest; do
  printf '// changed test file\n' >> "$kept_root/$pkg/sample_test.go"
done
git -C "$kept_root" add -- cmd internal
kept_changed_go=$(git -C "$kept_root" write-tree)
printf 'package p\n' > "$kept_root/cmd/dispatch/sample_test.go"
git -C "$kept_root" add -- cmd/dispatch/sample_test.go
kept_deleted_source=$(git -C "$kept_root" write-tree)
git -C "$kept_root" read-tree "$kept_base"
for harness in go_cpu_record ci-router-outputs; do
  printf '# head\n' > "$kept_root/.github/scripts/$harness.test.sh"
done
git -C "$kept_root" add -- .github/scripts
kept_changed_shell=$(git -C "$kept_root" write-tree)

# Stage a captured job in a synthetic jobs page while keeping its name and parser-relevant steps.
# A doctored job gets a separate id so the gh stand-in cannot serve the base's artifact in its place.
kept_stage() {
  local dir=$1 run=$2 captured=$3 id=$4 head_sha=$5 page="$1/jobs-$2-all-p1.json"
  mkdir -p "$dir/artifacts" "$dir/logs"
  if [[ ! -f $page ]]; then
    printf '%s\n' '{"jobs":[],"total_count":0}' > "$page"
    jq -cn --arg sha "$head_sha" --argjson id "$run" \
      '{id:$id,head_sha:$sha,event:"workflow_dispatch",status:"completed",conclusion:"success"}' > "$dir/run-$run.json"
  fi
  k_change "$page" --slurpfile capture "$fixtures/kept-jobs.excerpt.json" \
    --argjson captured "$captured" --argjson id "$id" --argjson run "$run" \
    '.jobs += [$capture[0].jobs[]|select(.id==$captured)|.id=$id|.run_id=$run] | .total_count=(.jobs|length)'
  if [[ -d "$fixtures/kept-go-test-events-$captured" ]]; then
    cp -R "$fixtures/kept-go-test-events-$captured" "$dir/artifacts/go-test-events-$id"
  fi
  if [[ $captured == "$skip_h" ]]; then
    cp -R "$fixtures/go-test-events-$skip_h/controls" "$dir/artifacts/go-test-events-$id/"
  fi
  if [[ -f "$fixtures/log-$captured.kept.excerpt.txt" ]]; then
    cp "$fixtures/log-$captured.kept.excerpt.txt" "$dir/logs/$id.txt"
  fi
}

kept_read() {
  local dir=$1 sha=$2
  shift 2
  read_with "$dir" kept --base-runs 93001 --head-run 93002 --base-sha "$kept_base" --head-sha "$sha" \
    --root "$kept_root" "$@"
}

kept_expect() { check "$1" "$(is "$status:$(contains "$err$out" "$3")" "$2:true")"; }

echo "case Kept1: invocation names, repeated executions and missing counterparts"
kept_random="$work/kept-random"
for pair in '143658482392 143701407113' '143658482325 143658820420' \
  '143658484030 143658823241' '143658483115 143658822814' \
  '143658483116 143701409640' '143658482553 93013'; do
  read -r base_job head_job <<< "$pair"
  kept_stage "$kept_random" 93001 "$base_job" "$base_job" "$kept_base"
  source_job=$head_job
  [[ $head_job != 93013 ]] || source_job=$base_job
  kept_stage "$kept_random" 93002 "$source_job" "$head_job" "$kept_changed_go"
done
kept_read "$kept_random" "$kept_changed_go"
kept_expect "different database-skips, backend-count, forced-order and race-memory file names keep their invocations" 0 '0 failure(s)'

proxy_path=internal/cipher/proxy
proxy_test=TestABoundHostGetsTheValueSwappedIntoTheHeaderTheEntryNames
proxy_file=database-skips-9LnLZL.jsonl
for variant in removed skipped; do
  kept_variant="$work/kept-proxy-http2-$variant"
  cp -R "$kept_random" "$kept_variant"
  art="$kept_variant/artifacts/go-test-events-143701407113/$proxy_file"
  # The captured first execution is unchanged. Act on the second run and terminal event alone.
  k_change "$art" -s --arg name "$proxy_test" --arg variant "$variant" \
    'foreach .[] as $e ({r:0,event:null}; if $e.Test==$name and $e.Action=="run" then .r+=1 else . end |
      .event=$e; if .r!=2 or .event.Test!=$name then .event
        elif $variant=="skipped" then .event|if .Action=="pass" then .Action="skip" else . end
        else empty end)'
  kept_read "$kept_variant" "$kept_changed_go"
  expected=absent
  [[ $variant == removed ]] || expected=skip
  kept_expect "HTTP/2 execution $variant fails though HTTP/1.1 still passes" 1 "$proxy_test #2: $expected"
  if [[ $variant == skipped ]]; then
    printf '%s:%s\tremoved\tlisted removal cannot excuse a skip\n' "$proxy_path" "$proxy_test" > "$kept_variant/changes.tsv"
    kept_read "$kept_variant" "$kept_changed_go" --changes "$kept_variant/changes.tsv"
    kept_expect "listing a base pass turned skip still fails" 1 "$proxy_test #2: skip"
    kept_read "$kept_variant" "$kept_changed_go" --head-run 93002 93001
    kept_expect "a passing result in another head arm does not excuse the skip" 1 "$proxy_test #2: skip"
  else
    kept_read "$kept_variant" "$kept_changed_go" --head-run 93001 93002
    kept_expect "a base pass missing from the second head arm fails although the first retains it" 1 "$proxy_test #2: absent"
  fi
done

kept_variant="$work/kept-second-forced-order-invocation-deleted"
cp -R "$kept_random" "$kept_variant"
art="$kept_variant/artifacts/go-test-events-143658823241"
second_forced=$(for file in "$art"/forced-order-*.jsonl; do
  jq -rs --arg file "$file" '[.[0].Time,$file]|@tsv' "$file"
done | sort | cut -f2 | sed -n '2p')
rm -- "$second_forced"
kept_read "$kept_variant" "$kept_changed_go"
check "deleting the second of three forced-order files fails and lists both invocation sets" \
  "$(is "$status:$(contains "$out" '^base run 93001 -> head run 93002, envoy-go-race / envoy-go-race (leg 6): invocations: base \[forced-order#1, forced-order#2, forced-order#3\]; head \[forced-order#1, forced-order#2\]$')" '1:true')"
kept_expect "a deleted invocation's test is absent, not matched to the other invocation" 1 'TestForcedOrderHoldsAStreamUpdateBeforeItStoresItsNewDuplicateWindow #1: absent'

echo "case Kept2: Go removals, renames, moves and generated names"
kept_go="$work/kept-go"
base_leg=143658482392
head_leg=143701407113
kept_stage "$kept_go" 93001 "$base_leg" "$base_leg" "$kept_base"
kept_stage "$kept_go" 93002 "$head_leg" "$head_leg" "$kept_base"
art="$kept_go/artifacts/go-test-events-$head_leg/$proxy_file"
cp "$art" "$kept_go/full.jsonl"
k_change "$art" --arg name "$proxy_test" 'select(.Test!=$name)'
kept_read "$kept_go" "$kept_base"
kept_expect "an unlisted removed base pass prints absent and fails" 1 "$proxy_test #1: absent"
printf '%s:%s\tremoved\tcoverage is in the replacement check\n' "$proxy_path" "$proxy_test" > "$kept_go/changes.tsv"
kept_read "$kept_go" "$kept_base" --changes "$kept_go/changes.tsv"
kept_expect "a removed base pass listed with its reason passes" 0 'removed listed: coverage is in the replacement check'
printf '%s:%s\trenamed:TestRenamedProxy\tclearer name\n' "$proxy_path" "$proxy_test" > "$kept_go/changes.tsv"
kept_read "$kept_go" "$kept_base" --changes "$kept_go/changes.tsv"
kept_expect "a declared rename without a new head execution fails" 1 'renamed:TestRenamedProxy not proved'
cp "$kept_go/full.jsonl" "$art"
k_change "$art" --arg name "$proxy_test" 'if .Test==$name then .Test="TestRenamedProxy" else . end'
kept_read "$kept_go" "$kept_base" --changes "$kept_go/changes.tsv"
kept_expect "a renamed base pass passes when the new name passes at head" 0 'renamed:TestRenamedProxy listed: clearer name'
k_change "$art" 'if .Test=="TestRenamedProxy" and .Action=="pass" then .Action="skip" else . end'
kept_read "$kept_go" "$kept_base" --changes "$kept_go/changes.tsv"
kept_expect "a renamed base pass fails when the new name skips at head" 1 'renamed:TestRenamedProxy not proved'
cp "$kept_go/full.jsonl" "$art"
kept_read "$kept_go" "$kept_deleted_source"
kept_expect "an unlisted source-only test removed from H fails even though no CI invocation ran it" 1 'TestNeverRun: removed from the source'

kept_moves="$work/kept-move"
cp -R "$kept_random" "$kept_moves"
art="$kept_moves/artifacts/go-test-events-$race_id"
head_art="$kept_moves/artifacts/go-test-events-93013"
mv "$head_art/$stat_inv.jsonl" "$head_art/dedicated-api.jsonl"
printf '%s\tmoved:%s->dedicated-api\tseparate service\n' "$api" "$stat_inv" > "$kept_moves/changes.tsv"
kept_read "$kept_moves" "$kept_changed_go" --changes "$kept_moves/changes.tsv"
kept_expect "the declared package move passes in the new invocation even with another API invocation present" 0 '0 failure(s)'
rm -- "$head_art/dedicated-api.jsonl"
kept_read "$kept_moves" "$kept_changed_go" --changes "$kept_moves/changes.tsv"
kept_expect "a moved test missing from both invocations fails" 1 "dedicated-api, $modpath/$api:TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan #1: absent"
cp "$art/$stat_inv.jsonl" "$head_art/dedicated-api.jsonl"
rm -- "$head_art/$default_inv.jsonl"
kept_read "$kept_moves" "$kept_changed_go" --changes "$kept_moves/changes.tsv"
kept_expect "the undeclared invocation cannot borrow the moved invocation's evidence" 1 "$default_inv, $modpath/$api:TestTheWalksOfTheListGrowInProportionToWhatTheyRead #1: absent"

kept_variant="$work/kept-proxy-move-with-unmoved-command"
cp -R "$kept_go" "$kept_variant"
art="$kept_variant/artifacts/go-test-events-$head_leg/$proxy_file"
jq -c --arg package "$modpath/$proxy_path" 'select(.Package==$package)' "$art" > "${art%/*}/dedicated-proxy.jsonl"
k_change "$art" --arg package "$modpath/$proxy_path" 'select(.Package!=$package)'
printf '%s\tmoved:database-skips#1->dedicated-proxy\tseparate service\n' "$proxy_path" > "$kept_variant/changes.tsv"
kept_read "$kept_variant" "$kept_base" --changes "$kept_variant/changes.tsv"
kept_expect "the proxy package moves out of the leg while cmd/cipher stays in its invocation" 0 '0 failure(s)'
k_change "$art" 'select(.Test!="TestGitTakesTheRunsProxyOverAConfiguredOne")'
kept_read "$kept_variant" "$kept_base" --changes "$kept_variant/changes.tsv"
kept_expect "an unmoved package's missing test still fails in the leg after the proxy move" 1 \
  'database-skips#1, github.com/sjawhar/envoy/cmd/cipher:TestGitTakesTheRunsProxyOverAConfiguredOne #1: absent'

kept_variant="$work/kept-proxy-pass-turned-fail"
cp -R "$kept_go" "$kept_variant"
art="$kept_variant/artifacts/go-test-events-$head_leg/$proxy_file"
k_change "$art" --arg test "$proxy_test" 'if .Test==$test and .Action=="pass" then .Action="fail" else . end'
kept_read "$kept_variant" "$kept_base"
kept_expect "a base pass that fails at head prints fail" 1 "$proxy_test #1: fail"

api_route='TestAnIssueMessageEditedBeforeAndAfterTheCutReadsItsTextThen//api/v1/messages/<uuid>'
for variant in absent skip; do
  kept_variant="$work/kept-generated-route-$variant"
  cp -R "$kept_random" "$kept_variant"
  art="$kept_variant/artifacts/go-test-events-143701409640/database-skips-PU0Mzi.jsonl"
  k_change "$art" --arg variant "$variant" \
    'if ((.Test//"")|contains("Then//api/v1/messages/")) then
      if $variant=="absent" then empty elif .Action=="pass" then .Action="skip" else . end
    else . end'
  kept_read "$kept_variant" "$kept_changed_go"
  kept_expect "a generated UUID route case turned $variant still fails" 1 "$api_route #1: $variant"
done
kept_read "$kept_random" "$kept_changed_go"
kept_expect "the two API runs with different message UUIDs compare as the same route cases" 0 '0 failure(s)'

# A subtest named by its test server's URL holds that server's port, a new one in each run.
kept_port="$work/kept-port"
kept_stage "$kept_port" 93001 "$base_leg" "$base_leg" "$kept_base"
kept_stage "$kept_port" 93002 "$head_leg" "$head_leg" "$kept_base"
port_name() { # port_name <events dir> <host:port>: proxy_test becomes its subtest named by that URL
  local file
  for file in "$1"/*.jsonl; do
    k_change "$file" --arg name "$proxy_test" --arg url "http://$2" \
      'if .Test==$name then .Test=($name+"/"+$url) else . end'
  done
}
port_name "$kept_port/artifacts/go-test-events-$base_leg" 127.0.0.1:41001
port_name "$kept_port/artifacts/go-test-events-$head_leg" 127.0.0.1:42002
kept_read "$kept_port" "$kept_base"
kept_expect "a subtest named by its loopback port compares across runs whose ports differ" 0 '0 failure(s)'
for file in "$kept_port/artifacts/go-test-events-$head_leg"/*.jsonl; do
  k_change "$file" --arg from "$proxy_test/http://127.0.0.1:42002" --arg to "$proxy_test/http://127.0.0.2:42002" \
    'if .Test==$from then .Test=$to else . end'
done
kept_read "$kept_port" "$kept_base"
kept_expect "a subtest whose host differs, not only its port, still fails" 1 "$proxy_test/http://127.0.0.1:<port> #1: absent"

echo "case Kept3: tagged tests and explicit head job sources"
kept_tagged="$work/kept-tagged"
memory_job=143658483479
kept_stage "$kept_tagged" 93001 "$memory_job" "$memory_job" "$kept_base"
kept_stage "$kept_tagged" 93002 "$memory_job" 93023 "$kept_changed_go"
art="$kept_tagged/artifacts/go-test-events-93023/dispatch-memory.jsonl"
tagged=TestAColdEditOfTheHeaviestDocumentsStaysWithinTheMemoryBound
skipped=TestProfileTheColdEditOfTheHeaviestDocuments
k_change "$art" --arg test "$tagged" 'if .Test==$test and .Action=="pass" then .Action="skip" else . end'
kept_read "$kept_tagged" "$kept_changed_go"
kept_expect "a tagged test of changed cmd/dispatch that skips in dispatch-memory fails" 1 "dispatch-memory / dispatch-memory, dispatch-memory, $modpath/cmd/dispatch:$tagged #1: skip"
k_change "$art" --arg tag "$tagged" --arg skip "$skipped" \
  'select(.Test!=$skip)|if .Test==$tag and .Action=="skip" then .Action="pass" else . end'
kept_read "$kept_tagged" "$kept_changed_go"
kept_expect "an unlisted removal of a test that skipped at B is still absent and fails" 1 "$skipped #1: absent"

kept_two="$work/kept-two-builds"
kept_stage "$kept_two" 93001 143608306400 143608306400 "$kept_base"
kept_stage "$kept_two" 93002 143608306400 93024 "$kept_changed_go"
k_change "$kept_two/jobs-93002-all-p1.json" '.jobs[0].conclusion="skipped"'
kept_stage "$kept_two" 46937290789 143670203053 143670203053 "$kept_changed_go"
kept_read "$kept_two" "$kept_changed_go"
kept_expect "dispatch-two-builds-same without a head job fails by name" 1 'dispatch-two-builds-same: no head evidence (skipped)'
alternative='dispatch-two-builds-same=46937290789:dispatch-two-builds'
kept_read "$kept_two" "$kept_changed_go" --head-job "$alternative"
kept_expect "the captured same-build dispatch supplies the base job's head source" 0 '0 failure(s)'

# Keep the genuinely captured pair above. Give this copy a different head, then change just the
# abbreviated build SHA in its event names to match (or not match) the event source's run.
kept_commit="$work/kept-two-builds-new-commit"
cp -R "$kept_two" "$kept_commit"
k_change "$kept_commit/run-93001.json" '.head_sha="cef0916a410ee28a378cba306608a4e61ddde47c"'
commit_events="$kept_commit/artifacts/go-test-events-143670203053/dispatch-two-builds.jsonl"
k_change "$commit_events" --arg sha "${kept_changed_go:0:12}" \
  'if .Test then .Test|=gsub("cef0916a410e"; $sha) else . end'
kept_read "$kept_commit" "$kept_changed_go" --head-job "$alternative"
kept_expect "the two-build tests keep their identity when their event names carry their own new commit" 0 '0 failure(s)'
kept_variant="$work/kept-two-builds-unrelated-hex"
cp -R "$kept_commit" "$kept_variant"
commit_events="$kept_variant/artifacts/go-test-events-143670203053/dispatch-two-builds.jsonl"
k_change "$commit_events" --arg sha "${kept_changed_go:0:12}" \
  'if .Test then .Test|=gsub($sha; "deadbeefcafe") else . end'
kept_read "$kept_variant" "$kept_changed_go" --head-job "$alternative"
kept_expect "unrelated hex stays a different name rather than matching the base commit placeholder" 1 \
  'TestTwoBuildsReadAndEditEachOthersDocuments/previous_build_(<commit>)_writes,_current_build_reads #1: absent'
check "the missing test names the unrelated hex case as new" "$(contains "$err" 'previous_build_(deadbeefcafe)_writes,_current_build_reads')"

art="$kept_two/artifacts/go-test-events-143670203053/dispatch-two-builds.jsonl"
k_change "$art" 'if .Test=="TestTwoBuildsAnswerEachOthersCLI" and .Action=="pass" then .Action="skip" else . end'
kept_read "$kept_two" "$kept_changed_go" --head-job "$alternative"
kept_expect "a base pass that skips in the explicit head source still fails" 1 'TestTwoBuildsAnswerEachOthersCLI #1: skip'

echo "case Kept4: captured skip counter controls and non-Go proofs"
kept_variant="$work/kept-no-timeout-quick-removed"
cp -R "$kept_random" "$kept_variant"
head_control_dir="$kept_variant/artifacts/go-test-events-143658820420/controls/database-skips.test.sh/no-timeout"
for file in "$head_control_dir"/*.jsonl; do
  k_change "$file" 'select(.Test!="TestPlantedQuick")'
done
kept_read "$kept_variant" "$kept_changed_go"
kept_expect "a missing TestPlantedQuick under no-timeout fails while its shell verdict stays green" 1 'controls/database-skips.test.sh/no-timeout, github.com/sjawhar/envoy/internal/cipher/api:TestPlantedQuick #1: absent'
check "the comparison labels the captured control side Bk" "$(contains "$err" 'base Bk run 93001')"
check "fixture precondition: the captured no-timeout verdict records database_skips=0 and go_test_exit=0" \
  "$(contains "$(< "$fixtures/log-143658820420.kept.excerpt.txt")" 'same run without --timeout passes — exit 0, printed database_skips=0|go_test_exit=0|')"
kept_variant="$work/kept-skip-proof-case-missing"
cp -R "$kept_random" "$kept_variant"
log="$kept_variant/logs/143658820420.txt"
grep -vF 'same run without --timeout passes' "$log" > "$log.new"
mv "$log.new" "$log"
kept_read "$kept_variant" "$kept_changed_go"
kept_expect "a passing skip counter case line missing from the head fails" 1 'control 4: the same run without --timeout passes #1: absent'

kept_variant="$work/kept-forced-order-proof-missing"
cp -R "$kept_random" "$kept_variant"
log="$kept_variant/logs/143658823241.txt"
grep -vF 'PASS summary:' "$log" > "$log.new"
mv "$log.new" "$log"
kept_read "$kept_variant" "$kept_changed_go"
kept_expect "a passing forced-order verdict missing from the head fails" 1 'forced-order.test.sh:summary #1: absent'

kept_nats="$work/kept-nats"
kept_stage "$kept_nats" 93001 143658482497 143658482497 "$kept_base"
kept_stage "$kept_nats" 93002 143701406261 143701406261 "$kept_base"
kept_read "$kept_nats" "$kept_base"
kept_expect "six captured callout assertions pass with different timing detail" 0 '0 failure(s)'
property='one broker killed and a new session admitted within 2 s'
kept_variant="$work/kept-callout-timings-changed"
cp -R "$kept_nats" "$kept_variant"
log="$kept_variant/logs/143701406261.txt"
sed '/one broker killed/s/after 9 ms/after 11 ms/; /one broker killed/s/the slowest 35 ms/the slowest 41 ms/' \
  "$log" > "$log.new"
mv "$log.new" "$log"
kept_read "$kept_variant" "$kept_base"
kept_expect "changing both timings of the one broker killed assertion keeps its property" 0 '0 failure(s)'
for variant in missing failed; do
  kept_variant="$work/kept-callout-$variant"
  cp -R "$kept_nats" "$kept_variant"
  log="$kept_variant/logs/143701406261.txt"
  if [[ $variant == missing ]]; then
    grep -vF "$property" "$log" > "$log.new"
    expected=absent
  else
    sed "s/PASS $property/FAIL $property/" "$log" > "$log.new"
    expected=fail
  fi
  mv "$log.new" "$log"
  kept_read "$kept_variant" "$kept_base"
  kept_expect "the callout assertion $variant at head fails by property" 1 "$property #1: $expected"
done

echo "case Kept5: changed shell harness cases and their identities"
kept_shell="$work/kept-shell"
shell_job=143703254466
kept_stage "$kept_shell" 93001 "$shell_job" "$shell_job" "$kept_base"
kept_stage "$kept_shell" 93002 "$shell_job" 93025 "$kept_changed_shell"
shell_head="$kept_shell/logs/93025.txt"
router=.github/scripts/ci-router-outputs.test.sh
section='an output whose full-ci literal is broken stays in the set and fails the full-ci case'
description='full-ci leaves exactly envoy_go_race_api off'
grep -vF "PASS: $description" "$shell_head" > "$shell_head.new"
mv "$shell_head.new" "$shell_head"
kept_read "$kept_shell" "$kept_changed_shell"
kept_expect "an unlisted deleted ci-router-outputs PASS case fails" 1 "$router:$section:$description:1: absent"
printf '%s:%s:%s:1\tremoved\treplaced by the lane case\n' "$router" "$section" "$description" > "$kept_shell/changes.tsv"
kept_read "$kept_shell" "$kept_changed_shell" --changes "$kept_shell/changes.tsv"
kept_expect "the deleted shell case listed removed passes with its reason" 0 'removed listed: replaced by the lane case'
cp "$kept_shell/logs/$shell_job.txt" "$shell_head"
kept_variant="$work/kept-shell-mktemp-path"
cp -R "$kept_shell" "$kept_variant"
# mktemp_path <log> <from> <to>: the description's PASS line, at the end of its line, gets <to> after it.
mktemp_path() {
  awk -v from="PASS: $description$2" -v to="PASS: $description$3" \
    '{ at = index($0, from) } at && substr($0, at) == from { $0 = substr($0, 1, at - 1) to } 1' "$1" > "$1.new"
  mv "$1.new" "$1"
}
mktemp_path "$kept_variant/logs/$shell_job.txt" "" " in /tmp/tmp.AbCdEfGh12"
mktemp_path "$kept_variant/logs/93025.txt" "" " in /tmp/tmp.ZyXwVu9876"
check "the mktemp row's two logs name two different paths" \
  "$(is "$(grep -c 'in /tmp/tmp\.\(AbCdEfGh12\|ZyXwVu9876\)$' "$kept_variant/logs/$shell_job.txt" "$kept_variant/logs/93025.txt" | cut -d: -f2 | tr '\n' ' ')" '1 1 ')"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "a shell case whose words hold a mktemp path compares across runs whose paths differ" 0 '0 failure(s)'
mktemp_path "$kept_variant/logs/93025.txt" " in /tmp/tmp.ZyXwVu9876" " in /tmp/tmp.ZyXwVu987"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "a path that is not mktemp's ten characters still fails" 1 "$router:$section:$description in /tmp/<tmp>:1: absent"
kept_variant="$work/kept-second-like-worded-case-missing"
cp -R "$kept_shell" "$kept_variant"
log="$kept_variant/logs/93025.txt"
lane_case='an output whose lane literal is broken fails its lane row'
awk -v case_="$lane_case" '/case: / { in_case=index($0, "case: " case_) > 0 }
  ! (in_case && /PASS: the set keeps all 16/)' "$log" > "$log.new"
mv "$log.new" "$log"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "the second like-worded check fails though the broken full-ci case still has the first" 1 "$router:$lane_case:the set keeps all 16:1: absent"
kept_variant="$work/kept-entire-harness-group-missing"
cp -R "$kept_shell" "$kept_variant"
log="$kept_variant/logs/93025.txt"
awk '/##\[group\]\.github\/scripts\/go_cpu_record\.test\.sh:/ { missing=1 }
  ! missing; /##\[endgroup\]/ { missing=0 }' "$log" > "$log.new"
mv "$log.new" "$log"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "a changed harness not run at head fails by name" 1 'no job ran harness .github/scripts/go_cpu_record.test.sh'

# Replace the pooled header with a direct command preview; leave the harness output after it.
as_direct_step() {
  local log=$1
  awk '/##\[group\]\.github\/scripts\/go_cpu_record\.test\.sh:/ {
    print $1 " ##[group]Run .github/scripts/go_cpu_record.test.sh"
    print $1 " ##[endgroup]"
    direct=1
    next
  }
  direct && /##\[endgroup\]/ { direct=0; next }
  1' "$log" > "$log.new"
  mv "$log.new" "$log"
}

kept_variant="$work/kept-head-direct-step-unknown"
cp -R "$kept_shell" "$kept_variant"
as_direct_step "$kept_variant/logs/93025.txt"
kept_read "$kept_variant" "$kept_changed_shell"
check "an unknown direct step at head fails by harness and step name" \
  "$(is "$status:$err" '1:go_cpu_record.py kept: head run 93002: harness .github/scripts/go_cpu_record.test.sh: its direct step "Run .github/scripts/go_cpu_record.test.sh" is not one kept knows, so its conclusion is unread')"

kept_variant="$work/kept-base-direct-step-unknown"
cp -R "$kept_shell" "$kept_variant"
as_direct_step "$kept_variant/logs/$shell_job.txt"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "an unknown direct step at base does not fail the harness" 0 '0 failure(s)'
log="$kept_variant/logs/93025.txt"
cpu_case='four runs exit 2'
grep -v "PASS: $cpu_case$" "$log" > "$log.new"
mv "$log.new" "$log"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "a missing head case still fails when the base direct step is unknown" 1 \
  ".github/scripts/go_cpu_record.test.sh::$cpu_case:1: absent"

kept_variant="$work/kept-skipped-base-test-job"
cp -R "$kept_shell" "$kept_variant"
k_change "$kept_variant/jobs-93001-all-p1.json" '.jobs[0].conclusion="skipped"'
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "a skipped base test job is refused by name" 1 'base run 93001: test / test is skipped'

kept_variant="$work/kept-carried-over-job"
cp -R "$kept_nats" "$kept_variant"
k_change "$kept_variant/jobs-93002-all-p1.json" \
  '.jobs += [(.jobs[0] | .id=143701406262 | .run_attempt=3)] | .total_count=(.jobs|length)'
kept_read "$kept_variant" "$kept_base"
check "kept reads the original artifact and log for an execution carried over again" \
  "$(is "$status:$(pick 'kept jobs' run=93002 id attempt):$(count_calls 143701406262)" $'0:143701406261\t2:0')"

kept_variant="$work/kept-selected-job-has-no-artifact"
cp -R "$kept_nats" "$kept_variant"
rm -r -- "$kept_variant/artifacts/go-test-events-143701406261"
kept_read "$kept_variant" "$kept_base"
kept_expect "a successful selected job without its own artifact fails as missing evidence" 1 'no artifact go-test-events-143701406261'

echo "case Kept5b: changed harnesses found by their labels in a graph run's test leg artifacts"
# pool_lines <log> <harness>: what the captured test job's pool printed for the harness, without
# the timestamps: the lines its harness_test target prints in its test.log.
pool_lines() {
  awk -v header="##[group]$2: " 'index($0, header) { inside = 1; next }
    inside && index($0, "##[endgroup]") { exit } inside' "$1" | cut -c30-
}
# graph_head <dir> <run> <job id> <artifact> <label>=[<status>][=<test.log>]...: makes that staged
# job a test leg of the build graph, named test-arm64 (1) with the step that keeps its evidence,
# whose log kept does not read; and <artifact> as .github/scripts/leg-evidence.sh lays it out:
# ordinary/bep.json with each target's test result and test.log URI, and its summary where a
# status is given, and under ordinary/testlogs/ each test.log given.
graph_head() {
  local dir=$1 run=$2 id=$3 art="$1/artifacts/$4" target label status source logs
  shift 4
  k_change "$dir/jobs-$run-all-p1.json" --argjson id "$id" \
    '(.jobs[] | select(.id == $id)) |= (.name = "test-arm64 (1)"
      | .steps = [{name: "Keep this leg\u0027s evidence", conclusion: "success"}])'
  rm -rf -- "$art"
  mkdir -p "$art/ordinary"
  : > "$art/ordinary/bep.json"
  for target in "$@"; do
    IFS='=' read -r label status source <<< "$target"
    logs=${label#//}
    logs=${logs/://}
    jq -cn --arg label "$label" --arg status "${status:-PASSED}" \
      --arg uri "file:///execroot/bazel-out/k8-fastbuild/testlogs/$logs/test.log" \
      '{id: {testResult: {label: $label, run: 1, shard: 1, attempt: 1}},
        testResult: {status: $status, testActionOutput: [{name: "test.log", uri: $uri}]}}' >> "$art/ordinary/bep.json"
    if [[ -n $status ]]; then
      jq -cn --arg label "$label" --arg status "$status" \
        '{id: {testSummary: {label: $label}}, testSummary: {overallStatus: $status}}' >> "$art/ordinary/bep.json"
    fi
    if [[ -n $source ]]; then
      mkdir -p "$art/ordinary/testlogs/$logs"
      cp "$source" "$art/ordinary/testlogs/$logs/test.log"
    fi
  done
}
kept_graph="$work/kept-graph"
kept_stage "$kept_graph" 93001 "$shell_job" "$shell_job" "$kept_base"
kept_stage "$kept_graph" 93002 "$shell_job" 93025 "$kept_changed_shell"
cpu_harness=.github/scripts/go_cpu_record.test.sh
for harness in "$cpu_harness" "$router"; do
  pool_lines "$fixtures/log-$shell_job.kept.excerpt.txt" "$harness" > "$kept_graph/${harness##*/}.log"
done
router_target=//.github/scripts:ci_router_outputs_test
router_log="$kept_graph/${router##*/}.log"
cpu_leg="//.github/scripts:go_cpu_record_test=PASSED=$kept_graph/${cpu_harness##*/}.log"
graph_art=bazel-bep-test-arm64-1
graph_head "$kept_graph" 93002 93025 "$graph_art" "$cpu_leg" "$router_target=PASSED=$router_log"
kept_read "$kept_graph" "$kept_changed_shell"
kept_expect "each changed harness's test.log, found by its label, keeps every case the base's pool printed" 0 '0 failure(s)'
check "it downloaded the run's test leg artifacts by their pattern, not by a leg's name" \
  "$(is "$(count_calls '^run download 93002 -R cybermonklabs/legion -p bazel-bep-\* -D '):$(count_calls ' -n bazel-bep-')" '1:0')"

kept_variant="$work/kept-graph-moved"
cp -R "$kept_graph" "$kept_variant"
mv "$kept_variant/artifacts/$graph_art" "$kept_variant/artifacts/bazel-bep-test-x86_64-2"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "the same targets packed into another job's leg keep the same verdict" 0 '0 failure(s)'

kept_variant="$work/kept-graph-base"
cp -R "$kept_graph" "$kept_variant"
graph_head "$kept_variant" 93001 "$shell_job" "$graph_art" "$cpu_leg" "$router_target=PASSED=$router_log"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "a graph base, which ran no pooled test job, is read from its test legs" 0 '0 failure(s)'

kept_variant="$work/kept-graph-case-failed"
cp -R "$kept_graph" "$kept_variant"
sed "s/PASS: $description\$/FAIL: $description/" "$router_log" > "$kept_variant/failed.log"
graph_head "$kept_variant" 93002 93025 "$graph_art" "$cpu_leg" "$router_target=FAILED=$kept_variant/failed.log"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "a harness whose test.log holds a FAIL line fails by name" 1 "harness $router did not pass"
kept_expect "and its case the base passed fails" 1 "$router:$section:$description:1: fail (base passed)"
graph_head "$kept_variant" 93002 93025 "$graph_art" "$cpu_leg" "$router_target=PASSED=$kept_variant/failed.log"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "a FAIL line fails the harness though its summary says PASSED" 1 "harness $router did not pass"

kept_variant="$work/kept-graph-target-failed"
cp -R "$kept_graph" "$kept_variant"
graph_head "$kept_variant" 93002 93025 "$graph_art" "$cpu_leg" "$router_target=FAILED=$router_log"
kept_read "$kept_variant" "$kept_changed_shell"
check "a harness target Bazel failed fails by harness name though every case line passes" \
  "$(is "$status:$err" "1:go_cpu_record.py kept: head run 93002: harness $router did not pass")"

kept_variant="$work/kept-graph-log-missing"
cp -R "$kept_graph" "$kept_variant"
graph_head "$kept_variant" 93002 93025 "$graph_art" "$cpu_leg" "$router_target=PASSED"
kept_read "$kept_variant" "$kept_changed_shell"
check "a harness whose test.log the artifact does not hold fails once, naming why, with no case called absent" \
  "$(is "$status:$err" "1:go_cpu_record.py kept: head run 93002: harness $router: $graph_art holds no test.log of $router_target")"

kept_variant="$work/kept-graph-no-summary"
cp -R "$kept_graph" "$kept_variant"
graph_head "$kept_variant" 93002 93025 "$graph_art" "$cpu_leg" "$router_target==$router_log"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "a target whose BEP file holds a result and no summary fails, naming why" 1 \
  "harness $router: the ordinary/bep.json of $graph_art holds no test summary of $router_target"

kept_variant="$work/kept-graph-no-artifact"
cp -R "$kept_graph" "$kept_variant"
rm -r -- "$kept_variant/artifacts/$graph_art"
kept_read "$kept_variant" "$kept_changed_shell"
kept_expect "a graph run whose leg artifacts gh cannot give fails, naming why" 1 'run 93002: no artifact bazel-bep-\*'

echo "case S6: only retained native legs count in a graph-era run"
native="$work/native"
mkdir -p "$native"
for run in "${six[@]}"; do
  cp "$fixtures/run-$run.json" "$native/"
  jq -cs '{jobs:[.[].jobs[] | select(.name | test("^envoy-go / envoy-go \\(leg [1-5]\\)$"))]} | .total_count=(.jobs|length)' \
    "$fixtures/jobs-$run"-p*.json > "$native/jobs-$run-p1.json"
done
read_with "$native" spread --runs "${six[@]}"
check "deleted shares and checks are not required for the native spread" "$(is "$status:$err" '0:')"
check "the five legs each have six successful job-runs" "$(is "$(pick spread n=6 job | wc -l)" 5)"

echo "case G1: coverage reads a graph run's Go ledgers from its test legs' artifacts, never by a job's id"
# A graph run of two test legs, made up here as .github/scripts/ci-leg.sh lays a leg's artifact out:
# test-arm64 leg 1 ran its ordinary run and a daily fresh run, each keeping its Go ledger under
# <run>/go-test-events/, and leg 2 was a validated empty part, which keeps only its empty-part record.
graph_go="$work/graph-go"
mkdir -p "$graph_go/artifacts"
jq -cn '{total_count: 2, jobs: [range(1; 3) as $leg | {id: (94100 + $leg), name: "test-arm64 (\($leg))",
  status: "completed", conclusion: "success", run_attempt: 1,
  started_at: "2026-12-15T05:00:00Z", completed_at: "2026-12-15T05:10:00Z",
  steps: [{name: "Keep this leg\u0027s evidence", conclusion: "success"}]}]}' > "$graph_go/jobs-94001-all-p1.json"
# The targets job's manifest, as .github/scripts/ci-targets/targets.py writes it into ci-targets:
# run_id and run_attempt strings, the test jobs its route started (a named test-arm64 dispatch),
# and every leg of every test job with its part.
mkdir -p "$graph_go/artifacts/ci-targets"
jq -n '{run_id: "94001", run_attempt: "1", route: "named", complete: true, started: ["test-arm64"],
  legs: {"test-arm64": {"1": {labels: ["//pkg:plain_test"]}, "2": {labels: []}},
         "test-x86_64": {"1": {labels: []}}, "test-browser": {"1": {labels: []}}}}' \
  > "$graph_go/artifacts/ci-targets/selection.json"
# go_ledger <go-test-events dir> <label>=<kind>=<executed|reused>[=go]...: one invocation's ledger,
# test-arm64-1, as ci-leg.sh writes it: the labels as targets.txt, those marked go as go-targets.txt
# (without the main repository's @@), a passed BEP of each (its configuration, its one result and
# its summary), and for each executed Go result its test2json events and its executed.jsonl line.
go_ledger() {
  local events=$1 ledger="$1/bazel/test-arm64-1" spec label kind how go plain id file
  shift
  mkdir -p "$ledger"
  printf '{"name":"test-arm64-1"}\n' > "$events/bazel/invocations.jsonl"
  : > "$ledger/targets.txt"
  : > "$ledger/go-targets.txt"
  : > "$ledger/executed.jsonl"
  : > "$ledger/bep.json"
  for spec in "$@"; do
    IFS='=' read -r label kind how go <<< "$spec"
    plain=${label#@@}
    printf '%s\n' "$plain" >> "$ledger/targets.txt"
    id=$(jq -cn --arg label "$label" '{label: $label, run: 1, shard: 1, attempt: 1}')
    jq -cn --arg label "$label" --arg kind "$kind rule" --argjson id "$id" --arg how "$how" '
      {id: {targetConfigured: {label: $label}}, configured: {targetKind: $kind}},
      {id: {testResult: $id}, testResult: ({status: "PASSED"}
        + (if $how == "reused" then {executionInfo: {cachedRemotely: true}} else {} end))},
      {id: {testSummary: {label: $label}}, testSummary: {overallStatus: "PASSED", totalRunCount: 1}}' >> "$ledger/bep.json"
    [[ $go == go ]] || continue
    printf '%s\n' "$plain" >> "$ledger/go-targets.txt"
    [[ $how == executed ]] || continue
    file="bazel-test-arm64-1-pkg-${plain#//pkg:}-1-1-1.jsonl"
    jq -cn --arg package "$modpath/pkg" '
      {Action: "run", Package: $package, Test: "TestA"}, {Action: "pass", Package: $package, Test: "TestA", Elapsed: 0.1},
      {Action: "pass", Package: $package, Elapsed: 0.2}' > "$events/$file"
    jq -cn --argjson id "$id" --arg file "$file" '{id: $id, events: $file}' >> "$ledger/executed.jsonl"
  done
  jq -cn '{id: {buildFinished: {}}, finished: {overallSuccess: true, exitCode: {name: "SUCCESS"}}, lastMessage: true}' >> "$ledger/bep.json"
}
leg1_art="$graph_go/artifacts/bazel-bep-test-arm64-1"
go_ledger "$leg1_art/ordinary/go-test-events" //pkg:plain_test=go_test=executed=go \
  @@//pkg:service_test=service_test=executed=go //pkg:cached_test=go_test=reused=go \
  //pkg:shell_service_test=service_test=executed
go_ledger "$leg1_art/fresh/go-test-events" //pkg:plain_test=go_test=executed=go
# The leg's own build-event files, which ci-leg.sh keeps beside the ledgers; the ledger's copy is
# no stand-in for them (leg_selection.Leg.short_of).
cp "$leg1_art/ordinary/go-test-events/bazel/test-arm64-1/bep.json" "$leg1_art/ordinary/bep.json"
cp "$leg1_art/fresh/go-test-events/bazel/test-arm64-1/bep.json" "$leg1_art/fresh/bep.json"
mkdir -p "$graph_go/artifacts/bazel-bep-test-arm64-2"
printf '%064d\n' 0 > "$graph_go/artifacts/bazel-bep-test-arm64-2/empty-part"
# The run's list of artifacts, as GitHub answers it: each leg's made after its job started.
jq -cn '{total_count: 2, artifacts: [range(1; 3) as $leg | {name: "bazel-bep-test-arm64-\($leg)",
  expired: false, created_at: "2026-12-15T05:09:00Z"}]}' > "$graph_go/artifacts-94001-p1.json"
read_with "$graph_go" coverage --run 94001 --root "$module"
check "it exits 0 and prints nothing on stderr: the run need hold no Go job" "$(is "$status:$err" 0:)"
check "the ordinary run's three Go results are read: the go_test and the service-wrapped Go test executed, one reused" \
  "$(is "$(pick 'coverage: test legs of run 94001' run=ordinary artifact go_targets executed reused events_files bad_lines verdict)" \
    $'bazel-bep-test-arm64-1\t3\t2\t1\t2\t0\tread: 2 executed, 1 reused')"
check "the fresh run's ledger is read too" \
  "$(is "$(pick 'coverage: test legs of run 94001' run=fresh artifact go_targets executed reused verdict)" \
    $'bazel-bep-test-arm64-1\t1\t1\t0\tread: 1 executed, 0 reused')"
check "the empty leg is a validated empty part, not a clean Go run" \
  "$(is "$(pick 'coverage: test legs of run 94001' artifact=bazel-bep-test-arm64-2 run verdict)" $'-\tno test: a validated empty part')"
check "it downloaded the legs' artifacts and the run's manifest once by their patterns, and no artifact named for a job's id" \
  "$(is "$(count_calls '^run download 94001 -R cybermonklabs/legion -p bazel-bep-\* -p ci-targets -D '):$(count_calls ' -n go-test-events-')" '1:0')"
check "and it leaves no download behind" "$(is "$left" "")"

echo "case G2: a service-wrapped Go test's executed result is held to its events, as a go_test's is"
graph_variant="$work/graph-go-service-no-events"
cp -R "$graph_go" "$graph_variant"
rm -- "$graph_variant/artifacts/bazel-bep-test-arm64-1/ordinary/go-test-events/bazel-test-arm64-1-pkg-service_test-1-1-1.jsonl"
read_with "$graph_variant" coverage --run 94001 --root "$module"
check "without the service-wrapped test's events, coverage exits 1 naming it, and nothing else" \
  "$(is "$status|$err" "1|go_cpu_record.py coverage: bazel-bep-test-arm64-1 ordinary: UNKNOWN: Bazel execution/reuse evidence: test-arm64-1: no execution events for //pkg:service_test")"
graph_variant="$work/graph-go-service-not-configured"
cp -R "$graph_go" "$graph_variant"
printf '//pkg:other_service_test\n' >> "$graph_variant/artifacts/bazel-bep-test-arm64-1/ordinary/go-test-events/bazel/test-arm64-1/go-targets.txt"
read_with "$graph_variant" coverage --run 94001 --root "$module"
check "a Go target of go-targets.txt that the BEP does not configure is UNKNOWN" \
  "$(is "$status:$(contains "$err" 'test-arm64-1: //pkg:other_service_test of go-targets.txt missing from BEP')" 1:true)"

echo "case G3: a leg that kept no ledger is not read, never clean"
for missing in ledger go-targets record artifacts; do
  graph_variant="$work/graph-go-no-$missing"
  cp -R "$graph_go" "$graph_variant"
  case $missing in
    ledger)
      rm -r -- "$graph_variant/artifacts/bazel-bep-test-arm64-1/ordinary/go-test-events"
      want="go_cpu_record.py coverage: bazel-bep-test-arm64-1 ordinary: UNKNOWN: no Go ledger: no go-test-events/bazel/"
      ;;
    go-targets)
      rm -- "$graph_variant/artifacts/bazel-bep-test-arm64-1/ordinary/go-test-events/bazel/test-arm64-1/go-targets.txt"
      want="go_cpu_record.py coverage: bazel-bep-test-arm64-1 ordinary: UNKNOWN: Bazel execution/reuse evidence: test-arm64-1: no go-targets.txt, so which results are Go results is unknown"
      ;;
    record)
      rm -- "$graph_variant/artifacts/bazel-bep-test-arm64-2/empty-part"
      want="go_cpu_record.py coverage: bazel-bep-test-arm64-2: UNKNOWN: bazel-bep-test-arm64-2 ran no test and holds no empty-part record"
      ;;
    artifacts)
      rm -r -- "$graph_variant/artifacts"
      mkdir -p "$graph_variant/artifacts"
      want="go_cpu_record.py coverage: run 94001's test legs: UNKNOWN: no artifact bazel-bep-*"
      ;;
  esac
  read_with "$graph_variant" coverage --run 94001 --root "$module"
  check "with no $missing, coverage exits 1 naming only that" "$(is "$status|$err" "1|$want")"
done

echo "case G4: the run's selection is the inventory of its legs, and a sample short of it is partial"
# A run can lack one leg's artifact and hold every other's (a cancelled leg, a failed upload): only
# the manifest every leg validates, ci-targets' selection.json, names the missing one. G1's manifest
# is a named test-arm64 dispatch's, whose test-x86_64 and test-browser legs did not start and owe
# nothing. The contract is tested once, in leg_selection.test.sh; these hold coverage's wiring.
graph_variant="$work/graph-go-leg-missing"
cp -R "$graph_go" "$graph_variant"
rm -r -- "$graph_variant/artifacts/bazel-bep-test-arm64-2"
read_with "$graph_variant" coverage --run 94001 --root "$module"
leg_missing="the run's selection says its route started this leg, and the run holds no artifact bazel-bep-test-arm64-2: the sample is partial"
check "with leg 2's artifact gone, coverage exits 1 naming that leg's artifact as partial, and nothing else" \
  "$(is "$status|$err" "1|go_cpu_record.py coverage: bazel-bep-test-arm64-2: UNKNOWN: $leg_missing")"
check "and prints that leg's row as UNKNOWN" \
  "$(is "$(pick 'coverage: test legs of run 94001' artifact=bazel-bep-test-arm64-2 run verdict)" $'-\t'"UNKNOWN: $leg_missing")"
check "leg 1 is still read" \
  "$(is "$(pick 'coverage: test legs of run 94001' run=ordinary artifact verdict)" $'bazel-bep-test-arm64-1\tread: 2 executed, 1 reused')"
# A leg whose part holds targets owes their invocation; an empty-part record does not stand for it.
graph_variant="$work/graph-go-leg-owes"
cp -R "$graph_go" "$graph_variant"
rm -r -- "$graph_variant/artifacts/bazel-bep-test-arm64-1/ordinary" "$graph_variant/artifacts/bazel-bep-test-arm64-1/fresh"
printf '%064d\n' 0 > "$graph_variant/artifacts/bazel-bep-test-arm64-1/empty-part"
read_with "$graph_variant" coverage --run 94001 --root "$module"
check "a leg with targets that kept only an empty-part record is UNKNOWN, named" \
  "$(is "$status|$err" "1|go_cpu_record.py coverage: bazel-bep-test-arm64-1: UNKNOWN: bazel-bep-test-arm64-1 ran 1 target(s) and holds no ordinary/bep.json, so what it ran is unknown")"
# Its ordinary/bep.json is the leg's evidence; the Go ledger's copy, still there, is no stand-in.
graph_variant="$work/graph-go-ledger-copy-only"
cp -R "$graph_go" "$graph_variant"
rm -- "$graph_variant/artifacts/bazel-bep-test-arm64-1/ordinary/bep.json"
read_with "$graph_variant" coverage --run 94001 --root "$module"
check "a leg whose ordinary/bep.json is gone, with its ledger and the ledger's copy kept, is UNKNOWN, named" \
  "$(is "$status|$err" "1|go_cpu_record.py coverage: bazel-bep-test-arm64-1: UNKNOWN: bazel-bep-test-arm64-1 ran 1 target(s) and holds no ordinary/bep.json, so what it ran is unknown")"
# Every label of the leg's part has a result in that file.
graph_variant="$work/graph-go-unreported-label"
cp -R "$graph_go" "$graph_variant"
jq '.legs["test-arm64"]["1"].labels += ["//pkg:never_reported_test"]' "$graph_go/artifacts/ci-targets/selection.json" \
  > "$graph_variant/artifacts/ci-targets/selection.json"
read_with "$graph_variant" coverage --run 94001 --root "$module"
check "a label of the leg's part with no result in its ordinary/bep.json is UNKNOWN, named" \
  "$(is "$status|$err" "1|go_cpu_record.py coverage: bazel-bep-test-arm64-1: UNKNOWN: bazel-bep-test-arm64-1's ordinary/bep.json holds no test result for 1 label(s) of its part: //pkg:never_reported_test, so the sample is partial")"
graph_variant="$work/graph-go-selection-other-run"
cp -R "$graph_go" "$graph_variant"
jq '.run_id = 94002' "$graph_go/artifacts/ci-targets/selection.json" > "$graph_variant/artifacts/ci-targets/selection.json"
read_with "$graph_variant" coverage --run 94001 --root "$module"
check "a manifest the shared reader refuses leaves the whole sample UNKNOWN, with its reason" \
  "$(is "$status:$(contains "$err" "run 94001's selection: UNKNOWN: .*names run 94002, not run 94001")" 1:true)"
graph_variant="$work/graph-go-selection-older"
cp -R "$graph_go" "$graph_variant"
jq 'del(.started)' "$graph_go/artifacts/ci-targets/selection.json" > "$graph_variant/artifacts/ci-targets/selection.json"
read_with "$graph_variant" coverage --run 94001 --root "$module"
check "a manifest from before started is read through the jobs that kept an artifact, and says so" \
  "$(is "$status:$(contains "$err" "run 94001's selection predates the .started. key")" 0:true)"

echo "case G5: a graph run whose every leg was cancelled before its upload step is judged by its manifest"
# Its targets job ran and wrote the manifest; its legs, cancelled, kept no artifact and never ran
# the step that keeps one, so no job's steps say the run tested on the graph: the targets job does.
graph_variant="$work/graph-go-legs-cancelled"
cp -R "$graph_go" "$graph_variant"
rm -r -- "$graph_variant"/artifacts/bazel-bep-*
jq -cn '{total_count: 3, jobs: ([{id: 94100, name: "targets", status: "completed", conclusion: "success",
    run_attempt: 1, started_at: "2026-12-15T04:55:00Z", completed_at: "2026-12-15T05:00:00Z", steps: []}]
  + [range(1; 3) as $leg | {id: (94100 + $leg), name: "test-arm64 (\($leg))", status: "completed",
    conclusion: "cancelled", run_attempt: 1, started_at: "2026-12-15T05:00:00Z", completed_at: "2026-12-15T05:01:00Z",
    steps: [{name: "Keep this leg\u0027s evidence", conclusion: "skipped"}]}])}' \
  > "$graph_variant/jobs-94001-all-p1.json"
read_with "$graph_variant" coverage --run 94001 --root "$module"
cancelled_why="the run's selection says its route started this leg, and the run holds no artifact"
check "coverage exits 1 naming each started leg as partial, not judging the run on its native jobs" \
  "$(is "$status:$(contains "$err" "bazel-bep-test-arm64-1: UNKNOWN: $cancelled_why bazel-bep-test-arm64-1"):$(contains "$err" "bazel-bep-test-arm64-2: UNKNOWN: $cancelled_why bazel-bep-test-arm64-2"):$(contains "$err" 'holds none of the Go jobs')" 1:true:true:false)"

echo "case G6: a graph run with nothing to judge fails, and so do an unowed artifact and a cut ordinary file"
# A named dispatch of a native job starts no test job (started: []), and a manifest from before
# started whose legs kept no artifact owes none: with no Go job held either, the run judged nothing.
for owed in none older; do
  graph_variant="$work/graph-go-nothing-$owed"
  cp -R "$graph_go" "$graph_variant"
  rm -r -- "$graph_variant"/artifacts/bazel-bep-*
  case $owed in
    none) filter='.started = []' ;;
    older) filter='del(.started)' ;;
  esac
  jq "$filter" "$graph_go/artifacts/ci-targets/selection.json" > "$graph_variant/artifacts/ci-targets/selection.json"
  jq -cn '{total_count: 1, jobs: [{id: 94100, name: "targets", status: "completed", conclusion: "success",
    run_attempt: 1, started_at: "2026-12-15T04:55:00Z", completed_at: "2026-12-15T05:00:00Z", steps: []}]}' \
    > "$graph_variant/jobs-94001-all-p1.json"
  read_with "$graph_variant" coverage --run 94001 --root "$module"
  check "a graph run whose manifest owes no leg ($owed) and that holds no Go job fails as having judged nothing" \
    "$(is "$status:$(contains "$err" 'go_cpu_record.py coverage: the run holds none of the Go jobs')" 1:true)"
done
# ci.yaml's one leg upload names each artifact after a started leg: one the manifest does not owe
# means the manifest and the evidence disagree.
graph_variant="$work/graph-go-unowed"
cp -R "$graph_go" "$graph_variant"
cp -R "$graph_variant/artifacts/bazel-bep-test-arm64-1" "$graph_variant/artifacts/bazel-bep-test-arm64-7"
read_with "$graph_variant" coverage --run 94001 --root "$module"
check "an artifact of a leg the manifest does not owe is UNKNOWN, named, and not read" \
  "$(is "$status|$err" "1|go_cpu_record.py coverage: bazel-bep-test-arm64-7: UNKNOWN: bazel-bep-test-arm64-7 is no leg the run's selection says its route started: the manifest and the evidence disagree")"
# A cancelled leg's evidence step can keep a file whose last event was cut.
graph_variant="$work/graph-go-cut-bep"
cp -R "$graph_go" "$graph_variant"
printf '{"id":{"testResult":{"label":"//pkg:pla' >> "$graph_variant/artifacts/bazel-bep-test-arm64-1/ordinary/bep.json"
read_with "$graph_variant" coverage --run 94001 --root "$module"
check "a cut ordinary/bep.json is UNKNOWN, named, with no traceback" \
  "$(is "$status:$(contains "$err" "bazel-bep-test-arm64-1: UNKNOWN: bazel-bep-test-arm64-1's ordinary/bep.json cannot be read"):$(contains "$err" Traceback)" 1:true:false)"

echo "case G7: an artifact older than its leg's latest attempt is UNKNOWN"
# A re-run of leg 1 that uploaded nothing leaves attempt 1's artifact, which GitHub made before
# attempt 2 started.
graph_variant="$work/graph-go-stale-artifact"
cp -R "$graph_go" "$graph_variant"
k_change "$graph_variant/jobs-94001-all-p1.json" '(.jobs[] | select(.id == 94101)) |= (.run_attempt = 2
  | .started_at = "2026-12-15T06:00:00Z" | .completed_at = "2026-12-15T06:50:00Z")'
read_with "$graph_variant" coverage --run 94001 --root "$module"
stale="GitHub made the artifact at 2026-12-15T05:09:00Z, before the leg's latest attempt (attempt 2) started at 2026-12-15T06:00:00Z: it is an earlier attempt's"
check "coverage exits 1, naming the artifact, when it was made and when the attempt started, and nothing else" \
  "$(is "$status|$err" "1|go_cpu_record.py coverage: bazel-bep-test-arm64-1: UNKNOWN: $stale")"
check "it reads none of the earlier attempt's ledgers" \
  "$(is "$(pick 'coverage: test legs of run 94001' artifact=bazel-bep-test-arm64-1 run verdict)" $'-\t'"UNKNOWN: $stale")"
check "the control: the same attempt 2 with an artifact GitHub made after it started reads clean" \
  "$(k_change "$graph_variant/artifacts-94001-p1.json" '(.artifacts[] | select(.name == "bazel-bep-test-arm64-1")) |= (.created_at = "2026-12-15T06:49:00Z")'
     read_with "$graph_variant" coverage --run 94001 --root "$module"; is "$status:$err" 0:)"

echo "case Bars1: every requested package ran and ended before time is judged"
bars_captured="$work/bars-captured"
mkdir -p "$bars_captured/artifacts/go-test-events-$leg2_job" "$bars_captured/artifacts/go-test-events-$leg5_job"
jq -c --argjson leg2 "$leg2_job" --argjson leg5 "$leg5_job" \
  '.jobs |= map(select(.id == $leg2 or .id == $leg5)) | .total_count = (.jobs | length)' \
  "$fixtures/jobs-$run1-p1.json" > "$bars_captured/jobs-$run1-all-p1.json"
bars_package_file=database-skips-ACphAT.jsonl
bars_skip_file=database-skips-3q1NYF.jsonl
cp "$fixtures/go-test-events-$leg2_job/$bars_package_file" "$bars_captured/artifacts/go-test-events-$leg2_job/"
cp "$fixtures/go-test-events-$leg5_job/$bars_skip_file" "$bars_captured/artifacts/go-test-events-$leg5_job/"
bars_package="$modpath/internal/cipher/api"
bars_no_tests="$modpath/internal/testpg"
bars_missing="$modpath/internal/bars-missing"

read_with "$bars_captured" bars --run "$run1" --packages "$bars_package" "$bars_missing"
check "bars names the missing second package and judges no time" \
  "$(is "$status:$(contains "$err" "$bars_missing: needs a package pass or fail"):$out" '1:true:')"
read_with "$bars_captured" bars --run "$run1" --packages "$bars_no_tests"
check "bars names and fails the captured [no test files] package skip" \
  "$(is "$status:$(contains "$err" "$bars_no_tests: needs a package pass or fail")" '1:true')"
bars_variant="$work/bars-package-start-only"
cp -R "$bars_captured" "$bars_variant"
k_change "$bars_variant/artifacts/go-test-events-$leg5_job/$bars_skip_file" --arg package "$bars_no_tests" \
  'select(.Package != $package or .Action == "start")'
read_with "$bars_variant" bars --run "$run1" --packages "$bars_no_tests"
check "bars names and fails a requested package with only a start" \
  "$(is "$status:$(contains "$err" "$bars_no_tests: needs a package pass or fail")" '1:true')"
bars_variant="$work/bars-package-without-test-verdict"
cp -R "$bars_captured" "$bars_variant"
k_change "$bars_variant/artifacts/go-test-events-$leg2_job/$bars_package_file" --arg package "$bars_package" \
  'if .Package == $package and .Test and .Action == "pass" then .Action = "skip" else . end'
read_with "$bars_variant" bars --run "$run1" --packages "$bars_package"
check "bars requires a test pass or fail as well as the timed package pass" \
  "$(is "$status:$(contains "$err" "$bars_package: needs a package pass or fail"):$out" '1:true:')"

echo "case Bars2: package and leaf limits come from their own elapsed events"
read_with "$bars_captured" bars --run "$run1" --packages "$bars_package"
check "bars reads the captured 228.322 s package-level pass without summing its tests" \
  "$(is "$status:$(pick 'bars over time limits' test= package s verdict)" \
    "1:$bars_package"$'\t228.322\tnot listed')"
bars_variant="$work/bars-package-over-limit"
cp -R "$bars_captured" "$bars_variant"
k_change "$bars_variant/artifacts/go-test-events-$leg2_job/$bars_package_file" --arg package "$bars_package" \
  'if .Package == $package and .Action == "pass" and (.Test | not) then .Elapsed = 60.01 else . end'
read_with "$bars_variant" bars --run "$run1" --packages "$bars_package"
check "bars fails and prints the unlisted 60.01 s package" \
  "$(is "$status:$(pick 'bars over time limits' test= package s verdict)" \
    "1:$bars_package"$'\t60.01\tnot listed')"

bars_leaf="$work/bars-leaf-over-limit"
cp -R "$bars_captured" "$bars_leaf"
bars_leaf_events="$bars_leaf/artifacts/go-test-events-$leg2_job/$bars_package_file"
bars_test=TestTheCarriedBodyIsReadNoFurtherThanItsLongestList
k_change "$bars_leaf_events" --arg package "$bars_package" --arg test "$bars_test" \
  'if .Package == $package and .Action == "pass" then
     if .Test == $test then .Elapsed = 1.01 elif (.Test | not) then .Elapsed = 60 else . end
   else . end'
read_with "$bars_leaf" bars --run "$run1" --packages "$bars_package"
check "bars fails and prints the unlisted 1.01 s leaf, not its 60 s package" \
  "$(is "$status:$(pick 'bars over time limits' "package=$bars_package" test s verdict)" \
    "1:$bars_test"$'\t1.01\tnot listed')"
bars_variant="$work/bars-at-exact-limits"
cp -R "$bars_leaf" "$bars_variant"
k_change "$bars_variant/artifacts/go-test-events-$leg2_job/$bars_package_file" --arg test "$bars_test" \
  'if .Test == $test and .Action == "pass" then .Elapsed = 1 else . end'
read_with "$bars_variant" bars --run "$run1" --packages "$bars_package"
check "bars passes a 1 s leaf and 60 s package" \
  "$(is "$status:$(contains "$out" '0 item(s) over the time bars; 0 failure(s)')" '0:true')"
bars_variant="$work/bars-slow-skipped-leaf"
cp -R "$bars_leaf" "$bars_variant"
k_change "$bars_variant/artifacts/go-test-events-$leg2_job/$bars_package_file" --arg test "$bars_test" \
  'if .Test == $test and .Action == "pass" then .Action = "skip" else . end'
read_with "$bars_variant" bars --run "$run1" --packages "$bars_package"
check "bars counts the time of a skipped leaf when another test passed in the package" \
  "$(is "$status:$(pick 'bars over time limits' "test=$bars_test" s verdict)" $'1:1.01\tnot listed')"

echo "case Bars3: running parents, not slash prefixes, determine leaves"
bars_api="$work/bars-api"
bars_api_job=143658483116
bars_carried_job=$((bars_api_job + 1))
bars_api_package="$modpath/internal/dispatch/api"
bars_api_file=database-skips-yHzKEk.jsonl
bars_parent=TestAnIssueMessageEditedBeforeAndAfterTheCutReadsItsTextThen
bars_messages="$bars_parent//api/v1/issues/ASOE-1/messages"
kept_stage "$bars_api" 93003 "$bars_api_job" "$bars_api_job" "$kept_base"
k_change "$bars_api/jobs-93003-all-p1.json" --argjson carried "$bars_carried_job" \
  '.jobs += [(.jobs[0] | .id=$carried | .run_attempt=2)] | .total_count=(.jobs|length)'
for variant in slash-sibling child; do
  bars_variant="$work/bars-$variant"
  cp -R "$bars_api" "$bars_variant"
  bars_timed_test=$bars_messages
  [[ $variant == slash-sibling ]] || bars_timed_test="$bars_parent/its_history"
  k_change "$bars_variant/artifacts/go-test-events-$bars_api_job/$bars_api_file" --arg test "$bars_timed_test" \
    'if .Action == "pass" then
       if .Test == $test then .Elapsed = 1.01 elif (.Test | not) then .Elapsed = 60 else . end
     else . end'
  read_with "$bars_variant" bars --run 93003 --packages "$bars_api_package"
  if [[ $variant == slash-sibling ]]; then
    description="bars prints the captured messages sibling even though messages/<id> follows it"
  else
    description="bars prints the 1.01 s child but not its slower running parent"
  fi
  check "$description" \
    "$(is "$status:$(pick 'bars over time limits' "package=$bars_api_package" id test s):$(count_calls "go-test-events-$bars_carried_job")" \
      "1:$bars_api_job"$'\t'"$bars_timed_test"$'\t1.01:0')"
done
bars_variant="$work/bars-paused-sibling"
cp -R "$bars_api" "$bars_variant"
k_change "$bars_variant/artifacts/go-test-events-$bars_api_job/$bars_api_file" --arg test "$bars_messages" \
  'if .Action != "pass" then .
   elif (.Test | not) then .Elapsed = 60
   elif .Test == $test then .Action = "pause" | del(.Elapsed)
   elif (.Test | startswith($test + "/")) then
     ., (.Test = $test | .Action = "cont" | del(.Elapsed)), (.Test = $test | .Elapsed = 1.01)
   else . end'
read_with "$bars_variant" bars --run 93003 --packages "$bars_api_package"
check "bars still prints the prefix-sharing sibling when it was paused at the other test's start" \
  "$(is "$status:$(pick 'bars over time limits' "package=$bars_api_package" test s)" "1:$bars_messages"$'\t1.01')"

echo "case Bars4: listing an exception and accepting it are separate decisions"
bars_listed="$work/bars-listed.tsv"
bars_accepted="$work/bars-accepted.tsv"
bars_reason='the CI case exercises both paths'
bars_review=https://example.invalid/reviews/1
printf '%s\t%s\t1\t%s\n' "$bars_package" "$bars_test" "$bars_reason" > "$bars_listed"
read_with "$bars_leaf" bars --run "$run1" --packages "$bars_package" --listed "$bars_listed"
check "bars fails an exception listed below its measured time" \
  "$(is "$status:$(pick 'bars over time limits' "test=$bars_test" s listed_s verdict)" \
    $'1:1.01\t1\tlisted time below measured time')"
printf '%s\t%s\t1.01\t%s\n' "$bars_package" "$bars_test" "$bars_reason" > "$bars_listed"
read_with "$bars_leaf" bars --run "$run1" --packages "$bars_package" --listed "$bars_listed"
check "bars passes a sufficiently listed leaf for the reviewer without --accepted" \
  "$(is "$status:$(pick 'bars over time limits' "test=$bars_test" listed_s verdict reason)" \
    $'0:1.01\tlisted, for the reviewer\t'"$bars_reason")"
printf '%s\t\t%s\n' "$bars_package" "$bars_review" > "$bars_accepted"
read_with "$bars_leaf" bars --run "$run1" --packages "$bars_package" --listed "$bars_listed" --accepted "$bars_accepted"
check "bars fails a listed leaf not named in --accepted even when its package was accepted" \
  "$(is "$status:$(pick 'bars over time limits' "test=$bars_test" verdict)" '1:not accepted')"
printf '%s\t%s\t%s\n' "$bars_package" "$bars_test" "$bars_review" >> "$bars_accepted"
read_with "$bars_leaf" bars --run "$run1" --packages "$bars_package" --listed "$bars_listed" --accepted "$bars_accepted"
check "bars passes the listed and accepted leaf with the review link" \
  "$(is "$status:$(pick 'bars over time limits' "test=$bars_test" verdict review)" $'0:accepted\t'"$bars_review")"
printf '%s\t\t228.322\t%s\n' "$bars_package" "$bars_reason" >> "$bars_listed"
read_with "$bars_captured" bars --run "$run1" --packages "$bars_package" --listed "$bars_listed" --accepted "$bars_accepted"
check "bars passes the listed and accepted package named with an empty test column" \
  "$(is "$status:$(pick 'bars over time limits' test= verdict review)" $'0:accepted\t'"$bars_review")"

summary "go_cpu_record.py"
