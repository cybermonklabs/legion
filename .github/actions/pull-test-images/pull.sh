#!/usr/bin/env bash
# The pulls of action.yml's start mode, in the order IMAGES then CONSTS, so a job that names an
# image a later step runs (the x86_64 legs' BuildKit) gets it first. Runs from the workspace.
images=()
while read -r image; do
  [ -z "$image" ] || images+=("$image")
done <<<"$IMAGES"
while read -r file name; do
  [ -n "$file" ] || continue
  image=$(sed -n "s/^const $name = \"\(.*\)\"\$/\1/p" "$file")
  [ -n "$image" ] || { echo "::error::no const $name in $file"; exit 1; }
  images+=("$image")
done <<<"$CONSTS"
[ "${#images[@]}" -gt 0 ] || { echo "::error::no image to pull"; exit 1; }
pull_stderr=$(mktemp)
trap 'rm -f -- "$pull_stderr"' EXIT
# Match Docker's answer at the start of a line or after ": ".
# HTTP statuses can follow other words. References and URLs do not contain spaces.
permanent_error='((^|:[[:blank:]]+)[[:blank:]]*'
permanent_error+='(manifest unknown|not found|denied|unauthorized|pull access denied'
permanent_error+='|(manifest for|image|repository) [^[:space:]]+ not found)'
permanent_error+='|(^|[[:blank:]])(401 unauthorized|404 not found))'
permanent_error+='($|[[:space:]]|[.,:]([[:space:]]|$))'
for image in "${images[@]}"; do
  for attempt in 1 2; do
    status=0
    docker pull "$image" 2>"$pull_stderr" || status=$?
    if [[ -s "$pull_stderr" ]]; then
      # Keep registry text visible without letting the runner interpret it as a command.
      sed -e 's/\r/\\r/g' -e 's/##\[/#\\x23[/g' -e 's/^/docker pull: /' "$pull_stderr" >&2
    fi
    if (( status == 0 )); then
      break
    fi
    if (( attempt == 1 )) && ! grep -Eiq "$permanent_error" "$pull_stderr"; then
      printf '%s\n' '::warning::Docker pull failed. Retrying the same image once.'
      continue
    fi
    printf '::error::Docker pull failed on attempt %d (exit code %d).\n' "$attempt" "$status"
    exit "$status"
  done
done
