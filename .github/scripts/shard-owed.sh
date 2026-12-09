#!/usr/bin/env bash
# The two checks that the shard plan spreads over the `shard (<entry>)` jobs of
# .github/workflows/ci.yaml and that no one of those jobs can make alone: the comparison of the
# full-lane shard targets' row ids, and the count of the arm64 shards' database skips. Each is a
# step of every shard job that owes it an item, under one rule: the step checks its own entry's
# items first, waiting a bounded time for the run's artifacts list to show them; it acts only once
# it sees every item the run owes; it never waits for another job; and it takes each other entry's
# item from the newest attempt in which that entry's job ran. So among the jobs that end success,
# the one whose upload the run lists last always acts, and neither check needs a job of its own on
# the verdict's path.
#
#   .github/scripts/shard-owed.sh rows
#   .github/scripts/shard-owed.sh skip-item
#   .github/scripts/shard-owed.sh skips
#
# Who runs it: each shard job of ci.yaml, after "Compare the daily test results with the cache"
# and before "Stop the cache reader", so the one Bazel invocation a step makes still reads the
# remote cache. `rows` runs at the step "Compare the full-lane shard targets' row ids" of every
# entry, after the step "Keep this entry's browser row lists" uploaded the entry's lists as
# browser-rows-<entry>-<attempt>. `skip-item` and `skips` have no step of ci.yaml yet: the skip
# counts stay browser-report's until INFRA-7839 moves them (Decision 38), to a step "Keep this
# entry's counted invocations" of each arm64 entry, before the upload of
# skip-count-<entry>-<attempt>, and a step "Count the database skips of the arm64 shards' Go
# tests" after it.
#
# It reads everything from the environment, never from an argument:
#   ENTRY               the job's plan entry, such as x86-64-3 or arm64-1;
#   RUNNER_TEMP         which holds the run's plan, shard-plan/shard-plan.json, each group's labels
#                       in the file its labels_file names
#                       (`tools/bazelci/cmd/bazel-shards/plan.go#writePlan`), and the job's own
#                       results, bazel-results/<configuration>-0000/ (bep.json, manifest.json,
#                       testlogs/);
#   RUN_OUTCOME         for `skips`: the outcome of the job's step "Run this entry's configuration
#                       groups";
#   GITHUB_EVENT_NAME   for `skips`: the run's event, passed to report-skips;
#   DISPATCH_MODE, REQUESTED_JOB
#                       for `skips` on workflow_dispatch: changes' normalized mode and job;
#   REPLACES_RUN        for `skips` with staged $RUNNER_TEMP/family/sources: the run whose plan
#                       is staged at $RUNNER_TEMP/replaced/shard-plan.json.
#   AUDIT               not empty: the step's one `bazel run` adds --config=audit, as the run's
#                       other Bazel invocations do;
#   REPLACES_RUN        for `rows`: on a replacement of a shard unit, the run it replaces (changes'
#                       replaces_run), and empty on every other run, a replacement of changes
#                       among them, whose plan is whole (below);
#   GH_TOKEN, GITHUB_REPOSITORY, GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT
#                       for the reads of the run, GITHUB_REF and GITHUB_SHA too for a replacement's
#                       family, and JOB_TIMEOUT_MINUTES for gh-read.sh's wait.
#
# The owed set. `rows`: each label //packages/dispatch:e2e_full_shard_<n> of a group of the plan's
# shard entries, with the entry that holds it. Its item is its two row lists,
# shard-<n>.selection.jsonl and shard-<n>.ran.jsonl (packages/dispatch/e2e/shard-reporter.ts),
# in its entry's artifact browser-rows-<entry>-<attempt>, wherever the upload's layout put them.
# `skips`: each arm64 entry of the plan's shard entries that holds a group of a configuration
# whose database_skips field in .github/ci/configurations.json is nonempty, as
# `tools/bazelci/cmd/bazel-shards/report.go#skipSuites` reads it. Its item is its artifact
# skip-count-<entry>-<attempt>. An entry that owes nothing, and an owed set that is empty (an
# ordinary pull request holds the full lane back), print one line that says so and exit 0, with
# no read of the run.
#
# `skip-item` copies, of the job's own results, the invocation <configuration>-0000 of each
# counted configuration ENTRY holds a group of, and nothing else, into $RUNNER_TEMP/skip-count/,
# which the upload after it keeps. An entry with no counted group copies nothing.
#
# Its own items first. `rows` and `skips` read this attempt's jobs, then the run's artifacts, each
# list every page, through `.github/scripts/gh-read.sh#gh_read`. The jobs are read first, so a job
# that ends without its item between the jobs read and the last artifacts read is read as still
# open. The run's artifacts list can lag a finished upload: in run 48046054569, job 147414116684
# finalized its upload browser-rows-request_dispatch-browser_x86-64-browser-full_1-1 at
# 11:46:42.48Z, the list its `rows` read by 11:46:43.77Z did not hold it, and the step failed a
# target that passed; a read of the list minutes later held it, created at 11:46:42Z. So where the
# list does not hold this job's own item of this attempt and that absence would fail the step (as
# below), the step reads the list again after each wait of own_waits, 2, 4, 8, 16 and 30 s, six
# reads over 60 s, a wide margin over that lag and far within the job's limit, and logs one line
# for each wait, naming the item, the wait and the read. It stops at the read that lists the item;
# where the last read does not, the absence fails the step as below, naming the reads and the
# wait. Where the absence would not fail the step, it reads the list once and does not wait. It
# waits for its own upload only, never for another job, and every later decision, the own
# download, a replacement's read of its family, each other entry's item and whether it acts, comes
# after the last read and takes this run's items from the list that read wrote. `rows` then
# downloads its own entry's artifact of this attempt, and needs it to hold both lists of each
# full-lane target ENTRY holds: it reads the upload and never the job's results, so an upload that
# leaves out one target's lists fails here, and this holds when one entry holds every full-lane
# target too. `skips` needs the run to list its own entry's artifact of this attempt. An own item
# that is absent or cannot be read fails the step, with an ::error:: line naming it, when the
# target that owes it passed (the label's testSummary in its group's bep.json says PASSED or FLAKY,
# a pass the cache served included) or, for `skips`, when RUN_OUTCOME is success. Otherwise a
# ::notice:: line names it and says that the target's own result decides, and the step goes on. So
# a job that ends success has uploaded every item it owes.
#
# The other items: the newest attempt, the rule of #7184's `rows` mode. An entry's item is its
# artifact of this attempt, which only this attempt's run of its job can make, or one of an earlier
# attempt created at or after the started_at that this attempt's jobs list gives the job
# `shard (<entry>)`, where that job has started (in_progress or completed). A job that a re-run of
# failed jobs carried keeps its earlier attempt's started_at in that list (run 42468236584: a leg
# at attempt 6 carries attempt 1's), so its earlier item counts; a job that ran again has a new
# one, so only its new item counts. Of several, the highest attempt and then the highest id; an
# expired artifact is none. `rows` downloads each other entry's item that the run lists, and a
# target is seen only where that item holds both its lists: a listed artifact without them leaves
# the target not seen. An owed entry whose job this attempt's jobs list does not hold is a failed
# read of the jobs, and fails the step naming it.
#
# When it acts. Only when it sees every owed item. Otherwise it names each item it did not see,
# with its job's status, compares or counts nothing, does not wait for them, and exits 0, but for
# an item whose job completed with the conclusion success, which fails the step, naming it: that
# job was carried from an earlier attempt and runs no own step in this one (S16 of #7184). An item
# whose job ended otherwise gets a notice that the job's own result decides the run. Each entry
# whose job ends success decided on a list that held its own item, so of those entries the one
# whose item the run lists last read a list that held every other one's, and acts. A list read once
# would not hold that: two entries whose uploads land within the lag can each read a list without
# the other's item, and neither acts.
#
# A replacement's rows. A replacement of one shard unit runs again the one entry its replaced
# merge_group run lost, and its plan holds that entry alone, so its own plan's owed set is a part.
# Its `rows` owes the replaced run's whole owed set instead, read from that run's own plan (Decision
# 36): it reads the replaced run's family with .github/scripts/ci-replacement-family.sh, which
# takes the replaced run and each other replacement of it at this head only once it has validated
# it, and downloads each one's shard-plan and browser-rows-* into a directory of that run's own.
# It reads the family only after the wait for its own item above, which it decides on this run's
# own plan: the full-lane targets it gives ENTRY and their results in this job's results. The
# replaced run's plan must be of this run's head, base and registry mode, and give ENTRY the
# full-lane targets this run's plan gives it, or the step fails. ENTRY's item is this job's own
# upload, as above. Each other owed entry's item is its newest complete source: of each run of the
# family, that run's newest attempt's browser-rows-<entry>-<a>, complete where it holds both lists
# of each of the entry's targets, and of those the one of the highest run id. An incomplete source
# is none, and an entry that no run holds complete stays not seen: the step names it, acts on
# none and exits 0, and the comparison never reruns a target it does not owe. Each replacement
# whose job ends success read its family after its own run listed its own item, so of those
# replacements the one whose upload this repository lists last read a family that held every
# other one's item, and acts. A family read before that wait would not hold that: the runs'
# artifacts lists lag a finished upload (above), so two replacements whose uploads land within the
# lag can each read a family without the other's item, and neither acts. Acting, it names the run,
# the artifact and the attempt each entry's lists came from.
#
# Acting, `rows` copies every owed target's two lists, as the run's artifacts hold them, into one
# directory, its own entry's from the copy its own check downloaded and the others' from their
# downloads, with cp -R, so a directory in a list's place reaches leg-rows.ts and is named there,
# and runs //packages/dispatch:e2e_leg_rows (packages/dispatch/e2e/tools/leg-rows.ts, over
# `packages/dispatch/e2e/leg-rows.ts#legRowFaults`) over it and shard-1 to shard-<n>. Two entries
# that act at once judge the same lists. `skips` checks that each owed entry's item, its own copy
# in $RUNNER_TEMP/skip-count and each download, holds the invocation <configuration>-0000 of each
# counted configuration the plan gives that entry a group of, and fails naming the entry, the item
# and the invocation it lacks. It then places each item in <dir>/bazel-results-shard-<entry>-<a>/,
# <a> being the attempt of the origin in its invocations' manifest.json, and runs bazel-shards'
# report-skips over that directory, the command browser-report ran, so the count fails where it
# failed there, with the same names. A listed item that cannot be downloaded or read fails the
# step, naming it. After its one `bazel run` the step collects that invocation, rows-0000 or
# skips-0000, into the job's own results with .github/actions/setup-bazel/collect-invocation.sh.
# Its status is the bazel run's, and a failed collect fails it too. A step that does not act runs
# no Bazel and collects nothing.
#
# Each list read is one `gh api --paginate`, each attempt bounded by `timeout 30`, as #7184's reads
# of the same routes were: at thirty jobs to a page, the five pages of the 122 jobs of run
# 46179591750 answered in 19 s together. Each download is the artifact's zip by its id, each
# attempt bounded by `timeout 120`, unzipped into a directory of its own; the size of a
# skip-count item is not measured yet.
#
# Run from anywhere: .github/scripts/shard-owed.sh rows|skip-item|skips
# Its tests are .github/scripts/shard-owed.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
# The root of the checkout: `bazel run` and collect-invocation.sh run there, and report-skips reads
# its --configurations from there.
cd "$script_dir/../.."
# No OIDC request variable in this step's Bazel command's build events (setup-bazel's Go SDK step,
# .github/ci-notes/ci.md#the-remote-cache-each-bazel-job-reads); its reads take GH_TOKEN alone.
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL

