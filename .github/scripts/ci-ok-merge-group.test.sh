#!/usr/bin/env bash
# Tests for `ci-ok-merge-group.sh`, which ci.yaml's `ci-ok-merge-group` job runs: the verdict of a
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

summary "ci-ok-merge-group.sh's declared set holds every job the merge-group verdict judges, as GitHub lists it"
