#!/usr/bin/env bash
set -euo pipefail
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
mode=${1:-all}
[[ $mode =~ ^(all|recovery|report|notice-baseline|split-proof|check-metadata|report-metadata)$ ]]
fixture_zip=$(realpath -- "${2:?fixture ZIP writer}")
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cd "$work"
mkdir -p bin .github/scripts .github/workflows .github/actions/setup-bazel docs/site packages/daemon/docker
if [[ -n ${PYTHONPATH:-} ]]; then
  printf '#!/bin/bash\nPYTHONPATH=%q exec %q "$@"\n' "$PYTHONPATH" "$(command -v python3)" > bin/python3
  chmod +x bin/python3
fi
cp "$scripts"/{ci-tools,release-current-source,release-job-inventory,release-recover-worker,release-registry-image,release-retry,release-worker-draft,release-worker-notices,release-worker-timeout,release-worker-tip}.sh .github/scripts/
cp "$scripts/../actions/setup-bazel/"{downloader.cfg,home-rc.sh,sandbox.bazelrc,sandbox-rc.sh} .github/actions/setup-bazel/
cp "$scripts/../release-version-args.json" .github/
mkdir -p tools/worker-release
cp "$scripts"/../../tools/worker-release/{release-args.jq,release-workflow.jq,release-workflow.yq} tools/worker-release/
printf '%s\n' 'jobs: {}' > .github/workflows/release.yaml
printf '%s\n' 'jobs:' '  publish:' '  publish_worker:' > .github/workflows/worker-image.yaml
printf '%s\n' 'FROM scratch' 'COPY docs/site/package.json /fixture/' 'COPY --from=worker-notice-sources / /notice' > packages/daemon/docker/worker.Dockerfile
printf '%s\n' '{"name":"fixture"}' > docs/site/package.json
printf '%s\n' '{"legion":["linux/amd64","linux/arm64"]}' > .github/go-release-targets.json
printf '%s\n' '8.9.0' > .bazelversion
printf '%s\n' 'fixture notice input' > docs/notice-input.rc
cat > bin/bazel <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ -z ${GH_TOKEN:-} && -z ${GITHUB_TOKEN:-} && -z ${RELEASE_TEST_SECRET:-} ]]
while [[ $1 == --* ]]; do shift; done
[[ $1 == build && ${!#} == //bazel/images:worker_notice_sources ]]
prefix=${2#--symlink_prefix=}
mkdir -p "${prefix}bin/bazel/images"
tar -cf "${prefix}bin/bazel/images/worker-notice-sources.tar" -C docs notice-input.rc
SH
chmod +x bin/bazel
row=bazel
if [[ $(uname -m) == aarch64 || $(uname -m) == arm64 ]]; then row=bazel-aarch64; fi
digest=$(sha256sum bin/bazel)
jq -n --arg row "$row" --arg digest "${digest%% *}" \
  '{tools:[{name:$row,version:"8.9.0",digest:$digest}]}' > .github/ci-tools.yaml
git init -qb main
git config user.name Fixture
git config user.email fixture@example.invalid
git remote add origin .
git commit -qm 'pre-cutover source' --allow-empty
pre_cutover=$(git rev-parse HEAD)
git tag legion-v1.2.2
if [[ $mode == notice-baseline ]]; then
  git tag legion-v1.2.1
  git commit -qm 'intermediate source' --allow-empty
  intermediate=$(git rev-parse HEAD)
fi
git add .
git commit -qm 'release source'
source=$(git rev-parse HEAD)
git tag legion-v1.2.3
printf '%s\n' documentation > docs/guide.md
git add docs
git commit -qm 'advance docs'
git tag legion-v1.2.4
cat > bin/gh <<'SH'
#!/usr/bin/env bash
set -euo pipefail
job_history() {
  jq -n --arg sha "$SOURCE" --arg conclusion "$JOB_RESULT" --arg mode "${ARCHIVE_MODE:-}" \
    --arg mixed "${MIXED_JOB:-}" --arg name "${WORKER_NAME:-worker_image}" \
    --arg view "$1" --arg jobs_mode "${JOBS_MODE:-}" --argjson reservation "${RESERVATION_ATTEMPT:-1}" \
    --arg export_step "${EXPORT_STEP:-}" --arg reservation_view "${RESERVATION_VIEW:-}" '
    def job($id; $attempt; $name; $result):
      {id:$id,run_id:23,run_attempt:$attempt,name:$name,head_sha:$sha,status:"completed",conclusion:$result,
        started_at:"2026-12-28T01:00:00Z",completed_at:"2026-12-28T01:01:00Z"};
    def failed_proof:
      {steps:[{name:"Report a worker failure after independent publication",status:"completed",conclusion:"failure"}]};
    def reservation_job($id; $attempt):
      job($id;$attempt;"plan_and_reserve / reserve_releases";"success") +
      {runner_id:1003696915,started_at:"2026-12-28T05:24:40Z",completed_at:"2026-12-28T05:24:44Z",
       steps:[
         {name:"Describe the original worker reservation for recovery",number:6,status:"completed",conclusion:"success",
          started_at:"2026-12-28T05:24:41Z",completed_at:"2026-12-28T05:24:41Z"},
         {name:"Keep the worker reservation receipt for exact-job recovery",number:7,status:"completed",conclusion:"success",
          started_at:"2026-12-28T05:24:41Z",completed_at:"2026-12-28T05:24:42Z"}
       ]};
    (if ($mode | IN("archive-only","archive-history-incomplete","ordinary-retained")) then 1 else 2 end) as $worker_try |
    (if ($mode | IN("retained","retained-missing-current","package-proof-prior-archive")) then 1 else 2 end) as $archive_try |
    (if $mode == "cancelled" then "cancelled"
     elif $mode == "package-proof-prior-archive" then "failure"
     elif ($mode | IN("", "unrelated-only", "timeout-aggregate") or startswith("signer-") or startswith("package-"))
     then "success" else "failure" end) as $archive_result |
    (if $reservation_view == "carried-row" then [reservation_job(75;1), reservation_job(175;2)]
     elif $reservation_view == "missing-origin" then [reservation_job(175;2)]
     else [reservation_job(75;$reservation)] end) + [
     (job(77;$worker_try;$name;$conclusion) + {check_run_url:"https://api.github.com/repos/example/project/check-runs/88"} +
      (if $export_step == "" then {} else {steps:[
        {name:(if $export_step == "upload" then "Set the worker archive upload deadline" else "Set the worker image deadline" end),
         number:20,status:"completed",conclusion:"success",
         started_at:"2026-12-28T20:08:55Z",completed_at:"2026-12-28T20:08:55Z"},
        {name:(if $export_step == "wrong-step" then "Return an ordinary error"
               elif $export_step == "upload" then "Upload the worker archive" else "Build and export the worker image" end),
         number:21,status:"completed",conclusion:"failure",
         started_at:"2026-12-28T20:08:55Z",completed_at:"2026-12-28T20:10:08Z"}
      ]} end)),
     job(81;1;"legion_build (linux/amd64)";"success"),
     job(82;$archive_try;"legion_build (linux/arm64)";$archive_result)] +
    (if ($mode | IN("unrelated","unrelated-only")) then [job(83;2;"envoy_publish / publish";"failure")]
     elif $mode == "retained" then
       [job(76;1;"worker_image";"cancelled"),job(84;2;"publish / publish_worker";"failure"),
        job(92;2;"legion_build (linux/arm64)";"failure")]
     elif ($mode | IN("archive-only","archive-history-incomplete")) then [job(85;2;"publish / publish_worker";"failure")]
     elif $mode == "package-only" then [job(114;2;"publish / publish";"failure"),job(84;2;"publish / publish_worker";"success")]
     elif ($mode | startswith("package-proof")) then [
       (job(114;2;"publish / publish";"failure") + failed_proof),
       job(86;(if $mode == "package-proof-carried" then 1 else 2 end);"publish / freshness";"success")
     ] + (if $mode == "package-proof-absent" then [] else [job(84;2;"publish / publish_worker";"skipped")] end)
     elif ($mode | startswith("signer-")) then [job(114;2;"publish / publish";"failure"),job(84;2;"publish / publish_worker";"failure")] +
       (if $mode == "signer-missing" then [] else
        [job(86;(if $mode == "signer-carried" then 1 else 2 end);"publish / freshness";"success")] end)
     elif $mode == "timeout-aggregate" then [job(84;2;"publish / publish_worker";"failure")]
     else [] end) +
    (if $mixed == "yes" then [job(79;2;"legion_build";"cancelled")] else [] end) |
    if $view == "history" then
      [{jobs:.,total_count:(length + (if ($mode | IN("incomplete","archive-history-incomplete")) then 1 else 0 end))}]
    else
      map(select(.run_attempt == 2 and (.id != 86 or $mode != "signer-hidden"))) |
      if $jobs_mode == "empty" then [{jobs:[],total_count:0}]
      elif $jobs_mode == "incomplete" then [{jobs:.,total_count:(length+1)}]
      elif $jobs_mode == "malformed" then [{"jobs":42}]
      else [{jobs:.,total_count:length}] end
    end'
}
reservation_json() {
  local baseline=${INITIAL_BASELINE:-initial} previous=0.0.0 tag_object=$RESERVATION_SOURCE
  if [[ $baseline != initial ]]; then previous=1.2.1; fi
  if [[ ${RECEIPT_MODE:-} == contradictory ]]; then tag_object=$baseline; fi
  jq -n --arg source "$RESERVATION_SOURCE" --arg tag_object "$tag_object" --arg baseline "$baseline" \
    --arg previous "$previous" --argjson attempt "${RESERVATION_ATTEMPT:-1}" --arg swapped "${SWAPPED_ARCHIVE:-}" '
    {schema:"legion-worker-reservation/v1",run_id:23,attempt:$attempt,source:$source,tag:"legion-v1.2.3",
     tag_object:$tag_object,previous:$previous,notice_baseline:$baseline} +
    (if $swapped == "yes" then {fixture_copy:"different bytes"} else {} end)'
}
reservation_zip() {
  reservation_json | "$RESERVATION_FIXTURE_ZIP"
}
case "$*" in
  'api repos/{owner}/{repo}/actions/runs/23' | 'api repos/example/project/actions/runs/23')
    attempt=2
    if [[ ${ATTEMPT_CHANGE:-} && -f run-read ]]; then
      if [[ $ATTEMPT_CHANGE == before-check ]]; then attempt=3; else touch replacement-queued; fi
    fi
    if [[ ${ATTEMPT_CHANGE:-} ]]; then touch run-read; fi
    jq -n --arg sha "$SOURCE" --arg conclusion "$RESULT" --argjson attempt "$attempt" '
      {id:23, run_attempt:$attempt, event:"push", path:".github/workflows/release.yaml", head_branch:"main", head_sha:$sha,
       status:"completed", conclusion:$conclusion, head_repository:{full_name:"example/project"}, repository:{full_name:"example/project"}}' ;;
  'api repos/{owner}/{repo}/commits/main --jq .sha') git rev-parse HEAD ;;
  'repo view --json nameWithOwner --jq .nameWithOwner') echo example/project ;;
  "api repos/example/project/contents/.github/workflows/release.yaml?ref=$SOURCE")
    if [[ ${EXPORT_STEP:-} == upload ]]; then
      workflow=$(printf '%s\n' 'jobs:' '  worker_image:' '    steps:' '      - name: Set the worker archive upload deadline' \
        '        id: upload_budget' '        env:' "          MAX_MINUTES: ${EXPORT_CAP:-3}" \
        "          RECORD_UPLOAD_DEADLINE: '${EXPORT_WITNESS:-true}'" '        run: *worker_budget' \
        '      - name: Upload the worker archive')
    else
    workflow=$(printf '%s\n' 'jobs:' '  worker_image:' '    steps:' '      - name: Set the worker image deadline' \
      '        id: build_budget' '        env:' "          MAX_MINUTES: ${EXPORT_CAP:-15}" \
      "          RECORD_EXPORT_DEADLINE: '${EXPORT_WITNESS:-true}'" '        run: *worker_budget' \
      '      - name: Build and export the worker image' \
      '        timeout-minutes: ${{ github.event_name == '\''push'\'' && fromJSON(steps.build_budget.outputs.minutes) || 30 }}')
    fi
    jq -n --arg content "$(printf '%s' "$workflow" | base64 -w0)" \
      '{type:"file",path:".github/workflows/release.yaml",encoding:"base64",content:$content}' ;;
  'api repos/example/project/actions/jobs/77/logs')
    echo read >> export-log-reads
    if [[ ${EXPORT_LOG:-} == missing ]]; then exit; fi
    timestamp=2026-12-28T20:08:55.9819943Z
    if [[ ${EXPORT_LOG:-} == outside ]]; then timestamp=2026-12-28T20:10:08.3926309Z; fi
    printf '%s %s\n' "$timestamp" 'printf "Worker image export deadline: run=%s attempt=%s source=%s minutes=%s\n"'
    marker='Worker image export deadline'
    if [[ ${EXPORT_STEP:-} == upload ]]; then marker='Worker archive upload deadline'; fi
    printf '%s %s: run=23 attempt=%s source=%s minutes=%s\n' \
      "$timestamp" "$marker" "${EXPORT_ATTEMPT:-2}" "$SOURCE" "${EXPORT_MINUTES:-1}"
    if [[ ${EXPORT_LOG:-} == duplicate ]]; then
      printf '%s %s: run=23 attempt=2 source=%s minutes=%s\n' "$timestamp" "$marker" "$SOURCE" "${EXPORT_MINUTES:-1}"
    fi
    if [[ ${EXPORT_LOG:-} != missing-error ]]; then
      error_time=2026-12-28T20:10:08.3926309Z
      if [[ ${EXPORT_LOG:-} == outside-error ]]; then error_time=2026-12-28T20:08:51.0000000Z; fi
      printf '%s ##[error]%s\n' "$error_time" "$ANNOTATION"
    fi ;;
  'api --paginate --slurp repos/example/project/actions/runs/23/jobs?filter=all&per_page=100')
    if [[ ${REPORT_JOBS:-} == history-nul ]]; then printf '\000'; fi
    job_history history ;;
  'api repos/example/project/actions/jobs/75/logs' | 'api repos/example/project/actions/jobs/175/logs')
    [[ ${RESERVATION_VIEW:-} != missing-upload ]] || exit
    printf '2026-12-28T05:24:42Z Artifact worker-reservation-23-%s has been successfully uploaded! Final size is 166 bytes. Artifact ID is 91\n' \
      "${RESERVATION_ATTEMPT:-1}" ;;
  'api --paginate --slurp repos/example/project/actions/runs/23/artifacts?per_page=100')
    digest=$(reservation_zip | sha256sum)
    jq -n --arg sha "$SOURCE" --arg name "worker-reservation-23-${RESERVATION_ATTEMPT:-1}" \
      --arg view "${RESERVATION_VIEW:-}" --arg digest "sha256:${digest%% *}" '
      [{id:91,name:$name,expired:false,digest:$digest,workflow_run:{id:23,head_sha:$sha,head_branch:"main"}}] |
      if $view == "duplicate-artifact" then . + [.[0] | .id = 92] else . end |
      . + [{id:90,name:"other-artifact"}] |
      [{total_count:length,artifacts:.}]' ;;
  'api repos/example/project/actions/artifacts/91/zip')
    printf 'artifact 91 worker-reservation-23-%s\n' "${RESERVATION_ATTEMPT:-1}" >> reservation-downloads
    [[ ${RECEIPT_MODE:-} != missing ]] || exit 1
    if [[ ${RESERVATION_VIEW:-} == swapped-bytes ]]; then
      SWAPPED_ARCHIVE=yes reservation_zip
    else
      reservation_zip
    fi ;;
  'api --paginate --slurp repos/example/project/actions/runs/23/attempts/2/jobs?per_page=100')
    if [[ ${REPORT_JOBS:-} == current-nul ]]; then printf '\000'; fi
    job_history current
    if [[ ${REPORT_JOBS:-} == current-error ]]; then exit 22; fi ;;
  'api repos/example/project') echo '{"full_name":"example/project","permissions":{"push":true}}' ;;
  'api --paginate --slurp repos/example/project/releases?per_page=100')
    if [[ -n ${DRAFT_MODE:-} ]]; then
      jq -cn --arg mode "$DRAFT_MODE" '
        [[{id:(if $mode == "copied" then 442 else 441 end),tag_name:"legion-v1.2.3",draft:true,prerelease:false}]]'
    else echo '[[]]'; fi ;;
  'api repos/example/project/releases/441' | 'api repos/example/project/releases/442')
    [[ -n ${DRAFT_MODE:-} ]] || exit 65
    jq -cn --arg mode "$DRAFT_MODE" --argjson id "${2##*/}" --rawfile notes draft-notes \
      --arg marker "$(base64 -w0 < draft-receipt.json)" '
      {id:$id,tag_name:"legion-v1.2.3",name:"legion-v1.2.3",draft:true,prerelease:false,published_at:null,
       body:($notes + (if $mode == "notes-changed" then "altered\n" else "" end) +
         (if $mode == "foreign" then "" else "\n<!-- legion-worker-draft " + $marker + " -->\n" end)),
       assets:[],
       upload_url:("https://uploads.github.com/repos/example/project/releases/" + ($id | tostring) + "/assets{?name,label}")}' ;;
  'attestation verify '*)
    [[ ${DRAFT_MODE:-} != forged ]] && cmp -s "$3" draft-receipt.json &&
      [[ "$*" == *'--cert-identity https://github.com/example/project/.github/workflows/worker-image.yaml@refs/heads/main'* &&
         "$*" == *"--source-digest $SOURCE"* && "$*" == *"--signer-digest $SOURCE"* ]] ;;
  'api repos/example/project/releases/tags/legion-v1.2.4 --jq '*)
    if [[ $NEW_RELEASE == yes ]]; then echo public; else echo 'gh: Not Found (HTTP 404)' >&2; exit 1; fi ;;
  'api repos/example/project/releases/tags/legion-v1.2.3 --jq '*)
    if [[ ${OWN_RELEASE:-} == yes ]]; then echo public; else echo 'gh: Not Found (HTTP 404)' >&2; exit 1; fi ;;
  'api repos/example/project/releases/tags/legion-v1.2.2 --jq '*)
    if [[ ${INTERMEDIATE_PUBLIC:-no} == yes ]]; then echo public; else echo 'gh: Not Found (HTTP 404)' >&2; exit 1; fi ;;
  'api repos/example/project/releases/tags/legion-v1.2.1 --jq '*)
    [[ ${BASELINE_PUBLIC:-no} == yes ]] || exit 65
    echo public ;;
  "run download 23 --repo example/project --name worker-reservation-23-${RESERVATION_ATTEMPT:-1} --dir "*)
    echo 'Unexpected name-based reservation download' >&2
    exit 65 ;;
  'run rerun 23 --job 77' | 'run rerun 23 --job 82' | 'run rerun 23 --job 86' | 'run rerun 23 --job 92' | \
  'api --method POST repos/example/project/actions/jobs/82/rerun' | \
  'api --method POST repos/example/project/actions/jobs/83/rerun')
    if [[ -e replacement-queued ]]; then
      printf '%s\n' "$*" >> stale-requests
      echo 'The fixture rejected a request for a superseded job.' >&2
      exit 1
    fi
    printf '%s\n' "$*" >> writes ;;
  *) printf 'Unexpected API call: %s\n' "$*" >&2; exit 65 ;;
