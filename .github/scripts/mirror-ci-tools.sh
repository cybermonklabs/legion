#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "$0")" && pwd)
cd "$script_dir/../.."

# shellcheck source=.github/scripts/ci-tools.sh
. "$script_dir/ci-tools.sh"

manifest=${CI_TOOLS_MANIFEST:-.github/ci-tools.yaml}
CI_TOOLS_MANIFEST=$manifest

ARCHIVE_LAYER=application/vnd.oci.image.layer.v1.tar+gzip
MEMBER_LAYER=application/octet-stream
CONFIG_TYPE=application/vnd.oci.image.config.v1+json
MANIFEST_TYPE=application/vnd.oci.image.manifest.v1+json

error() { printf '::error file=%s::%s\n' "$manifest" "$*" >&2; }

if [ -z "${GITHUB_ACTOR:-}" ] || [ -z "${GITHUB_TOKEN:-}" ]; then
  error "this run has no GITHUB_ACTOR and GITHUB_TOKEN to mint a push token from, and it writes to the package image-publish.yaml's ci-images job logs in to, so it reads nothing and fills nothing."
  exit 1
fi

work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/mirror-ci-tools.XXXXXX")
trap 'rm -rf "$work"' EXIT
headers="$work/headers"

rows=$(ci_tools_rows)
if [ -z "$rows" ]; then
  error "this file holds no row, so there is nothing to fill."
  exit 1
fi

registry=$(ci_tools_registry)
if [ -z "$registry" ]; then
  error "this file names no registry:, and every copy this run fills lives in that package."
  exit 1
