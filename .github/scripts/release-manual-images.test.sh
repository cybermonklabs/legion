#!/usr/bin/env bash
set -euo pipefail
scripts=$(cd -- "$(dirname -- "$0")" && pwd)
group=${1:?manual behavior group}
[[ $group == order || $group == registry ]]
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-manual-images.XXXXXXXX")
mkdir "$work/bin"
yq -o=json 'explode(.) | .jobs.publish_test_images' "$scripts/../workflows/release-envoy-listener.yaml" > "$work/job.json"
for step in source archives 'Publish only commit-tagged test images'; do
  jq -er --arg name "$step" '.steps[] | select(.id == $name or .name == $name) | .run' "$work/job.json" > "$work/${step%% *}.sh"
done
jq -e '.concurrency == {group:"release-publish-test-images","cancel-in-progress":false,queue:"max"} and
  .permissions == {actions:"read", packages:"write"} and
  any(.steps[]; .with."artifact-ids" == "${{ steps.archives.outputs.ids }}" and
    .with."run-id" == "${{ github.event.workflow_run.id }}" and .with."digest-mismatch" == "error")' "$work/job.json" >/dev/null

printf -v source '%040d' 1
printf -v head '%040d' 2
repo=example/release
title="Test images v2 · $source · request"
clock=$(date -u +%Y-%m-%dT%H:%M:%SZ)
# Artifact name, producer job name, and OCI archive file.
cat > "$work/producers" <<'EOF'
worker-oci|worker_image_test|worker.oci.tar
nats-hub-oci|nats_hub_build|nats-hub.oci.tar
postgres-fixture-oci|postgres_fixture_test|postgres-fixture.oci.tar
envoy-image-oci-amd64|envoy_image_test / Listener test image (amd64)|envoy-amd64.oci.tar
envoy-image-oci-arm64|envoy_image_test / Listener test image (arm64)|envoy-arm64.oci.tar
merge-window-image-oci-amd64|merge window docker (amd64)|envoy-merge-window-amd64.oci.tar
merge-window-image-oci-arm64|merge window docker (arm64)|envoy-merge-window-arm64.oci.tar
intake-receiver-image-oci-amd64|intake receiver docker (amd64)|envoy-intake-receiver-amd64.oci.tar
intake-receiver-image-oci-arm64|intake receiver docker (arm64)|envoy-intake-receiver-arm64.oci.tar
loadtest-oci-amd64|Loadtest image (amd64)|loadtest-amd64.oci.tar
loadtest-oci-arm64|Loadtest image (arm64)|loadtest-arm64.oci.tar
EOF
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
endpoint="repos/$GITHUB_REPOSITORY/actions/runs/$BUILD_RUN/attempts"
case "$*" in
  "api $endpoint/$BUILD_ATTEMPT"|"api ${endpoint%/attempts}")
    lookup=run
    if [[ $2 == "$endpoint/$BUILD_ATTEMPT" ]]; then lookup=attempt; fi
    printf '%s\n' "$lookup" >> "$CASE/metadata-reads"
    jq -cn --arg lookup "$lookup" --argjson id "$BUILD_RUN" --argjson attempt "$BUILD_ATTEMPT" --arg sha "$BUILD_SHA" \
      --arg repo "$GITHUB_REPOSITORY" --arg title "$BUILD_TITLE" --arg mode "$MODE" '
      {id:$id,run_attempt:$attempt,head_sha:$sha,head_branch:"main",head_repository:{full_name:$repo},display_title:$title,
       path:".github/workflows/release.yaml",event:"workflow_dispatch",status:"completed",conclusion:"success"} |
      if $mode == ("push-" + $lookup) then .event="push"
      elif $mode == "wrong-attempt" then .run_attempt+=1 elif $mode == "cancelled" then .conclusion="cancelled" else . end' ;;
  "api --paginate --slurp $endpoint/"*'/jobs?per_page=100')
    path=${!#}; attempt=${path#"$endpoint/"}; attempt=${attempt%%/*}
    printf '%s\n' "$attempt" >> "$CASE/job-reads"
    jq -Rsn --rawfile producers "$PRODUCERS" --argjson run "$BUILD_RUN" --argjson attempt "$attempt" \
      --arg mode "$MODE" --arg sha "$BUILD_SHA" '
      def row($id; $name): {id:$id,name:$name,run_id:$run,run_attempt:$attempt,head_sha:$sha,status:"completed",conclusion:"success"};
      ($producers | split("\n") | map(select(length>0) | split("|"))) as $items |
      ($mode | IN("carried", "history-cancelled", "history-timeout")) as $carry |
      [row(80 + $attempt; "image_source")] +
      [range(0; $items | length) as $i | ($i + 1) as $index |
        select(if $mode == "missing-history" then $index != 1
          elif $carry and $attempt == 1 then $index == 1
          elif $carry then $index != 1 else true end) |
        row(100*$attempt+$index; $items[$i][1])] |
      if $mode == "history-cancelled" and $attempt == 1 then .[1].conclusion="cancelled"
      elif $mode == "history-timeout" and $attempt == 1 then .[1].conclusion="timed_out"
      elif $mode == "duplicate-job" then . + [.[1]|.id+=20]
      elif $mode == "changed-history" then .[1].head_sha=""
      elif $mode == "failed-current" then .[1].conclusion="failure" else . end |
      [{total_count:(length + (if $mode == "incomplete-history" then 1 else 0 end)),jobs:.}]' ;;
  "api repos/$GITHUB_REPOSITORY/actions/jobs/"*'/logs')
    path=${!#}; job=${path%/logs}; job=${job##*/}; index=$((job%100))
    printf '%s\n' "$job" >> "$CASE/upload-reads"
    archive=$(awk -F '|' -v n="$index" 'NR==n {print $1}' "$PRODUCERS")
    [[ -n $archive ]]
    id=$((job+500))
    if [[ $MODE == duplicate-artifact ]]; then id=601; fi
    if [[ $MODE == missing-upload ]]; then exit 0; fi
    printf '%s Artifact %s has been successfully uploaded! Final size is 42 bytes. Artifact ID is %s\n' "$CLOCK" "$archive" "$id"
    if [[ $MODE == duplicate-upload ]]; then
      printf '%s Artifact %s has been successfully uploaded! Final size is 42 bytes. Artifact ID is %s\n' "$CLOCK" "$archive" "$id"
    fi ;;
  "api repos/$GITHUB_REPOSITORY/actions/artifacts/"*)
    path=${!#}; id=${path##*/}; index=$((id%100))
    archive=$(awk -F '|' -v n="$index" 'NR==n {print $1}' "$PRODUCERS")
    printf '%s\n' "$id" >> "$CASE/artifact-reads"
    jq -cn --argjson id "$id" --arg name "$archive" --argjson run "$BUILD_RUN" --arg sha "$BUILD_SHA" --arg mode "$MODE" '
      {id:$id,name:$name,size_in_bytes:42,expired:false,digest:("sha256:" + ("1" * 64)),
       workflow_run:{id:$run,head_sha:$sha,head_branch:"main"}} |
      if $mode == "changed-id" then .id+=1 elif $mode == "bad-digest" then .digest=""
      elif $mode == "expired" then .expired=true else . end' ;;
  *) printf 'Unexpected API call %s\n' "$*" >&2; exit 92 ;;