full_lane_label='^//packages/dispatch:e2e_full_shard_([1-9][0-9]*)$'
# The waits before each read of the run's artifacts after the first, while that list does not hold
# this job's own item and its absence would fail the step (the header's "Its own items first").
own_waits=(2 4 8 16 30)

usage() {
  echo "::error::shard-owed.sh takes one mode: .github/scripts/shard-owed.sh rows, which compares" \
    "the full-lane shard targets' row ids, .github/scripts/shard-owed.sh skip-item, which keeps" \
    "this entry's counted invocations for its upload, or .github/scripts/shard-owed.sh skips," \
    "which counts the arm64 shards' database skips. It was given: $*"
  exit 1
}
[ "$#" -eq 1 ] || usage "$@"
case $1 in
  rows | skip-item | skips) mode=$1 ;;
  *) usage "$@" ;;
esac

# need <variable>...: refuses, naming the first that is empty or unset.
need() {
  local name
  for name in "$@"; do
    if [ -z "${!name:-}" ]; then
      echo "::error::shard-owed.sh $mode needs $name in its environment"
      exit 1
    fi
  done
}
need ENTRY RUNNER_TEMP
if [ "$mode" != skip-item ]; then
  need GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID GITHUB_RUN_ATTEMPT
  if ! [[ $GITHUB_RUN_ATTEMPT =~ ^[1-9][0-9]*$ ]]; then
    echo "::error::GITHUB_RUN_ATTEMPT is '$GITHUB_RUN_ATTEMPT', not a run attempt"
    exit 1
  fi
  attempt=$GITHUB_RUN_ATTEMPT
