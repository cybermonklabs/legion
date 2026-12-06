#!/usr/bin/env bash
# The fixtures of the tests of ci-ok-replace.sh's verdict and wait modes: a stand-in GitHub (`gh`),
# `git`, clock (`date`) and `sleep` first on the PATH of each process of the script, a copy of the
# workflow tree whose ci.yaml declares the selector's inputs, and the helpers each case drives the
# real script with and reads its answers through. The classes are the script's own, read from the
# records, annotations and logs GitHub recorded (tests/ci/ci-ok-replace, whose README.md gives each
# file's command); each change a case makes to one is named beside it as a stated mutation, and no
# fixture file is edited.
#
# Sourced, never run, by ci-ok-replace-work.test.sh and its case files, and in a subshell by
# ci-ok.test.sh's producer-to-consumer cases. The caller sets wk_dir to its .github/scripts
# directory and wk_root to scratch of its own, and has sourced test-lib.sh (check, is, contains).
# Sourcing writes the stand-ins and tree under wk_root and sets no trap or shell option; the
# caller removes wk_root. WK_DEBUG makes wk_verdict and wk_wait print each read on stderr.

wk_fixtures=$wk_dir/../../tests/ci/ci-ok-replace

# wk_group <fi|ft|fu|ff>: the case's merge group, its run before and its event: F-i (run
# 47251097814, whose `test / test` was cancelled from outside), F-t (run 46755306161, whose
# `dispatch-browser / shard (3)` lost its runner and whose merge job followed it), F-u (run
# 47368667220, a pull-request run whose matrix jobs ran and were skipped, its jobs list taken as a
# merge group's, a stated mutation) or F-f (run 47554634390, superseded, likewise).
wk_group() {
  case $1 in
    'fi') wk_run_id=47251097814 wk_list_file=jobs-47251097814.json wk_head_sha=6e0db2eea80679b38125c53b1e5b428a8f0ea3d9
      wk_base_sha=6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 wk_branch=gh-readonly-queue/main/pr-6861-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 ;;
    ft) wk_run_id=46755306161 wk_list_file=jobs-46755306161.json wk_head_sha=570fcc253a89202b1de00cfd8ce5f4261c09ea5f
      wk_base_sha=e4cb76f8041b48d737748b80f7872211e12c720b wk_branch=gh-readonly-queue/main/pr-6057-e4cb76f8041b48d737748b80f7872211e12c720b ;;
    fu) wk_run_id=47368667220 wk_list_file=jobs-47368667220.json wk_head_sha=19c7a6709581852396af72ff237a362fb4726019
      wk_base_sha=6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 wk_branch=gh-readonly-queue/main/pr-7335-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 ;;
    ff) wk_run_id=47554634390 wk_list_file=jobs-47554634390.json wk_head_sha=466edb1465096d2fda007bd162bdcb9c06894526
      wk_base_sha=6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 wk_branch=gh-readonly-queue/main/pr-7292-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 ;;
  esac
  wk_head_ref=refs/heads/$wk_branch
}
wk_group 'fi'
# F-a, `test / test` of F-i, cancelled from outside at 02:56:01Z; the first read is at 02:57:00Z.
wk_fa=144773559520
# F-b, `dispatch-browser / shard (3)` of F-t, a lost runner (form 2); F-c, `daemon-go /
# daemon-go-race (leg 4)`, a lost runner whose log answered 404 (form 3); and F-h, a `test / test`
# that failed on its own.
wk_fb=143030674554
wk_fc=140956701409
wk_fh=143634541770
wk_t0=$(date -u -d 2026-12-04T02:57:00Z +%s)
wk_real_date=$(command -v date)

mkdir -p "$wk_root/bin"
cat > "$wk_root/bin/gh" <<'GH'
#!/usr/bin/env bash
# The stand-in GitHub, its files in $WK_GH. It logs each call's arguments to $WK_GH/calls, one a
# line, and answers as gh answers, a list through --paginate whole (30 items without it), each
# result of --jq printed as gh prints it:
#   repos/o/r/actions/runs/<id>/jobs?filter=latest...     latest-jobs/<id>.json, the jobs
#   repos/o/r/actions/runs/<id>/attempts/1/jobs...        attempt1-jobs/<id>.json, the jobs
#   repos/o/r/actions/runs/<id>/attempts/1                attempt1/<id>.json, the run object
#   repos/o/r/actions/runs/<id>/artifacts...              artifacts/<id>.json, the artifacts, or
#                                                         with artifacts/<id>.refused GitHub's 502
#   repos/o/r/actions/runs/<id>                           run/<id>.json
#   repos/o/r/actions/artifacts/<a>/zip (or its URL)      zips/<a>.zip, the bytes (none: it fails)
#   repos/o/r/actions/workflows/ci.yaml/runs...           runlist.json, the runs
#   repos/o/r/check-runs/<id>/annotations...              annotations/<id>.json (none without it)
#   repos/o/r/actions/jobs/<id>/logs                      logs/<id>, else logs/<id>.answer's status
#   POST repos/o/r/actions/workflows/ci.yaml/dispatches   dispatch/<n> for the n-th dispatch:
#                                                         `http <file>` (a captured answer, as
#                                                         `gh api -i` prints it), or `real`: the
#                                                         real gh against gh-read-stand-in.py
#   rate_limit                                            every budget far from spent
# Any other call fails by name.
# The jobs, run and list files are read as of the stand-in clock: a file `<file>.at-<epoch>` with
# the latest epoch at or before the clock is answered in place of the file itself, so one process
# that reads again and again (the wait) sees a run go on.
set -euo pipefail
printf '%s\n' "$*" >> "$WK_GH/calls"
route='' filter='' method=GET paginate='' previous=''
for argument in "${@:2}"; do
  case $previous in
    --jq) filter=$argument ;;
    --method | -X) method=$argument ;;
    -H | -f | -F) ;;
    *)
      case $argument in
        --paginate) paginate=yes ;;
        -*) ;;
        *) [ -n "$route" ] || route=$argument ;;
      esac
      ;;
  esac
  previous=$argument