fi
registry_url=$(ci_tools_registry_url)
origin_scheme=${registry_url%%://*}
origin_host=${registry_url#*://}
origin_host=${origin_host%%/*}
origin="$origin_scheme://$origin_host"

if ! token=$(ci_tools_ghcr_token "" pull,push "$GITHUB_ACTOR:$GITHUB_TOKEN"); then
  error "the registry would not answer a pull,push token request for $registry ($token), so this run reads nothing and fills nothing."
  exit 1
fi

registry_head() {
  local url=$1
  shift
  ci_tools_registry_head "$token" "$headers" "$url" "$@"
}

header_value() {
  awk -v want="$1:" '
    BEGIN { want = tolower(want) }
    tolower($1) == want { value = $2 }
    END { gsub(/\r/, "", value); print value }
  ' "$headers"
}

push_blob() {
  local row=$1 file=$2 digest=$3 what=$4 status location separator
  status=$(printf 'Authorization: Bearer %s' "$token" |
    curl -sS -X POST -o /dev/null -D "$headers" -w '%{http_code}' \
      -H @- -H 'Content-Length: 0' "$registry_url/blobs/uploads/") || status=000
  if [ "$status" != 202 ]; then
    error "$row: the upload of the $what started with POST $registry_url/blobs/uploads/, and the package answered $status where the registry API answers 202. The copy of this row is unchanged."
    return 1
  fi
  location=$(header_value location)
  case "$location" in
    http://* | https://*) ;;
    /*) location="$origin$location" ;;
    *)
      error "$row: the upload of the $what answered 202 with Location '$location', and this run reads an absolute URL or a path. The copy of this row is unchanged."
      return 1
      ;;
  esac
  case "$location" in
    *\?*) separator='&' ;;
    *) separator='?' ;;
  esac
  status=$(printf 'Authorization: Bearer %s' "$token" |
    curl -sS -X PUT -o /dev/null -w '%{http_code}' \
      -H @- -H 'Content-Type: application/octet-stream' \
      --data-binary "@$file" "${location}${separator}digest=sha256:$digest") || status=000
  if [ "$status" != 201 ]; then
    error "$row: the $what was PUT to $location and the package answered $status where the registry API answers 201. The copy of this row is unchanged."
    return 1
  fi
}

push_copy() {
  local row=$1 digest=$2 size=$3 media=$4 title=$5 tag=$6
  local config="$work/config.json" document="$work/manifest.json" config_digest config_size status
  CI_TOOLS_LAYER="sha256:$digest" PYTHONDONTWRITEBYTECODE=1 python3 - "$config" <<'PY'
import json
import os
import sys

document = {
    "architecture": "amd64",
    "os": "linux",
    "rootfs": {"type": "layers", "diff_ids": [os.environ["CI_TOOLS_LAYER"]]},
}
with open(sys.argv[1], "w") as handle:
    handle.write(json.dumps(document, separators=(",", ":")))
PY
  config_digest=$(sha256sum -- "$config")
  config_digest=${config_digest%% *}
  config_size=$(wc -c < "$config")
  push_blob "$row" "$config" "$config_digest" "config of the copy" || return 1
  PYTHONDONTWRITEBYTECODE=1 python3 - "$document" "$MANIFEST_TYPE" "$CONFIG_TYPE" \
    "$config_digest" "$config_size" "$media" "$digest" "$size" "$title" <<'PY'
import json
import sys

(
    path,
    manifest_type,
    config_type,
    config_digest,
    config_size,
    media,
    layer_digest,
    layer_size,
    title,
) = sys.argv[1:10]
document = {
    "schemaVersion": 2,
    "mediaType": manifest_type,
    "config": {
        "mediaType": config_type,
        "digest": f"sha256:{config_digest}",
        "size": int(config_size),
    },
    "layers": [
        {
            "mediaType": media,
            "digest": f"sha256:{layer_digest}",
            "size": int(layer_size),
            "annotations": {"org.opencontainers.image.title": title},
        }
    ],
}
with open(path, "w") as handle:
    handle.write(json.dumps(document, separators=(",", ":")))
PY
  status=$(printf 'Authorization: Bearer %s' "$token" |
    curl -sS -X PUT -o /dev/null -w '%{http_code}' \
      -H @- -H "Content-Type: $MANIFEST_TYPE" \
      --data-binary "@$document" "$registry_url/manifests/$tag") || status=000
  if [ "$status" != 201 ]; then
    error "$row: the manifest was PUT to $registry_url/manifests/$tag and the package answered $status where the registry API answers 201. The blob is in the package and the tag $tag names nothing, so re-run the ci-images job."
    return 1
  fi
}

held=0
filled=0
cold=0
uncopied=0
for name in $rows; do
  second=$(ci_tools_source_name "$name" second)
  if [ "$second" != ghcr-mirror ]; then
    echo "none $name needs no copy: its second source is $second, which serves the bytes itself"
    uncopied=$((uncopied + 1))
    continue
  fi
  digest=$(ci_tools_digest "$name")
  version=$(ci_tools_field "$name" version)
  from=$(ci_tools_field "$name" mirror_from)
  member=$(ci_tools_field "$name" mirror_member)
  max_time=$(ci_tools_field "$name" max_time)
  tag="tool-$name-$version-${digest:0:8}"
  blob_url=$(ci_tools_blob_url "$name")
  tag_url="$registry_url/manifests/$tag"
  blob_status=$(registry_head "$blob_url")
  blob_size=$(header_value content-length)
  tag_status=$(registry_head "$tag_url" -H "Accept: $MANIFEST_TYPE")
  case "$blob_status" in
    200 | 404) ;;
    *)
      error "$name: a HEAD of $blob_url answered $blob_status, and this run reads 200 for a blob the package holds and 404 for one it does not. It cannot tell what this row's copy is, so it fills nothing."
      exit 1
      ;;
  esac
  case "$tag_status" in
    200 | 404) ;;
    *)
      error "$name: a HEAD of $tag_url answered $tag_status, and this run reads 200 for a tag the package resolves and 404 for one it does not. It cannot tell what this row's copy is, so it fills nothing."
      exit 1
      ;;
  esac

  if [ -n "$member" ]; then
    media=$MEMBER_LAYER
    title=$(basename -- "$member")
  else
    media=$ARCHIVE_LAYER
    title=$(basename -- "$from")
  fi

  if [ "$blob_status" = 200 ]; then
    if [ "$tag_status" = 404 ]; then
      push_copy "$name" "$digest" "$blob_size" "$media" "$title" "$tag"
    fi
    echo "held $name sha256:$digest ($tag)"
    held=$((held + 1))
    continue
  fi

  if [ "$tag_status" = 200 ]; then
    error "$name: the package resolves $tag and holds no blob sha256:$digest, so it held this blob and does not hold it now. That is the garbage collection the tag exists to stop, and a run that filled it again would hide it. Read the package's versions for this tag, then re-run the ci-images job."
    exit 1
  fi

  asset="$work/$name.asset"
  status=0
  ci_tools_curl "$asset" "$max_time" "$(ci_tools_github_url "$from")" || status=$?
  if [ "$status" -ne 0 ]; then
    printf 'cold %s sha256:%s — %s did not answer (curl exit %s)\n' "$name" "$digest" "$from" "$status"
    printf '::warning::%s\n' \
      "mirror-ci-tools: $name has no second source yet, because $from did not answer this run and the package holds no blob sha256:$digest. Each install of this tool keeps the single source it has today until a later run of the ci-images job fills the copy." >&2
    rm -f -- "$asset"
    cold=$((cold + 1))
    continue
  fi

  bytes="$asset"
  if [ -n "$member" ]; then
    bytes="$work/$name.member"
    if ! report=$(ci_tools_extract "$asset" "$member" "$bytes" "$from"); then
      error "$name: $from answered, and $report. That member is the part of the archive this row pins, so nothing is pushed."
      exit 1
    fi
  fi
  if ! ci_tools_verify "$name" "$bytes" "$(ci_tools_source_name "$name" primary)"; then
    error "$name: $from served those bytes, and they are not the ones this row pins, so nothing is pushed."
    exit 1
  fi
  size=$(wc -c < "$bytes")

  push_blob "$name" "$bytes" "$digest" "layer of the copy"
  push_copy "$name" "$digest" "$size" "$media" "$title" "$tag"

  for wait in 1 2 4 8 16 0; do
    blob_status=$(registry_head "$blob_url")
    if [ "$blob_status" = 200 ] || [ "$wait" = 0 ]; then
      break
    fi
    echo "wait $name: a HEAD of $blob_url answered $blob_status; reading it again in ${wait}s"
    sleep "$wait"
  done
  if [ "$blob_status" != 200 ]; then
    error "$name: this run pushed the blob, the config and the manifest, and a HEAD of $blob_url then answered $blob_status, the last of six reads with waits of 1, 2, 4, 8 and 16 seconds between them. The asset served the pinned bytes, so this is a defect of the fill and not an outage. Read the package for this tag, then re-run the ci-images job."
    exit 1
  fi
  echo "filled $name sha256:$digest ($tag)"
  filled=$((filled + 1))
  rm -f -- "$asset" "$work/$name.member"
done
echo "$held ghcr-mirror row(s) held, $filled filled, $cold cold, and $uncopied row(s) that need no copy"
