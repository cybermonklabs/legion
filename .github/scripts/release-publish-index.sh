#!/usr/bin/env bash
set -euo pipefail

registry_retry_lines() {
  LC_ALL=C awk '
    function skopeo_message(line,    decoded) {
      sub(/^(time="[^"]*" )?level=fatal msg="/, "", line)
      sub(/"$/, "", line)
      while (match(line, /\\["\\]/)) {
        decoded = decoded substr(line, 1, RSTART - 1) substr(line, RSTART + 1, 1)
        line = substr(line, RSTART + RLENGTH)
      }
      line = decoded line
      if (index(line, oci_upload_error) == 1 && line ~ /\)$/)
        return substr(line, length(oci_upload_error) + 1, length(line) - length(oci_upload_error) - 1)
      return line
    }
    function strip_quotes(line,    clean, before, quoted) {
      while (match(line, /"([^"\\]|\\.)*"|"/)) {
        before = substr(line, 1, RSTART - 1)
        quoted = substr(line, RSTART, RLENGTH)
        if (quoted == "\"")
          return clean before quoted
        line = substr(line, RSTART + RLENGTH)
        clean = clean before " "
        if (before ~ /(^|[[:space:]])(Get|Head|Post|Put|Patch|Delete|Options|Trace|Connect) $/ &&
            quoted ~ /^"https?:\/\/[^"\\[:space:]]+"$/)
          clean = clean "\"\""
      }
      return clean line
    }
    BEGIN {
      classify_lines = ARGC == 2
      oci_upload_error = "Uploading manifest list failed, attempted the following formats: application/vnd.oci.image.index.v1+json("
      codes = "DENIED|UNAUTHORIZED|UNSUPPORTED|BLOB_UNKNOWN|BLOB_UPLOAD_UNKNOWN|BLOB_UPLOAD_INVALID|DIGEST_INVALID|MANIFEST_UNKNOWN|MANIFEST_INVALID|MANIFEST_BLOB_UNKNOWN|NAME_UNKNOWN|NAME_INVALID|SIZE_INVALID|TAG_INVALID"
      code_token = "(^|[^[:alnum:]_])(" codes ")([^[:alnum:]_]|$)"
      prefixes = tolower(codes)
      gsub(/_/, "[ _]", prefixes)
      code_prefix = "(^|:[[:space:]]+)(" prefixes "):[[:space:]]"
      status_form = "(unexpected HTTP status:[[:space:]]*|status code( from registry)?[[:space:]]+|" \
                    "error parsing HTTP[[:space:]]+|unexpected status from [A-Z]+ request to[[:space:]]+:[[:space:]]+)"
      transport = "(^|:[[:space:]]+)(TLS handshake timeout|I-O timeout|connection reset by peer|connection refused|" \
                  "use of closed network connection|unexpected EOF|temporary failure in name resolution|server misbehaving|" \
                  "context deadline exceeded|Client\\.Timeout exceeded)$|" \
                  " \\(Client\\.Timeout (exceeded while awaiting headers|or context cancellation while reading body)\\)$"
    }
    !classify_lines && FILENAME == ARGV[1] {
      copied[$0] = 1
      next
    }
    {
      if ($0 in copied)
        retry = 1
      skopeo = $0 ~ /^(time="[^"]*" )?level=fatal msg=".*"$/
      line = strip_quotes(skopeo ? skopeo_message($0) : $0)
      sub(/(^|[[:space:]])i\/o timeout([[:space:]]*)$/, " I-O timeout", line)
      gsub(/[^[:space:]]*\/[^[:space:]]*:[[:space:]]/, " : ", line)
      gsub(/[^[:space:]]*\/[^[:space:]]*/, " ", line)
      sub(/[[:space:]]+$/, "", line)
      if (line ~ code_token || line ~ code_prefix || line ~ /(^|[[:space:]])x509:[[:space:]]/ ||
          (skopeo && line ~ /(^|:[[:space:]]+)unknown:[[:space:]]/) ||
          line ~ status_form "4([01][0-9]|2[0-8]|[3-9][0-9])([^[:alnum:]_]|$)") {
        permanent = 1
        if (!classify_lines)
          exit
        next
      }
      if (line ~ /"": EOF$/ || line ~ transport ||
          (skopeo && line ~ /(^|:[[:space:]]+)StatusCode:[[:space:]]+429,/) ||
          line ~ status_form "(429|5[0-9][0-9])([^[:alnum:]_]|$)" ||
          line ~ /(^|[^[:alnum:]_])TOOMANYREQUESTS([^[:alnum:]_]|$)|(^|:[[:space:]]+)(toomanyrequests|too many requests):[[:space:]]/) {
        retry = 1
        if (classify_lines)
          print
      }
    }
    END {
      if (!classify_lines)
        exit permanent || !retry
    }
  ' "$@"
}

