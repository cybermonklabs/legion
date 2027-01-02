#!/usr/bin/env bash
set -euo pipefail
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
fixture_zip=$(realpath -- "${2:?fixture ZIP writer}")
mode=${1:-inventory}
signer=publish
if [[ $mode == split-deadlines ]]; then
  signer=publish_worker
  [[ $(yq -er '.jobs.freshness.timeout-minutes' "$scripts/../workflows/worker-image.yaml") == 5 ]]
  [[ $(yq -er '.jobs.publish_worker.timeout-minutes' "$scripts/../workflows/worker-image.yaml") == 15 ]]
  [[ $(yq -er '.jobs.worker_image.timeout-minutes' "$scripts/../workflows/release.yaml") == 30 ]]
fi
[[ -x $fixture_zip ]]
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-retry-inventory.XXXXXXXX")
printf 'Retry inventory fixtures: %s\n' "$work"
cd "$work"
mkdir -p .github/{scripts,workflows} packages/daemon/docker bin
cp "$scripts"/{release-worker-timeout,release-worker-notices}.sh .github/scripts/
cp "$scripts/../release-version-args.json" .github/
printf 'jobs: {}\n' > .github/workflows/release.yaml
printf '%s\n' 'jobs:' '  publish:' '    steps: []' > .github/workflows/worker-image.yaml
if [[ $signer == publish_worker ]]; then
  printf '%s\n' '  publish_worker:' '    steps: []' >> .github/workflows/worker-image.yaml
fi
printf '{"legion":["linux/amd64","linux/arm64"]}\n' > .github/go-release-targets.json
printf 'FROM scratch\nCOPY packages/daemon/ /app/\n' > packages/daemon/docker/worker.Dockerfile
git init -qb main
git config user.name Fixture
git config user.email fixture@example.invalid
git remote add origin .
git add .
git commit -qm 'reserve the worker release'
source=$(git rev-parse HEAD)
git tag legion-v1.2.3
git commit --allow-empty -qm 'advance without changing inputs'
advanced=$(git rev-parse HEAD)

jq -cn --arg source "$source" '
  {schema:"legion-worker-reservation/v1",run_id:23,attempt:2,source:$source,tag:"legion-v1.2.3",
   tag_object:$source,previous:"0.0.0",notice_baseline:"initial"}
' | "$fixture_zip" > reservation.zip
receipt_size=$(wc -c < reservation.zip)
receipt_digest=$(sha256sum < reservation.zip)
jq -cn --arg source "$source" --arg digest "sha256:${receipt_digest%% *}" '
  [{total_count:1,artifacts:[{id:91,name:"worker-reservation-23-2",digest:$digest,expired:false,
    workflow_run:{id:23,head_sha:$source,head_branch:"main"}}]}]
' > artifacts

jq -n --arg sha "$source" --arg signer "publish / $signer" '
  def job($id; $try; $name; $result):
    {id:$id,run_attempt:$try,name:$name,conclusion:$result,run_id:23,head_sha:$sha,status:"completed",
     started_at:"2026-12-28T01:00:00Z",completed_at:"2026-12-28T01:01:00Z"};
  [job(75;1;"plan_and_reserve / reserve_releases";"success"),
   job(77;1;"worker_image";"success"),job(76;1;"publish / freshness";"success"),
   job(78;2;"worker_image";"success"),(job(79;2;"plan_and_reserve / reserve_releases";"success") +
     {runner_id:17,steps:[
       {name:"Describe the original worker reservation for recovery",number:6,status:"completed",conclusion:"success",
        started_at:"2026-12-28T01:00:00Z",completed_at:"2026-12-28T01:00:00Z"},
       {name:"Keep the worker reservation receipt for exact-job recovery",number:7,status:"completed",conclusion:"success",
        started_at:"2026-12-28T01:00:00Z",completed_at:"2026-12-28T01:01:00Z"}]}),
   job(81;2;"legion_build (linux/amd64)";"success"),job(82;2;"legion_build (linux/arm64)";"success"),
   job(84;2;$signer;"failure"),job(86;2;"publish / freshness";"success")] |
  [{jobs:.,total_count:length}]' > history
jq -c '[.[0].jobs[] | select(.run_attempt==2)] | [{jobs:.,total_count:length}]' history > current
jq -n --arg sha "$source" '{id:23,run_attempt:2,event:"push",path:".github/workflows/release.yaml",head_branch:"main",head_sha:$sha,
  status:"completed",conclusion:"failure",repository:{full_name:"example/project"},head_repository:{full_name:"example/project"}}' > run