esac
SH
chmod +x bin/gh
cat > bin/curl <<'SH'
#!/usr/bin/env bash
set -eu
check=https://api.github.com/repos/example/project/check-runs/88
if [[ ${!#} == "$check" ]]; then
  late=false
  if [[ -s metadata-reads ]]; then late=true; fi
  if [[ -n ${CHECK_METADATA_MODE:-} ]]; then
    if [[ $CHECK_METADATA_MODE == late-nul && $late == true ]]; then printf '\000'; fi
    printf 'check metadata\n' >> metadata-reads
  fi
  jq -n --arg sha "${CHECK_SOURCE:-$SOURCE}" --arg slug "${CHECK_APP:-github-actions}" --arg check "$check" \
    --arg job "${CHECK_JOB:-77}" --arg mixed "${MIXED:-}" --arg diagnostic "${RUNNER_DIAGNOSTIC:-}" \
    --arg ordinary "${ORDINARY_ERROR:-}" '
    {id:88,head_sha:$sha,name:"worker_image",status:"completed",conclusion:"failure",
     details_url:("https://github.com/example/project/actions/runs/23/job/" + $job),
     app:{id:15368,slug:$slug,owner:{login:"github"}},
     output:{annotations_count:(1 + (if $mixed == "yes" then 1 else 0 end) +
             (if $diagnostic == "yes" then 1 else 0 end) + (if $ordinary == "yes" then 1 else 0 end)),
             annotations_url:($check + "/annotations")}}'
  if [[ ${CHECK_METADATA_MODE:-} == late-error && $late == true ]]; then exit 22; fi
  exit
fi
echo read >> annotation-reads
[[ ${!#} == "$check/annotations?per_page=100" ]]
case ${ANNOTATION_MODE:-} in
  empty) echo '[]'; exit ;;
  unreadable) exit 22 ;;
  exhausted) jq -n '[range(100) | {annotation_level:"notice",message:"Fixture"}]'; exit ;;
esac
jq -n --arg message "$ANNOTATION" --arg mixed "${MIXED:-}" --arg diagnostic "${RUNNER_DIAGNOSTIC:-}" --arg source "$SOURCE" \
  --arg ordinary "${ORDINARY_ERROR:-}" '
  [{annotation_level:"failure", message:$message,path:".github",
    blob_href:("https://github.com/example/project/blob/" + $source + "/.github")}] +
  (if $diagnostic == "yes" then [{annotation_level:"failure", message:"The operation was canceled."}] else [] end) +
  (if $mixed == "yes" then [{annotation_level:"failure", message:"Cancelled by operator"}] else [] end) +
  (if $ordinary == "yes" then [{annotation_level:"failure", message:"Process completed with exit code 23."}] else [] end)'
SH
chmod +x bin/curl
retry() {
  env PATH="$work/bin:$PATH" GIT_ALLOW_PROTOCOL=file SOURCE="${SOURCE_OVERRIDE:-$source}" RESERVATION_SOURCE="$source" \
    RESERVATION_FIXTURE_ZIP="$fixture_zip" \
    RESULT="$1" JOB_RESULT="$2" ANNOTATION="${3:-Process completed with exit code 1.}" NEW_RELEASE="$4" bash "$5" "${@:6}"
}
refuse() {
  if retry "$@"; then echo 'Expected refusal' >&2; exit 1; fi
  test ! -s writes
}
recover=.github/scripts/release-recover-worker.sh
timeout='The job has exceeded the maximum execution time of 30m0s'
export_timeout="The action 'Build and export the worker image' has timed out after 1 minutes."
if [[ $mode == split-proof ]]; then
  for handoff in package-proof package-proof-absent; do
    : > writes
    ARCHIVE_MODE=$handoff retry failure success '' no "$recover" 23 legion-v1.2.3
    [[ $(<writes) == 'run rerun 23 --job 86' ]]
    printf 'PASS: %s reruns only the current freshness job\n' "$handoff"
  done
  for handoff in package-only package-proof-carried package-proof-prior-archive; do
    : > writes
    rc=0
    ARCHIVE_MODE=$handoff retry failure success '' no "$recover" 23 legion-v1.2.3 > "$handoff.log" 2>&1 || rc=$?
    if [[ $rc == 0 || -s writes ]]; then
      printf 'FAIL: %s exit=%s, rerun ledger: %s\n' "$handoff" "$rc" "$(<writes)" >&2
      exit 1
    fi
    grep -Fq 'no eligible failed' "$handoff.log"
    printf 'PASS: %s leaves the rerun ledger empty\n' "$handoff"
  done
  exit 0
fi
if [[ $mode == notice-baseline ]]; then
  git tag -f legion-v1.2.2 "$intermediate" >/dev/null
  failures=0
  recovery_case() {
    local label=$1 expected=$2 attempt=$3 rc=0
    : > writes
    : > reservation-downloads
    BASELINE_PUBLIC=yes INITIAL_BASELINE="$pre_cutover" RESERVATION_ATTEMPT=$attempt ARCHIVE_MODE=signer-only \
      retry failure success '' no "$recover" 23 legion-v1.2.3 > recovery.stdout 2> recovery.stderr || rc=$?
    printf '%s attempt=%s exit=%s reserved=%s baseline=%s intermediate=%s reruns=%s downloads=%s\n' \
      "$label" "$attempt" "$rc" "$source" "$pre_cutover" "$intermediate" "$(paste -sd, writes)" \
      "$(sed -n 's/^artifact 91 //p' reservation-downloads | paste -sd,)"
    cat recovery.stdout recovery.stderr
    if [[ $expected == rerun ]]; then
      if [[ $rc == 0 && $(<writes) == 'run rerun 23 --job 86' ]] &&
         [[ $(<reservation-downloads) == "artifact 91 worker-reservation-23-$attempt" ]]; then return 0; fi
    elif [[ $rc != 0 && ! -s writes ]]; then
      return 0
    fi
    printf 'FAIL: %s expected %s\n' "$label" "$expected" >&2
    failures=$((failures + 1))
  }
  INTERMEDIATE_PUBLIC=yes recovery_case newer-public refusal 1
  recovery_case carried-reservation rerun 1
  RESERVATION_VIEW=carried-row recovery_case provider-carried-reservation rerun 1
  RESERVATION_VIEW=missing-origin recovery_case provider-missing-reservation-origin refusal 1
  RESERVATION_VIEW=missing-upload recovery_case provider-missing-reservation-upload refusal 1
  RESERVATION_VIEW=duplicate-artifact recovery_case provider-duplicate-reservation-artifact refusal 1
  RESERVATION_VIEW=swapped-bytes recovery_case provider-swapped-reservation-bytes refusal 1
  [[ $(<reservation-downloads) == 'artifact 91 worker-reservation-23-1' ]]
  recovery_case current-reservation rerun 2
  RECEIPT_MODE=missing recovery_case missing-receipt refusal 1
  RECEIPT_MODE=contradictory recovery_case contradictory-receipt refusal 1
  worker_digest=sha256:$(printf '8%.0s' {1..64})
  printf 'Reviewed release notes\n\n## Worker image\n\n`ghcr.io/example/project-worker@%s`\n' "$worker_digest" > draft-notes
  notes_hash=$(sha256sum < draft-notes)
  jq -cn --arg source "$source" --arg baseline "$pre_cutover" --arg notes "${notes_hash%% *}" \
    --arg digest "$worker_digest" '
      {schema:"legion-worker-draft/v1", repository:"example/project", run_id:23, attempt:2,
       source:$source, tag:"legion-v1.2.3", tag_object:$source, reservation_attempt:1,
       previous:"1.2.1", notice_baseline:$baseline, image:"ghcr.io/example/project-worker",
       worker_digest:$digest, release_id:441, notes_sha256:$notes,
       assets:(["SHA256SUMS","legion-linux-amd64.tar.gz","legion-linux-arm64.tar.gz"] |
         map({name:.,size:1,digest:$digest}))}' > draft-receipt.json
  DRAFT_MODE=original recovery_case original-draft rerun 1
  DRAFT_MODE=foreign recovery_case foreign-draft refusal 1
  DRAFT_MODE=copied recovery_case copied-draft-receipt refusal 1
  DRAFT_MODE=forged recovery_case unattested-draft-receipt refusal 1
  DRAFT_MODE=notes-changed recovery_case edited-draft-notes refusal 1
  DRAFT_MODE=original INTERMEDIATE_PUBLIC=yes recovery_case draft-with-newer-public-baseline refusal 1
  [[ $failures == 0 ]]
  git tag -a receipt-fixture "$source" -m 'same-source annotated reservation'
  raw=$(git rev-parse refs/tags/receipt-fixture)
  [[ $raw != "$source" && $(git rev-parse 'refs/tags/receipt-fixture^{commit}') == "$source" ]]
  plan=$(jq -cn --arg raw "$raw" --arg baseline "$pre_cutover" '
    {legion:{state:"reserved",tag:"legion-v1.2.3",tag_object:$raw,previous:"1.2.1",notice_baseline:$baseline}}')
  produce=$(yq -er '.jobs.reserve_releases.steps[] | select(.id == "worker_receipt") | .run' \
    "$scripts/../workflows/dispatch-grant-backfill.yaml")
  mkdir receipt
  PLAN="$plan" GITHUB_SHA="$source" GITHUB_RUN_ID=23 GITHUB_RUN_ATTEMPT=2 RUNNER_TEMP="$work/receipt" \
    bash -eo pipefail -c "$produce"
  jq -e --arg source "$source" --arg raw "$raw" --arg baseline "$pre_cutover" '
    . == {schema:"legion-worker-reservation/v1",run_id:23,attempt:2,source:$source,tag:"legion-v1.2.3",
          tag_object:$raw,previous:"1.2.1",notice_baseline:$baseline}
  ' receipt/worker-reservation.json >/dev/null
  printf 'Receipt generation retained annotated raw object %s at source %s for attempt 2.\n' "$raw" "$source"
  exit 0
fi
if [[ $mode == check-metadata || $mode == recovery || $mode == all ]]; then
  if [[ $mode == check-metadata ]]; then
    git update-ref refs/heads/main "$source"
  fi
  for metadata in healthy late-nul late-error; do
    : > writes
    : > metadata-reads
    : > export-log-reads
    rc=0
    EXPORT_STEP=failed CHECK_METADATA_MODE=$metadata \
      retry failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout \
      > "check-$metadata.log" 2>&1 || rc=$?
    printf 'Worker check metadata %s exit=%s reads=%s log_reads=%s reruns=%s\n' \
      "$metadata" "$rc" "$(wc -l < metadata-reads)" "$(wc -l < export-log-reads)" "$(<writes)"
    [[ $(wc -l < metadata-reads) == 2 ]]
    if [[ $metadata == healthy ]]; then
      [[ $rc == 0 && $(wc -l < export-log-reads) == 2 && $(<writes) == 'run rerun 23 --job 77' ]]
    else
      [[ $rc == 1 && $(wc -l < export-log-reads) == 1 && ! -s writes ]]
      grep -F 'The worker job identity or failure classification changed during recovery admission.' "check-$metadata.log"
    fi
  done
  if [[ $mode == check-metadata ]]; then exit 0; fi
fi
if [[ $mode != report && $mode != report-metadata ]]; then
unconfirmed=0
EXPORT_STEP=failed retry failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3 \
  > export-unconfirmed.log 2>&1 || unconfirmed=$?
unconfirmed_writes=$(cat writes 2>/dev/null || true)
: > writes
confirmed=0
EXPORT_STEP=failed retry failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout \
  > export-confirmed.log 2>&1 || confirmed=$?
printf 'Worker export deadline unconfirmed=%s unconfirmed-writes=%s confirmed=%s confirmed-writes=%s\n' \
  "$unconfirmed" "$unconfirmed_writes" "$confirmed" "$(<writes)"
[[ $unconfirmed == 1 && -z $unconfirmed_writes && $confirmed == 0 && $(<writes) == 'run rerun 23 --job 77' ]]
upload_timeout="The action 'Upload the worker archive' has timed out after 3 minutes."
: > writes
EXPORT_STEP=upload EXPORT_MINUTES=3 refuse failure failure "$upload_timeout" no "$recover" 23 legion-v1.2.3
EXPORT_STEP=upload EXPORT_MINUTES=3 retry failure failure "$upload_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
[[ $(<writes) == 'run rerun 23 --job 77' ]]
printf 'Worker archive upload deadline reruns exactly %s\n' "$(<writes)"
: > writes
EXPORT_STEP=upload EXPORT_MINUTES=3 MIXED=yes refuse failure failure "$upload_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
EXPORT_STEP=upload EXPORT_MINUTES=3 EXPORT_WITNESS=false refuse failure failure "$upload_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
EXPORT_STEP=upload EXPORT_MINUTES=3 EXPORT_LOG=outside-error refuse failure failure "$upload_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
printf 'Upload deadline with operator cancellation, missing witness, or displaced error made no rerun requests.\n'
: > writes
EXPORT_STEP=wrong-step refuse failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
EXPORT_STEP=failed CHECK_APP=foreign refuse failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
EXPORT_STEP=failed CHECK_SOURCE="$pre_cutover" refuse failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
EXPORT_STEP=failed CHECK_JOB=99 refuse failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3
EXPORT_STEP=failed EXPORT_WITNESS=false refuse failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3
EXPORT_STEP=failed EXPORT_ATTEMPT=1 refuse failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3
EXPORT_STEP=failed EXPORT_MINUTES=2 refuse failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3
for log_case in missing outside duplicate missing-error outside-error; do
  EXPORT_STEP=failed EXPORT_LOG=$log_case refuse failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3
done
EXPORT_STEP=failed MIXED=yes refuse failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
: > export-log-reads
EXPORT_STEP=failed ORDINARY_ERROR=yes refuse failure failure "$export_timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
[[ $(<export-log-reads) == read ]]
EXPORT_STEP=failed EXPORT_MINUTES=16 refuse failure failure "${export_timeout/1 minutes/16 minutes}" no "$recover" 23 legion-v1.2.3
refuse cancelled cancelled 'Cancelled by operator' no "$recover" 23 legion-v1.2.3 --confirmed-timeout
refuse timed_out cancelled "$timeout" no "$recover" 23 legion-v1.2.3
retry timed_out timed_out "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
test "$(< writes)" = 'run rerun 23 --job 77'
: > writes
refuse timed_out cancelled 'Cancelled by operator' no "$recover" 23 legion-v1.2.3 --confirmed-timeout
refuse timed_out timed_out 'The step has exceeded the maximum execution time of 15m0s' no "$recover" 23 legion-v1.2.3 --confirmed-timeout
refuse cancelled cancelled 'The step has exceeded the maximum execution time of 15m0s' no "$recover" 23 legion-v1.2.3 --confirmed-timeout
MIXED=yes refuse cancelled cancelled "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
MIXED_JOB=yes refuse cancelled cancelled "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
SOURCE_OVERRIDE="$pre_cutover" refuse cancelled cancelled "$timeout" no "$recover" 23 legion-v1.2.2 --confirmed-timeout
refuse cancelled cancelled "$timeout" no "$recover" 23 legion-v1.2.3
refuse cancelled cancelled "$timeout" no "$recover" 23 legion-v1.2.4 --confirmed-timeout
refuse cancelled cancelled "$timeout" yes "$recover" 23 legion-v1.2.3 --confirmed-timeout
refuse failure failure '' no .github/scripts/release-retry.sh 23
retry cancelled cancelled "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
test "$(< writes)" = 'run rerun 23 --job 77'
: > writes
RUNNER_DIAGNOSTIC=yes refuse failure cancelled "$timeout" no "$recover" 23 legion-v1.2.3
RUNNER_DIAGNOSTIC=yes MIXED=yes refuse failure cancelled "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
RUNNER_DIAGNOSTIC=yes MIXED_JOB=yes refuse failure cancelled "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
RUNNER_DIAGNOSTIC=yes retry failure cancelled "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
test "$(< writes)" = 'run rerun 23 --job 77'
: > writes
: > annotation-reads
refuse failure failure 'Cancelled by operator' no "$recover" 23 legion-v1.2.3
ANNOTATION_MODE=empty refuse failure failure '' no "$recover" 23 legion-v1.2.3
ANNOTATION_MODE=unreadable refuse failure failure '' no "$recover" 23 legion-v1.2.3
refuse failure failure 'Unknown worker result' no "$recover" 23 legion-v1.2.3
refuse failure failure "$timeout" no "$recover" 23 legion-v1.2.3
refuse failure failure '' no "$recover" 23 legion-v1.2.3 --confirmed-timeout
test "$(wc -l < annotation-reads)" -eq 6
retry failure failure "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
test "$(< writes)" = 'run rerun 23 --job 77'
: > writes
retry failure failure '' no "$recover" 23 legion-v1.2.3
test "$(< writes)" = 'run rerun 23 --job 77'
: > writes
ARCHIVE_MODE=failed retry failure failure '' no "$recover" 23 legion-v1.2.3
test "$(< writes)" = 'run rerun 23 --job 77'
: > writes
ARCHIVE_MODE=unrelated retry failure failure '' no "$recover" 23 legion-v1.2.3
test "$(< writes)" = 'run rerun 23 --job 77'
: > writes
ARCHIVE_MODE=unrelated-only refuse failure success '' no "$recover" 23 legion-v1.2.3
current=$(git rev-parse HEAD)
SOURCE_OVERRIDE="$current" refuse failure cancelled "$timeout" no .github/scripts/release-retry.sh 23 77
SOURCE_OVERRIDE="$current" refuse failure cancelled 'Cancelled by operator' no .github/scripts/release-retry.sh 23 77
SOURCE_OVERRIDE="$current" ANNOTATION_MODE=unreadable refuse failure failure '' no .github/scripts/release-retry.sh 23 77
SOURCE_OVERRIDE="$current" MIXED_JOB=yes refuse failure success '' no .github/scripts/release-retry.sh 23 77
SOURCE_OVERRIDE="$current" ARCHIVE_MODE=unrelated-only retry failure success '' no .github/scripts/release-retry.sh 23 83
test "$(< writes)" = 'api --method POST repos/example/project/actions/jobs/83/rerun'
: > writes
SOURCE_OVERRIDE="$current" ARCHIVE_MODE=ordinary-retained retry failure success '' no .github/scripts/release-retry.sh 23 > ordinary-list
grep -Fxq $'82\tlegion_build (linux/arm64)' ordinary-list
test ! -s writes
SOURCE_OVERRIDE="$current" ARCHIVE_MODE=ordinary-retained refuse failure success '' no .github/scripts/release-retry.sh 23 77
SOURCE_OVERRIDE="$current" ARCHIVE_MODE=ordinary-retained refuse failure skipped '' no .github/scripts/release-retry.sh 23 82
SOURCE_OVERRIDE="$current" ARCHIVE_MODE=ordinary-retained retry failure success '' no .github/scripts/release-retry.sh 23 82
test "$(< writes)" = 'api --method POST repos/example/project/actions/jobs/82/rerun'
: > writes
ARCHIVE_MODE=cancelled refuse failure failure '' no "$recover" 23 legion-v1.2.3
ARCHIVE_MODE=incomplete refuse failure failure '' no "$recover" 23 legion-v1.2.3
ARCHIVE_MODE=failed retry cancelled cancelled "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
test "$(< writes)" = 'run rerun 23 --job 77'
: > writes
unfinished=$(yq -er '.jobs.publish.steps[] | select(.id=="unfinished_archives") | .run' "$scripts/../workflows/worker-image.yaml")
if bash -eo pipefail -c "$unfinished" > unfinished.log 2>&1; then exit 1; fi
grep -q 'A required Legion archive build did not finish successfully' unfinished.log
ARCHIVE_MODE=retained retry failure success '' no "$recover" 23 legion-v1.2.3
test "$(< writes)" = 'run rerun 23 --job 92'
: > writes
ARCHIVE_MODE=retained-missing-current refuse failure success '' no "$recover" 23 legion-v1.2.3
ARCHIVE_MODE=archive-only retry failure success '' no "$recover" 23 legion-v1.2.3
test "$(< writes)" = 'run rerun 23 --job 82'
: > writes
ARCHIVE_MODE=signer-only retry failure success '' no "$recover" 23 legion-v1.2.3
test "$(< writes)" = 'run rerun 23 --job 86'
: > writes
for archive_mode in signer-missing signer-carried signer-hidden; do
  ARCHIVE_MODE=$archive_mode refuse failure success '' no "$recover" 23 legion-v1.2.3
done
ARCHIVE_MODE=package-only refuse failure success '' no "$recover" 23 legion-v1.2.3 2> package-only.log
grep -Fq 'no eligible failed' package-only.log
proof_step=$(yq -er '.jobs.freshness.steps[] | select(.id=="proof") | .run' "$scripts/../workflows/worker-image.yaml")
signer_step=$(yq -er '.jobs.publish_worker.steps[] | select(.id=="worker_source") | .run' "$scripts/../workflows/worker-image.yaml")
read_proof() {
  env PATH="$work/bin:$PATH" GITHUB_SHA="$source" GITHUB_OUTPUT="$work/freshness" \
    WORKER_SETUP=success RELEASE_TEST_SECRET=must-not-reach-bazel bash -eo pipefail -c "$proof_step"
}
read_proof
tip=$(sed -n 's/^tip=//p' "$work/freshness")
key=$(sed -n 's/^worker_release_key=//p' "$work/freshness")
test "$tip" = "$(git rev-parse HEAD)"
test "$key" = "$source"
image=ghcr.io/example/project-worker
worker_digest=sha256:$(printf '7%.0s' {1..64})
signer_env=(PATH="$work/bin:$PATH" SOURCE="$source" NEW_RELEASE=no GITHUB_EVENT_NAME=push
  GITHUB_REF=refs/heads/main GITHUB_SHA="$source" GITHUB_REPOSITORY=example/project
  GITHUB_STEP_SUMMARY="$work/signer-summary" GITHUB_WORKSPACE="$work" RUNNER_TEMP="$work"
  CHECKED_TIP="$tip" WORKER_RELEASE_KEY="$key" LEGION=1.2.3 LEGION_STATE=reserved PREVIOUS=0.0.0
  PLAN="$(jq -cn --arg source "$source" '{legion:{notice_baseline:"initial",tag_object:$source}}')" WORKER_IMAGE="$image" WORKER_DIGEST="$worker_digest"
  RELEASE_DIGEST="$worker_digest" ACTUAL_REGISTRY="$scripts/release-registry-image.sh")
cat > bin/skopeo <<'SH'
#!/bin/bash
set -eu
test "$*" = "copy --all --preserve-digests oci:$RUNNER_TEMP/worker-oci docker://$WORKER_IMAGE:sha-${GITHUB_SHA::12}"
printf 'commit %s\n' "$WORKER_DIGEST" >> publication
SH
cat > .github/scripts/release-create.sh <<'SH'
#!/bin/bash
set -eu
[[ $1 == --worker-draft && $2 == legion-v1.2.3 ]]
grep -Fxq "\`$WORKER_IMAGE@$RELEASE_DIGEST\`" "$3"
(cd assets && sha256sum --check --strict SHA256SUMS) >/dev/null
printf 'draft_id=441\n'
SH
cat > .github/scripts/release-worker-draft.sh <<'SH'
#!/bin/bash
set -eu
[[ $1 == finish && $2 == legion-v1.2.3 && $3 == 441 ]]
(cd assets && sha256sum --check --strict SHA256SUMS)
printf 'release %s\n' "$RELEASE_DIGEST" >> publication
SH
cat > .github/scripts/release-registry-image.sh <<'SH'
#!/bin/bash
set -eu
case $1 in
  --worker-notes | --worker-release-binding | --worker-reservation) exec "$ACTUAL_REGISTRY" "$@" ;;
esac
test "$*" = "--complete-worker $WORKER_IMAGE $LEGION $RELEASE_DIGEST"
grep -Fxq "release $RELEASE_DIGEST" publication
printf 'alias %s\n' "$RELEASE_DIGEST" >> publication
SH
chmod +x bin/skopeo .github/scripts/release-{create,registry-image}.sh
env "${signer_env[@]}" GITHUB_OUTPUT="$work/signer" bash -eo pipefail -c "$signer_step"
test "$(< "$work/signer")" = "tag_object=$source"$'\nrelease_state=missing\ncurrent=true'
signer_env+=(WORKER_TAG_OBJECT="$(sed -n 's/^tag_object=//p' "$work/signer")")
mkdir assets
printf 'retained amd64\n' > assets/legion-linux-amd64.tar.gz
printf 'retained arm64\n' > assets/legion-linux-arm64.tar.gz
notes_body=$(yq -er '.jobs.publish_worker.steps[] | select(.id=="legion_draft_body") | .run' "$scripts/../workflows/worker-image.yaml")
env "${signer_env[@]}" GITHUB_OUTPUT="$work/prepared-notes" HAS_NOTES=false \
  bash -eo pipefail -c "$notes_body"
signer_env+=(BODY_DIGEST="$(sed -n 's/^digest=//p' "$work/prepared-notes")")
for step in worker worker_release_binding legion_release legion_finish worker_version; do
  body=$(yq -er ".jobs.publish_worker.steps[] | select(.id==\"$step\") | .run" "$scripts/../workflows/worker-image.yaml")
  env "${signer_env[@]}" GITHUB_OUTPUT="$work/published-worker" HELD_DIGEST= DRAFT_ID=441 bash -eo pipefail -c "$body"
done
jq -e --arg source "$source" --arg image "$image" --arg digest "$worker_digest" \
  '. == {kind:"legion-worker-release/v1",ref:"refs/tags/legion-v1.2.3",tag_object:$source,source:$source,image:$image,digest:$digest}' \
  worker-release-binding.json >/dev/null
diff -u <(printf '%s\n' "commit $worker_digest" "release $worker_digest" "alias $worker_digest") publication
test "$(< "$work/published-worker")" = "digest=$worker_digest"$'\ndraft_id=441'
printf '%s\n' 'PASS: the selected freshness rerun and signer publish the retained archives and worker after a docs-only advance'

# The signer transport stubs are only for the workflow body exercise.
cp "$scripts"/{release-registry-image,release-worker-draft}.sh .github/scripts/
ARCHIVE_MODE=signer-only OWN_RELEASE=yes refuse failure success '' no "$recover" 23 legion-v1.2.3
ARCHIVE_MODE=archive-only refuse failure failure "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
ARCHIVE_MODE=archive-history-incomplete refuse failure success '' no "$recover" 23 legion-v1.2.3
ARCHIVE_MODE=timeout-aggregate refuse failure cancelled "$timeout" no "$recover" 23 legion-v1.2.3
ARCHIVE_MODE=timeout-aggregate refuse failure cancelled 'Cancelled by operator' no "$recover" 23 legion-v1.2.3 --confirmed-timeout
ARCHIVE_MODE=timeout-aggregate MIXED=yes refuse failure cancelled "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
ARCHIVE_MODE=timeout-aggregate retry failure cancelled "$timeout" no "$recover" 23 legion-v1.2.3 --confirmed-timeout
test "$(< writes)" = 'run rerun 23 --job 77'
: > writes
ATTEMPT_CHANGE=before-check ARCHIVE_MODE=failed refuse failure failure '' no "$recover" 23 legion-v1.2.3
test ! -e stale-requests
rm run-read
ATTEMPT_CHANGE=after-check ARCHIVE_MODE=failed refuse failure failure '' no "$recover" 23 legion-v1.2.3
test "$(< stale-requests)" = 'run rerun 23 --job 77'
rm run-read replacement-queued
printf '%s\n' 'changed fixture notice input' > docs/notice-input.rc
git add docs/notice-input.rc
git commit -qm 'change configured notice bytes'
git revert --no-edit HEAD >/dev/null
ARCHIVE_MODE=signer-only refuse failure success '' no "$recover" 23 legion-v1.2.3
: > "$work/freshness"
read_proof
test "$(< "$work/freshness")" = tip=superseded
printf '%s\n' 'PASS: restoring transiently changed notice bytes cannot admit the older signer or rerun'
printf '%s\n' '{"name":"changed-fixture"}' > docs/site/package.json
git add docs/site/package.json
git commit -qm 'advance a docs-site worker input'
refuse failure failure '' no "$recover" 23 legion-v1.2.3
printf '%s\n' changed > worker-input
git add worker-input
git commit -qm 'advance a worker input'
refuse failure failure '' no "$recover" 23 legion-v1.2.3
(cd docs && refuse failure failure '' no "$work/$recover" 23 legion-v1.2.3)
printf '%s\n' 'PASS: worker and Legion archive recovery preserve the original reservation and successful job attempts after a docs-only advance'

fi
if [[ $mode != recovery ]]; then
report=$(yq -er '.jobs.report_worker_timeout.steps[] | select(.id=="timeout_report") | .run' "$scripts/../workflows/release-envoy-listener.yaml")
yq -er '.jobs.report_worker_timeout.if' "$scripts/../workflows/release-envoy-listener.yaml" |
  grep -Fq 'contains(fromJSON('\''["failure", "cancelled", "timed_out"]'\''), github.event.workflow_run.conclusion)'
report_timeout() {
  env PATH="$work/bin:$PATH" SOURCE="$source" ANNOTATION="$1" JOB_RESULT="${REPORT_JOB_RESULT:-cancelled}" \
    GITHUB_REPOSITORY=example/project GITHUB_SERVER_URL=https://github.com RUN_ID=23 ATTEMPT=2 ISSUER="$source" \
    RUN_CONCLUSION="${REPORT_CONCLUSION:-cancelled}" \
    GITHUB_WORKSPACE="$work" GITHUB_STEP_SUMMARY="$work/summary" bash -eo pipefail -c "$report"
}
if [[ $mode == report-metadata || $mode == report || $mode == all ]]; then
  : > writes
  report_timeout 'Cancelled by operator' > report-cancelled.log 2>&1
  [[ ! -s report-cancelled.log && ! -s summary && ! -s writes ]]
  printf 'Deliberate cancellation exit=0 heading=none writes=0\n'
  rc=0
  report_timeout "$timeout" > report-deadline.log 2>&1 || rc=$?
  [[ $rc == 1 && -s summary && ! -s writes ]]
  grep -F 'GitHub reported the 30-minute worker deadline' report-deadline.log
  for malformed in current-nul current-error history-nul; do
    rc=0
    : > summary
    if [[ $malformed == history-nul ]]; then
      REPORT_JOBS=$malformed REPORT_JOB_RESULT=success ARCHIVE_MODE=archive-only report_timeout '' \
        > "$malformed.log" 2>&1 || rc=$?
    else
      REPORT_JOBS=$malformed report_timeout "$timeout" > "$malformed.log" 2>&1 || rc=$?
    fi
    printf 'Worker report %s exit=%s summary_bytes=%s writes=%s\n' \
      "$malformed" "$rc" "$(wc -c < summary)" "$(wc -l < writes)"
    cat "$malformed.log"
    if [[ -s summary ]]; then cat summary; fi
    [[ $rc == 1 && ! -s summary && ! -s writes ]]
    grep -Fq 'Could not read the worker timeout evidence' "$malformed.log"
  done
  if [[ $mode == report-metadata ]]; then exit 0; fi
fi
: > writes
report_timeout 'Cancelled by operator' > report.log
test ! -s report.log && test ! -s summary
REPORT_JOB_RESULT=success ARCHIVE_MODE=archive-only report_timeout '' > report.log
test ! -s report.log && test ! -s summary
REPORT_JOB_RESULT=failure report_timeout 'Process completed with exit code 1.' > report.log
test ! -s report.log && test ! -s summary
REPORT_JOB_RESULT=success MIXED_JOB=yes report_timeout '' > report.log
test ! -s report.log && test ! -s summary
if ARCHIVE_MODE=timeout-aggregate REPORT_CONCLUSION=timed_out report_timeout "$timeout" > report.log; then exit 1; fi
grep -q '::error::GitHub reported the 30-minute worker deadline' report.log
grep -qF '/actions/runs/23/attempts/2' summary
grep -Fq 'The workflow concluded with `timed_out`.' summary
test ! -s writes
: > summary
if RUNNER_DIAGNOSTIC=yes report_timeout "$timeout" > report.log; then exit 1; fi
grep -qF '/actions/runs/23/attempts/2' summary
grep -q 'Recovery requires the guarded release workflow and confirmation' summary
test ! -s writes
: > summary
for evidence in annotation sibling historical incomplete; do
  case $evidence in
    annotation) if MIXED=yes report_timeout "$timeout" > report.log; then exit 1; fi ;;
    sibling) if MIXED_JOB=yes report_timeout "$timeout" > report.log; then exit 1; fi ;;
    historical) if WORKER_NAME='worker_image / build' report_timeout "$timeout" > report.log; then exit 1; fi ;;
    incomplete) if JOBS_MODE=incomplete report_timeout "$timeout" > report.log; then exit 1; fi ;;
  esac
  grep -q '::error::GitHub reported the 30-minute worker deadline' report.log
  grep -qF '/actions/runs/23/attempts/2' summary
  if [[ $evidence != historical ]]; then
    grep -q 'ineligible for worker recovery' summary
  fi
  : > summary
