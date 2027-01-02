#!/usr/bin/env bash
set -euo pipefail

operation=${1:-}
case ${2:-} in
  pi-envoy|pi-legion|pi-dispatch|claude-envoy|codex-envoy|pi-cipher|claude-code-cipher|codex-cipher|claude-code-dispatch|codex-dispatch) package=$2 ;;
  *) echo '::error::Unrecognized package notes family.' >&2; exit 1 ;;
esac
family=${package//-/_}
notes="$RUNNER_TEMP/notes/$package-notes/release-notes.md"
has_notes=$(jq -er --arg family "$family" '.[$family].notes | select(IN("true", "false"))' <<< "$RELEASE_PACKAGE_PLAN")
field() {
  jq -er --arg key "$1" '.[$key] // "" | strings' <<< "$RELEASE_PACKAGE_ORIGINS"
}
id=$(field "${family}_notes_id")
digest=$(field "${family}_notes_digest")
invalid() {
  printf '::error::The planned %s notes have no matching verified %s.\n' "$package" "$1" >&2
  exit 1
}
if [[ $has_notes == true ]]; then
  attempt=$(field artifact_attempt)
  [[ $id =~ ^[1-9][0-9]{0,14}$ && $digest =~ ^[0-9a-f]{64}$ &&
     $attempt =~ ^[1-9][0-9]{0,14}$ && ${GITHUB_RUN_ATTEMPT:-} =~ ^[1-9][0-9]{0,14}$ ]] &&
    ((attempt <= GITHUB_RUN_ATTEMPT)) || invalid 'artifact origin'
else
  [[ -z $id$digest ]] || invalid 'artifact origin'
fi
if [[ $operation == origin ]]; then
  if [[ $has_notes == true ]]; then printf 'id=%s\n' "$id" >> "$GITHUB_OUTPUT"; fi
  exit 0
fi

if [[ $has_notes == true ]]; then
  shopt -s nullglob dotglob
  files=("${notes%/*}"/*)
  [[ ! -L ${notes%/*} && ${#files[@]} == 1 && ${files[0]} == "$notes" &&
     -f $notes && ! -L $notes && -s $notes ]] || invalid 'payload'
  sum=$(sha256sum < "$notes")
  [[ ${sum%% *} == "$digest" ]] || invalid 'payload digest'
  if ! jq -jRs 'select(index("\u0000") == null)' < "$notes" | cmp -s -- "$notes" -; then
    invalid 'UTF-8 payload without NUL bytes'
  fi
else
  [[ ! -e ${notes%/*} && ! -L ${notes%/*} ]] || invalid 'empty payload'
fi

case $operation in
  verify) ;;
  prepare)
    if [[ $has_notes == false ]]; then
      mkdir -p -- "${notes%/*}"
      : > "$notes"
    fi ;;
  *) exit 1 ;;
esac