cat > bin/gh <<'SH'
#!/bin/bash
set -euo pipefail
case "$*" in
  'repo view --json nameWithOwner --jq .nameWithOwner') echo example/project ;;
  'api repos/{owner}/{repo}/commits/main --jq .sha') git rev-parse main ;;
  'api repos/example/project/actions/runs/23'|'api repos/{owner}/{repo}/actions/runs/23')
    if [[ -e $CASE/read-run && -f $CASE/last-run ]]; then cat "$CASE/last-run"; else cat run; fi
    touch "$CASE/read-run" ;;
  'api --paginate --slurp repos/example/project/actions/runs/23/attempts/2/jobs?per_page=100')
    if [[ -e $CASE/read-current && -f $CASE/last-current ]]; then cat "$CASE/last-current"; else cat "$CASE/current"; fi
    touch "$CASE/read-current" ;;
  'api --paginate --slurp repos/example/project/actions/runs/23/jobs?filter=all&per_page=100')
    if [[ -e $CASE/read-history && -e $CASE/move-tag ]]; then git update-ref refs/tags/legion-v1.2.3 "$ADVANCED"; fi
    if [[ -e $CASE/read-history && -e $CASE/replace-tag ]]; then
      original=$(git rev-parse refs/tags/legion-v1.2.3)
      git tag -af -m 'replacement tag at the same source' legion-v1.2.3 "$original" >/dev/null
      replacement=$(git rev-parse refs/tags/legion-v1.2.3)
      peeled=$(git rev-parse 'refs/tags/legion-v1.2.3^{commit}')
      [[ $replacement != "$original" && $peeled == "$original" ]]
      printf 'original=%s replacement=%s peeled=%s\n' "$original" "$replacement" "$peeled" > "$CASE/replaced"
    fi
    if [[ -e $CASE/read-history && -f $CASE/last-history ]]; then cat "$CASE/last-history"; else cat "$CASE/history"; fi
    touch "$CASE/read-history" ;;
  'api repos/example/project/releases/tags/legion-v1.2.3'*)
    release="$CASE/release"
    if [[ -e $CASE/read-release && -f $CASE/final-release ]]; then release="$CASE/final-release"; fi
    touch "$CASE/read-release"
    if [[ ! -f $release ]]; then echo 'gh: Not Found (HTTP 404)' >&2; exit 1; fi
    if [[ $# == 2 ]]; then cat "$release"; else jq -r "$4" "$release"; fi ;;
  'api repos/example/project') echo '{"full_name":"example/project","permissions":{"push":true}}' ;;
  'api --paginate --slurp repos/example/project/releases?per_page=100') echo '[[]]' ;;
  'api repos/example/project/actions/jobs/79/logs')
    printf '%s Artifact worker-reservation-23-2 has been successfully uploaded! Final size is %s bytes. Artifact ID is 91\n' \
      2026-12-28T01:01:00Z "$RECEIPT_SIZE" ;;
  'api --paginate --slurp repos/example/project/actions/runs/23/artifacts?per_page=100') cat artifacts ;;
  'api repos/example/project/actions/artifacts/91/zip')
    printf '91\n' >> "$CASE/downloads"
    cat reservation.zip ;;
  'run rerun 23 --job '*|'api --method POST repos/example/project/actions/jobs/'*'/rerun')
    printf '%s\n' "$*" >> "$CASE/requests" ;;
  *) printf 'Unexpected offline call: %s\n' "$*" >&2; exit 65 ;;
