# shellcheck shell=bash
# shellcheck disable=SC2154 # Native hook supplies out/startup/flags and caller identity.
# Sourced only by the scratch native --bazel hook on a disposable CI runner.
# Reuses the validated ordered invocation; never starts a second test.
# Pi Envoy owns a core NATS and a separate authenticated native fixture.
# Its Docker containers are connectivity canaries only, never judges.
# All evidence is below the action's out, for its unchanged copy/upload steps.

# shellcheck source=scripts/e2e/lib/process-tree.sh
source scripts/e2e/lib/process-tree.sh
pilot_proof="$out/ownership"
mkdir -p "$pilot_proof"
pilot_saved=false
pilot_restored=false
pilot_collector_pid=
pilot_collector_identity=
pilot_test_pid=
pilot_test_identity=
pilot_server_identity=
pilot_launch_starting=false
pilot_pending_signal=
pilot_pending_status=
pilot_cleanup_status=0
pilot_finished=false
pilot_diagnostic_state="$RUNNER_TEMP/pi-ownership-diagnostic-$JOB-$UNIT-$LEG"
pilot_restriction_start=
pilot_restriction_applied=
pilot_restoration_start=
pilot_restoration_end=
pilot_capture_only=false
if [ "${GITHUB_EVENT_NAME:-}/${GITHUB_REF:-}" = workflow_dispatch/refs/heads/scratch/infra-8856-control-observation-9a365d08 ]; then
  pilot_capture_only=true
fi

pilot_snapshot() {
  local phase=$1 failed=0
  # Only reading netfilter needs sudo; the runner user must own the evidence files.
  { sudo -n iptables-save -c; } >"$pilot_proof/$phase.v4.rules" 2>"$pilot_proof/$phase.v4.stderr" || failed=1
  { sudo -n ip6tables-save -c; } >"$pilot_proof/$phase.v6.rules" 2>"$pilot_proof/$phase.v6.stderr" || failed=1
  return "$failed"
}

pilot_restore() {
  local v4=0 v6=0 captured=0
  [ "$pilot_saved" = true ] || return 0
  [ "$pilot_restored" != true ] || return 0
  # Both families are attempted even if a snapshot or one restore fails.
  pilot_snapshot restricted-end || captured=1
  # Builtin timestamps only: no diagnostic reader runs before network restoration.
  [ -n "$pilot_restoration_start" ] || TZ=UTC printf -v pilot_restoration_start '%(%Y-%m-%dT%H:%M:%SZ)T' -1
  sudo -n iptables-restore -w 5 -c <"$pilot_proof/before.v4.rules" 2>"$pilot_proof/restore.v4.stderr" || v4=$?
  sudo -n ip6tables-restore -w 5 -c <"$pilot_proof/before.v6.rules" 2>"$pilot_proof/restore.v6.stderr" || v6=$?
  TZ=UTC printf -v pilot_restoration_end '%(%Y-%m-%dT%H:%M:%SZ)T' -1
  pilot_snapshot after || captured=1
  jq -n --argjson ipv4_status "$v4" --argjson ipv6_status "$v6" --argjson snapshot_status "$captured" \
    '{ipv4_status:$ipv4_status,ipv6_status:$ipv6_status,snapshot_status:$snapshot_status}' >"$pilot_proof/restoration.json"
  if [ "$v4" -eq 0 ] && [ "$v6" -eq 0 ] && [ "$captured" -eq 0 ]; then
    pilot_restored=true
    return 0
  fi
  return 1
}

pilot_stop_collector() {
  local status=0
  [ -n "$pilot_collector_pid" ] || return 0
  mkdir -p "$pilot_proof/collector-shutdown"
  # The collector needs time to close Docker events and retain its final inventory.
  # Use the same direct-child/incarnation check, without a numeric-PID signal race.
  python3 .github/scripts/pi-ownership-receipts.py pidfd-stop \
    --out "$pilot_proof/collector-shutdown" --pid "$pilot_collector_pid" \
    --incarnation "$pilot_collector_identity" --term-timeout-ms 30000 || status=1
  wait "$pilot_collector_pid" || status=1
  pilot_collector_pid=
  return "$status"
}

