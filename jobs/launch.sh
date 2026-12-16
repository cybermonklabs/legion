#!/usr/bin/env bash
# launch.sh: one of the checks of the textarea list keys (web, browser, compare, census or old-new),
# or one shard of the browser check's rows or of a census or old-new set's texts, in a Job that the
# deployment's legion-remote-test.sh makes, at an exact pushed commit of the application and an
# exact commit of the tools branch that holds this directory. It runs where that runner runs, never
# inside the Job.
# README.md beside it says what each check runs, writes and exits.
#
# The runner checks out --head at /work/src and runs the command this script writes there, as the
# test user, whose own directory is RUNNER_TEMP (/work/runner-temp; /work itself is root's). That
# command stops unless RUNNER_TEMP is set, fetches --tools by its SHA from the same repository into
# $RUNNER_TEMP/tools, stops unless that is the exact commit, and runs jobs/<kind>.py from it with
# the inputs in its environment; jobs/lib/job.py checks that /work/src is --head and merges
# --merge-with into it. The runner stores /work/out whole (--artifacts /work/out).
#
# Every value private to the deployment (the runner itself, the namespace and the project) is an
# input with no default here: this file is public.
#
# Exit: the runner's exit, which is the Job command's exit once the Job ran (README.md, "Exit
# statuses"); 64 when this script refuses its inputs.
set -uo pipefail

usage() {
  cat <<'EOF'
usage: launch.sh --kind web|browser|compare|census|old-new --head <40 hex> --base <40 hex> --tools <40 hex>
                 --runner <legion-remote-test.sh> --namespace <namespace> --project <project>
                 --out <log file> [options]
required:
  --kind K          web, browser, compare, census or old-new
  --head SHA        the pushed application commit to test
  --base SHA        the base commit: web compares pmdoc's writers against it, and old-new takes
                    it as the old commit
  --tools SHA       the pushed tools-branch commit that holds jobs/ and zz-compare/
  --runner PATH     the deployment's legion-remote-test.sh
  --namespace NAME  the namespace the runner makes the Job in
  --project KEY     the Job's project label
  --out FILE        the log file the runner writes
options:
  --merge-with SHA  a commit merged into --head before the first step
  --texts REGEX     compare only: compare these texts of the generated set, not the whole set
  --shards N        compare only: collect processes of the head comparison (default 4)
  --set S           census and old-new only, and required there: the census set, 1 or 2, or
                    old-new's set of texts, generated, census1 or census2
  --shard I/N       browser, census and old-new only: run shard I of N of the browser rows or of
                    the set's texts, 1 <= I <= N (default 1/1, every row or text); README.md
                    says which rows or texts each shard runs
  --rows REGEX      browser only: of the shard's rows, run only those whose label the Python
                    regex finds; a narrowed run proves only those rows
  --cpus N --mem NGi --work-disk NGi --expect-secs S --deadline S
                    the Job's size; README.md's table gives each kind's defaults, and the
                    requests below the limits that it takes where --cpus or --mem is not given
  --title T         the Job's title (default: <kind> <head's first 12>); a census or old-new Job
                    adds " set S", a shard of N > 1 " shard I/N", and a run with --rows " narrowed"
  --owner LOGIN     the Job's owner label, where the runner cannot read it from the environment
  --dry-run         the runner renders and checks the Job and makes none
EOF
}

refuse() {
  printf 'launch.sh: %s\n' "$1" >&2
  exit 64
}

kind="" head="" base="" tools="" runner="" namespace="" project="" out="" merge_with="" texts="" shards="" shard="" census_set="" rows=""
cpus="" mem="" work_disk="" expect_secs="" deadline="" title="" owner="" dry_run=0
while [ $# -gt 0 ]; do
  case $1 in
  -h | --help)
    usage
    exit 0
    ;;
  --dry-run)
    dry_run=1
    shift
    continue
    ;;
  --kind | --head | --base | --tools | --runner | --namespace | --project | --out | --merge-with | --texts | --shards | \
    --shard | --set | --rows | --cpus | --mem | --work-disk | --expect-secs | --deadline | --title | --owner)
    [ $# -ge 2 ] || refuse "$1 needs a value"
    ;;
  *)
    usage >&2
    refuse "unknown argument: $1"
    ;;
  esac
  case $1 in
  --kind) kind=$2 ;;
  --head) head=$2 ;;
  --base) base=$2 ;;
  --tools) tools=$2 ;;
  --runner) runner=$2 ;;
  --namespace) namespace=$2 ;;
  --project) project=$2 ;;
  --out) out=$2 ;;
  --merge-with) merge_with=$2 ;;
  --texts) texts=$2 ;;
  --shards) shards=$2 ;;
  --shard) shard=$2 ;;
  --set) census_set=$2 ;;
  --rows) rows=$2 ;;
  --cpus) cpus=$2 ;;
  --mem) mem=$2 ;;
  --work-disk) work_disk=$2 ;;
  --expect-secs) expect_secs=$2 ;;
  --deadline) deadline=$2 ;;
  --title) title=$2 ;;
  --owner) owner=$2 ;;
  esac
  shift 2