esac
SH
cat > bin/curl <<'SH'
#!/bin/bash
[[ $# == 6 && ${!#} =~ ^https://api.github.com/repos/example/project/check-runs/(78|84|86)/annotations\?per_page=100$ ]] || exit 65
printf '%s\n' "${!#}" >> "$CASE/annotation-reads"
if [[ $CASE == */raw-final-annotation-release-retry && -e $CASE/read-annotations ]]; then
  printf '\000'
fi
if [[ -e $CASE/read-annotations && -f $CASE/final-annotations ]]; then
  cat "$CASE/final-annotations"
else
  touch "$CASE/read-annotations"
  cat "$CASE/annotations"
fi
SH
chmod +x bin/gh bin/curl

result=0
run_case() {
  local name=$1 entry=$2 tip=$3 expected=$4 change=${5:-} filter=${6:-} rc=0 observed
  local case_dir="$work/$name-$entry"
  mkdir "$case_dir"
  cp current history "$case_dir/"
  git update-ref refs/heads/main "$tip"
  git update-ref refs/tags/legion-v1.2.3 "$source"
  if [[ -n $change ]]; then
    case $change in
      prior-only)
        jq -c '.[0].jobs |= map(select(.id!=78 and .id!=81)) | .[0].total_count=(.[0].jobs|length)' current > "$case_dir/current"
        jq -c '.[0].jobs |= map(select(.id!=78) | if .id==81 then .run_attempt=1 else . end) |
          .[0].total_count=(.[0].jobs|length)' history > "$case_dir/history" ;;
      last-both)
        jq -c "$filter" current > "$case_dir/last-current"
        jq -c "$filter" history > "$case_dir/last-history" ;;
      both)
        jq -c "$filter" current > "$case_dir/current"
        jq -c "$filter" history > "$case_dir/history" ;;
      draft|prerelease|late-prerelease|public|draft-archive|draft-independent)
        release_file=release
        state=$change
        if [[ $change == late-prerelease ]]; then release_file=final-release; state=prerelease; fi
        if [[ $change == draft-archive ]]; then
          state=draft
          for view in current history; do
            jq -c '.[0].jobs |= map(if .id==81 then .conclusion="failure" else . end)' "$view" > "$case_dir/$view"
          done
        elif [[ $change == draft-independent ]]; then
          state=draft
          for view in current history; do
            jq -c '.[0].jobs |= map(if .id==84 then .name="pi_envoy_build" else . end)' "$view" > "$case_dir/$view"
          done
        fi
        jq -cn --arg state "$state" \
          '{tag_name:"legion-v1.2.3",draft:($state=="draft"),prerelease:($state=="prerelease"),
            assets:[{name:"archive.tar.gz",size:1,state:"uploaded"}]}' > "$case_dir/$release_file" ;;
      move-tag|replace-tag) touch "$case_dir/$change" ;;
      deadline|deadline-mixed|deadline-late-cancellation|deadline-late-mixed|deadline-prior-archive)
        local expired=${filter%%:*} minutes=${filter#*:}
        for view in current history; do
          jq -c --argjson id "$expired" --arg view "$view" --arg mode "$mode" --arg change "$change" '
            .[0].jobs |= map(
              if .id==$id then
                .conclusion="cancelled" | .check_run_url=("https://api.github.com/repos/example/project/check-runs/"+($id|tostring))
              elif $mode == "split-deadlines" and $id == 86 and .id == 84 then
                .conclusion="skipped"
              elif $change == "deadline-prior-archive" and .id == 82 then
                .conclusion="failure" | .run_attempt=1
              else . end) |
            .[0].jobs |= map(select($view == "history" or .run_attempt == 2)) |
            .[0].total_count = (.[0].jobs | length)' "$view" > "$case_dir/$view"
        done
        jq -cn --arg limit "$minutes" \
          '[{annotation_level:"failure",message:("The job has exceeded the maximum execution time of "+$limit)}]' \
          > "$case_dir/annotations"
        case $change in
          deadline-mixed) jq -c '. + [{annotation_level:"failure",message:"Cancelled by the operator"}]' \
            "$case_dir/annotations" > "$case_dir/mixed"; mv "$case_dir/mixed" "$case_dir/annotations" ;;
          deadline-late-cancellation) printf '[{"annotation_level":"failure","message":"Cancelled by the operator"}]\n' \
            > "$case_dir/final-annotations" ;;
          deadline-late-mixed) jq -c '. + [{annotation_level:"failure",message:"Cancelled by the operator"}]' \
            "$case_dir/annotations" > "$case_dir/final-annotations" ;;
        esac ;;
      ordinary-worker|ordinary-late-cancellation|ordinary-late-deadline)
        for view in current history; do
          jq -c '.[0].jobs[] |= if .id == 78 then
            .conclusion="failure" | .check_run_url="https://api.github.com/repos/example/project/check-runs/78"
            else . end' "$view" > "$case_dir/$view"
        done
        printf '[{"annotation_level":"failure","message":"Process completed with exit code 1."}]\n' > "$case_dir/annotations"
        case $change in
          ordinary-late-cancellation)
            printf '[{"annotation_level":"failure","message":"Cancelled by the operator"}]\n' > "$case_dir/final-annotations" ;;
          ordinary-late-deadline)
            printf '[{"annotation_level":"failure","message":"The job has exceeded the maximum execution time of 30m0s"}]\n' \
              > "$case_dir/final-annotations" ;;
        esac ;;
      last-*) jq -c "$filter" "${change#last-}" > "$case_dir/$change" ;;
      *) jq -c "$filter" "$change" > "$case_dir/$change" ;;
    esac
  fi
  local -a args=(23 legion-v1.2.3)
  if [[ $entry == release-retry ]]; then args=(23 84); fi
  if [[ $filter == 78:30m0s ]]; then args+=(--confirmed-timeout); fi
  env PATH="$work/bin:$PATH" GIT_ALLOW_PROTOCOL=file CASE="$case_dir" ADVANCED="$advanced" RECEIPT_SIZE="$receipt_size" \
    bash "$scripts/$entry.sh" "${args[@]}" > "$case_dir/stdout" 2> "$case_dir/stderr" || rc=$?
  observed=none
  if [[ -s $case_dir/requests ]]; then observed=$(<"$case_dir/requests"); fi
  printf '%s %s exit=%s request=%s\n' "$name" "$entry" "$rc" "$observed"
  if [[ $change == replace-tag ]]; then
    [[ -s $case_dir/replaced ]] || return 1
    cat "$case_dir/replaced"
  fi
  if [[ $expected == none ]]; then
    if [[ $rc != 1 || $observed != none ]]; then result=1; fi
  elif [[ $rc != 0 || $observed != "$expected" ]]; then
    cat "$case_dir/stderr" >&2
    result=1
  fi
  if [[ $entry == release-recover-worker && ( $expected != none || $change == replace-tag || $change == ordinary-* ) ]]; then
    if [[ ! -f $case_dir/downloads || $(<"$case_dir/downloads") != 91 ]]; then result=1; fi
  fi
  if [[ ( $filter == 78:30m0s && $change != deadline-mixed ) || $change == ordinary-* ]]; then
    local reads
    reads=0
    if [[ -f $case_dir/annotation-reads ]]; then reads=$(wc -l < "$case_dir/annotation-reads"); fi
    printf '%s worker annotation reads=%s\n' "$name" "$reads"
    if [[ $reads != 2 ]]; then result=1; fi
  fi
}

