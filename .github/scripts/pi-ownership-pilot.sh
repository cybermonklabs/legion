# shellcheck shell=bash
# shellcheck disable=SC2154 # out/startup/flags/extra/result/legs belong to the sourcing action.
# Sourced only by the existing bazel-test execution shell on a disposable CI runner.
# Reuses that shell's startup, flags and extra arrays; never starts a second test.
# Only loopback is needed by Pi's three target-owned servers. The judge isolation
# rows read their local fixtures and need no private network or outside allowlist.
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
pilot_test_starting=false
pilot_pending_signal=
pilot_pending_status=
pilot_cleanup_status=0
pilot_finished=false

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
  sudo -n iptables-restore -w 5 -c <"$pilot_proof/before.v4.rules" 2>"$pilot_proof/restore.v4.stderr" || v4=$?
  sudo -n ip6tables-restore -w 5 -c <"$pilot_proof/before.v6.rules" 2>"$pilot_proof/restore.v6.stderr" || v6=$?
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
  if incarnation_pid "$pilot_collector_identity" >/dev/null; then
    kill -TERM "$pilot_collector_pid" || status=1
  fi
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

pilot_register_test() {
  local recorded ticks trailing attempt
  # record_pid_sh publishes this atomically before exec; never infer a launch
  # identity from a numeric PID that may already have exited and been reused.
  for (( attempt = 0; attempt < 100; attempt++ )); do
    if [ -f "$pilot_proof/test-client.identity" ]; then
      read -r recorded ticks trailing <"$pilot_proof/test-client.identity" || return 1
      [[ $recorded = "$pilot_test_pid" && $ticks =~ ^[0-9]+$ && -z $trailing ]] || return 1
      pilot_test_identity="$recorded:$ticks"
      return 0
    fi
    sleep 0.01
  done
  return 1
}

pilot_stop_test() {
  local pid=$pilot_test_pid identity=$pilot_test_identity wait_status=0 failed=0 reaped=true survives=false
  [ -n "$pid" ] || return 0
  if [ -n "$identity" ]; then
    python3 .github/scripts/pi-ownership-receipts.py pidfd-stop --out "$pilot_proof" \
      --pid "$pid" --incarnation "$identity" || failed=1
  else
    # Without the child's pre-exec identity no numeric PID is authorized for a signal.
    failed=1
  fi
  # Do not restore/open the network until this exact shell child has been reaped.
  # INT/TERM are ignored by the EXIT handler, so they cannot interrupt this wait.
  wait "$pid" || wait_status=$?
  if [ "$wait_status" -eq 127 ]; then reaped=false; failed=1; fi
  if [ -n "$identity" ] && incarnation_pid "$identity" >/dev/null; then survives=true; failed=1; fi
  jq -n --arg pid "$pid" --arg incarnation "$identity" --argjson wait_status "$wait_status" \
    --argjson reaped "$reaped" --argjson survives "$survives" --argjson cleanup_status "$failed" \
    '{pid:$pid,incarnation:$incarnation,method:"pidfd",wait_status:$wait_status,reaped:$reaped,
      survives:$survives,cleanup_status:$cleanup_status}' >"$pilot_proof/test-shutdown.json" || failed=1
  pilot_test_pid=
  pilot_test_identity=
  return "$failed"
}

pilot_signal() {
  local signal=$1 status=$2
  if [ "$pilot_test_starting" = true ]; then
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
  # Reap the native client before opening the network, on every catchable exit.
  pilot_stop_test || cleanup=1
  # Restore before retention, even when shutdown or another cleanup failed.
  pilot_restore || cleanup=1
  pilot_cleanup_canaries || cleanup=1
  pilot_stop_collector || cleanup=1
  if [ "$pilot_finished" != true ]; then
    # Early failures and cancellation still audit every BEP that the shell produced.
    python3 .github/scripts/pi-ownership-receipts.py bep-environment --out "$out" --phase all || cleanup=1
    jq -n --argjson shell_status "$status" --argjson cleanup_status "$cleanup" \
      '{status:"fail",shell_status:$shell_status,cleanup_status:$cleanup_status,errors:["proof interval did not finish; no ownership verdict"]}' \
      >"$pilot_proof/pilot-status.json" || cleanup=1
    [ "$status" -ne 0 ] || status=1
  fi
  if [ "$cleanup" -ne 0 ] && [ "$status" -eq 0 ]; then status=1; fi
  exit "$status"
}

# These traps exist before the first rule installation, including a partial install.
trap 'pilot_exit "$?"' EXIT
trap 'pilot_signal INT 130' INT
trap 'pilot_signal TERM 143' TERM