done
route=${route#https://api.github.com/}
path=${route%%\?*}
# pick <file>: the file as of the stand-in clock.
pick() {
  local now best='' f at
  now=$(cat "$WK_GH/clock")
  for f in "$1".at-*; do
    [ -e "$f" ] || continue
    at=${f##*.at-}
    if [ "$at" -le "$now" ] && { [ -z "$best" ] || [ "$at" -gt "${best##*.at-}" ]; }; then best=$f; fi
  done
  printf '%s\n' "${best:-$1}"
}
# list <file> <key>: the file's array as GitHub's object of a list.
list() {
  local items file
  file=$(pick "$1")
  if [ -e "$file" ]; then items=$(jq -c . "$file"); else items='[]'; fi
  [ -n "$paginate" ] || items=$(jq -c '.[:30]' <<<"$items")
  jq -c --arg key "$2" '{total_count: length, ($key): .}' <<<"$items" | answer
}
answer() { if [ -n "$filter" ]; then jq -r -c "$filter"; else cat; fi; }
case $1:$method:$path in
  api:GET:rate_limit)
    jq -r "${filter:-.}" <<< '{"resources": {"core": {"limit": 15000, "remaining": 13927, "reset": 1796498511}, "graphql": {"limit": 5000, "remaining": 4990, "reset": 1796498511}}}'
    ;;
  api:GET:repos/o/r/actions/runs/*/attempts/1/jobs)
    id=${path#repos/o/r/actions/runs/}
    id=${id%%/*}
    list "$WK_GH/attempt1-jobs/$id.json" jobs
    ;;
  api:GET:repos/o/r/actions/runs/*/attempts/1)
    id=${path#repos/o/r/actions/runs/}
    id=${id%%/*}
    file=$(pick "$WK_GH/attempt1/$id.json")
    if [ ! -e "$file" ]; then echo "gh: Not Found (HTTP 404)" >&2; exit 1; fi
    answer < "$file"
    ;;
  api:GET:repos/o/r/actions/runs/*/jobs)
    id=${path#repos/o/r/actions/runs/}
    id=${id%%/*}
    list "$WK_GH/latest-jobs/$id.json" jobs
    ;;
  api:GET:repos/o/r/actions/runs/*/artifacts)
    id=${path#repos/o/r/actions/runs/}
    id=${id%%/*}
    if [ -e "$WK_GH/artifacts/$id.refused" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    list "$WK_GH/artifacts/$id.json" artifacts
    ;;
  api:GET:repos/o/r/actions/runs/*)
    id=${path#repos/o/r/actions/runs/}
    if [ ! -e "$WK_GH/run/$id.json" ]; then echo "gh: Not Found (HTTP 404)" >&2; exit 1; fi
    answer < "$WK_GH/run/$id.json"
    ;;
  api:GET:repos/*/actions/artifacts/*/zip)
    id=${path#*/actions/artifacts/}
    id=${id%%/*}
    cat "$WK_GH/zips/$id.zip"
    ;;
  api:GET:repos/o/r/actions/workflows/ci.yaml/runs)
    list "$WK_GH/runlist.json" workflow_runs
    ;;
  api:GET:repos/o/r/check-runs/*/annotations)
    id=${path#repos/o/r/check-runs/}
    id=${id%%/*}
    if [ -e "$WK_GH/annotations/$id.json" ]; then jq -c "${filter:-.}" "$WK_GH/annotations/$id.json"; fi
    ;;
  api:GET:repos/o/r/actions/jobs/*/logs)
    case " $* " in
      *" --allow-escape-sequences "*) ;;
      *)
        echo "the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway" >&2
        exit 1
        ;;
    esac
    id=${path#repos/o/r/actions/jobs/}
    id=${id%%/*}
    if [ -e "$WK_GH/logs/$id" ]; then cat "$WK_GH/logs/$id"; exit 0; fi
    if [ -e "$WK_GH/logs/$id.answer" ]; then
      echo "gh: HTTP $(sed -n '1s|^HTTP/[0-9.]* \([0-9]*\).*|\1|p' "$WK_GH/logs/$id.answer")" >&2
      exit 1
    fi
    echo "gh: Not Found (HTTP 404)" >&2
    exit 1
    ;;
  api:POST:repos/o/r/actions/workflows/ci.yaml/dispatches)
    n=$(grep -c -e '--method POST' "$WK_GH/calls")
    read -r kind file < "$WK_GH/dispatch/$n"
    case $kind in
      http)
        # As `gh api -i` prints a captured answer: the status, the headers and the body on stdout,
        # and for an error status gh's own line on stderr, exit 1.
        sed 's/}gh: .*$/}/' "$file"
        if [ "$(sed -n '1s|^HTTP/[0-9.]* \([0-9]*\).*|\1|p' "$file")" -ge 400 ]; then
          grep -o 'gh: .*$' "$file" >&2 || true
          exit 1
        fi
        ;;
      real)
        exec env GH_HOST=github.localhost GH_TOKEN=t GH_CONFIG_DIR="$WK_REAL/config" GH_NO_UPDATE_NOTIFIER=1 \
          GH_PROMPT_DISABLED=1 HTTP_PROXY="http://127.0.0.1:$(cat "$WK_REAL/port")" \
          http_proxy="http://127.0.0.1:$(cat "$WK_REAL/port")" NO_PROXY= no_proxy= "$(cat "$WK_REAL/gh")" "$@"
        ;;
    esac
    ;;
  *)
    echo "stand-in gh: an unexpected call: gh $*" >&2
    exit 2
    ;;
esac
GH
cat > "$wk_root/bin/git" <<'GIT'
#!/usr/bin/env bash
# The stand-in `git ls-remote`: the lines of $WK_GH/refs (`<sha>\t<ref>`) for the refs asked. With
# WK_GIT_SECONDS set, it answers that many real seconds late (`sleep` on PATH is the stand-in
# clock's), so a case can hold a verdict between its decision and its dispatch, where the WK3 read
# of the branch is.
set -euo pipefail
printf 'git %s\n' "$*" >> "$WK_GH/calls"
[ "${1:-}" = ls-remote ] || { echo "stand-in git: an unexpected call: git $*" >&2; exit 2; }
[ -z "${WK_GIT_SECONDS:-}" ] || command -p sleep "$WK_GIT_SECONDS"
for ref in "${@:3}"; do awk -F '\t' -v ref="$ref" '$2 == ref' "$WK_GH/refs"; done
GIT
cat > "$wk_root/bin/date" <<DATE
#!/usr/bin/env bash
# The stand-in clock: \`date -u +%s\` and \`date +%s\` answer \$WK_GH/clock; anything else is the real date.
case "\$*" in
  '-u +%s' | '+%s') cat "\$WK_GH/clock" ;;
  *) exec "$wk_real_date" "\$@" ;;
esac
DATE
cat > "$wk_root/bin/sleep" <<'SLEEP'
#!/usr/bin/env bash
# The stand-in sleep: moves the stand-in clock on by its seconds, at once.
seconds=${1%%.*}
echo $(($(cat "$WK_GH/clock") + ${seconds:-0})) > "$WK_GH/clock"
SLEEP
chmod +x "$wk_root/bin/gh" "$wk_root/bin/git" "$wk_root/bin/date" "$wk_root/bin/sleep"

# The tree the cases read: the checkout's workflow files, its ci.yaml declaring `replaces-run` and
# `job` beside `attempt`, and the checkout's .github/wait-in-place-producers.yaml, which names the
# producers a job waits for in place: since INFRA-7838 both fallbacks wait so for ci-images, with
# no needs: edge to it in ci.yaml, so a tree without the map would owe neither of them.
wk_checkout=$wk_dir/../workflows/ci.yaml
mkdir -p "$wk_root/declared/.github"
cp -R "$wk_dir/../workflows" "$wk_root/declared/.github/workflows"
cp "$wk_dir/../wait-in-place-producers.yaml" "$wk_root/declared/.github/wait-in-place-producers.yaml"
yq -i '.on.workflow_dispatch.inputs["replaces-run"] = {"type": "string", "required": false}
  | .on.workflow_dispatch.inputs.job = {"type": "string", "required": false}' "$wk_root/declared/.github/workflows/ci.yaml"
wk_declared=$wk_root/declared/.github/workflows/ci.yaml

# wk_case <name> [<group>]: a case of its own, as its `case:` line names it, on F-i's group unless
# it names another, with a fresh stand-in GitHub, a fresh state directory, the clock at the first
# read, the group's branch at its head, and the tree that declares the inputs.
wk_case() {
  echo "case: $1"
  wk_group "${2:-fi}"
  rm -rf "$wk_root/gh" "$wk_root/state" "$wk_root/runner-temp" "$wk_root/tree" "$wk_root/jobs.json"
  mkdir -p "$wk_root/gh"/{latest-jobs,attempt1,attempt1-jobs,artifacts,run,zips,annotations,logs,dispatch} \
    "$wk_root/state" "$wk_root/runner-temp"
  : > "$wk_root/gh/calls"
  echo "$wk_t0" > "$wk_root/gh/clock"
  printf '%s\t%s\n' "$wk_head_sha" "$wk_head_ref" > "$wk_root/gh/refs"
  wk_workflow=$wk_declared
  wk_jobs=$wk_root/jobs.json
}

# wk_also <name>: a case that goes on from the one before it, on the same state, as its `case:`
# line names it.
wk_also() { echo "case: $1"; }

# wk_tree: the case reads a copy of the declared tree of its own, which it changes.
wk_tree() {
  mkdir -p "$wk_root/tree"
  cp -R "$wk_root/declared/.github" "$wk_root/tree/.github"
  wk_workflow=$wk_root/tree/.github/workflows/ci.yaml
}

# The jq definitions the cases' programs take: `to($c)` makes a job end with that conclusion, or run
# (`in_progress`, `queued`); `job($name; $c)` and `jobs($regex; $c)` do it to the jobs so named;
# `set($name; f)` changes the job so named; `keep($regex)` keeps the jobs so named alone; and
# `never_ran` is a job a cancel ended before a runner took it, as F-o's record shows one
# (`runner_name` empty, no step, `started_at` equal to `created_at`).
wk_jq='
def to($c):
  if $c == "in_progress" or $c == "queued" then .status = $c | .conclusion = null | .completed_at = null
  else .status = "completed" | .conclusion = $c | .completed_at = (.completed_at // "2026-12-04T03:00:00Z") end;
def job($name; $c): map(if .name == $name then to($c) else . end);
def jobs($regex; $c): map(if (.name | test($regex)) then to($c) else . end);
def set($name; f): map(if .name == $name then f else . end);
def keep($regex): map(select(.name | test($regex)));
def never_ran: to("cancelled") | .runner_name = "" | .steps = [] | .started_at = .created_at;
def small: keep("^(changes|pr-title|priority-conflicts|ci-images|tool-fallback|tool-fallback-arm|browser-image|worker-image|envoy-go-race|ci-ok)$|^(lint|test|typecheck|daemon-go) / ");
'

# wk_before [<jq program> [<jq option>...]]: the case's run before, its group's jobs list with
# `cancel-started` and the merge job of each caller of dispatch-browser.yaml taken out, and for F-i
# the force-cancel of 03:11:53Z taken out (the mutations the header of ci-ok-replace-work.test.sh
# names), then changed by the program (a stated mutation where a case gives one). The jobs taken
# out are jobs this tree removed (INFRA-7845 removed cancel-started; INFRA-7837 removed
# dispatch-browser.yaml's merge job), so a run before lists the jobs this tree judges. The jobs
# route of the run answers the same list.
wk_before() {
  local program=${1:-.}
  [ "$#" -eq 0 ] || shift
  jq -c "$wk_jq"'map(select(.name != "cancel-started"
      and (.name | test("^(dispatch-browser|dispatch-browser-pr|dispatch-references) / merge$") | not)))
    | map(if .completed_at == "2026-12-04T03:11:53Z" and .name != "test / test" then to("success") else . end)
    | '"$program" "$@" "$wk_fixtures/$wk_list_file" > "$wk_jobs"
  cp "$wk_jobs" "$wk_root/gh/latest-jobs/$wk_run_id.json"
}

# wk_record <captured job id> [<jq program>]: the job object captured under that id as a job of the
# case's run before (its run_id made the run's), changed by the program (a stated mutation).
wk_record() { jq -c --argjson run "$wk_run_id" "$wk_jq"".run_id = \$run | ${2:-.}" "$wk_fixtures/job-$1.json"; }

# wk_annotate <job id> <captured job id>: GitHub answers that captured job's annotations, and no
# log, for the job.
wk_annotate() { cp "$wk_fixtures/annotations-$2.json" "$wk_root/gh/annotations/$1.json"; }

# wk_annotations <job id> <message>...: GitHub answers those failure annotations, and no other, for
# the job.
wk_annotations() {
  local id=$1
  shift
  jq -n '[$ARGS.positional[] | {annotation_level: "failure", message: .}]' --args "$@" > "$wk_root/gh/annotations/$id.json"
}

# wk_serve <captured job id> [<as id>]: GitHub answers that job's captured annotations and log (or
# its log's answer), under the other id where one is given.
wk_serve() {
  local to=${2:-$1}
  cp "$wk_fixtures/annotations-$1.json" "$wk_root/gh/annotations/$to.json"
  if [ -e "$wk_fixtures/job-$1.log" ]; then cp "$wk_fixtures/job-$1.log" "$wk_root/gh/logs/$to"; fi
  if [ -e "$wk_fixtures/job-$1.log.answer" ]; then cp "$wk_fixtures/job-$1.log.answer" "$wk_root/gh/logs/$to.answer"; fi
}

# The commit the changes job's base step finds, which it hands on as its output `base`: a stand-in
# sha, distinct from every group's event base (wk_base_sha), so a record that holds the event's
# base where it holds this one fails.
wk_changes_base=3333333333333333333333333333333333333333

# wk_writer <file> [<output>=<value>...]: runs the real writer of changes-outputs.json, the last
# step of changes, on an environment holding every output of ci.yaml's changes job, `false` but
# `base`, which is wk_changes_base, and the ones named. `base` is a sha and no job's selection.
wk_writer() {
  local file=$1 pair name reading
  shift
  local -a assignments=()
  reading=$(python3 "$wk_dir/workflow_paths.py" "$wk_checkout")
  while IFS= read -r name; do
    if [ "$name" = base ]; then assignments+=("base=$wk_changes_base"); else assignments+=("$name=false"); fi
  done < <(jq -r '.outputs | keys[]' <<<"$reading")
  for pair in "$@"; do assignments+=("$pair"); done
  env "${assignments[@]}" CI_OK_WORKFLOW="$wk_checkout" "$wk_dir/changes-outputs.sh" "$file" > /dev/null
}

# wk_listed <run id> <artifact id> <name> <created at> <file> <member>: the run's artifact of that
# name, F-l's artifact object with its name, id, URL and time made those (a stated mutation), whose
# zip holds the file as that member; the run's list of artifacts holds it after those before it.
wk_listed() {
  local run=$1 id=$2 name=$3 at=$4
  python3 - "$wk_root/gh/zips/$id.zip" "$5" "$6" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as archive:
    archive.write(sys.argv[2], sys.argv[3])
PY
  jq -c --argjson id "$id" --arg name "$name" --arg at "$at" --argjson run "$run" \
    '.artifacts[0] | .id = $id | .name = $name | .created_at = $at | .updated_at = $at
     | .url = "https://api.github.com/repos/o/r/actions/artifacts/\($id)"
     | .archive_download_url = "https://api.github.com/repos/o/r/actions/artifacts/\($id)/zip"
     | .workflow_run.id = $run' "$wk_fixtures/artifacts-47251097814-ci-filters.json" > "$wk_root/gh/artifact.json"
  if [ -e "$wk_root/gh/artifacts/$run.json" ]; then
    jq -c --slurpfile a "$wk_root/gh/artifact.json" '. + $a' "$wk_root/gh/artifacts/$run.json" > "$wk_root/gh/artifacts.next"
  else
    jq -c -s . "$wk_root/gh/artifact.json" > "$wk_root/gh/artifacts.next"
  fi
  mv "$wk_root/gh/artifacts.next" "$wk_root/gh/artifacts/$run.json"
}

# wk_artifact <run id> <artifact id> <created at> [<output>=<value>...]: the run's changes-outputs
# artifact (wk_listed), whose zip holds the writer's changes-outputs.json with those outputs.
wk_artifact() {
  local run=$1 id=$2 at=$3
  shift 3
  mkdir -p "$wk_root/gh/outputs"
  wk_writer "$wk_root/gh/outputs/$id.json" "$@"
  wk_listed "$run" "$id" changes-outputs "$at" "$wk_root/gh/outputs/$id.json" changes-outputs.json
}

# wk_base_artifact <artifact id> <created at> <text>: the run before's changes-base artifact
# (wk_listed), whose zip holds changes-base.txt with that text on one line, as the base step of
# changes writes the commit it found.
wk_base_artifact() {
  mkdir -p "$wk_root/gh/bases"
  printf '%s\n' "$3" > "$wk_root/gh/bases/$1.txt"
  wk_listed "$wk_run_id" "$1" changes-base "$2" "$wk_root/gh/bases/$1.txt" changes-base.txt
}

# wk_base_unknown <cause> [<warning regex>]: the case's two reads, the second after an upload
# that succeeded, of a run before whose changes-base proves nothing: each exits 0 and gives every
# judged job no-replacement with that cause, and neither writes a record nor dispatches.
# With a warning given, the first read must explain that invalid evidence on stderr.
wk_base_unknown() {
  wk_answer 1 200 $wk_r1
  for read in 1 2; do
    wk_verdict "$([ "$read" = 1 ] || echo success)"
    if [ "$read" = 1 ] && [ -n "${2:-}" ]; then
      check "the warning names the invalid listed evidence: $2" "$(contains "$wk_err" "$2")"
    fi
    check "read $read: exits 0, no-replacement naming the cause for every judged job, and no dispatch" \
      "$(is "$wk_status|$(wk_lines no-replacement)|$(wk_line changes)|$(wk_posts)" "0|$(wk_owed_all)|no-replacement	$1|0")"
    wk_tick
  done
  check "no record was written" "$(is "$(ls "$wk_root/state")" replace)"
}

# wk_before_artifact [<output>=<value>...]: the run before's changes-outputs artifact, made at
# 02:38:01Z inside its changes job (02:37:13Z to 02:38:06Z), with `test` selected unless the case
# names its own outputs.
wk_before_artifact() {
  local at=2026-12-04T02:38:01Z
  if [ "$#" -eq 0 ]; then set -- test=true; fi
  # Another group's artifact is made at its changes job's end, inside that job.
  [ "$wk_run_id" = 47251097814 ] || at=$(jq -r '.[] | select(.name == "changes") | .completed_at' "$wk_jobs")
  wk_artifact "$wk_run_id" 900001 "$at" "$@"
}

# wk_run_artifact <run id> <artifact id> [<output>=<value>...]: a replacement run's changes-outputs
# artifact, made at 03:00:30Z inside its changes job (03:00:01Z to 03:01:00Z).
wk_run_artifact() { wk_artifact "$1" "$2" 2026-12-04T03:00:30Z "${@:3}"; }

# wk_title <work> <attempt>: the replacement title of the run before, that work and attempt.
wk_title() { printf 'CI replacement: run %s, work %s, attempt %s, head %s' "$wk_run_id" "$1" "$2" "$wk_head_sha"; }

# wk_run <run id> <work> <attempt> <status> <conclusion> [<jq program>]: a replacement run at
# GitHub's attempt 1: F-j's run object as that run (its title the replacement title, the group's
# branch and head, its actor github-actions[bot]), and its jobs: the run before's list, each job
# with an id of its own, `changes` success at 03:00:01Z to 03:01:00Z and every other job skipped,
# changed by the program (the jobs the work runs).
wk_run() {
  local id=$1 work=$2 attempt=$3 status=$4 conclusion=$5
  jq -c --argjson id "$id" --arg title "$(wk_title "$work" "$attempt")" --arg branch "$wk_branch" --arg sha "$wk_head_sha" \
    --arg status "$status" --arg conclusion "$conclusion" \
    '.workflow_runs[0] | .id = $id | .name = "CI" | .display_title = $title | .head_branch = $branch | .head_sha = $sha
     | .event = "workflow_dispatch" | .status = $status | .conclusion = (if $conclusion == "" then null else $conclusion end)
     | .run_attempt = 1 | .actor.login = "github-actions[bot]" | .triggering_actor.login = "github-actions[bot]"' \
    "$wk_fixtures/dispatch-runs.json" > "$wk_root/gh/attempt1/$id.json"
  jq -c --argjson id "$id" "$wk_jq"'def add($name; $c): . as $all | . + [$all[0] | .name = $name | .id = ($id * 1000 + 500 + ($all | length)) | to($c)];
    to_entries | map(.value + {id: ($id * 1000 + .key), run_id: $id, runner_name: "", steps: []}
    | if .name == "changes" then .started_at = "2026-12-04T03:00:01Z" | .completed_at = "2026-12-04T03:01:00Z" | to("success")
      else .started_at = "2026-12-04T03:01:01Z" | .completed_at = "2026-12-04T03:01:01Z" | to("skipped") end)
    | '"${6:-.}" "$wk_jobs" > "$wk_root/gh/attempt1-jobs/$id.json"
}

# wk_id <run id> <job name>: that job's id in the replacement run.
wk_id() { jq -r --arg name "$2" '.[] | select(.name == $name) | .id' "$wk_root/gh/attempt1-jobs/$1.json"; }

# wk_list <run id>...: the run list of ci.yaml's dispatch runs shows those runs too.
wk_list() {
  local id
  [ -e "$wk_root/gh/runlist.json" ] || echo '[]' > "$wk_root/gh/runlist.json"
  for id in "$@"; do
    jq -c --slurpfile run "$wk_root/gh/attempt1/$id.json" '. + $run' "$wk_root/gh/runlist.json" > "$wk_root/gh/runlist.next"
    mv "$wk_root/gh/runlist.next" "$wk_root/gh/runlist.json"
  done
}

# wk_answer <n> <200 <run id>|204|422|real>: GitHub's answer to the n-th dispatch, F-k's capture; a
# 200 names the run (a stated mutation of its workflow_run_id and URLs); `real` is the answer of the
# real gh against gh-read-stand-in.py (wk_real_start in ci-ok-replace-work.test.sh).
wk_answer() {
  case $2 in
    200)
      sed "s/47556656231/$3/g" "$wk_fixtures/dispatch-answer-200.http" > "$wk_root/gh/dispatch/answer-$1.http"
      echo "http $wk_root/gh/dispatch/answer-$1.http" > "$wk_root/gh/dispatch/$1"
      ;;
    real) echo real > "$wk_root/gh/dispatch/$1" ;;
    *) echo "http $wk_fixtures/dispatch-answer-$2.http" > "$wk_root/gh/dispatch/$1" ;;
  esac
}
# The cause of a dispatch GitHub refused with F-k's 422.
wk_refused='GitHub refused the dispatch: 422 Unexpected inputs provided: ["replaces-run"]'

# wk_env <NAME=value>... <command>...: the command in the environment both modes run in, with the
# variables given: the stand-ins first on PATH, the case's run before, group and tree, its state
# directory, no retry delay, and none of the runner's limits or its cache of reads.
wk_env() {
  env -u JOB_TIMEOUT_MINUTES -u STEP_TIMEOUT_MINUTES -u RUNNER_SHUTDOWN_CACHE PATH="$wk_root/bin:$PATH" \
    WK_GH="$wk_root/gh" WK_REAL="$wk_root/real" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_SERVER_URL=https://github.com \
    GITHUB_RUN_ID=$wk_run_id BASE_SHA=$wk_base_sha HEAD_SHA=$wk_head_sha HEAD_REF=$wk_head_ref \
    CI_OK_REPLACE_STATE="$wk_root/state" GH_RETRY_SECONDS=0 CI_OK_WORKFLOW="$wk_workflow" "$@"
}

# wk_verdict [<MERGE_GROUP_WORK_UPLOAD>]: one read: `ci-ok-replace.sh verdict` on the run before,
# as the merge-group verdict calls it. Sets wk_out, wk_err and wk_status.
wk_verdict() {
  set +e
  wk_out=$(wk_env MERGE_GROUP_WORK_UPLOAD="${1:-}" CI_OK_REPLACE_POST_SECONDS=3 \
    "$wk_dir/ci-ok-replace.sh" verdict "$wk_jobs" 2> "$wk_root/err")
  wk_status=$?
  set -e
  wk_err=$(<"$wk_root/err")
  [ -z "${WK_DEBUG:-}" ] || printf "%s\n" "--- status $wk_status" "--- err" "$wk_err" "--- out" "$wk_out" >&2
}

# wk_tick [<seconds>]: the stand-in clock moves on, 60 seconds unless the case says otherwise.
wk_tick() { echo $(($(cat "$wk_root/gh/clock") + ${1:-60})) > "$wk_root/gh/clock"; }

# wk_posts: how many dispatches the stand-in GitHub was asked for in this case.
wk_posts() { grep -c -e '--method POST' "$wk_root/gh/calls" || true; }

# wk_post <n>: the arguments of the n-th dispatch, or nothing when there was none, so a case that
# finds no dispatch fails its check rather than stopping the harness.
wk_post() { awk -v n="$1" '/--method POST/ && ++seen == n' "$wk_root/gh/calls"; }

# wk_lines <state>: the jobs whose line has that state, sorted, one a line.
wk_lines() { awk -F '\t' -v s="$1" '$2 == s { print $1 }' <<<"$wk_out" | sort; }

# wk_line <job>: the rest of that job's line after its name.
wk_line() { awk -F '\t' -v j="$1" '$1 == j { sub(/^[^\t]*\t/, ""); print }' <<<"$wk_out"; }

# wk_states: every state the lines hold, sorted and unique, on one line.
wk_states() { awk -F '\t' '{ print $2 }' <<<"$wk_out" | sed '/^$/d' | sort -u | tr '\n' ' ' | sed 's/ $//'; }

# wk_ok: the read exited 0.
wk_ok() { is "$wk_status" 0; }

# wk_is_class <job> <row>: the read's class line of that job names the row, kind outside.
wk_is_class() { contains "$wk_err" "^ci-ok-replace: $1: $2 (outside)\$"; }

# wk_never_latest <run id>: true when the case read no attempt of that run but its attempt 1: no
# `actions/runs/<id>` and no `actions/runs/<id>/jobs` of its latest attempt.
wk_never_latest() {
  if grep -q -E "repos/o/r/actions/runs/$1(/jobs| |$)" "$wk_root/gh/calls"; then echo false; else echo true; fi
}

# wk_stamp <epoch> <file>...: each file, as written now, is what the stand-in answers from that
# moment of its clock on; the case then writes what it answers before it.
wk_stamp() {
  local at=$1 file
  shift
  for file in "$@"; do mv "$file" "$file.at-$at"; done
}

# The jobs of the work `test` in the run before: `test / test` and `test / tooling-checks`.
wk_test_jobs=$'test / test\ntest / tooling-checks'
# The first replacement run of a case, and the second.
wk_r1=47400000001
wk_r2=47400000002

# wk_test_dispatched [<answer>...]: the work `test` of F-a, on F-i's jobs that the small list keeps,
# read twice at the first read: the record asked for, then dispatched once its upload succeeded
# (the two calls the wait makes around the upload step, in one minute). The first dispatch is
# answered 200 with replacement 1 unless the case gives another answer.
wk_test_dispatched() {
  wk_before 'small'
  wk_serve $wk_fa
  wk_before_artifact
  if [ "$#" -eq 0 ]; then set -- 200 $wk_r1; fi
  wk_answer 1 "$@"
  wk_verdict
  wk_verdict success
}

# wk_dispatched [<output>=<value>...]: the run before's changes-outputs artifact with those outputs
# (wk_before_artifact), GitHub answering the first dispatch 200 with replacement 1, and the two
# reads of the first minute around the upload: the record asked for, then the work dispatched.
wk_dispatched() {
  wk_before_artifact "$@"
  wk_answer 1 200 $wk_r1
  wk_verdict
  wk_verdict success
}

# wk_spent_r1: replacement 1 of the work test runs on with its test / test cancelled from outside
# before it started (CL7), and the clock a minute on, at the read that follows.
wk_spent_r1() {
  wk_run $wk_r1 test 1 in_progress '' 'job("test / test"; "cancelled") | job("test / tooling-checks"; "in_progress")'
  wk_tick
}

# wk_source <command>...: runs the command in a subshell that has sourced ci-ok-replace.sh, on the
# case's tree, with a scratch directory of its own.
wk_source() {
  (
    replace_scratch=$(mktemp -d "$wk_root/reader.XXXXXX")
    export CI_OK_WORKFLOW=$wk_workflow
    # shellcheck source=.github/scripts/ci-ok-replace.sh
    source "$wk_dir/ci-ok-replace.sh"
    "$@"
  )
}

# wk_changes_lost [<jq program> [<jq option>...]]: the run before whose changes lost its runner
# (F-b's record as changes: its form 2 as GitHub recorded it, a stated mutation) and whose every
# other judged job ended skipped, as each job that needs changes does when it did not succeed; and
# dispatch-browser listed under its own id alone, skipped, as GitHub lists a caller it skipped whole
# (a stated mutation of F-i, which lists its leaves). The program changes it further.
wk_changes_lost() {
  local program=${1:-.}
  [ "$#" -eq 0 ] || shift
  wk_before '(map(select(.name == "dispatch-browser / binaries")) | map(.name = "dispatch-browser" | .id = 144781054000)) as $db
    | small + $db
    | map(if .name == "changes" then $fb elif .name == "ci-ok" or .name == "pr-title" then . else to("skipped") end)
    | '"$program" --argjson fb "$(wk_record $wk_fb '.name = "changes"')" "$@"
  wk_serve $wk_fb
}
# The jobs a replacement of the work changes runs on every change: ci.yaml's ALWAYS_RUN, changes
# among them, which wk_run already ends `success`.
wk_always='jobs("^(lint / .*|priority-conflicts)$"; "success")'

# wk_changes_dispatched [<jq program> [<jq option>...]]: the work changes, read and dispatched as
# wk_test_dispatched reads the work test.
wk_changes_dispatched() {
  wk_changes_lost "$@"
  wk_answer 1 200 $wk_r1
  wk_verdict
  wk_verdict success
}

# wk_caller_skipped_whole [<output>=<value>...]: changes and test / test both lost their runners;
# the replacement completed with its caller test listed once, skipped whole, and those outputs.
# The stated mutations are those of "work: WK13 a recovered changes that skips a caller whole
# replaces its lost leaf"; the caller's selection decides whether that skip replaces its leaf.
wk_caller_skipped_whole() {
  wk_changes_lost 'set("test / test"; $fc)' --argjson fc "$(wk_record $wk_fc '.name = "test / test"')"
  wk_serve $wk_fc
  wk_answer 1 200 $wk_r1
  wk_verdict
  wk_verdict success
  wk_run $wk_r1 changes 1 completed success "$wk_always"' | (map(select(.name == "test / test")) | map(.name = "test" | .id = 474000000019)) as $t
  | map(select(.name | startswith("test / ") | not)) + $t'
  wk_run_artifact $wk_r1 900101 "$@"
  wk_tick
  wk_verdict success
}

# wk_owed_all: every job of the run before the verdict judges, sorted: what the work changes owes.
wk_owed_all() { jq -r '[.[] | select(.name != "ci-ok" and .name != "pr-title") | .name] | sort[]' "$wk_jobs"; }

# The sibling of F-t's lost shard (3), dispatch-browser / shard (5), job 143030674560 of F-t.
wk_shard5=143030674560
# wk_shard5_running: a jq program of F-t's run before: shard (5) still runs (a stated mutation).
wk_shard5_running='job("dispatch-browser / shard (5)"; "in_progress")'
# The cause of every line once shard (5) of the run before failed on its own.
wk_shard5_failed='the group fails already: dispatch-browser / shard (5) failed'
# wk_shard5_fails [<jq program>]: F-t's run before, changed by the program, once shard (5) has ended
# `failure` on its own: F-h's record under shard (5)'s name and id (the same job, ended), its
# answers served under that id (stated mutations).
wk_shard5_fails() {
  wk_before "${1:-.}"' | set("dispatch-browser / shard (5)"; . as $job | $fh | .id = $job.id | .name = $job.name)' \
    --argjson fh "$(wk_record $wk_fh)"
  wk_serve $wk_fh $wk_shard5
}

# wk_wait [<MERGE_GROUP_WORK_UPLOAD>]: one step of the action .github/actions/ci-ok-replace:
# `ci-ok-replace.sh wait`, with the action's environment, a stand-in RUNNER_TEMP and GITHUB_OUTPUT,
# and the cache of reads the action's two wait steps share under that RUNNER_TEMP. Sets wk_out (the
# replacements file it wrote), wk_output (its step outputs), wk_err and wk_status.
wk_wait() {
  : > "$wk_root/runner-temp/github-output"
  set +e
  wk_env MERGE_GROUP_WORK_UPLOAD="${1:-}" CI_OK_HOLD_AGE_SECONDS=10200 CI_OK_HOLD_RUN_SECONDS=3330 \
    RUNNER_TEMP="$wk_root/runner-temp" GITHUB_OUTPUT="$wk_root/runner-temp/github-output" \
    RUNNER_SHUTDOWN_CACHE="$wk_root/runner-temp/ci-ok-replace-cache" \
    "$wk_dir/ci-ok-replace.sh" wait > /dev/null 2> "$wk_root/err"
  wk_status=$?
  set -e
  wk_out=$(cat "$wk_root/runner-temp/ci-ok-replace/replacements" 2> /dev/null || true)
  wk_output=$(<"$wk_root/runner-temp/github-output")
  wk_err=$(<"$wk_root/err")
  [ -z "${WK_DEBUG:-}" ] || printf "%s\n" "--- status $wk_status" "--- err" "$wk_err" "--- out" "$wk_out" >&2
}

# wk_reads: how many times the case read the jobs of the run before.
wk_reads() { grep -c -F "repos/o/r/actions/runs/$wk_run_id/jobs?filter=latest&per_page=30" "$wk_root/gh/calls" || true; }