esac
SH
cat > "$work/bin/skopeo" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$1:$2" in
  inspect:--raw)
    printf '%s\n' '{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64"}}]}' ;;
  inspect:--config)
    jq -cn --arg sha "$RELEASE_SHA" '{os:"linux",architecture:"amd64",config:{Labels:{"org.opencontainers.image.revision":$sha}}}' ;;
  --override-os:linux) jq -cn --arg arch "$4" '{os:"linux",architecture:$arch}' ;;
  copy:--all)
    [[ $3 == --preserve-digests ]]
    src=${@: -2:1}; dest=${!#}
    case $dest in
      oci:*)
        [[ $src == oci-archive:* && ${@: -4:1} == --digestfile ]]
        member=index.json
        case $src in */nats-hub-oci/*|*/postgres-fixture-oci/*|*/dist-pair/*) member=./index.json ;; esac
        file=${@: -3:1}
        digest=$(tar -xOf "${src#oci-archive:}" "$member" | jq -er '.manifests[0].digest')
        if [[ $MODE == changed-staged-bytes && $src == */loadtest-oci-arm64/* ]]; then
          printf -v digest 'sha256:%064d' 0
        fi
        if [[ $MODE == raw-staged-digest && $src == */worker-oci/* ]]; then
          printf '%s\000%s\n' "${digest:0:10}" "${digest:10}" > "$file"
          exit 0
        fi
        case $src in *-amd64.oci.tar|*-arm64.oci.tar)
          layout=${dest#oci:}; layout=${layout%:*}
          mkdir -p "$layout"
          tar -xf "${src#oci-archive:}" -C "$layout" index.json blobs
          ;;
        esac
        printf '%s\n' "$digest" > "$file" ;;
      docker://*@sha256:*)
        ref=${dest#docker://}
        layout=${src#oci:}; layout=${layout%/image:verified}
        [[ $(<"$layout/digest") == "${ref##*@}" ]]
        if [[ $MODE == interrupted-child && $ref == */envoy@* ]] &&
          grep -q '^CHILD .*\/envoy@' "$TRACE"; then exit 43; fi
        key=$(printf '%s' "$ref" | sha256sum)
        cp "$layout/digest" "$STATE/${key%% *}"
        printf 'CHILD %s\n' "$ref" >> "$TRACE" ;;
      docker://*:test-v2-*)
        layout=${src#oci:}; layout=${layout%/image:verified}; ref=${dest#docker://}
        if [[ ${MODE:-} == interrupted && $ref == *-dist:test-v2-* ]]; then exit 42; fi
        key=$(printf '%s' "$ref" | sha256sum)
        cp "$layout/digest" "$STATE/${key%% *}"
        printf 'TAG %s %s\n' "$ref" "$(<"$layout/digest")" >> "$TRACE" ;;
      *) exit 92 ;;
    esac ;;
  *) exit 92 ;;
