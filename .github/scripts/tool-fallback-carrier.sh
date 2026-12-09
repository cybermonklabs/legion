# shellcheck shell=bash
# Shared plain-step composition for the two existing live carriers. Go testing owns readings.
# Source this file from the copied runfiles root before an action changes PATH.
for variable in CI_TOOLS_WORKFLOW_TEST CI_TOOLS_ORIGIN CI_TOOLS_MODELS CI_COMPOSITE; do
  value=${!variable:?the carrier requires this declared executable}
  [[ $value = /* ]] || value="$PWD/$value"
  [ -x "$value" ] || { echo "carrier: $variable is not executable: $value" >&2; exit 1; }
  export "$variable=$value"
done
CI_TOOLS_CONFTEST=$(command -v conftest)
export CI_TOOLS_CONFTEST
# Capture standard discovery once for the entire carrier, not once per observation or arm job.
workflow_list=$("$CI_TOOLS_WORKFLOW_TEST" -test.list '^Test')
mapfile -t workflow_tests <<< "$workflow_list"
unset workflow_list

reading() {
  local test=$1 id=$2 found='' name
  shift 2
  for name in "${workflow_tests[@]}"; do
    if [ "$name" = "$test" ]; then found=1; break; fi
  done
  [ -n "$found" ] || { echo "carrier: selected test $test was not discovered" >&2; return 1; }
  step --env "CASE=$id" --env "OUTCOME=${STEP_OUTCOMES[$id]:-}" \
    --env "INSTALL_STARTED_AT=${STEP_STARTED[$id]:-}" \
    --env "INSTALL_FINISHED_AT=${STEP_FINISHED[$id]:-}" \
    --env "INSTALL_STATUS=${STEP_STATUSES[$id]:-}" \
    --env "CI_TOOLS_STEP_LOG=${STEP_LOGS[$id]:-}" "$@" \
    -- "$CI_TOOLS_WORKFLOW_TEST" -test.v -test.run "^$test$"
}

carrier_start() {
  job_start "$1"
  work="$RUNNER_TEMP/ci-tools-proof"
  export TMPDIR="$RUNNER_TEMP"
  export MISE_DATA_DIR="$work/mise-data" MISE_CACHE_DIR="$work/mise-cache"
  export MISE_CONFIG_DIR="$work/mise-config" MISE_STATE_DIR="$work/mise-state"
  export MISE_YES=1 MISE_TRUSTED_CONFIG_PATHS="$work/subject-config"
  trap carrier_end EXIT
}

carrier_end() {
  local status=$?
  trap - EXIT
  if [ -f "$work/cpuinfo-mounted" ]; then
    sudo umount /proc/cpuinfo || status=1
    rm -f "$work/cpuinfo-mounted"
  fi
  if [ -s "$work/hidden-oci-clients/moved" ]; then
    CASE=restore OUTCOME='' INSTALL_STATUS='' INSTALL_STARTED_AT='' INSTALL_FINISHED_AT='' \
      "$CI_TOOLS_WORKFLOW_TEST" -test.v -test.run '^TestOCIClientLifecycle$' || status=1
  fi
  job_end "$status"
}

carrier_origin() {
  local record pid
  : > "$work/corrupt"
  coproc CI_TOOLS_ORIGIN_PIPE { exec "$CI_TOOLS_ORIGIN" -payload "$work/payload" \
    -control "$work/corrupt" -log "$work/origin.jsonl" 2> "$work/origin.stderr"; }
  pid=$CI_TOOLS_ORIGIN_PIPE_PID
  printf '%s\n' "$pid" > "$work/origin.pid"
  IFS= read -r -t 30 -u "${CI_TOOLS_ORIGIN_PIPE[0]}" record
  [ "$(jq -er '.pid' <<< "$record")" = "$pid" ]
  github=$(jq -er '.github' <<< "$record")
  ghcr=$(jq -er '.ghcr' <<< "$record")
  npm=$(jq -er '.npm' <<< "$record")
  url=$(jq -er '.url' <<< "$record")
  printf 'origin: github=%s ghcr=%s npm=%s url=%s\n' "$github" "$ghcr" "$npm" "$url"
  printf '%s\n' "$record" > "$work/origin.ready.json"
}

carrier_fault() {
  local attempt pid port
  python3 .github/scripts/ci-fault-proxy.py --mode fail \
    --hosts github.com,release-assets.githubusercontent.com,objects.githubusercontent.com,get.helm.sh \
    --port 0 --port-file "$work/fault.port" > "$work/fault.log" 2>&1 &
  pid=$!
  printf '%s\n' "$pid" > "$work/fault.pid"
  for ((attempt=0; attempt<300; attempt++)); do
    [ ! -s "$work/fault.port" ] || break
    kill -0 "$pid" 2>/dev/null || { cat "$work/fault.log" >&2; return 1; }
    sleep 0.1
  done
  [ -s "$work/fault.port" ] || { echo 'carrier: fault proxy did not bind within 30 seconds' >&2; return 1; }
  read -r port < "$work/fault.port"
  export http_proxy="http://127.0.0.1:$port" https_proxy="http://127.0.0.1:$port"
  export HTTP_PROXY="$http_proxy" HTTPS_PROXY="$https_proxy" no_proxy='' NO_PROXY=''
}

carrier_curl() {
  mkdir -p "$work/bin"
  ln -s "$CI_TOOLS_WORKFLOW_TEST" "$work/bin/curl"
  export PATH="$work/bin:$PATH"
}

# Only job-owned directories are removed. The declared support mise and Conftest stay separate.
clear_mise() {
  rm -rf -- "$MISE_DATA_DIR" "$MISE_CACHE_DIR"
}

take_subject() {
  local entry
  read -r entry < "$work/mise-install/$1"
  [ ! -e "$work/kept-$1" ]
  mv -- "${entry%/*}" "$work/kept-$1"
  rm -rf -- "$MISE_CACHE_DIR"
}

return_subject() {
  local entry
  read -r entry < "$work/mise-install/$1"
  [ ! -e "$entry" ] && [ ! -L "$entry" ]
  rm -rf -- "${entry%/*}"
  mv -- "$work/kept-$1" "${entry%/*}"
}