pilot_cleanup_canaries() {
  local id message status failed=0
  [ -f "$pilot_proof/canaries/canary-ids.txt" ] || return 0
  while IFS= read -r id; do
    [[ $id =~ ^[0-9a-f]{64}$ ]] || { failed=1; continue; }
    status=0
    message=$(timeout 10 docker rm --force --volumes "$id" 2>&1) || status=$?
    printf '%s\n' "$message" >>"$pilot_proof/canary-cleanup.log"
    if [ "$status" -ne 0 ] && [[ $message != *"No such container"* ]]; then failed=1; fi
  done <"$pilot_proof/canaries/canary-ids.txt"
  return "$failed"
}

pilot_recorded_identity() {
  local file=$1 expected=$2 recorded ticks trailing attempt
  # record_pid_sh publishes this atomically before exec; never infer a launch
  # identity from a numeric PID that may already have exited and been reused.
  for (( attempt = 0; attempt < 100; attempt++ )); do
    if [ -f "$file" ]; then
      read -r recorded ticks trailing <"$file" || return 1
      [[ $recorded = "$expected" && $ticks =~ ^[0-9]+$ && -z $trailing ]] || return 1
      printf '%s:%s\n' "$recorded" "$ticks"
      return 0
    fi
    sleep 0.01
  done
  return 1
}

pilot_start_collector() {
  local identity_file=$1
  shift
  pilot_launch_starting=true
  sh -c "$record_pid_sh" record-pid "$identity_file" "$@" &
  pilot_collector_pid=$!
  pilot_collector_identity=$(pilot_recorded_identity "$identity_file" "$pilot_collector_pid")
  pilot_launch_starting=false
  if [ -n "$pilot_pending_signal" ]; then pilot_signal "$pilot_pending_signal" "$pilot_pending_status"; fi
}

pilot_server_command() {
  local phase=$1 command_status=0 failed=0 pid="" ticks="" observed="" established=false diagnostic=""
  local started_ns ended_ns
  local -a command=(timeout --signal=TERM --kill-after=5s 60s "$PI_OWNERSHIP_REAL_BAZEL" "${startup[@]}" info server_pid)
  unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
  started_ns=$(date +%s%N)
  # Bazel 8.9.0's BlazeCommandDispatcher.exec serializes info behind the test
  # through execExclusively's cleanup. The same executable, cwd and startup
  # options select its server; matching start ticks also refuses a replacement.
  "${command[@]}" >"$pilot_proof/server-$phase.stdout" 2>"$pilot_proof/server-$phase.stderr" || command_status=$?
  ended_ns=$(date +%s%N)
  printf '%s\n' "$command_status" >"$pilot_proof/server-$phase.exit" || failed=1
  if [ "$command_status" -ne 0 ]; then
    diagnostic="same-server info command failed or timed out"
  else
    pid=$(<"$pilot_proof/server-$phase.stdout")
    if [[ $pid =~ ^[1-9][0-9]*$ ]]; then ticks=$(proc_start "$pid"); fi
    if [[ $ticks =~ ^[0-9]+$ ]]; then observed="$pid:$ticks"; fi
    if [ -z "$observed" ]; then
      diagnostic="info did not identify a live server incarnation"
    elif [ "$phase" = before ]; then
      pilot_server_identity=$observed
      established=true
    elif [ -n "$pilot_server_identity" ] && [ "$observed" = "$pilot_server_identity" ]; then
      established=true
    else
      diagnostic="terminal command did not use the recorded pre-test server incarnation"
    fi
  fi
  [ "$established" = true ] || failed=1
  jq -n --arg phase "$phase" --arg expected "$pilot_server_identity" --arg observed "$observed" \
    --arg diagnostic "$diagnostic" --argjson command_status "$command_status" --argjson established "$established" \
    --arg started_ns "$started_ns" --arg ended_ns "$ended_ns" --args \
    '{phase:$phase,argv:$ARGS.positional,command_status:$command_status,established:$established,
      expected_incarnation:$expected,observed_incarnation:$observed,diagnostic:$diagnostic,
      started_ns:$started_ns,ended_ns:$ended_ns,
      stdout:("server-"+$phase+".stdout"),stderr:("server-"+$phase+".stderr")}' \
    -- "${command[@]}" >"$pilot_proof/server-$phase.json" || failed=1
  return "$failed"
}