if [[ $mode == inventory || $mode == raw-retry ]]; then
  cat > bin/git <<'SH'
#!/bin/bash
set -euo pipefail
if [[ ${CASE:-} == */raw-family-*-release-retry &&
      $* == '--no-replace-objects ls-remote --tags origin refs/tags/legion-v*' ]]; then
  row=$(/usr/bin/git "$@")
  [[ $row =~ ^[0-9a-f]{40}$'\t'refs/tags/legion-v1\.2\.3$ ]]
  if [[ -e $CASE/family-read ]]; then
    case $CASE in
      */raw-family-nul-release-retry) printf '%s\000%s\n' "${row:0:12}" "${row:12}" ;;
      */raw-family-peeled-nul-release-retry) printf '%s\n%s\000%s^{}\n' "$row" "${row:0:12}" "${row:12}" ;;
      */raw-family-duplicate-release-retry) printf '%s\n%s\n' "$row" "$row" ;;
      */raw-family-orphan-release-retry) printf '%s\n%s^{}\n' "$row" "${row/1.2.3/1.2.4}" ;;
      */raw-family-unframed-release-retry) printf '%s' "$row" ;;
      */raw-family-failed-read-release-retry) printf '%s\n' "$row"; exit 97 ;;
      *) exit 65 ;;
    esac
  else
    printf '%s\n' "$row"
    touch "$CASE/family-read"
  fi
  exit 0
fi
exec /usr/bin/git "$@"
SH
  mv bin/gh bin/gh-fixture
  cat > bin/gh <<'SH'
