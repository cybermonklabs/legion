#!/usr/bin/env bash
# INFRA-9347: copy what the measurement wrote into build-service.sh's private directory and let its publish
# put a copy with each of the build service's private values made x's under $RUNNER_TEMP/published.
#
# Usage: publish.sh arm K     one arm's directory of $FML_OUT, as published/arm-K-<arm>/
#        publish.sh results   all of $FML_OUT with the run's own files, as published/results/ and
#                             published/<label>-results.tgz
set -euo pipefail
kind=$1
private=$RUNNER_TEMP/build-service
state=$RUNNER_TEMP/fml
published=$RUNNER_TEMP/published
signin=$GITHUB_WORKSPACE/.github/scripts/build-service.sh
read -r -a arms <<< "$FML_ARMS"
mkdir -p "$published"
install -d -m 700 "$private/raw"

case $kind in
  arm)
    k=$2 arm=${arms[$2]}
    name=arm-$((k + 1))-$arm
    if [[ ! -d $FML_OUT/$arm ]]; then
      echo "::warning::arm $arm wrote no directory under $FML_OUT" >&2
      install -d "$published/$name"
      printf 'UNKNOWN: arm %s wrote no directory under %s; measure.exit is %s\n' "$arm" "$FML_OUT" \
        "$(cat "$state/measure.exit" 2>/dev/null || echo 'not written')" > "$published/$name/MISSING.txt"
      exit 0
    fi
    rm -rf -- "${private:?}/raw/$name"
    cp -a -- "$FML_OUT/$arm" "$private/raw/$name"
    ;;
  results)
    name=results
    rm -rf -- "${private:?}/raw/$name"
    install -d -m 700 "$private/raw/$name"
    if [[ -d $FML_OUT ]]; then cp -a -- "$FML_OUT" "$private/raw/$name/$(basename "$FML_OUT")"; fi
    for f in measure.log measure.started measure.exit refresh.log client.json; do
      if [[ -e $state/$f ]]; then cp -- "$state/$f" "$private/raw/$name/$f"; fi
    done
    cp -- "$FML_DRIVER/run.json" "$private/raw/$name/run.json"
    ;;
  *)
    echo "usage: publish.sh arm K | publish.sh results" >&2
    exit 2
    ;;
esac

status=0
bash "$signin" publish "$published" || status=$?
if [[ $kind == results ]]; then
  tar -C "$published/results" -czf "$published/$FML_LABEL-results.tgz" .
  sha256sum "$published/$FML_LABEL-results.tgz"
fi
find "$published/$name" -type f | sort | head -50
exit "$status"