pilot_stop_test() {
  local pid=$pilot_test_pid identity=$pilot_test_identity wait_status=null failed=0 reaped=false survives=null barrier_status=0
  [ -n "$pid" ] || return 0
  if [ -n "$identity" ]; then
    python3 .github/scripts/pi-ownership-receipts.py pidfd-stop --out "$pilot_proof" \
      --pid "$pid" --incarnation "$identity" --term-timeout-ms 30000 || failed=1
  else
    # Without the child's pre-exec identity no numeric PID is authorized for a signal.
    failed=1
  fi
  # Only wait after descriptor-bound shutdown confirms exit; a failed identity
  # check must not turn bounded cancellation into an unbounded shell wait.
  if [ -n "$identity" ] && jq -e --argjson pid "$pid" --arg incarnation "$identity" \
    '.pid == $pid and .incarnation == $incarnation and .exited == true' \
    "$pilot_proof/pidfd-test-shutdown.json" >/dev/null; then
    wait_status=0
    wait "$pid" || wait_status=$?
    if [ "$wait_status" -ne 127 ]; then reaped=true; else failed=1; fi
  else
    failed=1
  fi
  if [ -n "$identity" ]; then
    survives=false
    if incarnation_pid "$identity" >/dev/null; then survives=true; failed=1; fi
  fi
  # Reaping a force-killed client says nothing about its server-side command.
  # A failed barrier remains a cleanup failure; EXIT still attempts restoration.
  pilot_server_command terminal || barrier_status=$?
  [ "$barrier_status" -eq 0 ] || failed=1
  jq -n --arg pid "$pid" --arg incarnation "$identity" --argjson wait_status "$wait_status" \
    --argjson reaped "$reaped" --argjson survives "$survives" --argjson cleanup_status "$failed" \
    --argjson barrier_status "$barrier_status" \
    '{pid:$pid,incarnation:$incarnation,method:"pidfd",wait_status:$wait_status,reaped:$reaped,
      survives:$survives,barrier_status:$barrier_status,cleanup_status:$cleanup_status}' >"$pilot_proof/test-shutdown.json" || failed=1
  pilot_test_pid=
  pilot_test_identity=
  return "$failed"
}

pilot_signal() {
  local signal=$1 status=$2
  if [ "$pilot_launch_starting" = true ]; then
    # Finish assigning the asynchronous child before handling cancellation.
    pilot_pending_signal=$signal
    pilot_pending_status=$status
    return 0
  fi
  trap '' INT TERM
  printf '%s\n' "$signal" >"$pilot_proof/cancellation.signal" || pilot_cleanup_status=1
  exit "$status"
}

pilot_exit() {
  local status=$1 cleanup=$pilot_cleanup_status
  trap - EXIT
  trap '' INT TERM
  if [ -n "$pilot_pending_signal" ]; then
    status=$pilot_pending_status
    printf '%s\n' "$pilot_pending_signal" >"$pilot_proof/cancellation.signal" || cleanup=1
  fi
  # Reap the native client and establish server command termination before restoration.
  pilot_stop_test || cleanup=1
  if [ "$pilot_capture_only" = true ]; then
    # No snapshot, restore, canary judge or ownership verdict runs on this path.
    # Cleanup facts cannot change a native success/failure/cancellation status.
    pilot_stop_collector || cleanup=1
    python3 .github/scripts/pi-control-observation.py finalize --out "$out" \
      --status "$status" --cleanup-status "$cleanup" || :
    exit "$status"
  fi
  pilot_cleanup_canaries || cleanup=1
  pilot_stop_collector || cleanup=1
  # Restore before retention, even when shutdown or another cleanup failed.
  pilot_restore || cleanup=1
  if [ "$pilot_finished" != true ]; then
    # Early failures and cancellation still audit every BEP that the shell produced.
    python3 .github/scripts/pi-ownership-receipts.py bep-environment --out "$out" --phase all || cleanup=1
    jq -n --argjson shell_status "$status" --argjson cleanup_status "$cleanup" \
      '{status:"fail",shell_status:$shell_status,cleanup_status:$cleanup_status,errors:["proof interval did not finish; no ownership verdict"]}' \
      >"$pilot_proof/pilot-status.json" || cleanup=1
    [ "$status" -ne 0 ] || status=1
  fi
  if [ "$cleanup" -ne 0 ] && [ "$status" -eq 0 ]; then status=1; fi
  # Diagnostic failures never replace the native/cancellation or cleanup status.
  python3 .github/scripts/pi-ownership-diagnostics.py runner --out "$out" --state "$pilot_diagnostic_state" \
    --phase after-restoration --restriction-start "$pilot_restriction_start" \
    --restriction-applied "$pilot_restriction_applied" --restoration-start "$pilot_restoration_start" \
    --restoration-end "$pilot_restoration_end" || :
  python3 .github/scripts/pi-ownership-diagnostics.py collect --out "$out" --state "$pilot_diagnostic_state" \
    --status "$status" || :
  exit "$status"
}