#!/bin/bash
set -euo pipefail
fixture="$(dirname -- "$0")/gh-fixture"
case "${CASE:-}:$*" in
  */raw-main-release-retry:'api repos/{owner}/{repo}/commits/main --jq .sha')
    sha=$("$fixture" "$@")
    if [[ -e $CASE/main-read ]]; then printf '%s\000%s\n' "${sha:0:12}" "${sha:12}"
    else printf '%s\n' "$sha"; touch "$CASE/main-read"; fi ;;
  */raw-current-release-retry:'api --paginate --slurp repos/example/project/actions/runs/23/attempts/2/jobs?per_page=100')
    if [[ -e $CASE/read-current ]]; then printf '\000'; "$fixture" "$@"
    else "$fixture" "$@"; fi ;;
  */raw-history-release-retry:'api --paginate --slurp repos/example/project/actions/runs/23/jobs?filter=all&per_page=100')
    if [[ -e $CASE/read-history ]]; then printf '\000'; "$fixture" "$@"
    else "$fixture" "$@"; fi ;;
  */raw-main-failed-release-retry:'api repos/{owner}/{repo}/commits/main --jq .sha')
    "$fixture" "$@"
    if [[ -e $CASE/main-read ]]; then exit 97; fi
    touch "$CASE/main-read" ;;
  */raw-run-failed-release-retry:'api repos/{owner}/{repo}/actions/runs/23')
    if [[ -e $CASE/read-run ]]; then "$fixture" "$@"; exit 97
    else "$fixture" "$@"; fi ;;
  *) exec "$fixture" "$@" ;;
esac
SH
  chmod +x bin/git bin/gh
  run_case raw-healthy release-retry "$source" 'api --method POST repos/example/project/actions/jobs/84/rerun'
  run_case raw-stale-attempt release-retry "$source" none last-run '.run_attempt=3'
  run_case raw-cancelled release-retry "$source" none both '.[0].jobs[] |= if .id==78 then .conclusion="cancelled" else . end'
  run_case raw-final-annotation release-retry "$source" none ordinary-worker
  for defect in family-nul family-peeled-nul family-duplicate family-orphan family-unframed family-failed-read main current history main-failed run-failed; do
    run_case "raw-$defect" release-retry "$source" none
  done
  if [[ $mode == raw-retry ]]; then exit "$result"; fi
fi

if [[ $mode == annotations ]]; then
  for entry in release-recover-worker release-retry; do
    if [[ $entry == release-recover-worker ]]; then
      request='run rerun 23 --job 78'
    else
      request='api --method POST repos/example/project/actions/jobs/84/rerun'
    fi
    run_case ordinary-worker "$entry" "$source" "$request" ordinary-worker
    run_case ordinary-late-cancellation "$entry" "$source" none ordinary-late-cancellation
    run_case ordinary-late-deadline "$entry" "$source" none ordinary-late-deadline
  done
  exit "$result"
fi
if [[ $mode == reservation ]]; then
  run_case reservation-unchanged release-recover-worker "$advanced" 'run rerun 23 --job 86'
  run_case reservation-tag-replaced release-recover-worker "$advanced" none replace-tag
  exit "$result"
fi
if [[ $mode == split-deadlines ]]; then
  run_case provider-freshness-cancelled release-recover-worker "$source" 'run rerun 23 --job 86' deadline 86:5m0s
  run_case provider-signer-cancelled release-recover-worker "$source" 'run rerun 23 --job 84' deadline 84:15m0s
  run_case provider-worker-cancelled release-recover-worker "$source" 'run rerun 23 --job 78' deadline 78:30m0s
  run_case wrong-freshness-deadline release-recover-worker "$source" none deadline 86:15m0s
  run_case freshness-deadline-prior-archive release-recover-worker "$source" none deadline-prior-archive 86:5m0s
  run_case mixed-freshness-annotations release-recover-worker "$source" none deadline-mixed 86:5m0s
  run_case late-signer-cancellation release-recover-worker "$source" none deadline-late-cancellation 84:15m0s
  run_case late-worker-cancellation release-recover-worker "$source" none deadline-late-cancellation 78:30m0s
  exit "$result"
fi
[[ $mode == inventory ]] || exit 2

run_case copied-clock release-recover-worker "$advanced" 'run rerun 23 --job 86'
run_case prior-only-successes release-recover-worker "$advanced" 'run rerun 23 --job 86' prior-only
run_case prior-only-successes release-retry "$source" 'api --method POST repos/example/project/actions/jobs/84/rerun' prior-only
run_case ordinary release-retry "$source" 'api --method POST repos/example/project/actions/jobs/84/rerun'
run_case reservation-tag-moved release-recover-worker "$advanced" none move-tag
run_case reservation-tag-replaced release-recover-worker "$advanced" none replace-tag
for state in draft prerelease late-prerelease public; do
  run_case "$state" release-recover-worker "$advanced" none "$state"
done
run_case draft-archive release-recover-worker "$source" none draft-archive
for state in draft prerelease late-prerelease; do
  run_case "$state" release-retry "$source" none "$state"
