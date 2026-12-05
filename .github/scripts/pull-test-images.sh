#!/usr/bin/env bash
# Pulls pinned images before the tests or builds that use them: the image of each Go string
# constant a CONSTS line names (`<Go file> <constant>`), then each IMAGES line, the two inputs of
# .github/actions/pull-test-images.
#
# A pull that fails with no permanent answer is a fault of the network (the daemon's client
# timeouts and EOFs of testdata/setup-fetch/docker-pull-job-*.stderr): the same image is pulled
# again after growing waits (5, 10, 20, 40, then 40 s) while a wait still ends within 120 s of
# that image's first pull, so a 60-s outage passes on the fifth pull, at 75 s, and an outage that
# never ends stops after the sixth, at 115 s. A permanent answer stops the step at once with no
# other pull: manifest unknown, not found (a missing repository too), denied, unauthorized, or a
# manifest or layer whose bytes do not match its digest (Docker's own words, captured in
# testdata/setup-fetch/). The steps that use the action take limits sized from those waits and
# their own longest pull (`.github/scripts/step-limits.py#pull-test-images.sh`).
#
# Run from the repository root: CONSTS=<lines> IMAGES=<lines> .github/scripts/pull-test-images.sh
# CI runs it through .github/actions/pull-test-images.
set -euo pipefail

images=()
while read -r file name; do
  [ -n "$file" ] || continue
  image=$(sed -n "s/^const $name = \"\(.*\)\"\$/\1/p" "$file")
  [ -n "$image" ] || { echo "::error::no const $name in $file"; exit 1; }
  images+=("$image")
done <<<"${CONSTS:-}"
while read -r image; do
  [ -z "$image" ] || images+=("$image")
done <<<"${IMAGES:-}"
[ "${#images[@]}" -gt 0 ] || { echo "::error::no image to pull"; exit 1; }
pull_stderr=$(mktemp)
trap 'rm -f -- "$pull_stderr"' EXIT
# Match Docker's answer at the start of a line or after ": ".
# HTTP statuses can follow other words. References and URLs do not contain spaces.
permanent_error='((^|:[[:blank:]]+)[[:blank:]]*'
permanent_error+='(manifest unknown|not found|denied|unauthorized|pull access denied'
permanent_error+='|(manifest for|image|repository) [^[:space:]]+ not found'
permanent_error+='|(manifest|filesystem layer) verification failed for digest)'
permanent_error+='|(^|[[:blank:]])(401 unauthorized|404 not found))'
permanent_error+='($|[[:space:]]|[.,:]([[:space:]]|$))'
for image in "${images[@]}"; do
  started=$(date +%s)
  wait=5
  pulls=0
  while :; do
    pulls=$((pulls + 1))
    status=0
    docker pull "$image" 2>"$pull_stderr" || status=$?
    if [[ -s "$pull_stderr" ]]; then
      # Keep registry text visible without letting the runner interpret it as a command.
      sed -e 's/\r/\\r/g' -e 's/##\[/#\\x23[/g' -e 's/^/docker pull: /' "$pull_stderr" >&2
    fi
    if (( status == 0 )); then
      break
    fi
    if grep -Eiq "$permanent_error" "$pull_stderr"; then
      printf '::error::Docker pull of %s failed on pull %d with a permanent answer (exit code %d).\n' \
        "$image" "$pulls" "$status"
      exit "$status"
    fi
    spent=$(($(date +%s) - started))
    if (( spent + wait >= 120 )); then
      printf '::error::Docker pull of %s failed on pull %d, %d s after its first, and no wait is left within 120 s (exit code %d).\n' \
        "$image" "$pulls" "$spent" "$status"
      exit "$status"
    fi
    printf '::warning::Docker pull of %s failed with no permanent answer. Pulling it again in %d s.\n' \
      "$image" "$wait"
    sleep "$wait"
    wait=$((wait < 40 ? wait * 2 : 40))
  done
done