# These traps exist before the first rule installation, including a partial install.
trap 'pilot_exit "$?"' EXIT
trap 'pilot_signal INT 130' INT
trap 'pilot_signal TERM 143' TERM

pilot_prepare() {
  local tool source_head try warm_status=0
  local -a warm startup_args=() missing_sources=()
  if [ "$pilot_capture_only" = true ]; then pilot_capture_prepare; return; fi
  [ "$JOB/$UNIT/$LEG/$COMMAND" = pi-envoy/pi-envoy/1/test ]
  printf '%s\n' "$SERVICES_JSON" >"$pilot_proof/job-services.json"
  jq -e '. == null or (type == "object" and length == 0)' "$pilot_proof/job-services.json" >/dev/null
  for tool in sudo ip iptables iptables-save iptables-restore ip6tables ip6tables-save ip6tables-restore docker timeout; do
    command -v "$tool" >/dev/null
  done
  [ -d /proc/self ]
  python3 .github/scripts/pi-ownership-receipts.py require-pidfd --out "$pilot_proof"
  pilot_canary_image=$(jq -er '.judge | strings | select(length > 0)' <<<"$DOCKER_IMAGES_JSON")
  # Re-read the source definition; the image is a proof canary, not a Pi Envoy dependency.
  [ "$pilot_canary_image" = "$(bash packages/pi-legion/scripts/skill-scenarios/rig.sh judge-inputs | jq -er '.images.judge')" ]
  timeout 20 docker image inspect "$pilot_canary_image" --format '{{json .Id}}' >"$pilot_proof/canary-image-id.json"
  for source_head in 1bc4efa855394db9ebcb133d0130a9d1f8c2124f 733604809f3b804441fdc361346696188fd0c4d3; do
    # Collect only missing exact objects; fetch both together before restriction.
    if ! git cat-file -e "$source_head^{commit}" 2>/dev/null; then
      missing_sources+=("$source_head")
    fi
  done
  if [ "${#missing_sources[@]}" -ne 0 ]; then
    git fetch --no-tags --depth=1 origin "${missing_sources[@]}" >>"$pilot_proof/source-fetch.log" 2>&1
  fi
  python3 .github/scripts/pi-ownership-pilot.py context --out "$pilot_proof"
  cp "$RUNNER_TEMP/configured-plan/configured-plan.json" "$pilot_proof/admitted-plan.json"
  cp "$out/selection.json" "$pilot_proof/admitted-selection.json"
  for tool in "${startup[@]}"; do startup_args+=("--startup=$tool"); done
  python3 .github/scripts/pi-ownership-pilot.py prepare-argv --out "$out/preparation" \
    "${startup_args[@]}" -- "${flags[@]}"
  mapfile -d '' -t warm <"$out/preparation/prebuild.options.nul"
  # build never executes a test. Expanded test rc options preserve test_env/run_under/config.
  unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
  "$PI_OWNERSHIP_REAL_BAZEL" "${startup[@]}" build --config=ci "${warm[@]}" >"$out/preparation/prebuild.log" 2>&1 || warm_status=$?
  printf '%s\n' "$warm_status" >"$out/preparation/prebuild.exit"
  python3 .github/scripts/pi-ownership-receipts.py bep-environment --out "$out" --phase preparation
  [ "$warm_status" -eq 0 ] || return "$warm_status"
  unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
  "$PI_OWNERSHIP_REAL_BAZEL" "${startup[@]}" cquery --config=ci --output=files \
    //packages/envoy/internal/testnats/cmd/natsd >"$pilot_proof/declared-natsd.files" 2>"$pilot_proof/declared-natsd.stderr"
  local -a declared_natsd
  mapfile -t declared_natsd <"$pilot_proof/declared-natsd.files"
  [ "${#declared_natsd[@]}" -eq 1 ]
  local declared_digest execution_root
  # cquery paths are relative to the execution root; checkout symlinks may be disabled.
  unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
  execution_root=$("$PI_OWNERSHIP_REAL_BAZEL" "${startup[@]}" info --config=ci execution_root)
  declared_natsd[0]="$execution_root/${declared_natsd[0]}"
  [ -x "${declared_natsd[0]}" ]
  declared_digest=$(sha256sum -- "${declared_natsd[0]}")
  jq -n --arg path "$(realpath "${declared_natsd[0]}")" --arg sha256 "${declared_digest%% *}" \
    '{target:"//packages/envoy/internal/testnats/cmd/natsd",path:$path,sha256:$sha256}' >"$pilot_proof/declared-natsd.json"
  python3 .github/scripts/pi-ownership-pilot.py metadata \
    --workflow "$WORKFLOW_FILE" --out "$out/pre-test" --targets "$out/targets.txt" \
    --bazel-command "$COMMAND" -- "${flags[@]}"
  # The private execution-root locator is not part of the artifact directory.
  python3 .github/scripts/pi-ownership-diagnostics.py bind --out "$out" --state "$pilot_diagnostic_state" \
    --execution-root "$execution_root" || :
  pilot_server_command before
  pilot_start_collector "$pilot_proof/collector.identity" \
    python3 .github/scripts/pi-ownership-receipts.py collect-docker --image "$pilot_canary_image" --out "$pilot_proof"
  for (( try = 0; try < 100; try++ )); do
    [ ! -f "$pilot_proof/docker-collector.ready" ] || break
    incarnation_pid "$pilot_collector_identity" >/dev/null
    sleep 0.05
  done
  [ -f "$pilot_proof/docker-collector.ready" ]
  python3 .github/scripts/pi-ownership-canary.py --phase before --image "$pilot_canary_image" --out "$pilot_proof/canaries"
  ip -j -4 route >"$pilot_proof/routes.v4.json"
  ip -j -6 route >"$pilot_proof/routes.v6.json"
  pilot_snapshot before
  pilot_saved=true
}