esac
SH
cat > "$work/bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ $1:$2 == buildx:imagetools ]]
render_index() {
  local annotation=${2##*=} first=${3##*@} second=${4##*@}
  jq -n --arg revision "$annotation" \
    --slurpfile first "$FIXTURE/${first#sha256:}.json" \
    --slurpfile second "$FIXTURE/${second#sha256:}.json" '
    {schemaVersion:2,mediaType:"application/vnd.oci.image.index.v1+json",
      manifests:($first[0] + $second[0]),annotations:{"org.opencontainers.image.revision":$revision}}
  '
}
case $3:$4 in
  create:--dry-run)
    shift 4
    printf '%s\n' "$*" >> "$TRACE.dry-runs"
    body=$(render_index "$@")
    case $MODE in
      raw-index) printf '\000' ;;
      malformed-index) printf '{bad}\n'; exit 0 ;;
      wrong-child) body=$(jq '.manifests[0].digest = ("sha256:" + ("9" * 64))' <<< "$body") ;;
      wrong-revision) body=$(jq '.annotations["org.opencontainers.image.revision"] = ("9" * 40)' <<< "$body") ;;
      wrong-platform) body=$(jq '.manifests[0].platform.architecture = "arm64"' <<< "$body") ;;
      missing-attestation) body=$(jq 'del(.manifests[1])' <<< "$body") ;;
      duplicate-key) body=${body/\{/$'{\n  "schemaVersion": 1,'} ;;
    esac
    printf '%s\n' "$body"
    if [[ $MODE == failed-index ]]; then exit 47; fi ;;
  create:--tag)
    ref=$5; shift 5
    key=$(printf '%s' "$ref" | sha256sum)
    body=$(render_index "$@")
    sum=$(printf '%s' "$body" | sha256sum)
    printf 'sha256:%s\n' "${sum%% *}" > "$STATE/${key%% *}"
    printf 'TAG %s sha256:%s\n' "$ref" "${sum%% *}" >> "$TRACE" ;;
  inspect:--format)
    ref=$6; key=$(printf '%s' "$ref" | sha256sum)
    printf '%s\n' "$ref" >> "$TRACE.reads"
    case $MODE in
      registry-denied) echo 'ERROR: denied' >&2; exit 1 ;;
      raw-absence) printf 'ERROR: %s: not fou\000nd\n' "$ref" >&2; exit 1 ;;
      bad-stdout) echo 'unexpected stdout'; printf 'ERROR: %s: not found\n' "$ref" >&2; exit 1 ;;
      noisy-absence) printf 'ERROR: %s: not found\n\n' "$ref" >&2; exit 1 ;;
      wrong-status) printf 'ERROR: %s: not found\n' "$ref" >&2; exit 23 ;;
      successful-absence) printf 'ERROR: %s: not found\n' "$ref" >&2; exit 0 ;;
      mixed-streams) cat "$STATE/${key%% *}"; echo 'ERROR: denied' >&2; exit 0 ;;
      invalid-digest) echo sha256:bad; exit 0 ;;
      raw-digest) printf 'sha256:%032d\000%032d\n' 0 1; exit 0 ;;
      absence-no-newline) printf 'ERROR: %s: not found' "$ref" >&2; exit 1 ;;
      child-denied|child-conflict)
        if [[ $ref == */envoy@* && -f $STATE/${key%% *} ]]; then
          if [[ $MODE == child-denied ]]; then echo 'ERROR: denied' >&2; exit 1; fi
          printf 'sha256:%064d\n' 0
          exit 0
        fi ;;
    esac
    if [[ -f $STATE/${key%% *} ]]; then cat "$STATE/${key%% *}"
    else printf 'ERROR: %s: not found\n' "$ref" >&2; exit 1; fi ;;
  *) exit 92 ;;
esac
SH
chmod +x "$work/bin/"*

read_source() {
  local dir=$1 run=$2 attempt=$3 display_title=${4:-$title}
  mkdir "$dir"
  env GITHUB_OUTPUT="$dir/source" GITHUB_STEP_SUMMARY="$dir/summary" BUILD_BRANCH=main BUILD_TITLE="$display_title" \
    BUILD_URL=https://example.invalid/run BUILD_RUN="$run" BUILD_ATTEMPT="$attempt" bash -eo pipefail "$work/source.sh"
  local selected=all
  if [[ $display_title == 'Dispatch images v2 · '* ]]; then selected=dispatch; fi
  printf 'commit=%s\ntag=test-v2-%s-%s-%s\nimages=%s\n' "$source" "$source" "$run" "$attempt" "$selected" | cmp - "$dir/source"
}

refuse_source() {
  local branch=$1 display_title=$2 run=$3 attempt=$4 rc=0
  local -a locators=()
  [[ -z $run ]] || locators+=("BUILD_RUN=$run")
  [[ -z $attempt ]] || locators+=("BUILD_ATTEMPT=$attempt")
  env -u BUILD_RUN -u BUILD_ATTEMPT "${locators[@]}" GITHUB_OUTPUT="$work/rejected-source" \
    GITHUB_STEP_SUMMARY="$work/rejected-summary" BUILD_BRANCH="$branch" BUILD_TITLE="$display_title" \
    BUILD_URL=https://example.invalid/run bash -eo pipefail "$work/source.sh" > "$work/rejected-source.log" 2>&1 || rc=$?
  [[ $rc == 1 && ! -e $work/rejected-source && ! -e $work/rejected-summary ]]
  grep -Fq 'does not identify a test image source and producer attempt on main' "$work/rejected-source.log"
}

