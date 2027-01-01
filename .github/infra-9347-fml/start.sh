#!/usr/bin/env bash
# INFRA-9347: sign in to the build service as CI's Larger package tests do, keep the options in a private
# flags file, and start the brief's measure.py in the background with that file.
#
# Needs: BUILD_SERVICE and the job's OIDC request variables, FML_DRIVER, FML_SECOND, FML_DEADLINE, the
# tested checkout in GITHUB_WORKSPACE, and the resolver that "build-service.sh tailnet" left.
# Leaves: $RUNNER_TEMP/fml/measure.pid, measure.log, measure.exit (when it ends), refresh.log.
set -euo pipefail
private=$RUNNER_TEMP/build-service
state=$RUNNER_TEMP/fml
install -d -m 700 "$state"
signin=$GITHUB_WORKSPACE/.github/scripts/build-service.sh

remote=$(bash "$signin" sign-in)
if [[ -z $remote ]]; then
  echo '::error::The build service sign-in printed no options, so the tests would not run on rocq/legion-ci.' >&2
  exit 1
fi
flags=$private/legion-ci.flags
(umask 077 && printf '%s\n' "$remote" > "$flags")
chmod 600 "$flags"
echo "Signed in; the private flags file holds $(wc -l < "$flags") options."

# The ID token lasts an hour and Bazel caches the helper's answer for 30 minutes, so a new token replaces
# the file every 20 minutes. Each sign-in writes into its own directory, and a rename puts the token in
# place whole, so the helper never reads a file half written.
cat > "$state/refresh.sh" <<'EOF'
#!/usr/bin/env bash
set -uo pipefail
private=$1 state=$2 signin=$3
while sleep 1200; do
  alt=$(mktemp -d "$state/refresh.XXXXXX")
  install -d -m 700 "$alt/build-service"
  cp "$private/resolver" "$alt/build-service/resolver"
  if RUNNER_TEMP=$alt bash "$signin" sign-in > /dev/null 2>> "$state/refresh.log" && [[ -s $alt/build-service/token ]]; then
    mv -f "$alt/build-service/token" "$private/token"
    echo "$(date -u +%FT%TZ) token replaced" >> "$state/refresh.log"
  else
    echo "$(date -u +%FT%TZ) refresh FAILED" >> "$state/refresh.log"
  fi
  rm -rf -- "$alt"
done
EOF
chmod 700 "$state/refresh.sh"
setsid nohup "$state/refresh.sh" "$private" "$state" "$signin" > /dev/null 2>&1 < /dev/null &
echo $! > "$state/refresh.pid"

# The brief's command, run from the tested checkout: export GOTOOLCHAIN=auto, pinned Bazel on PATH (setup-bazel
# put bazelisk there, its Bazel held to .github/ci-tools.yaml), then measure.py. Only the sign-in reads the OIDC
# variables and BUILD_SERVICE, so the measurement does not get them.
mapfile -t argv < <(python3 -I -c 'import json,sys; print("\n".join(json.load(open(sys.argv[1]))["argv"]))' "$FML_DRIVER/run.json")
cat > "$state/measure.sh" <<'EOF'
#!/usr/bin/env bash
state=$1; shift
status=0
timeout --signal=TERM --kill-after=120 "$FML_DEADLINE" python3 -IB "$@" || status=$?
echo "$status" > "$state/measure.exit.tmp" && mv "$state/measure.exit.tmp" "$state/measure.exit"
echo "$(date -u +%FT%TZ) measure.py exited $status" >> "$state/measure.log"
EOF
chmod 700 "$state/measure.sh"
date -u +%FT%TZ > "$state/measure.started"
env -u ACTIONS_ID_TOKEN_REQUEST_TOKEN -u ACTIONS_ID_TOKEN_REQUEST_URL -u BUILD_SERVICE -u BUILD_SERVICE_TAILNET \
  GOTOOLCHAIN=auto RT_SECOND_ROOT="$FML_SECOND" LEGION_CI_REMOTE_FLAGS_FILE="$flags" \
  setsid nohup "$state/measure.sh" "$state" "${argv[@]}" >> "$state/measure.log" 2>&1 < /dev/null &
echo $! > "$state/measure.pid"
echo "measure.py started at $(< "$state/measure.started"), pid $(< "$state/measure.pid"): ${argv[*]}"