done
run_case draft-independent release-retry "$source" 'api --method POST repos/example/project/actions/jobs/84/rerun' draft-independent
run_case provider-freshness-cancelled release-recover-worker "$source" 'run rerun 23 --job 86' deadline 86:5m0s
run_case provider-signer-cancelled release-recover-worker "$source" 'run rerun 23 --job 84' deadline 84:15m0s
run_case wrong-freshness-deadline release-recover-worker "$source" none deadline 86:15m0s
run_case mixed-freshness-annotations release-recover-worker "$source" none deadline-mixed 86:5m0s
run_case late-signer-cancellation release-recover-worker "$source" none deadline-late-cancellation 84:15m0s
run_case provider-worker-cancelled release-recover-worker "$source" 'run rerun 23 --job 78' deadline 78:30m0s
run_case mixed-worker-annotations release-recover-worker "$source" none deadline-mixed 78:30m0s
run_case late-worker-cancellation release-recover-worker "$source" none deadline-late-cancellation 78:30m0s
run_case late-mixed-worker-annotations release-recover-worker "$source" none deadline-late-mixed 78:30m0s
for state in draft prerelease; do
  case_dir="$work/$state-release-recover-worker"
  rc=0
  env PATH="$work/bin:$PATH" GIT_ALLOW_PROTOCOL=file CASE="$case_dir" GITHUB_SHA="$source" \
    GITHUB_REPOSITORY=example/project bash "$scripts/release-create.sh" legion-v1.2.3 /dev/null archive.tar.gz \
    > "$case_dir/writer" 2>&1 || rc=$?
  printf 'real writer on %s exit=%d: %s\n' "$state" "$rc" "$(<"$case_dir/writer")"
  case $state in
    draft) [[ $rc == 1 ]] && grep -Fq 'is a draft' "$case_dir/writer" ;;
    prerelease) if [[ $rc != 1 ]]; then result=1; fi ;;
  esac
done
run_case failed-freshness release-recover-worker "$source" 'run rerun 23 --job 86' both \
  '.[0].jobs |= map(if .id==86 then .conclusion="failure" else . end)'
run_case exhausted-freshness-without-provider-evidence release-recover-worker "$source" none both \
  '.[0].jobs |= map(if .id==86 then .conclusion="timed_out" else . end)'
run_case exhausted-freshness-with-cancelled-sibling release-recover-worker "$source" none both \
  '.[0].jobs |= map(if .id==86 then .conclusion="timed_out" else . end) |
   .[0].jobs += [.[0].jobs[] | select(.id==84) | .id=87 | .name="pi_envoy_build" | .conclusion="cancelled"] |
   .[0].total_count = (.[0].jobs | length)'
run_case cancelled-freshness release-recover-worker "$source" none both \
  '.[0].jobs |= map(if .id==86 then .conclusion="cancelled" else . end)'
run_case lost-proof release-recover-worker "$source" 'run rerun 23 --job 86' both \
  '.[0].jobs |= map(if .id==84 then .steps=[{name:"Report a worker failure after independent publication",conclusion:"failure"}] else . end)'
for entry in release-recover-worker release-retry; do
  tip=$advanced
  if [[ $entry == release-retry ]]; then tip=$source; fi
  run_case archive-conflict "$entry" "$tip" none current '.[0].jobs |= map(if .id==82 then .conclusion="failure" else . end)'
  run_case late-cancellation "$entry" "$tip" none last-current '.[0].jobs |= map(if .id==82 then .conclusion="cancelled" else . end)'
  run_case late-freshness-clock "$entry" "$tip" none last-current '.[0].jobs |= map(if .id==86 then .completed_at="2026-12-28T01:01:01Z" else . end)'
  run_case late-worker-source "$entry" "$tip" none last-current '.[0].jobs |= map(if .id==78 then .head_sha="1111111111111111111111111111111111111111" else . end)'
  run_case late-signer-conflict "$entry" "$tip" none last-history '.[0].jobs |= map(if .id==84 then .conclusion="success" else . end)'
  run_case changed-since-selection "$entry" "$tip" none last-both '.[0].jobs |= map(if .id==84 then .completed_at="2026-12-28T01:01:02Z" else . end)'
  run_case late-reservation-conflict "$entry" "$tip" none last-history '.[0].jobs |= map(if .id==79 then .id=80 else . end)'
  run_case late-incomplete "$entry" "$tip" none last-current '.[0].jobs |= map(select(.id!=82))'
  run_case stale-attempt "$entry" "$tip" none last-run '.run_attempt=3'
done
exit "$result"