admit() {
  local dir=$1 run=$2 attempt=$3 mode=$4 rc=0 expected
  read_source "$dir" "$run" "$attempt"
  env PATH="$work/bin:$PATH" GITHUB_OUTPUT="$dir/archives" GITHUB_REPOSITORY="$repo" \
    BUILD_TITLE="$title" BUILD_RUN="$run" BUILD_ATTEMPT="$attempt" BUILD_SHA="$head" \
    MODE="$mode" CASE="$dir" CLOCK="$clock" PRODUCERS="$work/producers" POSTGRES_REQUIRED=true LOADTEST_REQUIRED=true \
    bash -eo pipefail "$work/archives.sh" > "$dir/admission.log" 2>&1 || rc=$?
  printf 'Archive admission %s run=%s attempt=%s exit=%s\n' "$mode" "$run" "$attempt" "$rc"
  if [[ $mode == healthy || $mode == carried ]]; then
    if [[ $rc != 0 ]]; then cat "$dir/admission.log"; return 1; fi
    if [[ $mode == carried ]]; then
      grep -Fxq 'ids=702,703,704,705,706,707,708,709,710,711,601' "$dir/archives"
      printf '2\n1\n' | cmp - "$dir/job-reads"
    else
      expected=$(awk -v base="$((100*attempt+500))" 'BEGIN {printf "ids="} {printf "%s%d", NR==1?"":",",base+NR} END {print ""}' "$work/producers")
      grep -Fxq "$expected" "$dir/archives"
    fi
  else
    [[ $rc != 0 && ! -e $dir/archives ]]
    case $mode in
      push-run|push-attempt)
        [[ ! -e $dir/job-reads && ! -e $dir/upload-reads && ! -e $dir/artifact-reads ]]
        if [[ $mode == push-run ]]; then printf 'run\n'; else printf 'run\nattempt\n'; fi | cmp - "$dir/metadata-reads" ;;
      history-cancelled|history-timeout)
        printf '2\n1\n' | cmp - "$dir/job-reads"
        printf '%s\n' {202..211} | cmp - "$dir/upload-reads"
        printf '%s\n' {702..711} | cmp - "$dir/artifact-reads" ;;
      wrong-attempt|cancelled) [[ ! -e $dir/job-reads ]] ;;
      duplicate-job|changed-history|failed-current|incomplete-history)
        [[ -s $dir/job-reads && ! -e $dir/upload-reads ]] ;;
      duplicate-upload|missing-upload) [[ -s $dir/upload-reads && ! -e $dir/artifact-reads ]] ;;
      duplicate-artifact|changed-id|bad-digest|expired|missing-history) [[ -s $dir/artifact-reads ]] ;;
    esac
  fi
}