done

# The default requests of the test container and PostgreSQL, with the runner's NATS beside them,
# ask at most about twice the use that README.md's size table gives for the kind: the pool keeps
# what a Job does not use. The limits stay where the kind's peaks need them, and the requests no
# lower than the runner's floors for PostgreSQL and NATS (README.md).
case $kind in
web) default_cpus=3 default_cpu_request=1 default_mem=8Gi default_mem_request=7Gi default_pg_mem_request=1Gi
  default_work_disk=6Gi default_expect=2400 default_deadline=7200 ;;
browser) default_cpus=2 default_cpu_request=1 default_mem=6Gi default_mem_request=5Gi default_pg_mem_request=3Gi
  default_work_disk=20Gi default_expect=3300 default_deadline=10800 ;;
compare) default_cpus=4 default_cpu_request=2 default_mem=20Gi default_mem_request=20Gi default_pg_mem_request=1Gi
  default_work_disk=16Gi default_expect=14400 default_deadline=21600 ;;
census) default_cpus=2 default_cpu_request=1 default_mem=6Gi default_mem_request=2Gi default_pg_mem_request=1Gi
  default_work_disk=8Gi default_expect=3600 default_deadline=10800 ;;
old-new) default_cpus=3 default_cpu_request=2 default_mem=6Gi default_mem_request=1792Mi default_pg_mem_request=512Mi
  default_work_disk=6Gi default_expect=3800 default_deadline=10800 ;;
