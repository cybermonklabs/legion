#!/usr/bin/env bash
# Tests for `ci-ok-merge-group.sh`, which the ci-ok-merge-group job of ci.yaml runs: the verdict of a
# merge group, which needs no job, waits in place for each job it judges, and judges them by one
# rule. The file starts with the inventory of what it judges, the declared set, written before the
# script:
#
# - I1, over the repository's own .github/workflows: the declared set names, at the top level,
#   every job of ci.yaml but those CI_OK_EXEMPT names, `changes` among them, and that is exactly
#   the needs: of the ci-ok job; under each caller it judges, every job of the file that caller
#   calls, each with the names GitHub lists its legs under and as many legs as its matrix makes
#   (read here with yq); no job of a caller CI_OK_EXEMPT names, though another caller of the same
#   file keeps it; and neither verdict job, ci-ok or ci-ok-merge-group.
# - I2, over GitHub's own listings of past runs (testdata/ci-ok-merge-group, whose README.md gives
#   each file's capture command), each read with the workflow files of its run's own head, never
#   with today's: every job a listing holds, but the exempt ones and the verdict, is exactly one
#   entry of the declared set, by the name of a leg or a name of the whole job; and in a listing of
#   a run that listed every job its head declares, each job of ci.yaml the set holds, and every
#   entry under a caller that ran (one the run does not list under its own name as skipped), is
#   listed, a matrix job with each of its legs or once as a whole, a job listed as skipped, such as
#   one a failed need skipped, as much as any other. The raw listing of run 47251097814, whose
#   group the queue removed before its jobs ended, lacks exactly one job its head declares,
#   dispatch-browser / merge.
#
# The declared set is what `ci-ok-merge-group.sh judged <workflows dir>` prints. It reads
# <dir>/ci.yaml and each file a job of it calls (`uses: ./.github/workflows/<f>`, read as
# <dir>/<f>), as the repository's .github/workflows and each testdata/ci-ok-merge-group/
# workflows-<head sha>/ hold them; the latter are cut to the fields the set reads, and a field a
# job lacks is there as null, which reads as no field. It prints one JSON array, one object per
# job of ci.yaml that the verdict judges (every job but those `.env.CI_OK_EXEMPT` names, read from
# the file), in the file's order. A job that runs steps is
#
#   {"id": "<job id>", "legs": ["<name>", ...], "whole": ["<name>", ...]}
#
# legs: the names GitHub lists the job under, one per leg: its `name:`, or its id when it has none;
# for a matrix job (a mapping of lists of plain values), one name per combination of the values,
# `<id> (<value>, ...)` when it has no `name:`, else its `name:` with each `${{ matrix.<key> }}`
# read as that leg's value. whole: for a matrix job, the names GitHub lists the job under once when
# it ended before its legs were made, its id and its `name:` text with the `${{ … }}` unevaluated;
# [] for a job with no matrix. A job that calls a file is
#
#   {"id": "<job id>", "whole": ["<name>"], "calls": "<f>", "jobs": [<object of the first shape>, ...]}
#
# whole: the name GitHub lists the caller under once when it skipped the whole call, its `name:` or
# its id; calls: the file it calls; jobs: one object for each job of that file, in the file's order,
# each name in it prefixed with `<the caller's name> / `. A caller has no legs of its own. A job is
# listed when every name of its legs is listed or any name of its whole is; a caller when its whole
# is or each of its jobs is. So dispatch-browser's jobs hold {"id": "shard", "legs":
# ["dispatch-browser / shard (1)", ..., "dispatch-browser / shard (6)"], "whole":
# ["dispatch-browser / shard"]}, and at the head of run 47369406079 envoy-e2e-local's jobs hold
# envoy-refill-legs with the whole names "envoy-e2e-local / envoy-refill-legs" and
# "envoy-e2e-local / envoy-refill (${{ matrix.scenario }})", the name GitHub listed it under as job
# 145177488114.
#
# It needs jq and mikefarah's yq v4.
#
# Run from anywhere: .github/scripts/ci-ok-merge-group.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

data=$script_dir/testdata/ci-ok-merge-group