fi
if [ "$mode" = skips ]; then
  need RUN_OUTCOME GITHUB_EVENT_NAME
fi

# Row comparisons do not read skip metadata. Both skip modes use the same declared members,
# and a failed or empty read is missing input, never a run that owes no skip count.
if [ "$mode" != rows ]; then
  configurations=.github/ci/configurations.json
  if ! counted=$(jq -er '.configurations[] | select((.database_skips // "") != "") | .name' "$configurations") ||
    [ -z "$counted" ]; then
    echo "::error::shard-owed.sh cannot read a nonempty counted-configuration set from $configurations"
    exit 1
  fi
  mapfile -t counted_configurations <<<"$counted"
fi

is_counted() {
  local configuration
  for configuration in "${counted_configurations[@]}"; do
    [ "$1" != "$configuration" ] || return 0
  done
  return 1
}

plan="$RUNNER_TEMP/shard-plan/shard-plan.json"
# read_groups <plan>: sets groups, one line per group of the plan's shard entries: its entry,
# architecture, configuration and labels file.
read_groups() {
  if ! groups=$(jq -r '.shard[] | .entry as $entry | .architecture as $architecture
      | .groups[] | [$entry, $architecture, .configuration, .labels_file] | @tsv' "$1"); then
    echo "::error::shard-owed.sh cannot read the shard plan $1"
    exit 1
  fi
}
read_groups "$plan"

if [ "$mode" = skip-item ]; then
  out="$RUNNER_TEMP/skip-count"
  mkdir -p "$out"
  kept=0
  while IFS=$'\t' read -r entry _ configuration _; do
    if [ "$entry" != "$ENTRY" ] || ! is_counted "$configuration"; then
      continue
    fi
    invocation="$RUNNER_TEMP/bazel-results/$configuration-0000"
    if [ -d "$invocation" ]; then
      cp -R "$invocation" "$out/"
      echo "kept $configuration-0000 of shard ($ENTRY)'s results in $out, for its upload"
      kept=$((kept + 1))
    else
      echo "::notice::shard ($ENTRY) holds a group of $configuration, and its results hold no" \
        "$configuration-0000 to keep, so its upload lacks it and the skip count names it"
    fi
  done <<<"$groups"
  if [ "$kept" -eq 0 ]; then
    echo "shard ($ENTRY) keeps no invocation for the skip count: it holds no group of a counted" \
      "configuration (${counted_configurations[*]}) whose invocation its results hold"
  fi
  exit 0
fi

# owe <plan>: the owed set of the plan whose groups read_groups read, in its order: owed_entries,
# each entry that owes an item; for `rows`, targets_of[<entry>], the numbers n of its full-lane
# targets, with target_configuration[<n>], the configuration of the group that holds it; for
# `skips`, configurations_of[<entry>], its counted configurations.
declare -a owed_entries
declare -A targets_of target_configuration configurations_of
owe() {
  owed_entries=()
  targets_of=() target_configuration=() configurations_of=()
  local entry architecture configuration labels_file labels label
  while IFS=$'\t' read -r entry architecture configuration labels_file; do
    [ -n "$entry" ] || continue
    if [ "$mode" = rows ]; then
      labels="$(dirname "$1")/$labels_file"
      if [ ! -f "$labels" ]; then
        echo "::error::the shard plan $1 gives shard ($entry) a group of $configuration whose" \
          "labels are in $labels, and there is no such file"
        exit 1
      fi
      while IFS= read -r label; do
        if [[ $label =~ $full_lane_label ]]; then
          [ -n "${targets_of[$entry]:-}" ] || owed_entries+=("$entry")
          targets_of[$entry]+="${targets_of[$entry]:+ }${BASH_REMATCH[1]}"
          target_configuration[${BASH_REMATCH[1]}]=$configuration
        fi
      done < "$labels"
    elif [ "$architecture" = arm64 ] && is_counted "$configuration"; then
      [ -n "${configurations_of[$entry]:-}" ] || owed_entries+=("$entry")
      configurations_of[$entry]+="${configurations_of[$entry]:+ }$configuration"
    fi
  done <<<"$groups"
}
owe "$plan"

if [ "${#owed_entries[@]}" -eq 0 ]; then
  if [ "$mode" = rows ]; then
    echo "no shard entry of the run's plan holds a full-lane shard target" \
      "(//packages/dispatch:e2e_full_shard_<n>), so no row lists are owed and none are compared:" \
      "this run holds the full lane back"
  else
    echo "no arm64 shard entry of the run's plan holds a group of a counted configuration" \
      "(${counted_configurations[*]}), so no skip count is owed and none is made: this run holds" \
      "those suites back"
  fi
  exit 0
fi
owes=false
for entry in "${owed_entries[@]}"; do
  [ "$entry" != "$ENTRY" ] || owes=true
done
if [ "$owes" != true ]; then
  if [ "$mode" = rows ]; then
    echo "shard ($ENTRY) holds no full-lane shard target, so it owes no row lists and compares" \
      "none: each entry that holds one compares them"
  else
    echo "shard ($ENTRY) holds no group of a counted configuration" \
      "(${counted_configurations[*]}), so it owes no skip count item and counts nothing: each" \
      "arm64 entry that holds one counts them"
  fi
  exit 0
fi
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

# A replacement of a shard unit owes the replaced run's whole owed set (the header's "A
# replacement's rows"): its family's runs, each validated and downloaded apart into $family, and
# that run's plan, which read_family reads only once this run lists its own item.
family=''
if [ "$mode" = rows ] && [ -n "${REPLACES_RUN:-}" ]; then
  need GITHUB_REF GITHUB_SHA
  family="$scratch/family"
fi

if [ "$mode" = rows ]; then
  prefix=browser-rows
else
  prefix='skip-count'
fi

# read_list <what> <route> <filter> <name>: every page of the route, each through the filter,
# into $scratch/<name>.json as one array. A list GitHub refused at every attempt fails the step.
read_list() {
  if ! gh_read timeout 30 gh api --paginate "$2" --jq "$3" > "$scratch/$4.jsonl"; then
    echo "::error::GitHub refused $1 (GET $2) at every attempt gh-read.sh made: a failed read" \
      "of the run, not a failed row or count"
    exit 1
  fi
  jq -s . "$scratch/$4.jsonl" > "$scratch/$4.json"
}
# A replacement's other entries are its family's, whose jobs are no job of this run.
[ -n "$family" ] || read_list "this attempt's jobs" \
  "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/attempts/$attempt/jobs?per_page=30" \
  '.jobs[] | {name, status, conclusion, started_at}' jobs
# read_artifacts: the run's artifacts list, into $scratch/artifacts.json, which choose reads.
read_artifacts() {
  read_list "the run's artifacts" \
    "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/artifacts?per_page=100" \
    '.artifacts[] | {id, name, created_at, expired}' artifacts
}
read_artifacts

# choose <entry> <job JSON|null>: the entry's item, as the artifact's JSON with its attempt
# added, or nothing: its artifact of this attempt, or, given its job, one of an earlier attempt
# that the header's rule takes.
choose() {
  jq -c --arg prefix "$prefix-$1-" --argjson attempt "$attempt" --argjson job "$2" '
    [.[] | select(.expired == false and (.name | startswith($prefix)))
      | (.name | ltrimstr($prefix)) as $a | select($a | test("^[0-9]+$"))
      | .attempt = ($a | tonumber)
      | select(.attempt == $attempt or (.attempt < $attempt and $job != null
          and ($job.status == "in_progress" or $job.status == "completed")
          and $job.started_at != null and .created_at >= $job.started_at))]
    | max_by([.attempt, .id]) // empty' "$scratch/artifacts.json"
}

# download <artifact JSON> <directory>: the artifact's zip by its id, unzipped into the
# directory, which is its own. Where it cannot, it sets download_failure and fails.
download() {
  local name id zip
  name=$(jq -r .name <<<"$1")
  id=$(jq -r .id <<<"$1")
  zip="$scratch/zips/$id.zip"
  mkdir -p "$scratch/zips"
  if ! gh_read_to "$zip" timeout 120 gh api "repos/$GITHUB_REPOSITORY/actions/artifacts/$id/zip"; then
    download_failure="GitHub refused the download of $name (id $id) at every attempt gh-read.sh made"
    return 1
  fi
  mkdir -p "$2"
  if ! unzip -q "$zip" -d "$2"; then
    download_failure="$name (id $id) downloaded as nothing unzip can read"
    return 1
  fi
  echo "downloaded $name (id $id) into a directory of its own: $(find "$2" -type f | wc -l) files"
}

# lists_in <directory> <n>: whether the directory holds both row lists of target n, once each,
# file or not: it sets selection_path[<n>] and ran_path[<n>], or list_fault to what keeps them.
declare -A selection_path=() ran_path=()
lists_in() {
  local name found count
  local -a paths=()
  list_fault=''
  for name in "shard-$2.selection.jsonl" "shard-$2.ran.jsonl"; do
    found=$(find "$1" -name "$name")
    count=$(grep -c . <<<"$found" || true)
    if [ "$count" -eq 1 ]; then
      paths+=("$found")
    elif [ "$count" -eq 0 ]; then
      list_fault+="${list_fault:+, }no $name"
    else
      list_fault+="${list_fault:+, }$count paths named $name"
    fi
  done
  [ -z "$list_fault" ] || return 1
  selection_path[$2]=${paths[0]}
  ran_path[$2]=${paths[1]}
}

# target_status <n>: the testSummary overallStatus of target n in its group's bep.json, or
# nothing where that file holds none.
target_status() {
  local bep="$RUNNER_TEMP/bazel-results/${target_configuration[$1]}-0000/bep.json"
  [ -f "$bep" ] || return 0
  jq -r --arg label "//packages/dispatch:e2e_full_shard_$1" \
    'select(.id.testSummary.label == $label) | .testSummary.overallStatus // empty' "$bep" \
    2> /dev/null | tail -n 1 || true
}

# target_passed <status>: whether a target's testSummary overallStatus is a pass, PASSED or FLAKY.
target_passed() {
  case $1 in
    PASSED | FLAKY) return 0 ;;
  esac
  return 1
}