native_archive() {
  local dir=$1 archive=$2 name=$3 digest=$4 arch=${2##*-}
  local layout="$dir/native/$archive/image" leaf sum root entries att ref
  local media=application/vnd.oci.image.manifest.v1+json index=application/vnd.oci.image.index.v1+json
  mkdir -p "$layout/blobs/sha256"
  leaf=$(printf '{"schemaVersion":2,"mediaType":"%s","annotations":{"fixture":"%s/%s"}}' "$media" "$digest" "$arch")
  sum=$(printf '%s' "$leaf" | sha256sum); ref=sha256:${sum%% *}
  printf '%s' "$leaf" > "$layout/blobs/sha256/${ref#sha256:}"
  entries=$(printf '[{"mediaType":"%s","digest":"%s","size":%s,"platform":{"architecture":"%s","os":"linux"}}]' \
    "$media" "$ref" "${#leaf}" "$arch")
  root=$ref
  if [[ $archive == envoy-image-oci-* ]]; then
    att=$(printf '{"schemaVersion":2,"mediaType":"%s","annotations":{"fixture":"%s"}}' "$media" "$ref")
    sum=$(printf '%s' "$att" | sha256sum)
    printf '%s' "$att" > "$layout/blobs/sha256/${sum%% *}"
    entries=$(jq -c --arg media "$media" --arg digest "sha256:${sum%% *}" --arg ref "$ref" --argjson size "${#att}" '
      . + [{mediaType:$media,digest:$digest,size:$size,platform:{os:"unknown",architecture:"unknown"},
        annotations:{"vnd.docker.reference.type":"attestation-manifest","vnd.docker.reference.digest":$ref}}]
    ' <<< "$entries")
    leaf=$(printf '{"schemaVersion":2,"mediaType":"%s","manifests":%s}' "$index" "$entries")
    sum=$(printf '%s' "$leaf" | sha256sum); root=sha256:${sum%% *}
    printf '%s' "$leaf" > "$layout/blobs/sha256/${root#sha256:}"
  fi
  printf '%s\n' "$entries" > "$dir/native/${root#sha256:}.json"
  printf '{"manifests":[{"digest":"%s"}]}\n' "$root" > "$layout/index.json"
  tar --blocking-factor=1 -cf "$dir/oci/$archive/$name" -C "$layout" index.json blobs
}

publish() {
  local dir=$1 state=$2 tag=$3 digest=$4 mode=$5 rc=0
  local ref key stored expected_tags
  local -a images
  local archive job name member dist_key list origin sum
  local optional=true selection=all event_run=$6 event_attempt=$7
  local fixture=$dir
  if [[ $group == registry ]]; then fixture="$work/native-input-${digest#sha256:}"; fi
  case $mode in registry-denied|raw-absence|conflicting-replay|raw-staged-digest) optional=false ;; esac
  if [[ $mode == dispatch* ]]; then selection=dispatch; optional=false; fi
  mkdir -p "$dir/oci/dist-pair"
  : > "$dir/effects"
  while IFS='|' read -r archive job name; do
    if [[ $selection == dispatch && $archive != envoy-image-oci-* && $archive != merge-window-image-oci-* ]]; then continue; fi
    if [[ $optional == false && ($archive == postgres-fixture-oci || $archive == loadtest-oci-*) ]]; then continue; fi
    mkdir "$dir/oci/$archive"
    member=index.json
    case $archive in nats-hub-oci|postgres-fixture-oci) member=./index.json ;; esac
    case $archive in
      *-amd64|*-arm64)
        if [[ $group == order ]]; then
          native_archive "$fixture" "$archive" "$name" "$digest"
        else
          if [[ ! -e $fixture/oci/$archive/$name ]]; then
            mkdir -p "$fixture/oci/$archive"
            native_archive "$fixture" "$archive" "$name" "$digest"
          fi
          ln "$fixture/oci/$archive/$name" "$dir/oci/$archive/$name"
        fi
        ;;
      *)
        printf '{"manifests":[{"digest":"%s"}]}\n' "$digest" > "$dir/index.json"
        tar --blocking-factor=1 -cf "$dir/oci/$archive/$name" -C "$dir" "$member"
        ;;
    esac
  done < "$work/producers"
  jq -cn --arg digest "$digest" '{manifests:[{digest:$digest}]}' > "$dir/index.json"
  dist_key=legion-dist-100-1
  tar --blocking-factor=1 -cf "$dir/oci/dist-pair/$dist_key.tar" -C "$dir" ./index.json
  printf '/opt/legion/bin/legion\n' > "$dir/oci/dist-pair/$dist_key.txt"
  sum=$(sha256sum < "$dir/oci/dist-pair/$dist_key.tar")
  list=$(sha256sum < "$dir/oci/dist-pair/$dist_key.txt")
  origin=$(jq -cn --arg key "$dist_key" --arg a "${sum%% *}" --arg b "${list%% *}" '
    {archive:{name:($key+".tar"),digest:$a},inventory:{name:($key+".txt"),digest:$b}}')
  if [[ $mode == modified-dist ]]; then printf 'extra bytes\n' >> "$dir/oci/dist-pair/$dist_key.tar"; fi
  if [[ $selection == dispatch ]]; then origin=''; fi
  env PATH="$work/bin:$PATH" GITHUB_REPOSITORY="$repo" RELEASE_SHA="$source" TEST_TAG="$tag" \
    IMAGES="$selection" BUILD_RUN="$event_run" BUILD_ATTEMPT="$event_attempt" \
    RUNNER_TEMP="$dir" GITHUB_STEP_SUMMARY="$dir/summary" GITHUB_OUTPUT="$dir/digests" STATE="$state" TRACE="$dir/effects" MODE="$mode" \
    FIXTURE="$fixture/native" POSTGRES_REQUIRED="$optional" LOADTEST_REQUIRED="$optional" DIST_REQUIRED="$optional" DIST_ORIGIN="$origin" \
    bash -eo pipefail "$work/Publish.sh" > "$dir/publish.log" 2>&1 || rc=$?
  printf 'Publisher %s %s exit=%s writes=%s\n' "$mode" "$tag" "$rc" "$(wc -l < "$dir/effects")"
  case $mode in
    dispatch-refused)
      [[ $rc == 1 && ! -s $dir/effects && ! -e $dir/effects.reads && ! -e $dir/effects.dry-runs ]]
      [[ ! -e $dir/digests && ! -e $dir/summary ]] ;;
    dispatch|dispatch-repeat)
      if [[ $rc != 0 ]]; then cat "$dir/publish.log"; return 1; fi
      if [[ $mode == dispatch ]]; then
        [[ $(grep -c '^TAG ' "$dir/effects") == 2 && $(grep -c '^CHILD ' "$dir/effects") == 4 ]]
      else [[ ! -s $dir/effects ]]; fi ;;
    fresh|duplicate|resume|resume-child)
      if [[ $rc != 0 ]]; then cat "$dir/publish.log"; return 1; fi
      images=("$repo-worker" "$repo-dist" "$repo/envoy" "$repo/loadtest" "$repo/envoy-merge-window"
        "$repo/envoy-intake-receiver" "$repo/ci" "$repo/postgres-fixture")
      for image in "${images[@]}"; do
        ref="ghcr.io/$image:$tag"; key=$(printf '%s' "$ref" | sha256sum)
        stored=$(<"$state/${key%% *}")
        grep -Fq "\`$ref\` → \`ghcr.io/$image@$stored\`" "$dir/summary"
        if [[ $mode == fresh || ($mode == resume && $image != "$repo-worker") ]]; then
          grep -Fxq "TAG $ref $stored" "$dir/effects"
        fi
      done
      if [[ $mode == fresh || $mode == resume ]]; then
        expected_tags=8
        if [[ $mode == resume ]]; then expected_tags=7; fi
        [[ $(grep -c '^TAG ' "$dir/effects") == "$expected_tags" && $(grep -c '^CHILD ' "$dir/effects") == 8 ]]
      elif [[ $mode == resume-child ]]; then
        [[ $(grep -c '^TAG ' "$dir/effects") == 6 && $(grep -c '^CHILD ' "$dir/effects") == 7 ]]
      else [[ ! -s $dir/effects ]]
      fi ;;
    interrupted)
      [[ $rc == 42 && $(wc -l < "$dir/effects") == 1 ]]
      grep -Fxq "TAG ghcr.io/$repo-worker:$tag $digest" "$dir/effects" ;;
    interrupted-child) [[ $rc == 43 && $(wc -l < "$dir/effects") == 3 ]] ;;
    *) [[ $rc != 0 && ! -s $dir/effects ]] ;;
  esac
}