pilot_prepare() {
  local tool source_head ticks try warm_status=0
  local -a warm startup_args=()
  [ "$JOB/$UNIT/$LEG/$COMMAND" = pi-legion/pi-legion/1/test ]
  [ -z "$GO_CPU_EXEC" ]
  [ "$DOWNLOAD" = success ] && [ "$result" = success ] && [ "$legs" -eq 1 ]
  printf '%s\n' "$SERVICES_JSON" >"$pilot_proof/job-services.json"
  jq -e '. == null or (type == "object" and length == 0)' "$pilot_proof/job-services.json" >/dev/null
  for tool in sudo ip iptables iptables-save iptables-restore ip6tables ip6tables-save ip6tables-restore docker timeout; do
    command -v "$tool" >/dev/null
  done
  [ -d /proc/self ]
  python3 .github/scripts/pi-ownership-receipts.py require-pidfd --out "$pilot_proof"
  pilot_judge_image=$(jq -er '.judge | strings | select(length > 0)' <<<"$DOCKER_IMAGES_JSON")
  timeout 20 docker image inspect "$pilot_judge_image" --format '{{json .Id}}' >"$pilot_proof/judge-image-id.json"
  source_head=3db8d1f949831ce30fcdc9acac4f1cc1b778e162
  # checkout is shallow. Fetch the named source object, not a moving ref, before restriction.
  if ! git cat-file -e "$source_head^{commit}" 2>/dev/null; then
    git fetch --no-tags --depth=1 origin "$source_head" >"$pilot_proof/source-fetch.log" 2>&1
  fi
  python3 .github/scripts/pi-ownership-pilot.py context --out "$pilot_proof"
  cp "$RUNNER_TEMP/bazel-reached/pilot-admission.json" "$pilot_proof/pilot-admission.json"
  for tool in "${startup[@]}"; do startup_args+=("--startup=$tool"); done
  python3 .github/scripts/pi-ownership-pilot.py prepare-argv --out "$out/preparation" \
    "${startup_args[@]}" -- "${flags[@]}" "${extra[@]}"
  mapfile -d '' -t warm <"$out/preparation/prebuild.options.nul"
  # build never executes a test. Expanded test rc options preserve test_env/run_under/config.
  bazel "${startup[@]}" build --config=ci "${warm[@]}" >"$out/preparation/prebuild.log" 2>&1 || warm_status=$?
  printf '%s\n' "$warm_status" >"$out/preparation/prebuild.exit"
  python3 .github/scripts/pi-ownership-receipts.py bep-environment --out "$out" --phase preparation
  [ "$warm_status" -eq 0 ] || return "$warm_status"
  python3 .github/scripts/own-servers-capture.py metadata \
    --workflow "$WORKFLOW_FILE" --out "$out/pre-test" --targets "$out/targets.txt" \
    --bazel-command "$COMMAND" -- "${flags[@]}" "${extra[@]}"
  python3 .github/scripts/pi-ownership-receipts.py collect-docker --image "$pilot_judge_image" --out "$pilot_proof" &
  pilot_collector_pid=$!
  ticks=$(proc_start "$pilot_collector_pid")
  [ -n "$ticks" ]
  pilot_collector_identity="$pilot_collector_pid:$ticks"
  for (( try = 0; try < 100; try++ )); do
    [ ! -f "$pilot_proof/docker-collector.ready" ] || break
    incarnation_pid "$pilot_collector_identity" >/dev/null
    sleep 0.05
  done
  [ -f "$pilot_proof/docker-collector.ready" ]
  python3 .github/scripts/pi-ownership-canary.py --phase before --image "$pilot_judge_image" --out "$pilot_proof/canaries"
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
  pilot_family_rules iptables 4
  pilot_family_rules ip6tables 6
  pilot_snapshot during
  python3 .github/scripts/pi-ownership-canary.py --phase during --image "$pilot_judge_image" --out "$pilot_proof/canaries"
}

pilot_wait() {
  local status=0 proof_status=0 identity current
  pilot_register_test
  pilot_test_starting=false
  if [ -n "$pilot_pending_signal" ]; then pilot_signal "$pilot_pending_signal" "$pilot_pending_status"; fi
  wait "$pilot_test_pid" || status=$?
  pilot_test_pid=
  pilot_test_identity=
  printf '%s\n' "$status" >"$pilot_proof/native-bazel.exit"
  # The measured target has ended. Restore before diagnostics or any artifact work.
  pilot_restore || proof_status=1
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
  pilot_stop_collector || proof_status=1
  pilot_cleanup_canaries || proof_status=1
  python3 .github/scripts/pi-ownership-receipts.py finish --out "$out" --status "$status" \
    --interval-status "$proof_status" || proof_status=1
  pilot_finished=true
  [ "$status" -eq 0 ] || return "$status"
  return "$proof_status"
}