pilot_family_rules() {
  local binary=$1 family=$2 chain=PIOWN_OUTPUT forward=PIOWN_FORWARD
  # Refuse name collisions. Never flush another chain to make the pilot install.
  if sudo -n "$binary" -w 5 -S "$chain" >/dev/null 2>&1; then return 1; fi
  if sudo -n "$binary" -w 5 -S "$forward" >/dev/null 2>&1; then return 1; fi
  sudo -n "$binary" -w 5 -N "$chain"
  sudo -n "$binary" -w 5 -A "$chain" -o lo -j ACCEPT
  sudo -n "$binary" -w 5 -A "$chain" -j REJECT
  sudo -n "$binary" -w 5 -I OUTPUT 1 -j "$chain"
  sudo -n "$binary" -w 5 -N "$forward"
  sudo -n "$binary" -w 5 -A "$forward" -j REJECT
  sudo -n "$binary" -w 5 -I FORWARD 1 -j "$forward"
  # The unprivileged shell owns these redirects; sudo only reads the firewall chain.
  if { sudo -n "$binary" -w 5 -S DOCKER-USER; } >"$pilot_proof/docker-user.v$family.rules" 2>"$pilot_proof/docker-user.v$family.stderr"; then
    printf 'present; rejection also precedes Docker in FORWARD\n' >"$pilot_proof/docker-user.v$family.surface"
    sudo -n "$binary" -w 5 -I DOCKER-USER 1 -j "$forward"
  else
    printf 'absent; built-in FORWARD is rejected unconditionally, not bypassed\n' >"$pilot_proof/docker-user.v$family.surface"
  fi
}

pilot_enter() {
  python3 .github/scripts/pi-ownership-diagnostics.py runner --out "$out" --state "$pilot_diagnostic_state" \
    --phase before-restriction || :
  TZ=UTC printf -v pilot_restriction_start '%(%Y-%m-%dT%H:%M:%SZ)T' -1
  pilot_family_rules iptables 4
  pilot_family_rules ip6tables 6
  TZ=UTC printf -v pilot_restriction_applied '%(%Y-%m-%dT%H:%M:%SZ)T' -1
  pilot_snapshot during
  python3 .github/scripts/pi-ownership-canary.py --phase during --image "$pilot_canary_image" --out "$pilot_proof/canaries"
}