if [[ $group == order ]]; then
  for fault in push-run push-attempt wrong-attempt cancelled duplicate-job changed-history failed-current incomplete-history \
      duplicate-upload missing-upload duplicate-artifact changed-id bad-digest expired; do
    admit "$work/$fault" 100 1 "$fault"
  done
  admit "$work/missing-history" 100 2 missing-history
  for fault in history-cancelled history-timeout; do
    admit "$work/$fault" 100 2 "$fault"
  done
  admit "$work/carried" 100 2 carried
  read_source "$work/max" 999999999999999 999999999999999
  max_tag=$(sed -n 's/^tag=//p' "$work/max/source")
  [[ ${#max_tag} == 80 && ${#max_tag} -le 128 ]]
  printf 'Maximum supported OCI tag length %s of 128\n' "${#max_tag}"
  for invalid in 0 01 1000000000000000 '1/2' '1.0'; do
    refuse_source main "$title" 100 "$invalid"
  done
  refuse_source Main "$title" 100 1
  refuse_source main 'Test images v2 · latest' 100 1
  refuse_source main "Test images · $source" 100 1
  refuse_source main "Dispatch images · $source" 100 1
  refuse_source main "Dispatch images v2 · latest" 100 1
  refuse_source main "$title" '' 1
  refuse_source main "$title" 100 ''
  read_source "$work/source-request" 123 2 "$title"
  read_source "$work/source-target" 123 2 "Test images v2 · $source · checked against legion-v1.2.3"
  read_source "$work/source-request-and-target" 123 2 "$title · checked against legion-v1.2.3"
  read_source "$work/source-invalid-target" 123 2 "$title · checked against legion-v1.2.3\`"
  grep -Fq 'rollback check ran against `legion-v1.2.3`' "$work/source-target/summary"
  grep -Fq 'rollback check ran against `legion-v1.2.3`' "$work/source-request-and-target/summary"
  if grep -Fq 'rollback check ran against' "$work/source-request/summary" "$work/source-invalid-target/summary"; then exit 1; fi
  printf 'PASS branch and title refusals with valid locators, independent missing-locator refusals and exact v2 source and rollback receipts\n'
  # An older publisher can update both commit aliases before or after this build.
  dispatch="$work/dispatch"
  mkdir "$dispatch"
  for image in envoy envoy-merge-window; do
    key=$(printf '%s' "ghcr.io/$repo/$image:test-$source" | sha256sum)
    printf 'sha256:%064d\n' 51 > "$dispatch/${key%% *}"
  done
  for locator in 101-2 100-1 101-1; do
    run=${locator%-*} attempt=${locator#*-} dir="$dispatch/$locator"
    dispatch_title="Dispatch images v2 · $source · request"
    read_source "$dir" "$run" "$attempt" "$dispatch_title"
    env PATH="$work/bin:$PATH" GITHUB_OUTPUT="$dir/archives" GITHUB_REPOSITORY="$repo" \
      BUILD_TITLE="$dispatch_title" BUILD_RUN="$run" BUILD_ATTEMPT="$attempt" BUILD_SHA="$head" \
      MODE=healthy CASE="$dir" CLOCK="$clock" PRODUCERS="$work/producers" IMAGES=dispatch \
      POSTGRES_REQUIRED=false LOADTEST_REQUIRED=false bash -eo pipefail "$work/archives.sh"
    printf '%s\n' "$attempt" | cmp - "$dir/job-reads"
    printf '%s4\n%s5\n%s6\n%s7\n' "${attempt}0" "${attempt}0" "${attempt}0" "${attempt}0" | cmp - "$dir/upload-reads"
    base=$((100*attempt+500))
    grep -Fxq "ids=$((base+4)),$((base+5)),$((base+6)),$((base+7))" "$dir/archives"
    tag=$(sed -n 's/^tag=//p' "$dir/source")
    printf -v digest 'sha256:%064d' "$run$attempt"
    if [[ $locator == 101-2 ]]; then
      # The event is fixed. Each valid-looking substitute changes just one tag field.
      publish "$dir/wrong-commit" "$dispatch" "test-v2-$head-101-2" "$digest" dispatch-refused 101 2
      publish "$dir/wrong-run" "$dispatch" "test-v2-$source-102-2" "$digest" dispatch-refused 101 2
      publish "$dir/wrong-attempt" "$dispatch" "test-v2-$source-101-3" "$digest" dispatch-refused 101 2
    fi
    publish "$dir" "$dispatch" "$tag" "$digest" dispatch "$run" "$attempt"
    for image in envoy envoy-merge-window; do
      key=$(printf '%s' "ghcr.io/$repo/$image:test-$source" | sha256sum)
      printf 'sha256:%064d\n' 52 > "$dispatch/${key%% *}"
    done
    publish "$dir/repeated" "$dispatch" "$tag" "$digest" dispatch-repeat "$run" "$attempt"
    cmp "$dir/digests" "$dir/repeated/digests"
  done
  for locator in 101-2 100-1 101-1; do
    for image in envoy envoy-merge-window; do
      key=$(printf '%s' "ghcr.io/$repo/$image:test-v2-$source-$locator" | sha256sum)
      output=envoy
      if [[ $image == envoy-merge-window ]]; then output=merge_window; fi
      grep -Fxq "$output=$(<"$dispatch/${key%% *}")" "$dispatch/$locator/digests"
    done
  done
  legacy_key=$(printf '%s' "ghcr.io/$repo-worker:test-$source" | sha256sum)
  plain_key=$(printf '%s' "ghcr.io/$repo-worker:test-v2-$source" | sha256sum)
  for order in '100 101' '101 100'; do
    state="$work/registry-${order// /-}"; mkdir "$state"
    printf 'legacy\n' > "$state/${legacy_key%% *}"
    for run in $order; do
      dir="$state/producer-$run"
      if [[ $order == '100 101' ]]; then admit "$dir" "$run" 1 healthy
      else read_source "$dir" "$run" 1
      fi
      tag=$(sed -n 's/^tag=//p' "$dir/source")
      printf -v digest 'sha256:%064d' "$run"
      publish "$dir" "$state" "$tag" "$digest" fresh "$run" 1
    done
    for run in $order; do
      tag="test-v2-$source-$run-1"; key=$(printf '%s' "ghcr.io/$repo-worker:$tag" | sha256sum)
      printf -v digest 'sha256:%064d' "$run"
      [[ $(<"$state/${key%% *}") == "$digest" ]]
      if [[ $order == '100 101' ]]; then publish "$state/duplicate-$run" "$state" "$tag" "$digest" duplicate "$run" 1; fi
    done
    [[ $(<"$state/${legacy_key%% *}") == legacy && ! -e $state/${plain_key%% *} ]]
  done
  printf 'PASS both completion orders, exact attempt locators, carried uploads and write-free duplicate delivery\n'
  exit 0
fi

state="$work/retry-state"
mkdir "$state"
read_source "$work/carried" 100 2
tag=$(sed -n 's/^tag=//p' "$work/carried/source")
printf -v other 'sha256:%064d' 102
printf -v conflicting 'sha256:%064d' 103
publish "$work/carried" "$state" "$tag" "$other" interrupted 100 2
publish "$work/resumed" "$state" "$tag" "$other" resume 100 2
publish "$work/conflicting-replay" "$state" "$tag" "$conflicting" conflicting-replay 100 2
grep -Fq 'holds digest' "$work/conflicting-replay/publish.log"
publish "$work/modified-dist" "$state" "$tag" "$other" modified-dist 100 2
publish "$work/changed-staged-bytes" "$state" "$tag" "$other" changed-staged-bytes 100 2
grep -Fq 'copied digest' "$work/changed-staged-bytes/publish.log"
publish "$work/registry-denied" "$state" "$tag" "$other" registry-denied 100 2
publish "$work/raw-absence" "$state" "test-v2-$source-100-3" "$other" raw-absence 100 3
grep -Fq 'Could not read the registry digest' "$work/raw-absence/publish.log"
publish "$work/raw-staged-digest" "$state" "$tag" "$other" raw-staged-digest 100 2
grep -Fq 'Invalid staged digest' "$work/raw-staged-digest/publish.log"
publish "$work/raw-index" "$state" "$tag" "$other" raw-index 100 2

mkdir "$work/child-state"
publish "$work/partial-child" "$work/child-state" "$tag" "$other" interrupted-child 100 2
child=$(grep '^CHILD ' "$work/partial-child/effects")
publish "$work/child-denied" "$work/child-state" "$tag" "$other" child-denied 100 2
grep -Fq 'Could not read the registry digest' "$work/child-denied/publish.log"
publish "$work/child-conflict" "$work/child-state" "$tag" "$other" child-conflict 100 2
grep -Fq 'returned digest' "$work/child-conflict/publish.log"
publish "$work/resume-child" "$work/child-state" "$tag" "$other" resume-child 100 2
grep -Fxq "${child#CHILD }" "$work/resume-child/effects.reads"
[[ -z $(comm -12 <(sort "$work/partial-child/effects") <(sort "$work/resume-child/effects")) ]]

awk '/^copy_image\(\)/{emit=1} /^worker_archive=/{emit=0} emit{print}' "$work/Publish.sh" > "$work/index.sh"
cat >> "$work/index.sh" <<'SH'
declare -A archive_digests=() archive_sources=()
for arch in amd64 arm64; do
  layout="$FIXTURE/envoy-image-oci-$arch/image"
  path="envoy-image-oci-$arch/envoy-$arch.oci.tar"
  archive_digests[$path]=$(jq -er '.manifests[0].digest' "$layout/index.json")
  archive_sources[$path]="oci:$layout:verified"
done
publish_index "$1" "$2" envoy-image-oci envoy
SH
mkdir "$work/index-probe"
image="ghcr.io/$repo/envoy"
first_tag="test-v2-$source-100-3"
first_parent=$(printf '%s' "$image:$first_tag" | sha256sum)
fixture="$work/native-input-${other#sha256:}/native"
for arch in amd64 arm64; do
  layout="$fixture/envoy-image-oci-$arch"
  digest=$(jq -er '.manifests[0].digest' "$layout/image/index.json")
  printf -v "$arch" '%s' "${digest#sha256:}"
  mkdir -p "$layout/blobs/sha256"
  printf 'Unrelated bytes beside the OCI layout.\n' > "$layout/blobs/sha256/${digest#sha256:}"
  key=$(printf '%s' "$image@$digest" | sha256sum)
  [[ $(<"$state/${key%% *}") == "$digest" ]]
done
sha256sum_tool=$(command -v sha256sum)
wc_tool=$(command -v wc)
metric_bin="$work/index-probe/bin"
mkdir "$metric_bin"
cat > "$metric_bin/staged-metric" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
name=${0##*/}
case $name in
  sha256sum) tool=$SHA256SUM_TOOL; status=71 ;;
  wc) tool=$WC_TOOL; status=72 ;;
  *) exit 92 ;;
esac
if [[ $MODE == "failed-$name" && /dev/stdin -ef $FAILED_BLOB ]]; then
  "$tool" "$@"
  printf '%s=%s\n' "$name" "$status" > "$TRACE.failed-metric"
  exit "$status"
fi
exec "$tool" "$@"
SH
chmod +x "$metric_bin/staged-metric"
ln -s staged-metric "$metric_bin/sha256sum"
ln -s staged-metric "$metric_bin/wc"
for mode in missing-root wrong-root-bytes malformed-root duplicate-root-key malformed-index wrong-child wrong-revision \
    wrong-platform missing-attestation duplicate-key failed-index failed-sha256sum failed-wc fresh duplicate; do
  probe_fixture=$fixture
  failed_blob=
  case $mode in
    failed-sha256sum) failed_blob="$fixture/envoy-image-oci-amd64/image/blobs/sha256/$amd64"; metric_failure=sha256sum=71 ;;
    failed-wc) failed_blob="$fixture/envoy-image-oci-arm64/image/blobs/sha256/$arm64"; metric_failure=wc=72 ;;
  esac
  case $mode in missing-root|wrong-root-bytes|malformed-root|duplicate-root-key)
    probe_fixture="$work/index-probe/$mode"
    target="$probe_fixture/envoy-image-oci-amd64"
    mkdir -p "$target/"{image/blobs,blobs}/sha256
    valid_root="$fixture/envoy-image-oci-amd64/image/blobs/sha256/$amd64"
    ln "$valid_root" "$target/blobs/sha256/$amd64"
    ln -s "$fixture/envoy-image-oci-arm64" "$probe_fixture/envoy-image-oci-arm64"
    ln -s "$fixture/$amd64.json" "$fixture/$arm64.json" "$probe_fixture/"
    case $mode in
      missing-root|wrong-root-bytes)
        cp "$fixture/envoy-image-oci-amd64/image/index.json" "$target/image/index.json"
        if [[ $mode == wrong-root-bytes ]]; then
          ln "$fixture/envoy-image-oci-arm64/image/blobs/sha256/$arm64" "$target/image/blobs/sha256/$amd64"
        fi ;;
      malformed-root|duplicate-root-key)
        if [[ $mode == malformed-root ]]; then
          malformed='{"schemaVersion":'
        else
          original=$(<"$valid_root")
          malformed=${original/\{/\{\"schemaVersion\":1,}
        fi
        sum=$(printf '%s' "$malformed" | sha256sum)
        printf '%s' "$malformed" > "$target/image/blobs/sha256/${sum%% *}"
        printf '{"manifests":[{"digest":"sha256:%s"}]}\n' "${sum%% *}" > "$target/image/index.json" ;;
    esac ;;
  esac
  trace="$work/index-probe/$mode.effects"
  : > "$trace"
  [[ $mode == duplicate || ! -e $state/${first_parent%% *} ]]
  rc=0
  env PATH="$metric_bin:$work/bin:$PATH" staging="$work/index-probe" MODE="$mode" STATE="$state" TRACE="$trace" \
    FAILED_BLOB="$failed_blob" SHA256SUM_TOOL="$sha256sum_tool" WC_TOOL="$wc_tool" \
    FIXTURE="$probe_fixture" RELEASE_SHA="$source" GITHUB_STEP_SUMMARY="$work/index-probe/$mode.summary" \
    bash -eo pipefail "$work/index.sh" "$image" "$first_tag" > "$work/index-probe/$mode.log" 2>&1 || rc=$?
  dry_runs=0
  if [[ -e $trace.dry-runs ]]; then dry_runs=$(wc -l < "$trace.dry-runs"); fi
  printf 'First index %s exit=%s child copies=%s parent tags=%s dry runs=%s\n' "$mode" "$rc" \
    "$(grep -c '^CHILD ' "$trace" || true)" "$(grep -c '^TAG ' "$trace" || true)" "$dry_runs"
  case $mode in
    fresh)
      if [[ $rc != 0 ]]; then cat "$work/index-probe/$mode.log"; exit 1; fi
      [[ $(wc -l < "$trace") == 1 && $dry_runs == 1 ]]
      grep -Fxq "TAG $image:$first_tag $(<"$state/${first_parent%% *}")" "$trace"
      ;;
    duplicate) [[ $rc == 0 && ! -s $trace && $dry_runs == 1 ]] ;;
    missing-root|wrong-root-bytes|malformed-root|duplicate-root-key)
      [[ $rc == 1 && ! -s $trace && $dry_runs == 0 && ! -e $state/${first_parent%% *} ]] ;;
    failed-sha256sum|failed-wc)
      grep -Fxq "$metric_failure" "$trace.failed-metric"
      [[ $rc == 1 && ! -s $trace && $dry_runs == 0 && ! -e $state/${first_parent%% *} ]] ;;
    failed-index) [[ $rc == 47 && ! -s $trace && $dry_runs == 1 ]] ;;
    *)
      [[ $rc == 1 && ! -s $trace && $dry_runs == 1 ]]
      grep -Fxq "Invalid dry-run index for $image." "$work/index-probe/$mode.log"
      ;;
  esac
done

awk '/^read_digest\(\)/{emit=1} /^record\(\)/{emit=0} emit{print}' "$work/Publish.sh" > "$work/lookup.sh"
printf 'read_ref "$1"\n' >> "$work/lookup.sh"
mkdir "$work/probe"
for mode in bad-stdout noisy-absence wrong-status successful-absence mixed-streams invalid-digest raw-digest absence-no-newline; do
  ref="ghcr.io/$repo-worker:$tag"
  rc=0
  env PATH="$work/bin:$PATH" staging="$work/probe" MODE="$mode" STATE="$state" TRACE="$work/probe/effects" \
    bash -eo pipefail "$work/lookup.sh" "$ref" > "$work/probe/$mode.out" 2> "$work/probe/$mode.err" || rc=$?
  [[ ! -s $work/probe/$mode.out ]]
  if [[ $mode == absence-no-newline ]]; then
    [[ $rc == 0 && ! -s $work/probe/$mode.err ]]
  else
    [[ $rc == 1 ]]
    grep -Fq 'Could not read the registry digest' "$work/probe/$mode.err"
  fi
  printf 'Registry lookup %s exit=%s\n' "$mode" "$rc"
done
printf 'PASS exact registry replies and attempt replay effects\n'