done
for evidence in empty-jobs malformed-jobs empty-annotations exhausted-annotations unavailable-annotations missing-prior-success incomplete-history; do
  case $evidence in
    empty-jobs) if JOBS_MODE=empty report_timeout "$timeout" > report.log 2>&1; then exit 1; fi ;;
    malformed-jobs) if JOBS_MODE=malformed report_timeout "$timeout" > report.log 2>&1; then exit 1; fi ;;
    empty-annotations) if ANNOTATION_MODE=empty report_timeout "$timeout" > report.log 2>&1; then exit 1; fi ;;
    exhausted-annotations) if ANNOTATION_MODE=exhausted report_timeout "$timeout" > report.log 2>&1; then exit 1; fi ;;
    unavailable-annotations) if ANNOTATION_MODE=unreadable report_timeout "$timeout" > report.log 2>&1; then exit 1; fi ;;
    missing-prior-success) if ARCHIVE_MODE=archive-only report_timeout "$timeout" > report.log 2>&1; then exit 1; fi ;;
    incomplete-history) if REPORT_JOB_RESULT=success ARCHIVE_MODE=archive-history-incomplete report_timeout "$timeout" > report.log 2>&1; then exit 1; fi ;;
  esac
  grep -q 'Could not read the worker timeout evidence' report.log
  test ! -s summary
done
test ! -s writes
if EXPORT_STEP=failed REPORT_JOB_RESULT=failure REPORT_CONCLUSION=failure report_timeout "$export_timeout" > report.log; then
  echo 'The 1-minute worker image export deadline was not reported.' >&2
  exit 1
fi
grep -Fq 'GitHub reported the 1-minute worker image export deadline' report.log
grep -Fq '/actions/runs/23/attempts/2' summary
test ! -s writes
echo 'PASS: failed and cancelled release runs report the worker deadline without starting a rerun'
fi
