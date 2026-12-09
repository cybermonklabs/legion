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
  local test=$1 id=$2 found='' name evidence=''
  shift 2
  for name in "${workflow_tests[@]}"; do
    if [ "$name" = "$test" ]; then found=1; break; fi
  done
  [ -n "$found" ] || { echo "carrier: selected test $test was not discovered" >&2; return 1; }
  reading_sequence=$((reading_sequence + 1))
  if [ -n "$carrier_evidence" ]; then
    printf -v evidence '%s/readings/%04d-%s-%s' "$carrier_evidence" "$reading_sequence" \
      "${test//[^a-zA-Z0-9._-]/_}" "${id//[^a-zA-Z0-9._-]/_}"
  fi
  step --env "CASE=$id" --env "OUTCOME=${STEP_OUTCOMES[$id]:-}" \
    --env "INSTALL_STARTED_AT=${STEP_STARTED[$id]:-}" \
    --env "INSTALL_FINISHED_AT=${STEP_FINISHED[$id]:-}" \
    --env "INSTALL_STATUS=${STEP_STATUSES[$id]:-}" \
    --env "CI_TOOLS_STEP_LOG=${STEP_LOGS[$id]:-}" \
    --env "CI_TOOLS_TEST_EVIDENCE_DIR=$evidence" "$@" \
    -- "$CI_TOOLS_WORKFLOW_TEST" -test.v -test.run "^$test$"
}

carrier_start() {
  job_start "$1"
  work="$RUNNER_TEMP/ci-tools-proof"
  carrier_evidence=${CI_TOOLS_TEST_EVIDENCE_DIR:-}
  if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
    carrier_evidence="$TEST_UNDECLARED_OUTPUTS_DIR/ci-tools-proof"
  fi
  reading_sequence=0
  export TMPDIR="$RUNNER_TEMP"
  export MISE_DATA_DIR="$work/mise-data" MISE_CACHE_DIR="$work/mise-cache"
  export MISE_CONFIG_DIR="$work/mise-config" MISE_STATE_DIR="$work/mise-state"
  export MISE_YES=1 MISE_TRUSTED_CONFIG_PATHS="$work/subject-config"
  trap carrier_end EXIT
}

carrier_end() {
  local status=$? evidence_status=0
  trap - EXIT
  carrier_export || evidence_status=$?
  [ "$status" -ne 0 ] || status=$evidence_status
  if [ -f "$work/cpuinfo-mounted" ]; then
    sudo umount /proc/cpuinfo || { [ "$status" -ne 0 ] || status=1; }
    rm -f "$work/cpuinfo-mounted" || { [ "$status" -ne 0 ] || status=1; }
  fi
  if [ -s "$work/hidden-oci-clients/moved" ]; then
    CASE=restore OUTCOME='' INSTALL_STATUS='' INSTALL_STARTED_AT='' INSTALL_FINISHED_AT='' \
      CI_TOOLS_TEST_EVIDENCE_DIR='' "$CI_TOOLS_WORKFLOW_TEST" -test.v -test.run '^TestOCIClientLifecycle$' \
      || { [ "$status" -ne 0 ] || status=1; }
  fi
  job_end "$status"
}

# Copy only public metadata and the named steps' contract files, never a temporary tree.
# The token remains in its existing grant file; grep reads it without putting it in argv/output.
carrier_copy() {
  local source=$1 relative=$2 result
  if [ ! -f "$source" ] || [ -L "$source" ]; then
    echo "carrier: not a regular evidence file: $relative" >&2
    return 1
  fi
  if [ -s "${CI_COMPOSITE_GITHUB_TOKEN_FILE:-/dev/null}" ]; then
    if LC_ALL=C grep -aFqf "$CI_COMPOSITE_GITHUB_TOKEN_FILE" -- "$source"; then
      echo "carrier: refusing evidence containing the job token: $relative" >&2
      return 1
    else
      result=$?
      [ "$result" -eq 1 ] || return "$result"
    fi
  fi
  install -D -m 0644 -- "$source" "$carrier_evidence/$relative"
}

carrier_export() {
  [ -n "$carrier_evidence" ] || return 0
  local relative source id dir name status=0
  for relative in inventory.json rows.json payload/payload.json records.jsonl cases.jsonl \
    receipts.jsonl origin.jsonl fault.log curl.log mark.json subject-config/mise.toml \
    subject-config/mise.lock mise.toml.before mise.lock.before origin.ready.json origin.pid \
    origin.stderr fault.pid fault.port corrupt single-corrupt cached.json hidden-oci-clients/moved \
    mise-install/conftest mise-install/oras mise-install/jv \
    mise-install/conftest-aarch64 mise-install/oras-aarch64 mise-install/jv-aarch64; do
    source="$work/$relative"
    if [ -e "$source" ] || [ -L "$source" ]; then
      carrier_copy "$source" "$relative" || status=1
    fi
  done
  for id in "${!STEP_LOGS[@]}"; do
    dir=${STEP_LOGS[$id]%/log}
    for name in log env path output; do
      # Keep the original step directory basename so STEP_LOGS still resolves its log.
      carrier_copy "$dir/$name" "steps/${dir##*/}/$name" || status=1
    done
  done
  source="$RUNNER_TEMP/ci-tools-proof-step-maps.bash"
  if declare -p STEP_OUTCOMES STEP_STATUSES STEP_STARTED STEP_FINISHED STEP_LOGS STEP_OUTPUTS > "$source"; then
    carrier_copy "$source" step-maps.bash || status=1
  else
    status=1
  fi
  return "$status"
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