pilot_wait() {
  local status=0 proof_status=0 identity current
  if [ "$pilot_capture_only" = true ]; then pilot_capture_wait; return; fi
  pilot_test_identity=$(pilot_recorded_identity "$pilot_proof/test-client.identity" "$pilot_test_pid")
  pilot_launch_starting=false
  if [ -n "$pilot_pending_signal" ]; then pilot_signal "$pilot_pending_signal" "$pilot_pending_status"; fi
  wait "$pilot_test_pid" || status=$?
  printf '%s\n' "$status" >"$pilot_proof/native-bazel.exit"
  # This also covers an externally killed client that returned without a shell signal.
  pilot_server_command terminal || proof_status=1
  pilot_test_pid=
  pilot_test_identity=
  python3 .github/scripts/pi-ownership-receipts.py services --out "$out" || proof_status=1
  : >"$pilot_proof/service-survival.tsv"
  while IFS= read -r identity; do
    current=$(proc_start "${identity%%:*}")
    if incarnation_pid "$identity" >/dev/null; then
      printf '%s\talive\t%s\n' "$identity" "$current" >>"$pilot_proof/service-survival.tsv"
      proof_status=1
    else
      printf '%s\tgone\t%s\n' "$identity" "$current" >>"$pilot_proof/service-survival.tsv"
    fi
  done <"$pilot_proof/service-identities.tsv"
  pilot_cleanup_canaries || proof_status=1
  pilot_stop_collector || proof_status=1
  # Owned target cleanup and exact-incarnation observations precede restoration.
  # Restore even when an interval check failed, before final audits or retention.
  pilot_restore || proof_status=1
  python3 .github/scripts/pi-ownership-receipts.py finish --out "$out" --status "$status" \
    --interval-status "$proof_status" || proof_status=1
  pilot_finished=true
  [ "$status" -eq 0 ] || return "$status"
  return "$proof_status"
}

# Capture-only preparation reuses the native option expansion and same-server
# barrier. All command/aquery/environment metadata stays in private OUT.
pilot_capture_prepare() {
  local warm_status=0 execution_root tool try
  local -a warm startup_args=()
  [ "$JOB/$UNIT/$LEG/$COMMAND" = pi-envoy/pi-envoy/1/test ]
  python3 .github/scripts/pi-ownership-receipts.py require-pidfd --out "$pilot_proof"
  for tool in "${startup[@]}"; do startup_args+=("--startup=$tool"); done
  python3 .github/scripts/pi-ownership-pilot.py prepare-argv --out "$out/preparation" \
    "${startup_args[@]}" -- "${flags[@]}"
  mapfile -d '' -t warm <"$out/preparation/prebuild.options.nul"
  "$PI_OWNERSHIP_REAL_BAZEL" "${startup[@]}" build --config=ci "${warm[@]}" \
    >"$out/preparation/prebuild.log" 2>&1 || warm_status=$?
  printf '%s\n' "$warm_status" >"$out/preparation/prebuild.exit"
  [ "$warm_status" -eq 0 ] || return "$warm_status"
  execution_root=$("$PI_OWNERSHIP_REAL_BAZEL" "${startup[@]}" info --config=ci execution_root)
  python3 .github/scripts/pi-ownership-pilot.py metadata \
    --workflow "$WORKFLOW_FILE" --out "$out/pre-test" --targets "$out/targets.txt" \
    --bazel-command "$COMMAND" -- "${flags[@]}"
  python3 .github/scripts/pi-ownership-diagnostics.py bind --out "$out" \
    --state "$pilot_diagnostic_state" --execution-root "$execution_root" || :
  # Use an interruptible wait and the existing descriptor-bound child cleanup.
  pilot_start_collector "$pilot_proof/capability-probe.identity" \
    python3 .github/scripts/pi-control-observation.py prepare --out "$out"
  wait "$pilot_collector_pid" || :
  pilot_collector_pid=
  pilot_collector_identity=
  pilot_server_command before
  pilot_start_collector "$pilot_proof/collector.identity" \
    python3 .github/scripts/pi-control-observation.py observe --out "$out" \
      --server "$pilot_server_identity"
  # The observer publishes readiness after its bounded event-attach attempt.
  for (( try = 0; try < 100; try++ )); do
    [ ! -f "$out/ownership/control-observer.ready" ] || break
    incarnation_pid "$pilot_collector_identity" >/dev/null || break
    sleep 0.05
  done
}

pilot_capture_wait() {
  local status=0 barrier=0
  pilot_test_identity=$(pilot_recorded_identity "$pilot_proof/test-client.identity" "$pilot_test_pid")
  pilot_launch_starting=false
  if [ -n "$pilot_pending_signal" ]; then pilot_signal "$pilot_pending_signal" "$pilot_pending_status"; fi
  wait "$pilot_test_pid" || status=$?
  printf '%s\n' "$status" >"$pilot_proof/native-bazel.exit"
  pilot_server_command terminal || barrier=$?
  pilot_test_pid=
  pilot_test_identity=
  pilot_stop_collector || pilot_cleanup_status=1
  [ "$barrier" -eq 0 ] || pilot_cleanup_status=1
  return "$status"
}