image=${1:?image repository}
shift
[[ $# == 1 || $# == 2 ]]
archives=("$@")
# The commit the images are built from: the run's own commit, or the release-branch commit that a
# run from main builds (IMAGE_REVISION). Its tag and the index's revision name it either way.
revision=${IMAGE_REVISION:-$GITHUB_SHA}
[[ $revision =~ ^[0-9a-f]{40}$ ]] || { printf 'The image revision %q is no full commit SHA.\n' "$revision" >&2; exit 1; }
ref="$image:$revision"
script_dir=$(dirname -- "${BASH_SOURCE[0]}")
retry_delay=${RELEASE_REGISTRY_RETRY_DELAY:-15}
if ! [[ $retry_delay =~ ^[0-9]{1,3}$ ]] || [ "$((10#$retry_delay))" -gt 120 ]; then
  printf 'RELEASE_REGISTRY_RETRY_DELAY must be whole seconds from 0 to 120, not %s.\n' "$retry_delay" >&2
  exit 1
fi
attempts=$(mktemp -d)
trap 'rm -rf "$attempts"' EXIT
copied=$attempts/copied
: > "$copied"
registry() {
  local attempt status
  for attempt in 1 2 3; do
    status=0
    "$@" > "$attempts/out" 2> "$attempts/err" || status=$?
    cat "$attempts/err" >&2
    if [ "$status" -eq 0 ]; then
      cat "$attempts/out" || return
      return 0
    fi
    if [ "$attempt" -eq 3 ] || ! registry_retry_lines "$copied" "$attempts/err"; then
      printf '%s failed on attempt %s of 3.\n' "${1##*/} ${2:-}" "$attempt" >&2
      return "$status"
    fi
    printf '%s met a transient registry error on attempt %s of 3; retrying in %ss.\n' "${1##*/} ${2:-}" "$attempt" "$((10#$retry_delay * attempt))" >&2
    sleep "$((10#$retry_delay * attempt))" || return
  done
}
existing=$(registry "$script_dir/release-registry-image.sh" "$ref" release-envoy-listener.yaml)
if [ -n "$existing" ]; then
  printf '%s\n' "$existing"
  exit 0
fi
sources=()
for source in "$@"; do
  digest=$(tar -xOf "$source" index.json | jq -er '.manifests | select(length == 1) | .[0].digest | select(test("^sha256:[0-9a-f]{64}$"))')
  sources+=("$image@$digest")
done
annotation="index:org.opencontainers.image.revision=$revision"
for i in "${!sources[@]}"; do
  registry skopeo copy --all --preserve-digests --format oci "oci-archive:${archives[i]}" "docker://${sources[i]}" >&2
done
printf 'ERROR: %s: not found\n' "${sources[@]}" > "$copied"
manifest=$(registry docker buildx imagetools create --dry-run --annotation "$annotation" "${sources[@]}")
sum=$(printf '%s' "$manifest" | sha256sum)
digest="sha256:${sum%% *}"
registry docker buildx imagetools create --tag "$image@$digest" --annotation "$annotation" "${sources[@]}" >&2
printf 'ERROR: %s: not found\n' "$image@$digest" >> "$copied"
stored=$(registry docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$image@$digest")
if [ "$stored" != "$digest" ]; then
  printf '%s holds digest %s; expected %s.\n' "$image@$digest" "$stored" "$digest" >&2
  exit 1
fi
printf 'digest=%s\nsigned=false\n' "$digest"
