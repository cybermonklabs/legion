#!/usr/bin/env bash
set -euo pipefail

refuse() {
  printf '::error::%s\n' "$*" >&2
  exit 1
}

match_digest() {
  local file=$1 digest=$2 sum
  [[ -f $file && ! -L $file && -s $file ]] || return 1
  sum=$(sha256sum < "$file") || return
  [[ ${sum%% *} == "$digest" ]]
}

case ${1:?release Legion artifacts command} in
  record)
    target=${2:?matrix target}
    key=${3:?archive key}
    id=${4:?artifact ID}
    digest=${5:?artifact digest}
    file=${6:?archive path}
    [[ $target =~ ^[a-z0-9]+/[a-z0-9]+$ && $key =~ ^[0-9a-f]{64}$ &&
       $id =~ ^[1-9][0-9]{0,14}$ && $digest =~ ^[0-9a-f]{64}$ &&
       $GITHUB_RUN_ID =~ ^[1-9][0-9]{0,14}$ && $GITHUB_RUN_ATTEMPT =~ ^[1-9][0-9]{0,14}$ &&
       $GITHUB_SHA =~ ^[0-9a-f]{40}$ ]] || refuse 'Invalid Legion artifact identity from the upload.'
    name="legion-assets-$key-$GITHUB_RUN_ATTEMPT-${target/\//-}.tar.gz"
    [[ ${file##*/} == "$name" ]] && match_digest "$file" "$digest" || refuse 'Legion upload digest does not match this build file.'
    origin=$(jq -cn --arg target "$target" --arg key "$key" --arg id "$id" --arg digest "$digest" \
      --arg run "$GITHUB_RUN_ID" --arg attempt "$GITHUB_RUN_ATTEMPT" --arg source "$GITHUB_SHA" --arg name "$name" \
      '{target:$target,key:$key,id:$id,digest:$digest,run:$run,attempt:$attempt,source:$source,name:$name}')
    printf 'origin=%s\n' "$origin"
    ;;
  select)
    origins=$(jq -cen --argjson plan "$PLAN" --argjson outputs "$MATRIX_OUTPUTS" \
      --arg run "$GITHUB_RUN_ID" --arg attempt "$GITHUB_RUN_ATTEMPT" --arg source "$GITHUB_SHA" '
      def decimal: type == "string" and test("\\A[1-9][0-9]{0,14}\\z");
      def digest: type == "string" and test("\\A[0-9a-f]{64}\\z");
      def target: type == "string" and test("\\A[a-z0-9]+/[a-z0-9]+\\z");
      select(($run | decimal) and ($attempt | decimal) and ($source | test("\\A[0-9a-f]{40}\\z"))) |
      $plan.legion_archive_key as $key | $plan.legion_targets as $targets |
      select(($key | digest) and ($targets | type == "array" and length > 0 and all(.[]; target)) and
        ($targets | length) == ($targets | unique | length) and ($outputs | type == "object")) |
      ($outputs | with_entries(select(.value != ""))) as $active |
      select(($active | keys) == ($targets | map(gsub("/"; "_")) | sort)) |
      [$targets[] as $target |
        $active[$target | gsub("/"; "_")] | fromjson |
        select(.target == $target and .key == $key and .source == $source and .run == $run and
          (.id | decimal) and (.digest | digest) and (.attempt | decimal and tonumber <= ($attempt | tonumber)) and
          .name == "legion-assets-\($key)-\(.attempt)-\($target | gsub("/"; "-")).tar.gz")] |
      select(length == ($targets | length) and length == (map(.id) | unique | length))
    ') || refuse 'The release needs one verified Legion artifact origin for each planned target.'
    ids=$(jq -er 'map(.id) | join(",")' <<< "$origins")
    directory=$(mktemp -d "$RUNNER_TEMP/legion-archives.XXXXXXXX")
    printf 'ids=%s\norigins=%s\ndirectory=%s\n' "$ids" "$origins" "$directory"
    ;;
  verify)
    : "${ARCHIVE_DOWNLOAD:?download directory}" "${ARCHIVE_ORIGINS:?verified matrix origins}"
    [[ -d $ARCHIVE_DOWNLOAD && ! -L $ARCHIVE_DOWNLOAD && ! -e assets && ! -L assets ]] ||
      refuse 'The Legion artifact destination is not isolated.'
    entries=$(jq -er '.[] | [.name, .digest, .target] | @tsv' <<< "$ARCHIVE_ORIGINS")
    count=$(jq -er 'length | select(. > 0)' <<< "$ARCHIVE_ORIGINS")
    shopt -s dotglob nullglob
    downloaded=("$ARCHIVE_DOWNLOAD"/*)
    [[ ${#downloaded[@]} == "$count" ]] || refuse 'The download did not return exactly the selected Legion artifacts.'
    files=() names=()
    while IFS=$'\t' read -r name digest target; do
      [[ $name =~ ^legion-assets-[0-9a-f]{64}-[1-9][0-9]*-[a-z0-9]+-[a-z0-9]+\.tar\.gz$ &&
         $digest =~ ^[0-9a-f]{64}$ && $target =~ ^[a-z0-9]+/[a-z0-9]+$ ]] || refuse 'Invalid selected Legion archive record.'
      path=$ARCHIVE_DOWNLOAD/$name
      if (( count > 1 )); then
        [[ -d $path && ! -L $path ]] || refuse "The exact download omitted $target."
        members=("$path"/*)
        [[ ${#members[@]} == 1 ]] || refuse "The exact download did not return one file for $target."
        path=$path/$name
      fi
      match_digest "$path" "$digest" || refuse "The exact download does not match the producer digest for $target."
      files+=("$path")
      names+=("legion-${target/\//-}.tar.gz")
    done <<< "$entries"
    prepared=$(mktemp -d "$PWD/.legion-assets.XXXXXXXX")
    trap 'rm -rf -- "$prepared"' EXIT
    for i in "${!files[@]}"; do mv -- "${files[i]}" "$prepared/${names[i]}"; done
    mv -T -- "$prepared" assets
    ;;
  *) exit 2 ;;
esac