# newest_complete <entry>: in a replacement's family, the entry's newest complete source: of each
# run ci-replacement-family.sh took, the highest run id first, its newest attempt's
# browser-rows-<entry>-<a>, complete where it holds both lists of each of the entry's targets. The
# first complete one sets provenance[<entry>] and each target's lists. Where no run holds it
# complete, each target is not seen, naming what each run holds, and it fails.
declare -A provenance=()
newest_complete() {
  local entry=$1 id dir candidate a newest fault n
  local -a numbers_of=() held=()
  read -ra numbers_of <<<"${targets_of[$entry]}"
  while IFS='=' read -r id dir; do
    newest=''
    for candidate in "$dir/$prefix-$entry-"*; do
      a=${candidate#"$dir/$prefix-$entry-"}
      [ -d "$candidate" ] && [[ $a =~ ^[1-9][0-9]*$ ]] || continue
      [ -z "$newest" ] || [ "$a" -gt "$newest" ] || continue
      newest=$a
    done
    if [ -z "$newest" ]; then
      held+=("run $id lists no $prefix-$entry-<attempt>")
      continue
    fi
    fault=''
    for n in "${numbers_of[@]}"; do
      lists_in "$dir/$prefix-$entry-$newest" "$n" || fault+="${fault:+, }$list_fault"
    done
    if [ -n "$fault" ]; then
      held+=("run $id's $prefix-$entry-$newest holds $fault")
      continue
    fi
    provenance[$entry]="run $id's $prefix-$entry-$newest (attempt $newest)"
    return 0
  done < <(sort -t= -k1,1nr "$family/sources")
  for n in "${numbers_of[@]}"; do
    unseen+=("$entry the row lists of //packages/dispatch:e2e_full_shard_$n (no run of the family holds them complete: $(printf '%s; ' "${held[@]}" | sed 's/; $//'))")
  done
  return 1
}

# own_absence_fails: whether the absence of this job's own item fails the step: in `rows`, one of
# ENTRY's full-lane targets passed (PASSED or FLAKY in its results); in `skips`, RUN_OUTCOME is
# success.
own_absence_fails() {
  local n
  if [ "$mode" = skips ]; then
    [ "$RUN_OUTCOME" = success ]
    return
  fi
  for n in ${targets_of[$ENTRY]}; do
    if target_passed "$(target_status "$n")"; then
      return 0
    fi
  done
  return 1
}

# wait_for_own_item: sets own_item to this job's own item of this attempt in the run's artifacts
# list, or to nothing, with own_absent saying why; where the list does not hold it and its absence
# fails the step, it reads the list again after each of own_waits, until the list holds it.
wait_for_own_item() {
  local reads=1 waited=0 seconds
  own_item=$(choose "$ENTRY" null)
  own_absent="the run lists no $own_name"
  if [ -n "$own_item" ] || ! own_absence_fails; then
    return 0
  fi
  for seconds in "${own_waits[@]}"; do
    reads=$((reads + 1))
    echo "the run does not list $own_name yet; reading the run's artifacts again in $seconds s" \
      "(read $reads of $((${#own_waits[@]} + 1)))"
    sleep "$seconds"
    waited=$((waited + seconds))
    read_artifacts
    own_item=$(choose "$ENTRY" null)
    own_absent="the run lists no $own_name after $reads reads over $waited s"
    [ -z "$own_item" ] || break
  done
}

# read_family: a replacement's family and the replaced run's plan, whose owed set it takes for
# this step's (the header's "A replacement's rows"); fails where the family read fails, or where
# that plan is not of this run's head, base and registry mode or gives ENTRY other targets.
read_family() {
  if ! "$script_dir/ci-replacement-family.sh" "$family" "$plan" '^(shard-plan|browser-rows-.+)$'; then
    echo "::error::the read of the family of run $REPLACES_RUN, which this run replaces, failed," \
      "so this step has no owed set to compare"
    exit 1
  fi
  local replaced_plan="$family/$REPLACES_RUN/shard-plan/shard-plan.json"
  if ! jq -e --slurpfile own "$plan" '.head == $own[0].head and .ci_base_sha == $own[0].ci_base_sha
      and .registry_mode == $own[0].registry_mode' "$replaced_plan" > /dev/null 2>&1; then
    echo "::error::run $REPLACES_RUN, which this run replaces, holds no shard plan of this run's" \
      "head, base and registry mode ($replaced_plan), so this step has no owed set to compare"
    exit 1
  fi
  local own_targets=${targets_of[$ENTRY]}
  read_groups "$replaced_plan"
  owe "$replaced_plan"
  if [ "${targets_of[$ENTRY]:-}" != "$own_targets" ]; then
    echo "::error::this run's plan gives shard ($ENTRY) the full-lane targets $own_targets, and" \
      "run $REPLACES_RUN's plan gives it ${targets_of[$ENTRY]:-none}: this run replays no entry of" \
      "that plan"
    exit 1
  fi
  echo "the owed set is run $REPLACES_RUN's: its plan's ${#owed_entries[@]} entries that hold a" \
    "full-lane shard target, of which this run replays shard ($ENTRY)"
}

# Its own items. own_failed counts those whose absence fails the step; unseen holds one line per
# owed item not seen, `<entry> <what>`. A replacement reads its family only once the wait is over,
# deciding the wait on this run's own plan: ENTRY's targets, which the replaced plan must give it
# too, and their results in this job's results.
own_name="$prefix-$ENTRY-$attempt"
wait_for_own_item
[ -z "$family" ] || read_family
own_failed=0
unseen=()
if [ "$mode" = rows ]; then
  own_dir=''
  if [ -z "$own_item" ]; then
    why=$own_absent
  else
    own_dir="$scratch/items/$own_name"
    if ! download "$own_item" "$own_dir"; then
      why=$download_failure
      own_dir=''
    fi
  fi
  read -ra own_numbers <<<"${targets_of[$ENTRY]}"
  for n in "${own_numbers[@]}"; do
    label="//packages/dispatch:e2e_full_shard_$n"
    if [ -n "$own_dir" ]; then
      if lists_in "$own_dir" "$n"; then
        echo "$label: its two row lists are in this job's upload, $own_name"
        continue
      fi
      why="$own_name holds $list_fault"
    fi
    status=$(target_status "$n")
    unseen+=("$ENTRY the row lists of $label (this job, whose target's result is ${status:-not in its results})")
    if target_passed "$status"; then
      echo "::error::$label passed ($status in this job's results), and its row lists" \
        "shard-$n.selection.jsonl and shard-$n.ran.jsonl cannot be read from this job's upload:" \
        "$why. A target that passes owes them to the comparison of the full-lane shard targets'" \
        "row ids"
      own_failed=$((own_failed + 1))
    else
      echo "::notice::the row lists of $label cannot be read from this job's upload ($why)," \
        "and the target did not pass (${status:-no result in the BEP}): its own" \
        "result decides the run, so this step does not fail for it"
    fi
  done
elif [ -n "$own_item" ]; then
  echo "shard ($ENTRY): the run lists its skip count item, $own_name"
else
  unseen+=("$ENTRY the skip count item $own_name (this job; its run's outcome $RUN_OUTCOME)")
  if own_absence_fails; then
    echo "::error::shard ($ENTRY) ran its configuration groups with the outcome success, and" \
      "$own_absent: $own_name is the item of its counted invocations it owes to the count of the" \
      "arm64 shards' database skips"
    own_failed=1
  else
    echo "::notice::the run lists no $own_name, and shard ($ENTRY) ran its configuration groups" \
      "with the outcome $RUN_OUTCOME: its own result decides the run, so this step does not fail" \
      "for it"
  fi
fi
[ "$own_failed" -eq 0 ] || exit 1

# Every owed entry's job must be in the read; then select each other entry's item. A
# replacement's other entries are no job of this run, and each takes its newest complete source.
declare -A job_of=() item_of=() item_dir=()
absent=0
for entry in "${owed_entries[@]}"; do
  [ -z "$family" ] || continue
  job_of[$entry]=$(jq -c --arg name "shard ($entry)" 'map(select(.name == $name)) | first // empty' \
    "$scratch/jobs.json")
  if [ -z "${job_of[$entry]}" ]; then
    echo "::error::shard ($entry) owes an item by the run's plan, and this attempt's jobs list" \
      "holds no job of that name: a failed read of the jobs, so this step decides nothing"
    absent=$((absent + 1))
  fi
done
[ "$absent" -eq 0 ] || exit 1
for entry in "${owed_entries[@]}"; do
  [ "$entry" != "$ENTRY" ] || continue
  if [ -n "$family" ]; then
    newest_complete "$entry" || true
    continue
  fi
  item_of[$entry]=$(choose "$entry" "${job_of[$entry]}")
  if [ -z "${item_of[$entry]}" ]; then
    if [ "$mode" = rows ]; then
      read -ra entry_numbers <<<"${targets_of[$entry]}"
      for n in "${entry_numbers[@]}"; do
        unseen+=("$entry the row lists of //packages/dispatch:e2e_full_shard_$n (the run lists no $prefix-$entry-<attempt> this step takes)")
      done
    else
      unseen+=("$entry the skip count item $prefix-$entry-<attempt>")
    fi
    continue
  fi
  [ "$mode" = rows ] || continue
  name=$(jq -r .name <<<"${item_of[$entry]}")
  item_dir[$entry]="$scratch/items/$name"
  if ! download "${item_of[$entry]}" "${item_dir[$entry]}"; then
    echo "::error::$download_failure: shard ($entry)'s item, which this step cannot read"
    exit 1
  fi
  read -ra entry_numbers <<<"${targets_of[$entry]}"
  for n in "${entry_numbers[@]}"; do
    lists_in "${item_dir[$entry]}" "$n" ||
      unseen+=("$entry the row lists of //packages/dispatch:e2e_full_shard_$n ($name holds $list_fault)")
  done
done

if [ "${#unseen[@]}" -gt 0 ]; then
  carried=0
  waits=()
  for line in "${unseen[@]}"; do
    entry=${line%% *}
    what=${line#* }
    if [ "$entry" = "$ENTRY" ] || [ -n "$family" ]; then
      waits+=("$what")
      continue
    fi
    status=$(jq -r .status <<<"${job_of[$entry]}")
    conclusion=$(jq -r '.conclusion // "none"' <<<"${job_of[$entry]}")
    started=$(jq -r '.started_at // "unknown"' <<<"${job_of[$entry]}")
    expected="$prefix-$entry-$attempt"
    [ "$attempt" -eq 1 ] || expected+=", or an earlier attempt's created at or after $started"
    if [ "$status" != completed ]; then
      waits+=("$what, from shard ($entry), $status")
    elif [ "$conclusion" = success ]; then
      echo "::error::shard ($entry) completed with the conclusion success without $what" \
        "(expected $expected): a job that a re-run carried from an earlier attempt runs no own" \
        "step in this one, so this step fails for it"
      carried=$((carried + 1))
    else
      echo "::notice::shard ($entry) ended with the conclusion $conclusion without $what" \
        "(expected $expected): its own result decides the run, so this step does not fail for it"
    fi
  done
  if [ "${#waits[@]}" -gt 0 ]; then
    joined=$(printf '%s; ' "${waits[@]}")
    echo "::notice::this step does not see every owed item, so it acts on none and does not" \
      "wait for them: the step of the entry, or the replacement, whose upload is listed last acts." \
      "Not seen: ${joined%; }"
  fi
  [ "$carried" -eq 0 ] || exit 1
  exit 0
fi

audit=()
[ -z "${AUDIT:-}" ] || audit=(--config=audit)

# finish <invocation> <the bazel run's status>: collects the step's invocation into the job's own
# results, and exits with the bazel run's status, or with the collect's where only that failed.
finish() {
  local collected=0
  CACHE_JOB="shard-$ENTRY" CACHE_INVOCATION=$1 bash .github/actions/setup-bazel/collect-invocation.sh ||
    collected=$?
  if [ "$collected" -ne 0 ]; then
    echo "::error::the collect of this step's Bazel invocation, $1, into shard ($ENTRY)'s" \
      "results failed (exit $collected)"
  fi
  [ "$2" -eq 0 ] || exit "$2"
  exit "$collected"
}

if [ "$mode" = rows ]; then
  item_of[$ENTRY]=$own_item
  # Every owed target's number, in numeric order.
  numbers=()
  for entry in "${owed_entries[@]}"; do
    read -ra entry_numbers <<<"${targets_of[$entry]}"
    numbers+=("${entry_numbers[@]}")
  done
  mapfile -t numbers < <(printf '%s\n' "${numbers[@]}" | sort -n)
  lists="$scratch/lists"
  mkdir "$lists"
  for entry in "${owed_entries[@]}"; do
    if [ -n "${provenance[$entry]:-}" ]; then
      item_label=${provenance[$entry]}
    else
      item_label=$(jq -r '"\(.name) (id \(.id), attempt \(.attempt))"' <<<"${item_of[$entry]}")
      [ -z "$family" ] || item_label="this run's $item_label"
    fi
    echo "shard ($entry): $item_label, for e2e_full_shard_${targets_of[$entry]// /, e2e_full_shard_}"
  done
  legs=()
  for n in "${numbers[@]}"; do
    cp -R "${selection_path[$n]}" "$lists/shard-$n.selection.jsonl"
    cp -R "${ran_path[$n]}" "$lists/shard-$n.ran.jsonl"
    legs+=("shard-$n")
  done
  status=0
  bazel run --config=ci "${audit[@]}" //packages/dispatch:e2e_leg_rows -- "$lists" "${legs[@]}" ||
    status=$?
  finish rows-0000 "$status"
fi

# skips: each item, its own entry's from the job's own copy, must hold each owed invocation.
item_dir[$ENTRY]="$RUNNER_TEMP/skip-count"
declare -A item_name=([$ENTRY]="$own_name (this job's $RUNNER_TEMP/skip-count)")
for entry in "${owed_entries[@]}"; do
  [ "$entry" != "$ENTRY" ] || continue
  item_name[$entry]=$(jq -r .name <<<"${item_of[$entry]}")
  item_dir[$entry]="$scratch/items/${item_name[$entry]}"
  if ! download "${item_of[$entry]}" "${item_dir[$entry]}"; then
    echo "::error::$download_failure: shard ($entry)'s item, which this step cannot read"
    exit 1
  fi
done
lacking=0
for entry in "${owed_entries[@]}"; do
  for configuration in ${configurations_of[$entry]}; do
    if [ ! -d "${item_dir[$entry]}/$configuration-0000" ]; then
      echo "::error::shard ($entry)'s item ${item_name[$entry]} lacks the invocation" \
        "$configuration-0000 of the group of $configuration that the run's plan gives that entry," \
        "so the count cannot read that group"
      lacking=$((lacking + 1))
    fi
  done
done
[ "$lacking" -eq 0 ] || exit 1

# origin_attempt <directory> <item>: sets item_attempt to the attempt every invocation's origin
# in the item names, or fails naming the item.
origin_attempt() {
  local manifest found
  item_attempt=''
  for manifest in "$1"/*/manifest.json; do
    [ -f "$manifest" ] || continue
    found=$(jq -r '.origin.attempt' "$manifest" 2> /dev/null) || found=''
    if ! [[ $found =~ ^[1-9][0-9]*$ ]]; then
      echo "::error::$2: ${manifest#"$1"/} names no attempt in its origin, so where the count" \
        "reads it from cannot be told"
      return 1
    fi
    if [ -n "$item_attempt" ] && [ "$found" != "$item_attempt" ]; then
      echo "::error::$2: its invocations' origins name attempt $item_attempt and attempt $found"
      return 1
    fi
    item_attempt=$found
  done
  if [ -z "$item_attempt" ]; then
    echo "::error::$2 holds no invocation's manifest.json, so its attempt cannot be read"
    return 1
  fi
}
results="$scratch/results"
mkdir "$results"
for entry in "${owed_entries[@]}"; do
  origin_attempt "${item_dir[$entry]}" "${item_name[$entry]}" || exit 1
  placed="bazel-results-shard-$entry-$item_attempt"
  mkdir "$results/$placed"
  cp -R "${item_dir[$entry]}/." "$results/$placed/"
  echo "shard ($entry): ${item_name[$entry]}, placed as $placed"
done
# Match the native report step: a staged sources file carries the replaced plan and run, and
# each line is one source. Dispatch context belongs only to a workflow_dispatch.
report_family=()
if [ -f "$RUNNER_TEMP/family/sources" ]; then
  report_family=(--replaces-plan "$RUNNER_TEMP/replaced/shard-plan.json" --replaces-run "$REPLACES_RUN")
  while read -r run; do report_family+=(--source "$run"); done < "$RUNNER_TEMP/family/sources"
fi
report_mode=()
if [ "$GITHUB_EVENT_NAME" = workflow_dispatch ]; then
  [ -z "${DISPATCH_MODE:-}" ] || report_mode+=(--dispatch-mode "$DISPATCH_MODE")
  [ -z "${REQUESTED_JOB:-}" ] || report_mode+=(--requested-job "$REQUESTED_JOB")
fi
status=0
bazel run --config=ci "${audit[@]}" //tools/bazelci/cmd/bazel-shards -- report-skips \
  --plan "$plan" --configurations "$configurations" --workflow .github/workflows/ci.yaml \
  --results "$results" --event-name "$GITHUB_EVENT_NAME" "${report_family[@]}" "${report_mode[@]}" ||
  status=$?
finish skips-0000 "$status"