# The jq every check below starts from.
# listed_as: the names a job of ci.yaml is listed under, read for a job the verdict does not judge:
# its id, its `name:`, and for a `name:` that is an expression each name it can evaluate to and the
# expression's own text, which GitHub lists a skipped job under (run 47317346894's private-names).
# exempt: those names of every job CI_OK_EXEMPT names and of both verdict jobs, and the name of each
# of them that calls a file, whose jobs GitHub lists under it.
# legs and whole: the names GitHub lists a job under, as this file reads its matrix (the header's
# shapes); a matrix whose legs it cannot name is an error naming the job.
# entries: every entry of a declared set, each job a caller calls included, with that caller;
# entry_name: how a check names one.
read -r -d '' lib <<'JQ' || true
def listed_as($id; $job):
  ($job.name // null) as $n
  | [$id]
    + if $n == null then []
      elif ($n | test("\\$\\{\\{")) then
        [$n | scan("'([^']*)'") | .[0]] + [($n | sub("^\\$\\{\\{\\s*"; "") | sub("\\s*\\}\\}$"; "")), $n]
      else [$n] end;
def exempt:
  .jobs as $jobs
  | [((.env.CI_OK_EXEMPT // "[]") | fromjson) + ["ci-ok", "ci-ok-merge-group"] | unique | .[]
     | select(. as $j | $jobs | has($j))] as $ids
  | {names: ([$ids[] | listed_as(.; $jobs[.])[]] | unique),
     callers: [$ids[] | select(($jobs[.].uses // null) != null) | ($jobs[.].name // .)]};
def is_exempt($x): . as $n | any($x.names[]; . == $n) or any($x.callers[]; . as $c | $n | startswith($c + " / "));
def legs($p; $id; $job):
  ($job.strategy.matrix // null) as $m | ($job.name // null) as $n
  | if $m == null then [$p + ($n // $id)]
    elif ($m | type) == "object" and ($m | length) > 0
      and all($m[]; type == "array" and length > 0 and all(.[]; type == "string" or type == "number" or type == "boolean"))
      and ($n == null or ($n | test("\\$\\{\\{ *matrix\\.[A-Za-z0-9_-]+ *\\}\\}")))
    then [$m | to_entries | map(.key as $k | .value | map({($k): .})) | combinations | add]
      | map(. as $c | $p + (if $n == null then "\($id) (\([$c[] | tostring] | join(", ")))"
                            else $n | gsub("\\$\\{\\{ *matrix\\.(?<k>[A-Za-z0-9_-]+) *\\}\\}"; $c[.k] | tostring) end))
    else error("\($p)\($id): a matrix whose legs this test cannot name: \($m | tojson)") end;
def whole($p; $id; $job):
  if ($job.strategy.matrix // null) == null then [] else [$p + $id] + [$job.name // empty | $p + .] | unique end;
def entries: .[] | {caller: null, id, legs, whole}, (.id as $c | (.jobs // [])[] | {caller: $c, id, legs, whole});
def names: (.legs // [])[], .whole[];
def entry_name: if .caller then "\(.caller) / \(.id)" else .id end;
JQ

# found <program> <jq option>...: the lines a check's jq program prints, the mismatches it finds,
# run with -n over the files its options name. A program that fails prints that it could not run,
# so a check that could not read its input fails rather than pass on an empty answer.
found() {
  local out
  if out=$(jq -n -r "${@:2}" "$lib $1" 2>&1); then
    printf '%s' "$out"
  else
    printf 'the check could not run: %s' "$out"
  fi
}

# held <description> <mismatches>: one check that passes when there are no mismatches, and lists
# each one under its FAIL line otherwise.
held() {
  check "$1" "$(is "$2" "")"
  if [ -n "$2" ]; then
    sed 's/^/      /' <<<"$2"
  fi
}

# workflows <dir> <out>: <dir>/ci.yaml and each file a job of it calls, read with yq into one JSON
# object, {"ci": <ci.yaml>, "files": {"<f>": <that file>}}, at <out>.
workflows() {
  local dir=$1 out=$2 f
  yq -o=json '.' "$dir/ci.yaml" > "$out.ci"
  : > "$out.files"
  while IFS= read -r f; do
    yq -o=json '.' "$dir/$f" | jq -c --arg f "$f" '{($f): .}' >> "$out.files"
  done < <(jq -r '[.jobs[] | .uses // empty | select(startswith("./.github/workflows/")) | ltrimstr("./.github/workflows/")] | unique[]' "$out.ci")
  jq -n -c --slurpfile ci "$out.ci" --slurpfile files "$out.files" '{ci: $ci[0], files: ($files | add // {})}' > "$out"
}

# declared <workflows dir> <out>: the declared set `ci-ok-merge-group.sh judged` prints for that
# directory, at <out>. When the script fails or prints no JSON array, the case fails here by one
# check naming the call and what it wrote on stderr, and the case's other checks do not run, since
# they would read nothing.
declared() {
  local dir=$1 out=$2 status=0
  "$script_dir/ci-ok-merge-group.sh" judged "$dir" > "$out" 2> "$out.err" || status=$?
  if [ "$status" = 0 ] && jq -e 'type == "array"' "$out" > /dev/null 2>&1; then
    return 0
  fi
  check "ci-ok-merge-group.sh judged ${dir#"$repo/"} prints the declared set (it exited $status: $(tr '\n' ' ' < "$out.err"))" false
  return 1
}

echo "case: I1, the declared set of the repository's own ci.yaml"
real=$repo/.github/workflows
workflows "$real" "$work/real-workflows.json"
w=(--slurpfile w "$work/real-workflows.json" --slurpfile d "$work/real-declared.json")
exempt_callers=$(found '$w[0].ci | exempt | .callers | join(", ")' --slurpfile w "$work/real-workflows.json")
if declared "$real" "$work/real-declared.json"; then
  held "the top level names every job of ci.yaml but those CI_OK_EXEMPT names, changes among them" "$(found '
    ($w[0].ci.env.CI_OK_EXEMPT | fromjson) as $x
    | [$w[0].ci.jobs | keys_unsorted[] | select(. as $j | any($x[]; . == $j) | not)] as $want
    | [$d[0][].id] as $have
    | ($have - $want | map("declared, but CI_OK_EXEMPT names it or ci.yaml has no such job: \(.)")[]),
      ($want - $have | map("judged, but not declared: \(.)")[]),
      ($have | group_by(.) | map(select(length > 1) | "declared \(length) times: \(.[0])")[])' "${w[@]}")"
  held "and they are exactly the needs: of the ci-ok job" "$(found '
    ($w[0].ci.jobs["ci-ok"].needs | if type == "string" then [.] else . end) as $needs | [$d[0][].id] as $have
    | ($have - $needs | map("declared, but ci-ok does not need it: \(.)")[]), ($needs - $have | map("ci-ok needs it, but it is not declared: \(.)")[])' "${w[@]}")"
  held "neither verdict job, ci-ok or ci-ok-merge-group, is in it" "$(found '
    $d[0] | entries | . as $e | (if .caller == null then .id else empty end), names
    | select(. == "ci-ok" or . == "ci-ok-merge-group" or startswith("ci-ok / ")
      or startswith("ci-ok-merge-group / ")) | "\($e | entry_name): \(.)"' "${w[@]}")"
  held "no job of a caller CI_OK_EXEMPT names ($exempt_callers) is in it" "$(found '
    ($w[0].ci | exempt | .callers) as $xc
    | $d[0] | entries | . as $e | (if .caller == null then .id else empty end), names
    | select(. as $n | any($xc[]; . as $c | $n == $c or ($n | startswith($c + " / ")))) | "\($e | entry_name): \(.)"' "${w[@]}")"
  held "each caller it judges is listed under its own name when the whole call is skipped, names the file it calls, and has no legs of its own" "$(found '
    $w[0].ci.jobs as $jobs
    | $d[0][] | select(($jobs[.id].uses // null) != null) | . as $e | ($jobs[.id].name // .id) as $name
    | ($jobs[.id].uses | ltrimstr("./.github/workflows/")) as $f
    | (if .whole != [$name] then "\(.id): whole \(.whole | tojson), want [\($name | tojson)]" else empty end),
      (if .calls != $f then "\(.id): calls \(.calls | tojson), want \($f | tojson)" else empty end),
      (if has("legs") then "\(.id): legs \(.legs | tojson), want none" else empty end),
      (if (.jobs | type) != "array" then "\(.id): jobs \(.jobs | tojson), want an array" else empty end)' "${w[@]}")"
  held "under each caller it judges, every job of the file it calls, each with the names GitHub lists its legs under" "$(found '
    $w[0].ci.jobs as $jobs
    | $d[0][] | select(($jobs[.id].uses // null) != null) | . as $e | ($jobs[.id].name // .id) as $name
    | $w[0].files[$jobs[.id].uses | ltrimstr("./.github/workflows/")].jobs as $called
    | ([($e.jobs // [])[].id] | sort) as $have | ($called | keys | sort) as $want
    | (if $have != $want then "\($e.id): jobs \($have | tojson), want those of the file it calls, \($want | tojson)" else empty end),
      (($e.jobs // [])[] | select($called[.id] != null) | . as $j
       | legs($name + " / "; .id; $called[.id]) as $legs | whole($name + " / "; .id; $called[.id]) as $whole
       | (if (.legs | sort) != ($legs | sort) then "\($e.id) / \(.id): legs \(.legs | tojson), want \($legs | tojson)" else empty end),
         (if (.whole | sort) != ($whole | sort) then "\($e.id) / \(.id): whole \(.whole | tojson), want \($whole | tojson)" else empty end))' "${w[@]}")"
  held "each of those jobs with as many legs as its matrix makes, read with yq" "$(found '
    $w[0].ci.jobs as $jobs
    | $d[0][] | select(($jobs[.id].uses // null) != null) | . as $e
    | $w[0].files[$jobs[.id].uses | ltrimstr("./.github/workflows/")].jobs as $called
    | ($e.jobs // [])[] | select($called[.id] != null)
    | ([($called[.id].strategy.matrix // {})[] | length] | reduce .[] as $n (1; . * $n)) as $count
    | select((.legs | length) != $count) | "\($e.id) / \(.id): \(.legs | length) legs, and its matrix makes \($count)"' "${w[@]}")"
  held "each job of ci.yaml it judges that runs steps is listed under its own name, or a matrix job under each leg" "$(found '
    $w[0].ci.jobs as $jobs
    | $d[0][] | select(($jobs[.id].uses // null) == null) | . as $e
    | legs(""; .id; $jobs[.id]) as $legs | whole(""; .id; $jobs[.id]) as $whole
    | (if (.legs | sort) != ($legs | sort) then "\(.id): legs \(.legs | tojson), want \($legs | tojson)" else empty end),
      (if (.whole | sort) != ($whole | sort) then "\(.id): whole \(.whole | tojson), want \($whole | tojson)" else empty end),
      (if has("jobs") or has("calls") then "\(.id): it calls no file, yet carries jobs or calls" else empty end)' "${w[@]}")"
fi

# Each captured run with a jobs listing, with the listing's file and what the case holds it to:
# `ended`, a listing of a run that listed every job its head declares, where every job it lists is
# one entry, and each job of ci.yaml the set holds and every entry under a caller that ran is
# listed; `mapped`, the first clause alone, for the pages of runs read while they ran (jobsroute-*),
# both attempts of re-run run 47327695112, and run 47376410725, whose open jobs were cancelled,
# some before their legs were made; `raw`, the first clause, and the one entry it never lists is
# dispatch-browser / merge.
listings=(
  "47066326538 jobs-47066326538.json ended"
  "47226227529 jobs-47226227529.json ended"
  "47251097814 jobs-47251097814.json raw"
  "47251097814 jobs-47251097814-recovery.json ended"
  "47317346894 jobs-47317346894.json ended"
  "47327695112 jobs-47327695112-attempt1.json mapped"
  "47327695112 jobs-47327695112-latest.json mapped"
  "47369406079 jobsroute-47369406079.json mapped"
  "47370278761 jobsroute-47370278761.json mapped"
  "47373433991 jobsroute-47373433991.json mapped"
  "47376410725 jobs-47376410725.json mapped"
)
# The jobs GitHub listed once as a whole, before their legs were made, each with the entry it is: a
# matrix job its own `if:` skipped on the pull-request lane (47317346894), one its own `if:` skipped
# under the other caller of its file, listed under its `name:` unevaluated (47369406079), and one
# cancelled before its legs were made (47376410725).
wholes=(
  "47317346894|dispatch-browser-pr / alone|dispatch-browser-pr / alone"
  "47369406079|envoy-e2e-local / envoy-refill (\${{ matrix.scenario }})|envoy-e2e-local / envoy-refill-legs"
  "47376410725|dispatch-browser-pr / shard|dispatch-browser-pr / shard"
)

echo "case: I2, every jobs listing testdata holds is one this file reads"
held "and each one it reads is there" "$(
  read_here=$(printf '%s\n' "${listings[@]}" | cut -d' ' -f2 | sort)
  there=$(for f in "$data"/jobs-*.json "$data"/jobsroute-*.json; do printf '%s\n' "${f##*/}"; done | sort)
  comm -3 <(printf '%s\n' "$read_here") <(printf '%s\n' "$there") | sed 's/^\t/in testdata, read by no case: /; t; s/^/read by a case, not in testdata: /'
)"

for listing in "${listings[@]}"; do
  read -r run file clause <<<"$listing"
  head=$(jq -r .head_sha "$data/run-$run.json")
  dir=$data/workflows-$head
  echo "case: I2, run $run's $file, read with the workflow files of its head ${head:0:8}"
  if [ ! -f "$dir/ci.yaml" ]; then
    check "testdata holds the workflow files of head $head" false
    continue
  fi
  out=$work/declared-$file
  if ! declared "$dir" "$out"; then
    continue
  fi
  yq -o=json '.' "$dir/ci.yaml" > "$out.ci"
  w=(--slurpfile ci "$out.ci" --slurpfile d "$out" --slurpfile l "$data/$file")
  held "every job it lists, but the exempt ones and the verdict, is one entry of the declared set" "$(found '
    ($ci[0] | exempt) as $x | [$d[0] | entries] as $entries
    | $l[0] | (if type == "object" then .jobs else . end)[] | .name | select(is_exempt($x) | not) | . as $n
    | [$entries[] | select(any(names; . == $n)) | entry_name] as $hits
    | select($hits | length != 1) | "\($n): \($hits | length) entries \($hits | tojson)"' "${w[@]}")"
  missing=$(found '
    [$l[0] | (if type == "object" then .jobs else . end)[] | {name, conclusion}] as $listed
    | def listed($n): any($listed[]; .name == $n);
      def unlisted: if any(.whole[]; listed(.)) then empty else .legs[] | select(listed(.) | not) end;
      $d[0][]
      | if has("jobs") then
          (if [.whole[] as $w | $listed[] | select(.name == $w and .conclusion == "skipped")] != [] then empty
           else .jobs[] | unlisted end)
        else unlisted end' "${w[@]}")
  case $clause in
    ended)
      held "each job of ci.yaml it judges, and every entry under a caller that ran, is listed, a matrix job with all its legs or once as a whole" "$missing" ;;
    raw)
      check "the one entry it never lists is the merge job its head declares, dispatch-browser / merge" \
        "$(is "$missing" "dispatch-browser / merge")"
      [ "$missing" = "dispatch-browser / merge" ] || sed 's/^/      /' <<<"$missing" ;;
  esac
  for whole in "${wholes[@]}"; do
    IFS='|' read -r whole_run name entry <<<"$whole"
    [ "$whole_run" = "$run" ] || continue
    check "it lists $name once, the whole of $entry" "$(is "$(found '
      $d[0] | [entries | select(any(.whole[]; . == $name)) | entry_name] | join(", ")' "${w[@]}" --arg name "$name")" "$entry")"
  done
done

# --- Rule rows, NEEDS builder, overlay cases, and negative controls ---
# Each NC copies ci-ok-merge-group.sh, ci-ok-judged.jq, and ci-ok-ended.jq into its own
# `mktemp -d`, applies one mutation to a single line, and passes only when the row's check fails
# against that copy.

# mutant_copy <file> <old_line> <new_line>: creates a copy of the verdict scripts under its own
# mktemp -d with one exact substring replaced in <file>, and prints the copy's directory.
mutant_copy() {
  local file=$1 old=$2 new=$3 dir content count
  dir=$(mktemp -d "$work/mutant.XXXXXX")
  cp "$script_dir/ci-ok-merge-group.sh" "$script_dir/ci-ok-judged.jq" "$script_dir/ci-ok-ended.jq" "$dir/"
  chmod +x "$dir/ci-ok-merge-group.sh"
  count=$(grep -F -c -- "$old" "$dir/$file" || true)
  if [ "$count" != 1 ]; then
    echo "mutant_copy: expected 1 match for mutation target in $file, got $count" >&2
    return 1
  fi
  content=$(<"$dir/$file")
  printf '%s\n' "${content/"$old"/"$new"}" > "$dir/$file"
  printf '%s\n' "$dir"
}

# fails_there <true|false>: an NC passes when the row's check fails on the mutated copy.
fails_there() { is "$1" false; }

# as_of <jobs file> <iso-or-epoch> <out>: transforms a captured listing as of a fake clock time.
as_of() {
  python3 "$script_dir/ci-ok-merge-group-stand-in.py" as-of "$1" "$2" > "$3"
}

# Stub gh used ONLY when running real ci-ok.sh on a synthetic failure case (N2), where
# runner-shutdown.sh queries commits/<sha>/check-runs; returns empty so failures stay failures and
# no network request is made.
mkdir -p "$work/stub-gh"
cat > "$work/stub-gh/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  *"/commits/"*"/check-runs"*) exit 0 ;;
  *) echo "unexpected gh call: $*" >&2; exit 2 ;;
esac
STUB
chmod +x "$work/stub-gh/gh"

# run_ci_ok <ci.yaml> <needs file> <event> <out file>: invokes the real ci-ok.sh with classes
# read off <ci.yaml> and returns ci-ok.sh's exit status.
run_ci_ok() {
  local ci_yaml=$1 needs_file=$2 event=$3 out_file=$4
  local classes selected_by pr_only always_run rc=0
  classes=$("$script_dir/ci-ok-classes.sh" "$ci_yaml")
  selected_by=$(jq -c .selected_by <<<"$classes")
  pr_only=$(jq -c .pull_request_only <<<"$classes")
  always_run=$(jq -c .always_run <<<"$classes")
  PATH="$work/stub-gh:$PATH" \
    NEEDS=$(<"$needs_file") \
    EVENT=$event \
    SELECTED_BY=$selected_by \
    PULL_REQUEST_ONLY=$pr_only \
    ALWAYS_RUN=$always_run \
    GH_TOKEN=stub-token \
    HEAD_SHA=e6bc1bf81570cde3dd0ed8e7edfc4cfe4c7e3051 \
    GITHUB_REPOSITORY=cybermonklabs/legion \
    GITHUB_RUN_ID=47066326538 \
    "$script_dir/ci-ok.sh" > "$out_file" 2>&1 || rc=$?
  return "$rc"
}

# Unzip changes-outputs.json from the fixture archive once for N1, N2 and R10.
mkdir -p "$work/changes-outputs"
python3 -m zipfile -e "$data/changes-outputs.zip" "$work/changes-outputs"
changes_outputs_47066=$work/changes-outputs/changes-outputs.json

echo "case: judged refuses a judged matrix whose legs it cannot count"
mkdir -p "$work/bad-matrix"
cat > "$work/bad-matrix/ci.yaml" <<'YAML'
env:
  CI_OK_EXEMPT: '["ci-ok"]'
jobs:
  changes:
    runs-on: ubuntu-24.04-arm
  dynamic:
    strategy:
      matrix: ${{ fromJson(needs.changes.outputs.matrix) }}
  ci-ok:
    runs-on: ubuntu-24.04-arm
YAML
bad_rc=0
bad_err=$("$script_dir/ci-ok-merge-group.sh" judged "$work/bad-matrix" 2>&1 >/dev/null) || bad_rc=$?
check "uncountable matrix exits non-zero and names the job" \
  "$([ "$bad_rc" -ne 0 ] && contains "$bad_err" 'dynamic')"

echo "case R1 (+NC): a caller listed skipped has ended, its called jobs not expected"
r1_check() {
  local bin=$1 out=$2
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$data/jobs-47066326538.json" > "$out"
  jq -e '.state == "ended"
    and ([.jobs[] | select(.id == "browser-image") | .state == "ended" and .result == "skipped" and .skipped_caller == true and (.jobs | length) == 0] | all)
    and ([.jobs[] | select(.id == "dispatch-browser") | .state == "ended" and .result == "skipped" and .skipped_caller == true] | all)' "$out" >/dev/null && echo true || echo false
}
check "R1: run 47066326538 concludes ended with browser-image and other skipped callers ended skipped" \
  "$(r1_check "$script_dir" "$work/r1.json")"
r1_mut=$(mutant_copy ci-ok-ended.jq \
  'def caller_is_skipped($w): $w != null and $w.state == "ended" and $w.result == "skipped";' \
  'def caller_is_skipped($w): false;')
check "R1 NC: a rule that waits for each declared job does not conclude" \
  "$(fails_there "$(r1_check "$r1_mut" "$work/r1-nc.json")")"

echo "case R2 (+NC): a declared job of a running caller not yet listed keeps it unfinished"
as_of "$data/jobs-47226227529.json" "2026-12-04T00:05:40Z" "$work/r2-40.json"
as_of "$data/jobs-47226227529.json" "2026-12-04T00:05:41Z" "$work/r2-41.json"
r2_check() {
  local bin=$1 out40=$2 out41=$3
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobs-47226227529.json" "$work/r2-40.json" > "$out40"
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobs-47226227529.json" "$work/r2-41.json" > "$out41"
  jq -e -n --slurpfile a "$out40" --slurpfile b "$out41" '
    ($a[0].jobs[] | select(.id == "worker-image")) as $w40
    | ($b[0].jobs[] | select(.id == "worker-image")) as $w41
    | $w40.state == "unfinished"
      and ($w40.jobs[] | select(.id == "attest") | .state == "unfinished" and .not_listed == ["worker-image / attest"])
      and $w41.state == "ended" and $w41.result == "success"
      and ($w41.jobs[] | select(.id == "attest") | .state == "ended" and .result == "skipped")' >/dev/null && echo true || echo false
}
check "R2: worker-image is unfinished at 00:05:40Z (attest not listed) and ended at 00:05:41Z (attest listed by created_at)" \
  "$(r2_check "$script_dir" "$work/r2-out40.json" "$work/r2-out41.json")"
r2_mut=$(mutant_copy ci-ok-ended.jq \
  'def caller_jobs_ended($cresults): all($cresults[]; .state == "ended");' \
  'def caller_jobs_ended($cresults): any($cresults[]; .state == "ended") and all($cresults[]; .state == "ended" or ((.not_listed // []) | length > 0));')
check "R2 NC: a rule that ends once every listed job ended answers ended for worker-image at 00:05:40Z" \
  "$(fails_there "$(r2_check "$r2_mut" "$work/r2-nc40.json" "$work/r2-nc41.json")")"

echo "case R3: matrix job with 5 of 6 legs listed is unfinished and names the missing leg"
as_of "$data/jobs-47251097814.json" "2026-12-04T02:55:51Z" "$work/r3-51.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47251097814.json" "$work/r3-51.json" > "$work/r3.json"
check "R3: dispatch-browser / shard is unfinished at 02:55:51Z and names shard (6) as not listed" \
  "$(jq -e '.jobs[] | select(.id == "dispatch-browser") | .jobs[] | select(.id == "shard")
    | .state == "unfinished" and .not_listed == ["dispatch-browser / shard (6)"] and .why == "not listed: shard (6)"' "$work/r3.json" >/dev/null && echo true || echo false)"

echo "case R3b (+NC): 5 of 6 matrix legs ended success, leg 6 unlisted, still unfinished"
# Hand-edit of run 47251097814 at 02:55:51Z: every listed job of dispatch-browser (including
# shards 1 to 5) is set completed/success while shard (6) stays absent, so only the missing leg
# keeps dispatch-browser / shard unfinished.
jq 'map(if (.name | startswith("dispatch-browser / ")) then .status = "completed" | .conclusion = "success" else . end)' \
  "$work/r3-51.json" > "$work/r3b-51.json"
r3b_check() {
  local bin=$1 out=$2
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobs-47251097814.json" "$work/r3b-51.json" > "$out"
  jq -e '.jobs[] | select(.id == "dispatch-browser") | .jobs[] | select(.id == "shard")
    | .state == "unfinished" and .not_listed == ["dispatch-browser / shard (6)"] and .why == "not listed: shard (6)"' "$out" >/dev/null && echo true || echo false
}
check "R3b: dispatch-browser / shard stays unfinished naming shard (6) when legs 1..5 all succeeded" \
  "$(r3b_check "$script_dir" "$work/r3b.json")"
r3b_mut=$(mutant_copy ci-ok-ended.jq \
  'def legs_ended($states): all($states[]; .state == "ended");' \
  'def legs_ended($states): any($states[]; .state == "ended") and all($states[]; .state == "ended" or .why == "not listed");')
check "R3b NC: a rule that takes one listed leg for all reports dispatch-browser / shard as ended" \
  "$(fails_there "$(r3b_check "$r3b_mut" "$work/r3b-nc.json")")"

echo "case R4: whole matrix job listed once under bare id as skipped has ended"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47317346894.json" "$data/jobs-47317346894.json" > "$work/r4.json"
check "R4: run 47317346894 dispatch-browser-pr / alone (listed once, skipped) is ended skipped" \
  "$(jq -e '(.jobs[] | select(.id == "dispatch-browser-pr")) as $c
    | $c.state == "ended" and $c.result == "success"
      and ($c.jobs[] | select(.id == "alone") | .state == "ended" and .result == "skipped" and .whole == true and (.not_listed | length) == 0)' "$work/r4.json" >/dev/null && echo true || echo false)"

echo "case R4b (+NC): whole matrix job listed once under bare id as cancelled keeps cancelled"
r4b_check() {
  local bin=$1 out=$2 needs_out=$3
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobs-47376410725.json" "$data/jobs-47376410725.json" > "$out"
  "$bin/ci-ok-merge-group.sh" needs "$out" > "$needs_out"
  jq -e -n --slurpfile e "$out" --slurpfile n "$needs_out" '
    ($e[0].jobs[] | select(.id == "dispatch-browser-pr")) as $c
    | $c.state == "ended" and $c.result == "cancelled"
      and ($c.jobs[] | select(.id == "shard") | .state == "ended" and .result == "cancelled" and .whole == true and (.not_listed | length) == 0)
      and $n[0]["dispatch-browser-pr"].result == "cancelled"' >/dev/null && echo true || echo false
}
check "R4b: run 47376410725 dispatch-browser-pr / shard is ended cancelled and NEEDS carries dispatch-browser-pr as cancelled" \
  "$(r4b_check "$script_dir" "$work/r4b.json" "$work/r4b-needs.json")"
r4b_mut=$(mutant_copy ci-ok-ended.jq \
  'def whole_entry_state($w): $w;' \
  'def whole_entry_state($w): if $w.state == "ended" then $w + {result: "skipped"} else $w end;')
check "R4b NC: reading every bare matrix entry as skipped fails R4b (shard becomes skipped while caller fold stays cancelled)" \
  "$([ "$(fails_there "$(r4b_check "$r4b_mut" "$work/r4b-nc.json" "$work/r4b-nc-needs.json")")" = true ] \
    && jq -e '(.jobs[] | select(.id == "dispatch-browser-pr")) as $c
      | $c.result == "cancelled" and ($c.jobs[] | select(.id == "shard") | .result == "skipped")' "$work/r4b-nc.json" >/dev/null && echo true || echo false)"

echo "case R4c (+NC): whole matrix job listed once under unevaluated name expression as skipped has ended"
r4c_head=$(jq -r .head_sha "$data/run-47369406079.json")
r4c_check() {
  local bin=$1 decl=$2 out=$3
  "$bin/ci-ok-merge-group.sh" judged "$data/workflows-$r4c_head" > "$decl"
  "$bin/ci-ok-merge-group.sh" ended "$decl" "$data/jobsroute-47369406079.json" > "$out"
  jq -e '(.jobs[] | select(.id == "envoy-e2e-local")) as $c
    | $c.state == "ended" and $c.result == "success"
      and ($c.jobs[] | select(.id == "envoy-refill-legs") | .state == "ended" and .result == "skipped" and .whole == true and (.not_listed | length) == 0)' "$out" >/dev/null && echo true || echo false
}
check "R4c: run 47369406079 envoy-e2e-local / envoy-refill-legs (unevaluated name) is ended skipped covering all 4 legs" \
  "$(r4c_check "$script_dir" "$work/r4c-decl.json" "$work/r4c.json")"
r4c_mut=$(mutant_copy ci-ok-judged.jq \
  '  else ([$p + $id] + [$job.name // empty | $p + .]) | unique end;' \
  '  else [$p + $id] end;')
check "R4c NC: accepting only bare id or rendered legs keeps envoy-refill-legs unfinished naming all 4 legs" \
  "$([ "$(fails_there "$(r4c_check "$r4c_mut" "$work/r4c-nc-decl.json" "$work/r4c-nc.json")")" = true ] \
    && jq -e '.jobs[] | select(.id == "envoy-e2e-local") | .jobs[] | select(.id == "envoy-refill-legs")
      | .state == "unfinished" and .why == "not listed: envoy-refill (reread), envoy-refill (interrupt), envoy-refill (recreate-live), envoy-refill (refuse)"' "$work/r4c-nc.json" >/dev/null && echo true || echo false)"

echo "case R5: a job of ci.yaml not listed yet at the run's start is unfinished (and stand-in as-of shapes)"
as_of "$data/jobs-47066326538.json" "2026-12-03T08:25:08Z" "$work/r5-start.json"
as_of "$data/jobs-47066326538.json" "2026-12-03T08:28:15Z" "$work/r5-mid.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$work/r5-start.json" > "$work/r5.json"
check "R5: at run start priority-conflicts is not listed yet and changes is queued" \
  "$(jq -e '.state == "unfinished"
    and (.jobs[] | select(.id == "priority-conflicts") | .state == "unfinished" and .not_listed == ["priority-conflicts"])
    and (.jobs[] | select(.id == "changes") | .state == "unfinished" and .why == "queued")' "$work/r5.json" >/dev/null && echo true || echo false)"
check "R5 stand-in: as-of produces GitHub's queued shape before started_at and in_progress with step states during run" \
  "$(jq -e -n --slurpfile s "$work/r5-start.json" --slurpfile m "$work/r5-mid.json" '
    ($s[0][] | select(.name == "changes")) as $q
    | ($m[0][] | select(.name == "changes")) as $ip
    | $q.status == "queued" and $q.started_at == $q.created_at and $q.completed_at == null
      and $q.conclusion == null and $q.runner_name == null and ($q.steps | length) == 0
      and $ip.status == "in_progress" and $ip.completed_at == null and $ip.conclusion == null
      and ($ip.runner_name | type) == "string" and ($ip.runner_name | length) > 0
      and any($ip.steps[]; .status == "completed")
      and any($ip.steps[]; .status == "in_progress" and .completed_at == null and .conclusion == null)
      and any($ip.steps[]; .status == "pending" and .started_at == null and .completed_at == null and .conclusion == null)' >/dev/null && echo true || echo false)"

echo "case R5b (+NC): captured queued (started_at set, no steps) and in_progress jobs are unfinished"
r5b_check() {
  local bin=$1 out_q=$2 out_ip=$3
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobsroute-47373433991.json" "$data/jobsroute-47373433991.json" > "$out_q"
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobsroute-47370278761.json" "$data/jobsroute-47370278761.json" > "$out_ip"
  jq -e -n --slurpfile q "$out_q" --slurpfile ip "$out_ip" '
    ($q[0].jobs[] | select(.id == "priority-conflicts") | .state == "unfinished" and .why == "queued")
    and ($ip[0].jobs[] | select(.id == "plugin-pack") | .jobs[] | select(.id == "plugin-pack")
         | .state == "unfinished" and .why == "in_progress")' >/dev/null && echo true || echo false
}
check "R5b: captured queued priority-conflicts and in_progress plugin-pack are unfinished (decided from status, not timestamps)" \
  "$(r5b_check "$script_dir" "$work/r5b-q.json" "$work/r5b-ip.json")"
r5b_mut=$(mutant_copy ci-ok-ended.jq \
  'def job_is_ended($j): $j.status == "completed";' \
  'def job_is_ended($j): $j.status == "completed" or ($j.started_at != null and (($j.steps // []) | length) == 0);')
check "R5b NC: deciding from timestamps (started_at set with no steps) wrongly ends the queued job" \
  "$(fails_there "$(r5b_check "$r5b_mut" "$work/r5b-nc-q.json" "$work/r5b-nc-ip.json")")"

echo "case R10 (rule part): a job cancelled at its own limit, with no replacement line, is ended cancelled and fails ci-ok.sh"
jq 'map(if .name == "typecheck / typecheck" then .conclusion = "cancelled" else . end)' \
  "$data/jobs-47066326538.json" > "$work/r10-jobs.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$work/r10-jobs.json" > "$work/r10-ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/r10-ended.json" "$changes_outputs_47066" > "$work/r10-needs.json"
r10_ci_yaml=$data/workflows-$(jq -r .head_sha "$data/run-47066326538.json")/ci.yaml
r10_rc=0
run_ci_ok "$r10_ci_yaml" "$work/r10-needs.json" merge_group "$work/r10-ciok.out" || r10_rc=$?
check "R10: ended reports typecheck ended cancelled and NEEDS carries cancelled" \
  "$(jq -e -n --slurpfile e "$work/r10-ended.json" --slurpfile n "$work/r10-needs.json" '
    $e[0].state == "ended"
    and ($e[0].jobs[] | select(.id == "typecheck") | .state == "ended" and .result == "cancelled")
    and $n[0].typecheck.result == "cancelled"' >/dev/null && echo true || echo false)"
check "R10: real ci-ok.sh fails naming typecheck ended cancelled" \
  "$([ "$r10_rc" -ne 0 ] && contains "$(<"$work/r10-ciok.out")" '^::error::typecheck ended cancelled')"

echo "case N1: built NEEDS equals captured toJSON(needs) and real ci-ok.sh matches captured log lines"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$data/jobs-47066326538.json" > "$work/n1-ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/n1-ended.json" "$changes_outputs_47066" > "$work/n1-needs.json"
check "N1: built NEEDS equals captured toJSON(needs) of run 47066326538 (values and key order)" \
  "$(jq -e -n --slurpfile have "$work/n1-needs.json" --slurpfile want "$data/needs-47066326538.json" '
    $have[0] == $want[0].needs and ($have[0] | keys_unsorted) == ($want[0].needs | keys_unsorted)' >/dev/null && echo true || echo false)"
n1_rc=0
run_ci_ok "$r10_ci_yaml" "$work/n1-needs.json" merge_group "$work/n1-ciok.out" || n1_rc=$?
check "N1: real ci-ok.sh exits 0 and prints the exact verdict and result lines of the captured log" \
  "$([ "$n1_rc" -eq 0 ] && jq -e -n --rawfile have "$work/n1-ciok.out" --slurpfile want "$data/needs-47066326538.json" '
    ($have | rtrimstr("\n") | split("\n")) == $want[0].lines' >/dev/null && echo true || echo false)"

echo "case N2: caller fold for mixed success+skip, failure+cancel, and all skipped, judged by real ci-ok.sh"
# (a) Mixed success and skip: run 47066326538 already has tooling-checks / tooling-checks=success
#     and tooling-checks / test=skipped (same for plugin-pack, step-models-chain, pi-legion).
check "N2a: mixed success and skip folds to success and real ci-ok.sh passes" \
  "$([ "$n1_rc" -eq 0 ] && jq -e '.["tooling-checks"].result == "success" and .["plugin-pack"].result == "success"' "$work/n1-needs.json" >/dev/null && echo true || echo false)"
# (b) A failure and a cancel under one selected caller (docs: build=failure, private-names=cancelled).
jq 'map(if .name == "docs / build" then .conclusion = "failure"
        elif .name == "docs / private-names" then .conclusion = "cancelled"
        else . end)' "$data/jobs-47066326538.json" > "$work/n2b-jobs.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$work/n2b-jobs.json" > "$work/n2b-ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/n2b-ended.json" "$changes_outputs_47066" > "$work/n2b-needs.json"
n2b_rc=0
run_ci_ok "$r10_ci_yaml" "$work/n2b-needs.json" merge_group "$work/n2b-ciok.out" || n2b_rc=$?
check "N2b: failure and cancel under docs folds to failure and real ci-ok.sh fails naming docs ended failure" \
  "$([ "$n2b_rc" -ne 0 ] && jq -e '.docs.result == "failure"' "$work/n2b-needs.json" >/dev/null \
    && contains "$(<"$work/n2b-ciok.out")" '^::error::docs ended failure')"
# (c) All skipped: selected caller (docs) folds to skipped and fails ci-ok.sh; unselected caller
#     (contracts, expanded with all called jobs skipped) folds to skipped and passes ci-ok.sh.
jq 'map(if (.name | startswith("docs / ")) then .conclusion = "skipped" else . end)' \
  "$data/jobs-47066326538.json" > "$work/n2c-sel-jobs.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$work/n2c-sel-jobs.json" > "$work/n2c-sel-ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/n2c-sel-ended.json" "$changes_outputs_47066" > "$work/n2c-sel-needs.json"
n2c_sel_rc=0
run_ci_ok "$r10_ci_yaml" "$work/n2c-sel-needs.json" merge_group "$work/n2c-sel-ciok.out" || n2c_sel_rc=$?
check "N2c (selected): all called jobs of selected docs skipped folds to skipped and real ci-ok.sh fails" \
  "$([ "$n2c_sel_rc" -ne 0 ] && jq -e '.docs.result == "skipped"' "$work/n2c-sel-needs.json" >/dev/null \
    && contains "$(<"$work/n2c-sel-ciok.out")" '^::error::docs ended skipped')"
jq 'map(select(.name != "contracts")) + [{id: 9991, name: "contracts / contracts", status: "completed", conclusion: "skipped"}]' \
  "$data/jobs-47066326538.json" > "$work/n2c-unsel-jobs.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$work/n2c-unsel-jobs.json" > "$work/n2c-unsel-ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/n2c-unsel-ended.json" "$changes_outputs_47066" > "$work/n2c-unsel-needs.json"
n2c_unsel_rc=0
run_ci_ok "$r10_ci_yaml" "$work/n2c-unsel-needs.json" merge_group "$work/n2c-unsel-ciok.out" || n2c_unsel_rc=$?
check "N2c (unselected): all called jobs of unselected contracts skipped folds to skipped and real ci-ok.sh passes" \
  "$([ "$n2c_unsel_rc" -eq 0 ] && jq -e '.contracts.result == "skipped"' "$work/n2c-unsel-needs.json" >/dev/null && echo true || echo false)"

echo "case: overlay lines at the rule level (replacing, upload, replaced including unlisted child, no-replacement)"
# (1) replacing keeps a completed job unfinished.
printf 'typecheck / typecheck\treplacing\t999001\n' > "$work/ov-replacing.tsv"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$data/jobs-47066326538.json" "$work/ov-replacing.tsv" > "$work/ov-replacing.json"
check "overlay replacing keeps typecheck unfinished" \
  "$(jq -e '.state == "unfinished" and (.jobs[] | select(.id == "typecheck") | .state == "unfinished" and .why == "replacing")' "$work/ov-replacing.json" >/dev/null && echo true || echo false)"

# (2) upload keeps a job unfinished and exposes upload_dir.
printf 'typecheck / typecheck\tupload\t/tmp/mgw-dir\n' > "$work/ov-upload.tsv"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$data/jobs-47066326538.json" "$work/ov-upload.tsv" > "$work/ov-upload.json"
check "overlay upload keeps typecheck unfinished and records upload_dir" \
  "$(jq -e '.state == "unfinished" and .upload_dir == "/tmp/mgw-dir" and (.jobs[] | select(.id == "typecheck") | .state == "unfinished" and .why == "upload")' "$work/ov-upload.json" >/dev/null && echo true || echo false)"

# (3) replaced success <id> ends cancelled jobs AND satisfies a declared child job that run 1 never
#     listed (dispatch-browser / merge in raw jobs-47251097814.json), and records changes' run_id.
jq -r '.[] | select(.conclusion == "cancelled") | "\(.name)\treplaced\tsuccess\t999002"' "$data/jobs-47251097814.json" > "$work/ov-replaced.tsv"
printf 'dispatch-browser / merge\treplaced\tsuccess\t999002\n' >> "$work/ov-replaced.tsv"
printf 'changes\treplaced\tsuccess\t999003\n' >> "$work/ov-replaced.tsv"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47251097814.json" "$data/jobs-47251097814.json" "$work/ov-replaced.tsv" > "$work/ov-replaced.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/ov-replaced.json" "$changes_outputs_47066" > "$work/ov-replaced-needs.json"
check "overlay replaced success ends cancelled jobs, adds entry for unlisted dispatch-browser / merge, and records changes run_id" \
  "$(jq -e -n --slurpfile e "$work/ov-replaced.json" --slurpfile n "$work/ov-replaced-needs.json" '
    $e[0].state == "ended"
    and ($e[0].jobs[] | select(.id == "changes") | .state == "ended" and .result == "success" and .run_id == "999003")
    and ($e[0].jobs[] | select(.id == "test") | .state == "ended" and .result == "success")
    and ($e[0].jobs[] | select(.id == "dispatch-browser") | .state == "ended" and .result == "success"
         and (.jobs[] | select(.id == "merge") | .state == "ended" and .result == "success" and .run_id == "999002"))
    and $n[0].test.result == "success" and $n[0]["dispatch-browser"].result == "success"' >/dev/null && echo true || echo false)"

# (4) no-replacement <cause> ends the rule as failed naming the cause even while other jobs run,
#     and puts failure into NEEDS.
printf 'test / test\tno-replacement\tthird cancel from outside of work test\n' > "$work/ov-norep.tsv"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47251097814.json" "$work/r3-51.json" "$work/ov-norep.tsv" > "$work/ov-norep.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/ov-norep.json" "$changes_outputs_47066" > "$work/ov-norep-needs.json"
check "overlay no-replacement ends as failed naming job and cause, and NEEDS carries failure" \
  "$(jq -e -n --slurpfile e "$work/ov-norep.json" --slurpfile n "$work/ov-norep-needs.json" '
    $e[0].state == "failed"
    and $e[0].failed == [{job: "test", name: "test / test", cause: "third cancel from outside of work test"}]
    and ($e[0].jobs[] | select(.id == "test") | .state == "failed" and .result == "failure" and .cause == "third cancel from outside of work test")
    and $n[0].test.result == "failure"' >/dev/null && echo true || echo false)"

summary "ci-ok-merge-group.sh's declared set, rule, NEEDS builder and overlay hold every case"
