#!/usr/bin/env bash
# One arm of INFRA-9347's packed pairs: sign in to the build service, run the arm, publish a redacted
# copy of everything the arm wrote.
#
# Usage: run-arm.sh PAIR POSITION
# Needs: BUILD_SERVICE and the job's OIDC request variables, PACKED_ROOT, PACKED_MODE, PACKED_DRIVER, and
# PACKED_TOOLS (the checkout whose .github/scripts/build-service.sh signs in).
set -euo pipefail
pair=$1 position=$2
private=$RUNNER_TEMP/build-service/raw
published=$PACKED_ROOT/published
flags=$RUNNER_TEMP/build-service/arm-$pair-$position.flags

started=$(date +%s%N)
remote=$(bash "$PACKED_TOOLS/.github/scripts/build-service.sh" sign-in)
signed=$(date +%s%N)
# Only the sign-in reads these. Bazel writes its client environment into the event file.
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL BUILD_SERVICE BUILD_SERVICE_TAILNET
if [[ -z $remote ]]; then
  echo '::error::The build service sign-in printed no options, so this arm would not run on rocq/legion-ci.' >&2
  exit 1
fi
install -d -m 700 "$private"
printf '%s\n' "$remote" > "$flags"
chmod 600 "$flags"
signin_seconds=$(awk -v a="$started" -v b="$signed" 'BEGIN { printf "%.6f", (b - a) / 1e9 }')

status=0
python3 -I "$PACKED_DRIVER/packed_pairs.py" arm --root "$PACKED_ROOT" --private "$private" \
  --pair "$pair" --position "$position" --mode "$PACKED_MODE" --bazel "$(type -P bazel)" \
  --remote-flags "$flags" --signin-seconds "$signin_seconds" || status=$?

# Everything Bazel and the driver wrote for this arm carries the build service's private names, so only
# build-service.sh's redacted copy reaches the uploaded directory.
publish=0
bash "$PACKED_TOOLS/.github/scripts/build-service.sh" publish "$published" || publish=$?
rm -f -- "$flags"
if [[ $publish != 0 ]]; then
  echo "::error::build-service.sh publish exited $publish for arm $pair-$position." >&2
  if [[ $status == 0 ]]; then status=$publish; fi
fi
exit "$status"