"") refuse "no --kind: name web, browser, compare, census or old-new" ;;
*) refuse "--kind $kind is not web, browser, compare, census or old-new" ;;
esac
sha='^[0-9a-f]{40}$'
for pair in "head:$head" "base:$base" "tools:$tools"; do
  name=${pair%%:*} value=${pair#*:}
  [ -n "$value" ] || refuse "no --$name: give the 40-hex commit"
  [[ $value =~ $sha ]] || refuse "--$name $value is no 40-character lower-case commit"
done
[ -z "$merge_with" ] || [[ $merge_with =~ $sha ]] || refuse "--merge-with $merge_with is no 40-character lower-case commit"
[ -n "$runner" ] || refuse "no --runner: give the path of the deployment's legion-remote-test.sh"
[ -f "$runner" ] || refuse "--runner $runner is no file"
[ -n "$namespace" ] || refuse "no --namespace: give the namespace the runner makes the Job in"
[[ $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || refuse "--namespace $namespace is no Kubernetes name"
[ -n "$project" ] || refuse "no --project: give the Job's project label"
[[ $project =~ ^[a-z][a-z0-9_-]*$ ]] || refuse "--project $project is no label value"
[ -n "$out" ] || refuse "no --out: give the log file the runner writes"
[ -d "$(dirname -- "$out")" ] || refuse "--out $out: its directory does not exist"
if [ "$kind" = compare ]; then
  shards=${shards:-4}
  [[ $shards =~ ^[1-9][0-9]*$ ]] || refuse "--shards $shards is no positive whole number"
else
  [ -z "$texts" ] || refuse "--texts is for --kind compare"
  [ -z "$shards" ] || refuse "--shards is for --kind compare"
fi
label=""
if [ "$kind" = census ]; then
  [ -n "$census_set" ] || refuse "no --set: name census set 1 or 2"
  [[ $census_set =~ ^[12]$ ]] || refuse "--set $census_set is not 1 or 2"
  label=" set $census_set"
  [ "$census_set" = 1 ] || default_mem_request=1Gi default_pg_mem_request=512Mi
elif [ "$kind" = old-new ]; then
  [ -n "$census_set" ] || refuse "no --set: name the set generated, census1 or census2"
  [[ $census_set =~ ^(generated|census1|census2)$ ]] || refuse "--set $census_set is not generated, census1 or census2"
  label=" set $census_set"
else
  [ -z "$census_set" ] || refuse "--set is for --kind census or old-new"
fi
if [ "$kind" = browser ] || [ "$kind" = census ] || [ "$kind" = old-new ]; then
  shard=${shard:-1/1}
  [[ $shard =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] && [ "${BASH_REMATCH[1]}" -le "${BASH_REMATCH[2]}" ] ||
    refuse "--shard $shard is no I/N with 1 <= I <= N"
  [ "$shard" = 1/1 ] || label+=" shard $shard"
else
  [ -z "$shard" ] || refuse "--shard is for --kind browser, census or old-new"
fi
if [ "$kind" = browser ]; then
  [ -z "$rows" ] || label+=" narrowed"
else
  [ -z "$rows" ] || refuse "--rows is for --kind browser"
fi
# A given --cpus or --mem sets that request to its limit, as the runner does.
[ -z "$cpus" ] || default_cpu_request=$cpus
[ -z "$mem" ] || default_mem_request=$mem
cpus=${cpus:-$default_cpus} mem=${mem:-$default_mem} work_disk=${work_disk:-$default_work_disk}
expect_secs=${expect_secs:-$default_expect} deadline=${deadline:-$default_deadline}
[[ $cpus =~ ^[1-9][0-9]*$ ]] || refuse "--cpus $cpus is no positive whole number"
for pair in "mem:$mem" "work-disk:$work_disk"; do
  [[ ${pair#*:} =~ ^[1-9][0-9]*(Gi|Mi)$ ]] || refuse "--${pair%%:*} ${pair#*:} is no whole number of Gi or Mi"
done
for pair in "expect-secs:$expect_secs" "deadline:$deadline"; do
  [[ ${pair#*:} =~ ^[1-9][0-9]*$ ]] || refuse "--${pair%%:*} ${pair#*:} is no positive whole number of seconds"
done
[ "$expect_secs" -le "$deadline" ] || refuse "--expect-secs $expect_secs is above --deadline $deadline"
title=${title:-"$kind ${head:0:12}"}$label

# The Job's command. The inputs are exported first, each quoted for bash; the rest is fixed text.
inputs=$(printf 'export JOB_KIND=%q JOB_HEAD=%q JOB_BASE=%q JOB_TOOLS=%q JOB_MERGE_WITH=%q JOB_SHARDS=%q JOB_TEXTS=%q JOB_SHARD=%q JOB_SET=%q JOB_ROWS=%q' \
  "$kind" "$head" "$base" "$tools" "$merge_with" "$shards" "$texts" "$shard" "$census_set" "$rows")
read -r -d '' bootstrap <<'EOF'
echo "JOB_INPUTS kind=$JOB_KIND head=$JOB_HEAD base=$JOB_BASE tools=$JOB_TOOLS merge_with=${JOB_MERGE_WITH:-none}"
[ -n "${RUNNER_TEMP:-}" ] && [ -d "$RUNNER_TEMP" ] || { echo 'JOB_STAGE_FAILED tools-fetch: RUNNER_TEMP, the test user directory, is unset or no directory'; exit 90; }
tools=$RUNNER_TEMP/tools
repo=$(git -C /work/src remote get-url origin) || { echo 'JOB_STAGE_FAILED tools-fetch: /work/src has no origin'; exit 90; }
# Only git's transport gets the origin URL. What the Job prints names the repository alone, and
# git's own messages, which repeat the URL or its host in their own spelling, have each replaced.
name=${repo%/}; name=${name%.git}
case $name in
  *://*) host=${name#*://}; host=${host#*@}; host=${host%%/*}; name=${name#*://}; name=${name#*@}; name=${name#*/} ;;
  *) host=${name#*@}; host=${host%%:*}; name=${name#*@}; name=${name#*:} ;;
esac
host=${host%%:*}
host_pattern=$(printf '%s' "$host" | sed -E 's/[][\.^$*+?(){}|/]/\\&/g')
fetched=$({ git init -q "$tools" && git -C "$tools" remote add origin "$repo" &&
  git -C "$tools" fetch -q --depth 1 origin "$JOB_TOOLS" &&
  git -C "$tools" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD; } 2>&1) ||
  { printf '%s\n' "$fetched" | sed -E "s#[[:alpha:]][[:alnum:]+.-]*://[^[:space:]'\"]+#$name#g; s#[^[:space:]'\"@]+@[^[:space:]'\":/]+:[^[:space:]'\"]+#$name#g; s#(^|[^[:alnum:].-])$host_pattern(:[0-9]+)?([^[:alnum:].-]|$)#\\1$name\\3#g"
    echo "JOB_STAGE_FAILED tools-fetch: cannot check out $JOB_TOOLS of $name at $tools"; exit 90; }
tools_head=$(git -C "$tools" rev-parse HEAD)
[ "$tools_head" = "$JOB_TOOLS" ] || { echo "JOB_STAGE_FAILED tools-commit: $tools is $tools_head, not $JOB_TOOLS"; exit 91; }
echo "Verified exact tools commit $tools_head at $tools"
exec python3 -u "$tools/jobs/$JOB_KIND.py"
EOF

args=(--ref "$head" --namespace "$namespace" --project "$project" --cpus "$cpus" --cpu-request "$default_cpu_request"
  --mem "$mem" --mem-request "$default_mem_request" --postgres-mem-request "$default_pg_mem_request" --work-disk "$work_disk"
  --expect-secs "$expect_secs" --deadline "$deadline" --title "$title" --out "$out" --artifacts /work/out)
[ "$kind" != browser ] || args+=(--browser)
[ -z "$owner" ] || args+=(--owner "$owner")
[ "$dry_run" = 0 ] || args+=(--dry-run)
printf 'launch.sh: %s%s at %s%s, tools %s, through %s\n' "$kind" "$label" "$head" "${merge_with:+ merged with $merge_with}" "$tools" "$runner" >&2
exec bash "$runner" "${args[@]}" --sh "$inputs"$'\n'"$bootstrap"
