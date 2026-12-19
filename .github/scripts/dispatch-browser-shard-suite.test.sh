#!/usr/bin/env bash
# Exercise the real tool wrapper, checkout runner, shard suite, run-identity reader, readiness
# script and one-collection preparation/check.
# Only their executable boundaries are stand-ins: no browser, Postgres, SeaweedFS or network
# runs here. The stand-in store and browser are real owned processes, so signals and cleanup
# are exercised rather than inferred from source text. This is not browser/runtime proof.
# The record/restoration harness runs this companion. Run its entry point from the root:
# bash .github/scripts/dispatch-browser-shard-record.test.sh
# Pass --tools-wrapper-only to run the tool activation and wrapped-command boundary cases alone.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
real_timeout=$(command -v timeout)
real_setsid=$(command -v setsid)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$repo/scripts/e2e/lib/process-tree.sh"

cleanup() {
  local file pid
  for file in "$work"/*/control/*.pid; do
    [ -f "$file" ] || continue
    pid=$(cat "$file")
    kill -KILL "$pid" 2>/dev/null || true
  done
  rm -rf "$work"
}
trap cleanup EXIT

fixture() {
  local dir="$work/$1"
  mkdir -p "$dir/repo/.github/scripts" "$dir/repo/packages/dispatch" \
    "$dir/repo/packages/envoy/internal/tests3" "$dir/repo/scripts/e2e/lib" \
    "$dir/bin" "$dir/temp" "$dir/outputs" "$dir/control" "$dir/testtmp" \
    "$dir/runfiles/_main/bazel/sh" "$dir/runfiles/_main/bazel/tools" \
    "$dir/runfiles/declared/bun" "$dir/runfiles/declared/postgresql"
  mkdir -p "$dir/repo/packages/dispatch/e2e"
  : > "$dir/repo/packages/dispatch/e2e/first.stub.e2e.ts"
  : > "$dir/repo/packages/dispatch/e2e/second stub.e2e.ts"
  : > "$dir/repo/packages/dispatch/e2e/first.e2e.ts"
  : > "$dir/repo/packages/dispatch/e2e/broker-approval.e2e.ts"
  printf 'print("21001 21002 21003 21004 21005 21006 21007 21008 21009")\n' \
    > "$dir/repo/packages/dispatch/e2e/dispatch-browser-ports.py"
  cp "$script_dir/dispatch-browser-shard-suite.sh" \
    "$script_dir/dispatch-browser-shard-record.sh" \
    "$script_dir/dispatch-browser-wait-for-store.sh" \
    "$script_dir/dispatch-browser-run-identity.sh" "$dir/repo/.github/scripts/"
  cp "$repo/packages/envoy/internal/tests3/one-collection.sh" "$dir/repo/packages/envoy/internal/tests3/"
  cp "$repo/scripts/e2e/lib/process-tree.sh" "$dir/repo/scripts/e2e/lib/"
  cp "$repo/bazel/tools/with-tools.sh" "$dir/runfiles/_main/bazel/tools/"
  cp "$repo/bazel/sh/checkout.sh" "$dir/runfiles/_main/bazel/sh/"
  : > "$dir/repo/.bazelversion"
  ln -s "$dir/repo/.bazelversion" "$dir/runfiles/_main/.bazelversion"
  printf '#!/usr/bin/env bash\nexit 93\n' > "$dir/bin/bun"
  printf '#!/usr/bin/env bash\nexit 94\n' > "$dir/runfiles/declared/postgresql/psql"
  cat > "$dir/repo/.github/scripts/dispatch-browser-samples.sh" <<'STANDIN'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  sample)
    echo memory > "$2/memory-samples.txt"
    echo cpu > "$2/cpu-samples.txt"
    case "$MODE" in sampler-stubborn | sampler-stubborn-failure) trap '' TERM ;; esac
    echo "$$" > "$CONTROL/sampler.pid"
    exec sleep 300
    ;;
  report)
    # Whether the sampler still wrote when its report read the samples.
    if kill -0 "$(cat "$CONTROL/sampler.pid")" 2>/dev/null; then echo running; else echo stopped; fi > "$CONTROL/report.sampler"
    echo "samples: $3"
    ;;
  *) exit 2 ;;
esac
STANDIN
  cat > "$dir/bin/weed" <<'STANDIN'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  server)
    printf '%s\n' "$*" > "$CONTROL/store.args"
    echo "$RUNNER_TEMP" > "$CONTROL/runtime"
    echo "$$" > "$CONTROL/store.pid"
    echo 'target-owned store started'
    : > "$CONTROL/store.ready"
    [ "$MODE" != dead-store ] || exit 7
    # Each line is weed's own message after glog's severity letter: the readiness script reads
    # only the message, so the source location glog writes between them is left out.
    if [ "$MODE" = outside-store ]; then
      # Another process holds the S3 port, and answers on it: weed 3.97 ends at the bind.
      sleep 2
      echo 'F0000 S3 API Server listener on 127.0.0.1:18333 error: listen tcp 127.0.0.1:18333: bind: address already in use'
      exit 1
    fi
    port=18333
    for arg in "$@"; do case "$arg" in -s3.port=*) port=${arg#*=} ;; esac; done
    echo "I0000 Start Seaweed S3 API Server 30GB 3.97 at http port $port"
    child=
    # A graceful stop that waits, as SeaweedFS 3.97's does on a connection that carries no
    # request: the target must never ask for one.
    stop_store() {
      : > "$CONTROL/store.stopping"
      case "$MODE" in
        store-delayed*) while :; do sleep 0.01; done ;;
        store-stubborn*) trap '' TERM INT HUP; exec sleep 300 ;;
        # As SeaweedFS 3.97 stops on a signal: its master drops the volume server at once, and
        # the volume server waits 10 s before the process ends (here, until it is killed).
        group-signal*) : > "$CONTROL/store.deregistered"; trap '' TERM INT HUP; while :; do sleep 0.01; done ;;
      esac
      kill "$child" 2>/dev/null || true
      wait "$child" 2>/dev/null || true
      exit 0
    }
    trap stop_store TERM INT HUP
    while :; do sleep 1 & child=$!; wait "$child" || true; done
    ;;
  shell)
    while IFS= read -r command; do
      printf '%s\n' "$command" >> "$CONTROL/store.commands"
      case "$command" in
        's3.bucket.create -name '*)
          if [ "$MODE" = signal-preparation ] || [ "$MODE" = signal-group ] || [ "$MODE" = preparation-timeout ]; then
            echo "$$" > "$CONTROL/preparation.pid"
            "$REAL_TIMEOUT" 300 sleep 300 & nested=$!
            echo "$nested" > "$CONTROL/nested.pid"
            while ! kill -0 -- "-$nested" 2>/dev/null; do sleep 0.01; done
            echo 'preparation diagnostic' >> "$RUNNER_TEMP/weed.log"
            : > "$CONTROL/preparation.ready"
            : > "$CONTROL/readiness.ready"
            wait "$nested"
          fi
          bucket=${command#'s3.bucket.create -name '}
          # As weed shell does over a command that fails: an error line, and the shell goes on.
          if [ "$MODE" = prepare-failure ] && [ "$bucket" = dispatch-e2e-files ]; then
            echo "error: the stand-in made no bucket $bucket"
          else
            echo "created bucket $bucket"
            printf '%s\n' "$bucket" >> "$CONTROL/buckets"
          fi
          ;;
        s3.bucket.list)
          if [ -f "$CONTROL/buckets" ]; then
            while IFS= read -r bucket; do printf '  %s\tsize:0\tchunk:0\n' "$bucket"; done < "$CONTROL/buckets"
          fi
          ;;
        collection.list)
          # The collections the master grew (the wget stand-in), and one more where the case says.
          if [ -f "$CONTROL/collections" ]; then
            while IFS= read -r grown; do printf 'collection:"%s"\tvolumeCount:1\n' "$grown"; done < "$CONTROL/collections"
          fi
          [ "$MODE" != collection-failure ] || printf 'collection:"elsewhere"\tvolumeCount:1\n'
          ;;
        *) echo "unexpected weed command: $command" >&2; exit 2 ;;
      esac
    done
    ;;
  *) exit 2 ;;
esac
STANDIN
  cat > "$dir/bin/wget" <<'STANDIN'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$CONTROL/master.calls"
url=${!#}
case "$url" in
  */vol/grow\?collection=*'&count=1')
    grown=${url#*/vol/grow?collection=}
    printf '%s\n' "${grown%&count=1}" >> "$CONTROL/collections"
    echo '{"count":1}'
    exit 0
    ;;
esac
# A master whose volume server has gone lists no data node, and so no "Url".
if [ -e "$CONTROL/store.deregistered" ]; then
  echo '{"Topology":{"DataCenters":[{"Id":"DefaultDataCenter","Racks":[{"Id":"DefaultRack","DataNodes":null}]}]}}'
else
  echo '{"Url":"127.0.0.1:8080"}'
fi
STANDIN
  cat > "$dir/bin/curl" <<'STANDIN'
#!/usr/bin/env bash
set -euo pipefail
output= method=GET url=
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) output=$2; shift 2 ;;
    -X) method=$2; shift 2 ;;
    --max-time | --proto | --data-binary) shift 2 ;;
    http://*) url=$1; shift ;;
    *) shift ;;
  esac
done
printf '%s %s\n' "$method" "$url" >> "$CONTROL/s3.calls"
if [ "$MODE" = readiness-failure ] && [ "$method" = PUT ] && [[ $url == */readiness ]]; then exit 28; fi
[ -z "$output" ] || printf ready > "$output"
STANDIN
  cat > "$dir/bin/timeout" <<'STANDIN'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$CONTROL/timeouts"
exec "$REAL_TIMEOUT" "$@"
STANDIN
  cat > "$dir/bin/setsid" <<'STANDIN'
#!/usr/bin/env bash
set -euo pipefail
case "$MODE:$1" in
  launch-browser:bun | launch-sampler:*/dispatch-browser-samples.sh | launch-preparation:*/dispatch-browser-wait-for-store.sh)
    echo "$$" > "$CONTROL/launch.pid"
    : > "$CONTROL/launch.ready"
    exec sleep 300
    ;;
esac
exec "$REAL_SETSID" "$@"
STANDIN
  cat > "$dir/runfiles/declared/bun/bun" <<'STANDIN'
#!/usr/bin/env bash
set -euo pipefail
[ "$1" = x ] && [ "$2" = playwright ] && [ "$3" = test ] || exit 2
printf '%s\n' "$*" > "$CONTROL/browser.args"
printf '%s\n' "$(command -v bun)|$(command -v psql)|$PGBIN" > "$CONTROL/browser.tools"
printf '%s\n' "$PWD|$PWTEST_CACHE_DIR" > "$CONTROL/browser.checkout"
printf '%s\n' "${GITHUB_RUN_ID-unset}|${GITHUB_RUN_ATTEMPT-unset}|${GITHUB_JOB-unset}|${RUNNER_NAME-unset}|${GITHUB_SHA-unset}|${OTHER-unset}" \
  > "$CONTROL/browser.identity"
printf '%s\n' "${DISPATCH_E2E_FILE_STORE_BUCKET-unset}" > "$CONTROL/bucket"
printf '%s\n' "${DISPATCH_E2E_FILE_STORE_STACK_BUCKETS-unset}" > "$CONTROL/stack-buckets"
printf '%s\n' "${DISPATCH_E2E_WEB_DIST-unset}" > "$CONTROL/web-dist"
printf '%s\n' "${DISPATCH_E2E_STUB_PORT-unset}" > "$CONTROL/stub-port"
printf '%s\n' "${DISPATCH_E2E_GROUP_BROKER-unset}" > "$CONTROL/group-broker"
printf '%s\n' "$@" > "$CONTROL/browser.argv"
echo "$$" > "$CONTROL/browser.pid"
mkdir -p "$PLAYWRIGHT_BLOB_OUTPUT_DIR" "$RUNNER_TEMP/test-results" \
  "$RUNNER_TEMP/dispatch-e2e-run-fixture/worker-0/log"
echo blob > "$PLAYWRIGHT_BLOB_OUTPUT_DIR/$PLAYWRIGHT_BLOB_OUTPUT_NAME"
# The row lists carry the leg's name, as e2e/shard-reporter.ts names them.
if [ "$MODE" = no-tests ]; then
  : > "$DISPATCH_E2E_LEG_ROWS_DIR/$DISPATCH_E2E_LEG_NAME.selection.jsonl"
  : > "$DISPATCH_E2E_LEG_ROWS_DIR/$DISPATCH_E2E_LEG_NAME.ran.jsonl"
else
  printf '%s\n' '["stub","first.stub.e2e.ts","row"]' '["chromium","first.e2e.ts","row"]' > "$DISPATCH_E2E_LEG_ROWS_DIR/$DISPATCH_E2E_LEG_NAME.selection.jsonl"
  cp "$DISPATCH_E2E_LEG_ROWS_DIR/$DISPATCH_E2E_LEG_NAME.selection.jsonl" "$DISPATCH_E2E_LEG_ROWS_DIR/$DISPATCH_E2E_LEG_NAME.ran.jsonl"
fi
echo trace > "$RUNNER_TEMP/test-results/trace.zip"
echo 'worker diagnostic' > "$RUNNER_TEMP/dispatch-e2e-run-fixture/worker-0/log/dispatch.log"
[ "$MODE" = no-tests ] || echo 'Running 4 tests using 4 workers'
case "$MODE" in
  growth | failed-growth | group-signal-growth) echo 'volume grow &{unexpected}' >> "$RUNNER_TEMP/weed.log" ;;
  # A collection outside the list, which only the final check's list of the collections names.
  collection-growth) echo elsewhere >> "$CONTROL/collections" ;;
  store-dies) kill -TERM "$(cat "$CONTROL/store.pid")"; while kill -0 "$(cat "$CONTROL/store.pid")" 2>/dev/null; do sleep 0.1; done ;;
esac
case "$MODE" in
  signal-browser | launch-sampler | store-delayed-signal | store-stubborn-signal | group-signal*)
    sleep 300 & child=$!
    echo "$child" > "$CONTROL/browser-child.pid"
    trap 'kill "$child" 2>/dev/null || true; wait "$child" 2>/dev/null || true; echo browser-interrupted; exit 130' INT
    : > "$CONTROL/browser.ready"
    wait "$child"
    ;;
esac
case "$MODE" in
  sampler-stubborn | sampler-stubborn-failure)
    while [ ! -f "$CONTROL/sampler.pid" ]; do sleep 0.01; done
    ;;
esac
case "$MODE" in
  suite-failure | failed-growth | sampler-stubborn-failure | store-delayed-failure | store-stubborn-failure) exit 42 ;;
esac
STANDIN
  # The target's own `wait`, `sleep`, `kill`, `mv`, `source`, `trap` and `exit`, through BASH_ENV,
  # in the target's shells: the wrapper's pid itself, which every script the wrapper execs runs as
  # and which is the target's top level, and the body process that top level starts
  # (DISPATCH_BROWSER_SHARD_BODY, its parent the wrapper), whose pid it records. Their `&` jobs
  # inherit them, and inside them `$$` is that shell.
  # - As the body starts its readiness wait (`wait -n -p ready_ended`), `wait` records the bound's
  #   pid, before a fast readiness can have the bound stopped, and marks that the body waits.
  # - The bound, `sleep 180` as a `&` job, ends at the test's word in preparation-timeout rather
  #   than after 180 real seconds; the target's owned processes stay real.
  # - The top level's `kill -TERM` of its body marks that it has forwarded a signal.
  # - signal-startup: the `mv` that publishes the store's pid holds the body in a command
  #   substitution whose output is closed, where bash 5.2 drops a SIGINT sent to the shell alone. It
  #   marks the hold once the body sleeps on it (state S in /proc/PID/stat, after the comm
  #   `(bash)`), and lets go once the signal has reached the body: once the top level has forwarded
  #   it, or, in a target with no top level, once the test has sent it.
  # - signal-early: the body waits, before its traps, until a signal ends it, and the top level's
  #   `kill` then reads a line (`eval :`) once the body is gone, as which bash forgets a job a signal
  #   ended (parse.y, notify_and_cleanup).
  # - signal-group, signal-finish: finish's `trap - EXIT`, before it ignores the stop signals, marks
  #   that the cleanup has begun and waits until the test has sent the body a TERM.
  # - signal-exit: the body's last `exit` expands a command substitution that sends the body TERM,
  #   so the TERM is pending as the EXIT trap starts and no command ends between them.
  # - signal-bound-gap: once the store and the sampler have started, a DEBUG trap sends the body
  #   TERM as it reaches `ready_bound=$!`, between the bound's `&` and its pid's variable
  #   (execute_cmd.c runs DEBUG before the command).
  # - comsub-audit: a DEBUG trap logs each command of the body's own shell that holds a command
  #   substitution while its signal traps are set, which is where bash runs a pending trap inside
  #   that substitution's parse (eval.c, parse_command), as `start_of`'s note in the script says.
  cat > "$dir/wrapper-sleep.sh" <<'STANDIN'
seam_wrapper= seam_body=
[ ! -f "$CONTROL/wrapper.pid" ] || read -r seam_wrapper < "$CONTROL/wrapper.pid"
[ -z "${DISPATCH_BROWSER_SHARD_BODY-}" ] || [ "$PPID" != "$seam_wrapper" ] || seam_body=1
if [ -n "$seam_wrapper" ] && { [ "$BASHPID" = "$seam_wrapper" ] || [ -n "$seam_body" ]; }; then
  [ -z "$seam_body" ] || echo "$BASHPID" > "$CONTROL/body.pid"
  wait() {
    if [ "${1-}" = -n ] && [ "${2-}" = -p ] && [ "${3-}" = ready_ended ]; then
      printf '%s\n' "$ready_bound" > "$CONTROL/bound.pid"
      : > "$CONTROL/wrapper.waiting"
    fi
    builtin wait "$@"
  }
  sleep() {
    if [ "$BASHPID" != "$$" ] && [ "$*" = 180 ]; then
      if [ "$MODE" = preparation-timeout ]; then
        until [ -f "$CONTROL/readiness.advance" ]; do command sleep 0.05; done
        printf '%s\n' "$*" > "$CONTROL/readiness.deadline"
        exit 0
      fi
      exec sleep "$@"
    fi
    command sleep "$@"
  }
  kill() {
    builtin kill "$@" || return
    [ "$BASHPID" = "$seam_wrapper" ] && [ "${1-}" = -TERM ] || return 0
    : > "$CONTROL/signal.forwarded"
    if [ "$MODE" = signal-early ]; then
      until [ ! -e "/proc/$2" ]; do command sleep 0.01; done
      eval :
    fi
  }
  mv() {
    command mv "$@" || return
    [ "$MODE" = signal-startup ] && [ ! -e "$CONTROL/startup.held" ] || return 0
    local release=signal.forwarded state=
    [ "$BASHPID" != "$seam_wrapper" ] || release=signal.sent
    : "$(
      exec >&-
      until [ "$state" = S ]; do
        command sleep 0.01
        read -r _ _ state _ < "/proc/$$/stat" || break
      done
      : > "$CONTROL/startup.held"
      until [ -f "$CONTROL/$release" ]; do command sleep 0.01; done
    )"
  }
  source() {
    if [ "$MODE" = signal-early ] && [ -n "$seam_body" ]; then
      : > "$CONTROL/early.held"
      while :; do command sleep 1; done
    fi
    builtin source "$@"
  }
  trap() {
    if [ "$*" = '- EXIT' ]; then
      seam_traps=
      if [ "$MODE" = signal-group ] || [ "$MODE" = signal-finish ]; then
        : > "$CONTROL/finish.held"
        until [ -f "$CONTROL/second.sent" ]; do command sleep 0.01; done
      fi
    elif [ "$#" -ge 2 ] && [ -n "$1" ] && [ "$1" != - ] && [ "${!#}" = TERM ]; then
      seam_traps=1
    fi
    builtin trap "$@"
  }
  exit() {
    [ "$#" -gt 0 ] || set -- "$?"
    if [ "$MODE" = signal-exit ] && [ -n "$seam_body" ] && [ ! -e "$CONTROL/exit.sent" ]; then
      : > "$CONTROL/exit.sent"
      builtin exit "$(builtin kill -TERM "$$"; printf '%s' "$1")"
    fi
    builtin exit "$@"
  }
  if [ -n "$seam_body" ]; then
    case "$MODE" in
      signal-bound-gap)
        seam_gap() {
          [ "$BASH_COMMAND" = 'ready_bound=$!' ] || return 0
          builtin trap - DEBUG
          until [ -f "$CONTROL/store.ready" ] && [ -f "$CONTROL/sampler.pid" ]; do command sleep 0.01; done
          echo "$!" > "$CONTROL/bound.pid"
          builtin kill -TERM "$$"
        }
        builtin trap seam_gap DEBUG
        ;;
      comsub-audit)
        seam_traps=
        seam_audit() {
          [ -n "$seam_traps" ] && [ "$BASHPID" = "$$" ] || return 0
          [ -e "$CONTROL/audit.seen" ] || : > "$CONTROL/audit.seen"
          [[ $BASH_COMMAND =~ \$\([^\(] ]] || return 0
          printf '%s\n' "$BASH_COMMAND" >> "$CONTROL/comsub.log"
        }
        set -T
        builtin trap seam_audit DEBUG
        ;;
    esac
  fi
fi
STANDIN
  chmod +x "$dir/bin/"* "$dir/repo/.github/scripts/"*.sh \
    "$dir/repo/packages/envoy/internal/tests3/one-collection.sh" \
    "$dir/runfiles/_main/bazel/sh/checkout.sh" "$dir/runfiles/_main/bazel/tools/with-tools.sh" \
    "$dir/runfiles/declared/bun/bun" "$dir/runfiles/declared/postgresql/psql"
  echo "$dir"
}

start_suite() {
  local dir=$1 mode=$2 lane=$3
  local legacy_env=()
  [ "$lane" != full ] || legacy_env=(DISPATCH_E2E_LEGACY_WEB_DIST="$dir/legacy")
  # Per-run identity comes from the reader, not Bazel's environment or the tool wrapper.
  (
    cd "$dir/repo/packages/dispatch"
    exec env -u DISPATCH_E2E_LEGACY_WEB_DIST -u GITHUB_RUN_ID -u GITHUB_RUN_ATTEMPT -u GITHUB_JOB \
      -u RUNNER_NAME -u GITHUB_SHA -u OTHER -u LEGION_TOOL_FILES \
      -u LEGION_BUN_CHECKOUT_INSTALL -u LEGION_BUN_CHECKOUT_TOOL --default-signal=INT,QUIT \
      PATH="$dir/bin:$PATH" CONTROL="$dir/control" MODE="$mode" LANE="$lane" \
      TEST_SRCDIR="$dir/runfiles" TEST_TMPDIR="$dir/testtmp" \
      LEGION_TOOL_PATH="declared/bun/bun declared/postgresql/psql" \
      LEGION_TOOL_DIRS=PGBIN PGBIN=declared/postgresql/psql \
      LEGION_WRAPPED_TEST="${4:-_main/bazel/sh/checkout.sh}" DISPATCH_E2E_PG_CONNECTIONS=100 \
      REAL_TIMEOUT="$real_timeout" REAL_SETSID="$real_setsid" \
      RUNNER_TEMP="$dir/temp" GITHUB_WORKSPACE="$dir/repo" TEST_UNDECLARED_OUTPUTS_DIR="$dir/outputs" \
      BASH_ENV="$dir/wrapper-sleep.sh" "${legacy_env[@]}" "$real_timeout" --kill-after=5s 50s \
      bash -c 'echo "$$" > "$CONTROL/wrapper.pid"; exec bash "$TEST_SRCDIR/_main/bazel/tools/with-tools.sh" --in packages/dispatch -- ../../.github/scripts/dispatch-browser-run-identity.sh ../../.github/scripts/dispatch-browser-shard-suite.sh --target 1 "$LANE" real -- e2e/first.e2e.ts'
  ) > "$dir/log" 2>&1 &
  wrapper=$!
}

finish_suite() {
  status=0
  wait "$wrapper" || status=$?
  out=$(cat "$1/log")
}

await_file() {
  local deadline=$((SECONDS + 15))
  until [ -f "$1" ]; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      echo "fixture never reached $1" >&2
      cat "${1%/control/*}/log" >&2
      exit 1
    fi
    sleep 0.05
  done
}

stopped() {
  local file=$1
  [ -f "$file" ] && [ -z "$(proc_start "$(cat "$file")")" ] && echo true || echo false
}

# The lane bucket, the stacks' buckets of a real-stack group of four workers, and the store's
# collections that group prepares and checks: the filer's own, the lane bucket and the stacks'.
bucket=dispatch-e2e-files
stack_buckets=$bucket-worker-0,$bucket-worker-1,$bucket-worker-2,$bucket-worker-3
collections=dispatch-e2e-objects,$bucket,$stack_buckets

for lane in full pull-request; do
  echo "case: $lane owns its store and restores all output from its own runtime"
  dir=$(fixture "$lane")
  printf 'GITHUB_RUN_ID=run-%s\nGITHUB_RUN_ATTEMPT=2\nGITHUB_JOB=shard\nRUNNER_NAME=GitHub Actions 7\nGITHUB_SHA=sha-%s\nOTHER=ignored\n' \
    "$lane" "$lane" > "$dir/temp/run-identity.env"
  start_suite "$dir" success "$lane"
  finish_suite "$dir"
  check 'succeeds' "$(is "$status" 0)"
  check 'activates the declared Bun and PostgreSQL clients before running rows' \
    "$(is "$(cat "$dir/control/browser.tools")" "$dir/runfiles/declared/bun/bun|$dir/runfiles/declared/postgresql/psql|$dir/runfiles/declared/postgresql")"
  check 'runs rows from the checkout with a private Playwright transform cache' \
    "$(is "$(cat "$dir/control/browser.checkout")" "$dir/repo/packages/dispatch|$dir/testtmp/playwright-transform-cache")"
  check 'gives the browser run the identity the job recorded, and no other name' \
    "$(is "$(cat "$dir/control/browser.identity")" "run-$lane|2|shard|GitHub Actions 7|sha-$lane|unset")"
  check 'stops its store' "$(stopped "$dir/control/store.pid")"
  check 'stops its sampler' "$(stopped "$dir/control/sampler.pid")"
  check 'stops its readiness bound' "$(stopped "$dir/control/bound.pid")"
  check 'stops its sampler before its report reads the samples' "$(is "$(cat "$dir/control/report.sampler")" stopped)"
  check 'keeps the store log' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"
  read -r store_pid store_start < "$dir/outputs/dispatch-e2e-record/weed.pid"
  check 'records the owned store PID and start ticks' \
    "$([ "$store_pid" = "$(cat "$dir/control/store.pid")" ] && [[ $store_start =~ ^[0-9]+$ ]] && echo true || echo false)"
  check 'keeps worker diagnostics' "$(is "$(cat "$dir/outputs/dispatch-e2e-record/workers/worker-0/dispatch.log")" 'worker diagnostic')"
  check 'keeps the blob' "$([ -s "$dir/outputs/leg-report/blob-report/report-$lane-shard-1.zip" ] && echo true || echo false)"
  check 'keeps the count' "$(is "$(cat "$dir/outputs/leg-report/rows/$lane-shard-1.txt")" 4)"
  check 'keeps the whole seconds the runner took' \
    "$(grep -qxE '[0-9]+' "$dir/outputs/leg-report/rows/$lane-shard-1.seconds" && echo true || echo false)"
  check 'keeps traces' "$(is "$(cat "$dir/outputs/test-results/trace.zip")" trace)"
  check 'removes only its private runtime' "$([ ! -d "$(cat "$dir/control/runtime")" ] && [ -d "$dir/temp" ] && echo true || echo false)"
  check 'keeps its real preparation receipt' \
    "$(is "$(cat "$dir/outputs/dispatch-e2e-record/file-store-prepared.txt")" "collections=$collections")"
  check 'keeps the actual final check status' \
    "$(is "$(cat "$dir/outputs/dispatch-e2e-record/file-store-check.txt")" "$(printf 'collections=%s\nstep=check\nstatus=0' "$collections")")"
  check 'starts its store with the first collection of the list as the filer'"'"'s own' \
    "$(contains "$(cat "$dir/control/store.args")" '-filer.collection=dispatch-e2e-objects')"
  check 'makes the lane bucket and each stack'"'"'s bucket in preparation' \
    "$(is "$(sed -n 's/^s3\.bucket\.create -name //p' "$dir/control/store.commands" | paste -sd, -)" "${collections#*,}")"
  check 'grows each collection of the list, the filer'"'"'s own first' \
    "$(is "$(paste -sd, "$dir/control/collections")" "$collections")"
  check 'makes no bucket with an S3 request' \
    "$(! grep -qE '^PUT http://127\.0\.0\.1:21007/[^/]+$' "$dir/control/s3.calls" && echo true || echo false)"
  check 'uses the exact lane bucket' "$(is "$(cat "$dir/control/bucket")" "$bucket")"
  check 'hands Playwright the stacks'"'"' buckets, the ones its preparation made' \
    "$(is "$(cat "$dir/control/stack-buckets")" "$stack_buckets")"
  check 'probes that same bucket on its own S3 port' "$(contains "$(cat "$dir/control/s3.calls")" "PUT http://127.0.0.1:21007/$bucket/readiness")"
  check 'bounds the final check' "$(contains "$(cat "$dir/control/timeouts")" '--kill-after=5s 120s')"
  check 'runs four workers over the whole group' "$(contains "$(cat "$dir/control/browser.args")" '--shard=1/1 --workers 4')"
  check 'retains the volume and Raft settings' "$(contains "$(cat "$dir/control/store.args")" '-volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 -master.raftHashicorp -master.raftBootstrap')"
  check 'checks both readiness and completed-suite storage' "$(is "$(grep -c '^collection.list$' "$dir/control/store.commands")" 3)"
  if [ "$lane" = full ]; then
    # The nightly collector (dispatch-browser-shard-outputs.sh) over every file this run wrote,
    # listed from its outputs rather than by name: a new output the collector does not take fails
    # here, not first in a nightly leg.
    collect="$dir/collect"
    mkdir -p "$collect/restored"
    echo //packages/dispatch:e2e_full_shard_1 > "$collect/targets.txt"
    (cd "$dir/outputs" && find . -type f | sed 's#^\./##' | LC_ALL=C sort) > "$collect/files.txt"
    jq -cRn --arg root "$dir/outputs" '[inputs] as $names |
      {id: {testResult: {label: "//packages/dispatch:e2e_full_shard_1", run: 1, shard: 1, attempt: 1}},
       testResult: {status: "PASSED", testActionOutput:
         ($names | map({name: ("test.outputs/" + .), uri: ("file://" + $root + "/" + .)}))}}' \
      < "$collect/files.txt" > "$collect/bep.json"
    set +e
    collected=$(RUNNER_TEMP="$collect/restored" "$script_dir/dispatch-browser-shard-outputs.sh" 1 full "$collect/bep.json" 2>&1)
    collect_status=$?
    set -e
    [ "$collect_status" -eq 0 ] || printf '%s\n' "$collected" >&2
    check "the nightly collector restores this run's outputs, all $(grep -c '^leg-report/' "$collect/files.txt") report files among them" \
      "$(is "$collect_status" 0)"
    check 'which hold the blob, the count, the seconds and both row lists' \
      "$(is "$(grep -c '^leg-report/' "$collect/files.txt")" 5)"
    restored_all=true
    while IFS= read -r file; do
      case "$file" in
        leg-report/*) cmp -s "$dir/outputs/$file" "$collect/restored/$file" || restored_all=false ;;
      esac
    done < "$collect/files.txt"
    check 'and each report file byte for byte' "$restored_all"
  fi
done

# run_target <dir> <mode> <argument>...: the runner in target mode, as a group target runs it;
# NO_RUNNER_TEMP=1 runs it as a ci.yaml leg's Bazel does, with no RUNNER_TEMP in its environment.
run_target() {
  local dir=$1 mode=$2
  local stack_env=() temp_env=(RUNNER_TEMP="$dir/temp")
  [ "$mode" != suite-failure ] || stack_env=(DISPATCH_E2E_PG_CONNECTIONS=100)
  [ "${NO_RUNNER_TEMP:-0}" != 1 ] || temp_env=()
  shift 2
  set +e
  out=$(cd "$dir/repo/packages/dispatch" &&
    env -u DISPATCH_E2E_PG_CONNECTIONS -u DISPATCH_E2E_LEGACY_WEB_DIST -u RUNNER_TEMP \
      PATH="$dir/runfiles/declared/bun:$dir/bin:$PATH" CONTROL="$dir/control" MODE="$mode" \
      TEST_SRCDIR="$dir/runfiles" "${temp_env[@]}" GITHUB_WORKSPACE="$dir/repo" \
      TEST_UNDECLARED_OUTPUTS_DIR="$dir/outputs" PGBIN="$dir/runfiles/declared/postgresql" \
      PWTEST_CACHE_DIR="$dir/testtmp/playwright-transform-cache" "${stack_env[@]}" \
      REAL_TIMEOUT="$real_timeout" REAL_SETSID="$real_setsid" \
      "$dir/repo/.github/scripts/dispatch-browser-shard-suite.sh" "$@" 2>&1)
  status=$?
  set -e
}

echo 'case: stub target runs only the named files without the real stack'
dir=$(fixture target-stub)
mkdir -p "$dir/runfiles/declared/web"
run_target "$dir" success --target 101 pull-request stub --web-dist declared/web -- \
  e2e/first.stub.e2e.ts 'e2e/second stub.e2e.ts'
check 'succeeds without Postgres or binaries' "$(is "$status" 0)"
check 'resolves the declared web build' "$(is "$(cat "$dir/control/web-dist")" "$dir/runfiles/declared/web")"
check 'does not start a file store' "$([ ! -e "$dir/control/store.pid" ] && echo true || echo false)"
check 'passes the allocated stub port to Playwright' "$(is "$(cat "$dir/control/stub-port")" 21009)"
check 'names the stub projects and no real project' \
  "$([ "$(grep -c '^--project=stub' "$dir/control/browser.argv")" = 3 ] &&
    ! grep -q '^--project=chromium$' "$dir/control/browser.argv" && echo true || echo false)"
check 'passes both file filters as anchored literal paths' \
  "$(grep -Fqx '(^|/)e2e/first\.stub\.e2e\.ts$' "$dir/control/browser.argv" &&
    grep -Fqx '(^|/)e2e/second stub\.e2e\.ts$' "$dir/control/browser.argv" && echo true || echo false)"
check 'keeps this target blob and its row lists' \
  "$([ -s "$dir/outputs/leg-report/blob-report/report-pull-request-shard-101.zip" ] &&
    [ -s "$dir/outputs/leg-report/rows/pull-request-shard-101.selection.jsonl" ] &&
    [ -s "$dir/outputs/leg-report/rows/pull-request-shard-101.ran.jsonl" ] && echo true || echo false)"

echo 'case: full stub needs no historical build, database, or file store'
dir=$(fixture target-full-stub)
mkdir -p "$dir/runfiles/declared/web"
run_target "$dir" success --target 102 full stub --web-dist declared/web -- e2e/first.stub.e2e.ts
check 'succeeds without real-stack inputs' "$(is "$status" 0)"
check 'starts no store' "$([ ! -e "$dir/control/store.pid" ] && echo true || echo false)"
check 'does not permit an empty full selection' \
  "$(! grep -qx -- '--pass-with-no-tests' "$dir/control/browser.argv" && echo true || echo false)"

echo 'case: a full group refuses a file with no selected row even if another matched'
dir=$(fixture target-full-unmatched)
mkdir -p "$dir/runfiles/declared/web"
run_target "$dir" success --target 103 full stub --web-dist declared/web -- \
  e2e/first.stub.e2e.ts 'e2e/second stub.e2e.ts'
check 'names the unmatched file' "$([ "$status" -ne 0 ] && [[ "$out" == *'second stub.e2e.ts selected no full-lane rows'* ]] && echo true || echo false)"

echo 'case: real target reports a browser failure and keeps its blob'
dir=$(fixture target-failure)
run_target "$dir" suite-failure --target 5 pull-request real -- e2e/first.e2e.ts
check 'returns the browser failure' "$(is "$status" 42)"
check 'retains the failing target blob' "$([ -s "$dir/outputs/leg-report/blob-report/report-pull-request-shard-5.zip" ] && echo true || echo false)"
check 'selects real projects without stub projects' \
  "$(grep -q '^--project=chromium$' "$dir/control/browser.argv" &&
    ! grep -q '^--project=stub' "$dir/control/browser.argv" && echo true || echo false)"
check 'runs the file store on the allocated ports' \
  "$(contains "$(cat "$dir/control/store.args")" '-master.port=21001')"
check 'real PR applies the anchored @pr filter' \
  "$(grep -Fqx -- '--grep=(^|\s)@pr(\s|$)' "$dir/control/browser.argv" && echo true || echo false)"
check 'an unrelated group does not start the real broker' "$(is "$(cat "$dir/control/group-broker")" 0)"

echo 'case: a group containing the broker spec requests its broker'
dir=$(fixture target-broker)
run_target "$dir" suite-failure --target 6 pull-request real -- e2e/broker-approval.e2e.ts
check 'requests the real broker from its declared spec' "$(is "$(cat "$dir/control/group-broker")" 1)"

echo 'case: a full target with no selected rows fails despite Playwright sharding'
dir=$(fixture target-full-no-tests)
mkdir -p "$dir/runfiles/declared/web"
run_target "$dir" no-tests --target 104 full stub --web-dist declared/web -- e2e/first.stub.e2e.ts
check 'rejects an empty full selection' "$([ "$status" -ne 0 ] && [[ "$out" == *'selected no rows'* ]] && echo true || echo false)"

echo 'case: a PR target with no selected rows records an explicit zero'
dir=$(fixture target-no-tests)
mkdir -p "$dir/runfiles/declared/web"
run_target "$dir" no-tests --target 105 pull-request stub --web-dist declared/web -- e2e/first.stub.e2e.ts
check 'allows an empty PR selection' "$(is "$status" 0)"
check 'records zero with empty row lists' \
  "$([ "$(cat "$dir/outputs/leg-report/rows/pull-request-shard-105.txt")" = 0 ] &&
    [ -f "$dir/outputs/leg-report/rows/pull-request-shard-105.selection.jsonl" ] &&
    [ ! -s "$dir/outputs/leg-report/rows/pull-request-shard-105.ran.jsonl" ] && echo true || echo false)"
check 'passes no-tests allowance only in the PR target' \
  "$(grep -qx -- '--pass-with-no-tests' "$dir/control/browser.argv" && echo true || echo false)"

echo 'case: a whole group is one shard of one'
dir=$(fixture target-whole)
mkdir -p "$dir/runfiles/declared/web"
run_target "$dir" success --target 101 pull-request stub --web-dist declared/web -- e2e/first.stub.e2e.ts
check 'passes --shard=1/1 and no other shard' \
  "$([ "$(grep -c '^--shard=' "$dir/control/browser.argv")" = 1 ] && grep -qx -- '--shard=1/1' "$dir/control/browser.argv" && echo true || echo false)"

echo 'case: a split group runs its part and names its report by its group number'
dir=$(fixture target-split)
mkdir -p "$dir/runfiles/declared/web"
run_target "$dir" success --target 302 pull-request stub --web-dist declared/web --split 2/3 -- e2e/first.stub.e2e.ts
check 'succeeds' "$(is "$status" 0)"
check 'runs its part of the group' \
  "$([ "$(grep -c '^--shard=' "$dir/control/browser.argv")" = 1 ] && grep -qx -- '--shard=2/3' "$dir/control/browser.argv" && echo true || echo false)"
check 'names its report and lists for its group number' \
  "$([ -s "$dir/outputs/leg-report/blob-report/report-pull-request-shard-302.zip" ] &&
    [ -s "$dir/outputs/leg-report/rows/pull-request-shard-302.ran.jsonl" ] && echo true || echo false)"

echo 'case: a split beyond its count, or a group named other than by number, is refused'
dir=$(fixture target-bad-split)
mkdir -p "$dir/runfiles/declared/web"
run_target "$dir" success --target 302 pull-request stub --web-dist declared/web --split 4/3 -- e2e/first.stub.e2e.ts
check 'refuses split 4/3' "$([ "$status" -ne 0 ] && [ ! -e "$dir/control/browser.pid" ] && echo true || echo false)"
dir=$(fixture target-named)
mkdir -p "$dir/runfiles/declared/web"
run_target "$dir" success --target stub-a pull-request stub --web-dist declared/web -- e2e/first.stub.e2e.ts
check 'refuses a group name' "$([ "$status" -ne 0 ] && [ ! -e "$dir/control/browser.pid" ] && echo true || echo false)"

echo 'case: in a ci.yaml leg, with no RUNNER_TEMP, the outputs carry the lane, as ci-ok reads them'
dir=$(fixture target-ci-leg)
mkdir -p "$dir/runfiles/declared/web"
NO_RUNNER_TEMP=1 run_target "$dir" success --target 21 pull-request stub --web-dist declared/web -- e2e/first.stub.e2e.ts
check 'succeeds' "$(is "$status" 0)"
check 'writes the blob, count and lists the reader owes, at the top of its outputs' \
  "$([ -s "$dir/outputs/blob-report/report-pull-request-shard-21.zip" ] &&
    [ "$(cat "$dir/outputs/rows/pull-request-shard-21.txt")" = 4 ] &&
    [ -s "$dir/outputs/rows/pull-request-shard-21.selection.jsonl" ] &&
    [ -s "$dir/outputs/rows/pull-request-shard-21.ran.jsonl" ] && echo true || echo false)"

echo 'case: missing stub web runfile fails before starting a browser'
dir=$(fixture target-missing-web)
run_target "$dir" success --target stub-b full stub --web-dist declared/missing -- e2e/first.stub.e2e.ts
check 'reports missing runfile' "$([ "$status" -ne 0 ] && [[ "$out" == *'declared/missing'* ]] && echo true || echo false)"
check 'starts no browser' "$([ ! -e "$dir/control/browser.pid" ] && echo true || echo false)"

echo 'case: target mode refuses the removed lane before starting a browser'
dir=$(fixture target-removed-lane)
mkdir -p "$dir/runfiles/declared/web"
run_target "$dir" success --target removed references stub --web-dist declared/web -- e2e/first.stub.e2e.ts
check 'rejects the removed lane' "$([ "$status" -ne 0 ] && [[ "$out" == *'pull-request|full'* ]] && echo true || echo false)"
check 'starts no browser or store' "$([ ! -e "$dir/control/browser.pid" ] && [ ! -e "$dir/control/store.pid" ] && echo true || echo false)"

echo 'case: a missing wrapped executable fails before starting the store or rows'
dir=$(fixture missing-wrapped-test)
start_suite "$dir" success pull-request _main/missing-test
finish_suite "$dir"
check 'returns the missing-runfile status' "$(is "$status" 2)"
check 'names the missing wrapped executable' "$(contains "$out" 'no runfile _main/missing-test')"
check 'starts no store' "$([ ! -e "$dir/control/store.pid" ] && echo true || echo false)"
check 'runs no rows' "$([ ! -e "$dir/control/browser.args" ] && echo true || echo false)"

if [ "${1:-}" = --tools-wrapper-only ]; then
  summary 'dispatch-browser shard tool activation and wrapped execution'
  exit 0
fi

for mode in suite-failure growth failed-growth collection-growth prepare-failure collection-failure readiness-failure dead-store outside-store store-dies; do
  echo "case: $mode fails without losing the original status or diagnostic log"
  dir=$(fixture "$mode")
  start_suite "$dir" "$mode" full
  finish_suite "$dir"
  expected=1
  case "$mode" in suite-failure | failed-growth) expected=42 ;; esac
  check 'returns the expected failure' "$(is "$status" "$expected")"
  [ "$mode" != suite-failure ] || check 'runs the browser with no identity where the job recorded none' \
    "$(is "$(cat "$dir/control/browser.identity")" 'unset|unset|unset|unset|unset|unset')"
  check 'stops its owned store' "$(stopped "$dir/control/store.pid")"
  check 'stops its sampler' "$(stopped "$dir/control/sampler.pid")"
  check 'stops its readiness bound' "$(stopped "$dir/control/bound.pid")"
  check 'keeps the diagnostic log after failure' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"
  case "$mode" in
    growth | failed-growth)
      check 'the real no-growth check refuses injected growth' "$(contains "$out" 'a write grew the store')"
      check 'records the actual failed check status' \
        "$(contains "$(cat "$dir/outputs/dispatch-e2e-record/file-store-check.txt")" '^status=1$')"
      ;;
    collection-growth)
      check 'the real check refuses a collection outside the list' \
        "$(contains "$out" 'the store holds a collection outside dispatch-e2e-objects,dispatch-e2e-files,')"
      check 'records the actual failed check status' \
        "$(contains "$(cat "$dir/outputs/dispatch-e2e-record/file-store-check.txt")" '^status=1$')"
      ;;
    prepare-failure)
      check 'the real preparation names the bucket it did not make' \
        "$(contains "$out" 'the filer lists no bucket dispatch-e2e-files, so s3.bucket.create did not make it')"
      check 'runs no final check over a store it did not prepare' \
        "$([ ! -e "$dir/outputs/dispatch-e2e-record/file-store-check.txt" ] && echo true || echo false)"
      ;;
    collection-failure)
      check 'the real preparation refuses a collection outside the list before any write' \
        "$(contains "$out" 'before the first write the store does not hold dispatch-e2e-objects,')"
      check 'writes no readiness object' "$(! grep -q readiness "$dir/control/s3.calls" && echo true || echo false)"
      ;;
    readiness-failure) check 'names the unanswered readiness request' "$(contains "$out" 'did not answer within 15 s')" ;;
    dead-store) check 'refuses an unrelated responding endpoint' "$(contains "$out" 'stopped before readiness')" ;;
    outside-store)
      check 'refuses a port its own store did not bind' "$(contains "$out" 'stopped before readiness')"
      check 'sends no request to the store that answers on the port' "$([ ! -s "$dir/control/s3.calls" ] && echo true || echo false)"
      check 'prepares no store it does not own' "$([ ! -e "$dir/control/store.commands" ] && echo true || echo false)"
      ;;
    store-dies) check 'refuses a store that died during the suite' "$(contains "$out" 'file store stopped during the browser run')" ;;
  esac
done

# A list without the lane bucket, and one that names it only first, as the filer's own collection,
# of which prepare makes no bucket. The store's log already holds the line readiness waits for, so
# a readiness that took either list would go on to its requests at once.
for listed in "dispatch-e2e-objects,$stack_buckets" "$bucket,dispatch-e2e-objects"; do
  echo "case: readiness refuses the collections $listed, which name no lane bucket, before any request"
  dir=$(fixture "unlisted-${listed%%,*}")
  echo 'I0000 Start Seaweed S3 API Server 30GB 3.97 at http port 21007' > "$dir/temp/weed.log"
  set +e
  out=$(cd "$dir/repo" &&
    env PATH="$dir/bin:$PATH" CONTROL="$dir/control" MODE=success REAL_TIMEOUT="$real_timeout" \
      RUNNER_TEMP="$dir/temp" GITHUB_WORKSPACE="$dir/repo" \
      DISPATCH_E2E_FILE_STORE_ENDPOINT=http://127.0.0.1:21007 DISPATCH_E2E_FILE_STORE_BUCKET="$bucket" \
      .github/scripts/dispatch-browser-wait-for-store.sh "$$" "$listed" 2>&1)
  status=$?
  set -e
  check 'refuses the list' "$(is "$status" 1)"
  check 'names the list and the lane bucket' \
    "$(contains "$out" "^::error::the store's collections $listed name no bucket $bucket,")"
  check 'sends the store no request' \
    "$([ ! -e "$dir/control/s3.calls" ] && [ ! -e "$dir/control/master.calls" ] &&
      [ ! -e "$dir/control/store.commands" ] && echo true || echo false)"
done

echo 'case: the 180 s readiness deadline stops preparation and its nested timeout group'
dir=$(fixture readiness-deadline)
start_suite "$dir" preparation-timeout full
await_file "$dir/control/readiness.ready"
await_file "$dir/control/sampler.pid"
check 'reaches real in-flight preparation' "$(is "$(stopped "$dir/control/preparation.pid")" false)"
check 'starts the real nested timeout descendant' "$(is "$(stopped "$dir/control/nested.pid")" false)"
check 'the nested timeout leads its own process group' \
  "$(is "$(proc_group "$(cat "$dir/control/nested.pid")")" "$(cat "$dir/control/nested.pid")")"
: > "$dir/control/readiness.advance"
finish_suite "$dir"
check 'ends readiness at its own 180 s bound' "$(is "$(cat "$dir/control/readiness.deadline")" 180)"
check 'returns the readiness deadline status without the watchdog' "$(is "$status" 124)"
check 'names the readiness deadline' "$(contains "$out" '124 is the 180 s bound')"
check 'stops in-flight preparation at the deadline' "$(stopped "$dir/control/preparation.pid")"
check 'stops the nested timeout descendant at the deadline' "$(stopped "$dir/control/nested.pid")"
check 'stops its owned store at the deadline' "$(stopped "$dir/control/store.pid")"
check 'stops its sampler at the deadline' "$(stopped "$dir/control/sampler.pid")"
check 'keeps preparation diagnostics after the deadline' \
  "$(contains "$(cat "$dir/outputs/dispatch-e2e-record/weed.log")" 'preparation diagnostic')"
check 'keeps sampler diagnostics after the deadline' \
  "$([ -s "$dir/outputs/dispatch-e2e-record/memory-samples.txt" ] && [ -s "$dir/outputs/dispatch-e2e-record/cpu-samples.txt" ] && echo true || echo false)"

for phase in browser preparation; do
  for signal in TERM HUP INT; do
    echo "case: $signal during $phase stops only this execution and keeps diagnostics"
    dir=$(fixture "$phase-$signal")
    start_suite "$dir" "signal-$phase" full
    await_file "$dir/control/$phase.ready"
    if [ "$phase" = preparation ]; then
      check 'recognizes in-flight preparation as running' "$(is "$(stopped "$dir/control/preparation.pid")" false)"
      # The signal lands once the target's body has entered its readiness wait (wrapper-sleep.sh).
      await_file "$dir/control/wrapper.waiting"
    fi
    kill -"$signal" "$(cat "$dir/control/wrapper.pid")"
    : > "$dir/control/signal.sent"
    finish_suite "$dir"
    case "$signal" in TERM) expected=143 ;; HUP) expected=129 ;; INT) expected=130 ;; esac
    check 'keeps the signal status' "$(is "$status" "$expected")"
    check 'stops its store' "$(stopped "$dir/control/store.pid")"
    check 'stops its sampler' "$(stopped "$dir/control/sampler.pid")"
    check 'stops its readiness bound' "$(stopped "$dir/control/bound.pid")"
    if [ "$phase" = browser ]; then
      check 'stops the browser descendant' "$(stopped "$dir/control/browser-child.pid")"
      check 'allows graceful browser teardown' "$(contains "$out" browser-interrupted)"
    else
      check 'stops in-flight preparation' "$(stopped "$dir/control/preparation.pid")"
      check 'stops the nested timeout descendant' "$(stopped "$dir/control/nested.pid")"
    fi
    check 'keeps signal diagnostics in test outputs' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"
  done
done

echo 'case: a group TERM, and a second TERM as cleanup starts, stop the target once, keeping diagnostics'
dir=$(fixture preparation-group-TERM)
start_suite "$dir" signal-group full
await_file "$dir/control/preparation.ready"
await_file "$dir/control/wrapper.waiting"
await_file "$dir/control/body.pid"
# As a TERM to the wrapper's process group would, the body, the bound and the store get it at once
# besides the top level. The group itself is not signalled: the outer watchdog leads it, and a TERM
# to the watchdog arms its kill 5 s on. The body's cleanup then waits at its start
# (wrapper-sleep.sh) until a second TERM has reached it, which it must ignore.
kill -TERM "$(cat "$dir/control/wrapper.pid")" "$(cat "$dir/control/body.pid")" \
  "$(cat "$dir/control/bound.pid")" "$(cat "$dir/control/store.pid")"
await_file "$dir/control/finish.held"
# A body that a second TERM has already ended is gone; its checks below then fail.
kill -TERM "$(cat "$dir/control/body.pid")" 2>/dev/null || :
: > "$dir/control/second.sent"
: > "$dir/control/signal.sent"
finish_suite "$dir"
check 'keeps the signal status without the watchdog' "$(is "$status" 143)"
check 'stops in-flight preparation' "$(stopped "$dir/control/preparation.pid")"
check 'stops the nested timeout descendant' "$(stopped "$dir/control/nested.pid")"
check 'stops its sampler after the second TERM' "$(stopped "$dir/control/sampler.pid")"
check 'stops its readiness bound' "$(stopped "$dir/control/bound.pid")"
check 'stops its owned store' "$(stopped "$dir/control/store.pid")"
check 'keeps its record after the second TERM' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"

for mode in group-signal group-signal-growth; do
  echo "case: $mode: a TERM to the whole group as rows run, as at Bazel's timeout, reads the store's log alone"
  dir=$(fixture "$mode")
  start_suite "$dir" "$mode" full
  await_file "$dir/control/browser.ready"
  await_file "$dir/control/body.pid"
  master_calls=$(wc -l < "$dir/control/master.calls")
  # As a TERM to the wrapper's process group would (see the group TERM case above): the top level,
  # the body and the store get it at once. The browser runs in a session of its own, which the
  # group's signal does not reach; the body's cleanup stops it.
  kill -TERM "$(cat "$dir/control/wrapper.pid")" "$(cat "$dir/control/body.pid")" \
    "$(cat "$dir/control/store.pid")"
  finish_suite "$dir"
  check 'keeps the signal status' "$(is "$status" 143)"
  check 'the store took the signal and left its master with no volume server' \
    "$([ -e "$dir/control/store.deregistered" ] && echo true || echo false)"
  check 'asks the signalled store nothing' "$(is "$(wc -l < "$dir/control/master.calls")" "$master_calls")"
  check 'says the check reads the log alone' "$(contains "$out" "reads the store's log alone")"
  check 'names no stopped store and no missing volume server' \
    "$([[ $out != *'the master lists no volume server'* && $out != *'file store stopped during'* ]] && echo true || echo false)"
  if [ "$mode" = group-signal ]; then
    check 'records the log check that passed' \
      "$(is "$(cat "$dir/outputs/dispatch-e2e-record/file-store-check.txt")" "$(printf 'collections=%s\nstep=check-log\nstatus=0' "$collections")")"
  else
    check 'still refuses a growth the log holds' "$(contains "$out" 'a write grew the store')"
    check 'records the log check that failed' \
      "$(is "$(cat "$dir/outputs/dispatch-e2e-record/file-store-check.txt")" "$(printf 'collections=%s\nstep=check-log\nstatus=1' "$collections")")"
  fi
  check 'stops its owned store' "$(stopped "$dir/control/store.pid")"
  check 'keeps store diagnostics' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"
done

echo 'case: TERM to the body as its cleanup starts leaves that cleanup to run to its end'
dir=$(fixture finish-TERM)
start_suite "$dir" signal-finish pull-request
await_file "$dir/control/finish.held"
# The rows have ended and the body's cleanup waits at its start, before it ignores the stop
# signals (wrapper-sleep.sh). A TERM there must change nothing.
kill -TERM "$(cat "$dir/control/body.pid")" 2>/dev/null || :
: > "$dir/control/second.sent"
finish_suite "$dir"
check 'keeps the suite status' "$(is "$status" 0)"
check 'stops its owned store' "$(stopped "$dir/control/store.pid")"
check 'keeps its record' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"

echo 'case: TERM pending as the body'"'"'s EXIT trap starts runs the cleanup once'
dir=$(fixture exit-TERM)
# The body's last `exit` sends the body TERM from the substitution it expands (wrapper-sleep.sh),
# so bash runs the TERM trap as it parses the EXIT trap, before that trap's first command.
start_suite "$dir" signal-exit pull-request
finish_suite "$dir"
check 'sends the TERM from the body'"'"'s last exit' "$([ -e "$dir/control/exit.sent" ] && echo true || echo false)"
check 'keeps the signal status' "$(is "$status" 143)"
check 'stops its owned store' "$(stopped "$dir/control/store.pid")"
check 'keeps its record' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"

echo 'case: INT while the target waits for a short command at start-up stops it, keeping diagnostics'
dir=$(fixture startup-INT)
start_suite "$dir" signal-startup full
await_file "$dir/control/startup.held"
await_file "$dir/control/store.ready"
await_file "$dir/control/sampler.pid"
# The target's shell waits for a command substitution as it publishes the store's pid
# (wrapper-sleep.sh), a window where bash 5.2 drops a SIGINT sent to that shell alone.
kill -INT "$(cat "$dir/control/wrapper.pid")"
: > "$dir/control/signal.sent"
finish_suite "$dir"
check 'keeps the signal status without the watchdog' "$(is "$status" 130)"
check 'starts no readiness after the signal' \
  "$([ ! -e "$dir/control/s3.calls" ] && [ ! -e "$dir/control/store.commands" ] && echo true || echo false)"
check 'stops its store' "$(stopped "$dir/control/store.pid")"
check 'stops its sampler' "$(stopped "$dir/control/sampler.pid")"
check 'keeps signal diagnostics in test outputs' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"

echo 'case: the body expands no command substitution while its signal traps are set'
dir=$(fixture comsub-audit)
start_suite "$dir" comsub-audit pull-request
finish_suite "$dir"
check 'succeeds' "$(is "$status" 0)"
# bash runs a trap pending as it parses a command substitution's text, where the trap's own text
# can fail to parse and its signal is lost; the log names each such command (wrapper-sleep.sh).
check 'watches the body while its traps are set' "$([ -e "$dir/control/audit.seen" ] && echo true || echo false)"
check 'expands none from its traps to its cleanup' \
  "$([ ! -e "$dir/control/comsub.log" ] && echo true || { cat "$dir/control/comsub.log" >&2; echo false; })"

echo 'case: TERM between the bound'"'"'s launch and its pid'"'"'s variable leaves no bound running'
dir=$(fixture bound-gap)
start_suite "$dir" signal-bound-gap full
finish_suite "$dir"
check 'keeps the signal status without the watchdog' "$(is "$status" 143)"
check 'stops the bound it launched' "$(stopped "$dir/control/bound.pid")"
check 'stops its owned store' "$(stopped "$dir/control/store.pid")"
check 'stops its sampler' "$(stopped "$dir/control/sampler.pid")"

echo 'case: TERM to a body that has set no trap yet ends the target with that status'
dir=$(fixture early-TERM)
start_suite "$dir" signal-early full
await_file "$dir/control/early.held"
# The body is killed by the TERM; the top level then reads a line, as which bash forgets that body,
# and its wait names no pid (wrapper-sleep.sh). It must stop waiting, not wait for the watchdog.
kill -TERM "$(cat "$dir/control/wrapper.pid")"
finish_suite "$dir"
check 'keeps the signal status without the watchdog' "$(is "$status" 143)"
check 'starts no store' "$([ ! -e "$dir/control/store.pid" ] && echo true || echo false)"

echo 'case: the cleanup signals and reaps only a child of the shell that runs it'
dir=$(fixture end-child)
# end_child, as the script defines it, against a process this shell did not start (its parent left)
# and against a child of its own: a pid bash lost or the kernel gave to another is the first kind.
bash -c '
  eval "$(sed -n "/^end_child() {/,/^}/p" "$1/repo/.github/scripts/dispatch-browser-shard-suite.sh")"
  (sleep 300 & echo "$!" > "$1/control/stranger.pid")
  sleep 300 & echo "$!" > "$1/control/child.pid"
  end_child TERM "$(cat "$1/control/stranger.pid")"; echo "stranger: $?"
  end_child TERM "$(cat "$1/control/child.pid")"; echo "child: $?"
' _ "$dir" > "$dir/log" 2>&1
out=$(cat "$dir/log")
check 'leaves running a process it did not start' "$(is "$(stopped "$dir/control/stranger.pid")" false)"
check 'returns at once for it' "$(contains "$out" '^stranger: 0$')"
check 'stops its own child' "$(stopped "$dir/control/child.pid")"
check 'and reaps it, returning its status' "$(contains "$out" '^child: 143$')"

# These stand-ins stop before the browser, readiness or sampler establishes its session.
# The outer watchdog makes a missed direct child finite.
for phase in browser preparation sampler; do
  echo "case: TERM at the $phase launch boundary stops the owned direct child"
  dir=$(fixture "launch-$phase")
  start_suite "$dir" "launch-$phase" full
  await_file "$dir/control/launch.ready"
  await_file "$dir/control/store.ready"
  [ "$phase" != sampler ] || await_file "$dir/control/browser.ready"
  [ "$phase" = sampler ] || await_file "$dir/control/sampler.pid"
  # The body has started the bound once it waits for readiness.
  [ "$phase" != preparation ] || await_file "$dir/control/wrapper.waiting"
  check 'has not established its owned group' \
    "$(! kill -0 -- "-$(cat "$dir/control/launch.pid")" 2>/dev/null && echo true || echo false)"
  kill -TERM "$(cat "$dir/control/wrapper.pid")"
  finish_suite "$dir"
  check 'keeps the signal status without the watchdog' "$(is "$status" 143)"
  check 'stops the pre-group direct child' "$(stopped "$dir/control/launch.pid")"
  check 'stops its owned store' "$(stopped "$dir/control/store.pid")"
  check 'stops its readiness bound' "$(stopped "$dir/control/bound.pid")"
  if [ "$phase" != sampler ]; then
    check 'stops its sampler' "$(stopped "$dir/control/sampler.pid")"
  else
    check 'allows graceful browser teardown' "$(contains "$out" browser-interrupted)"
    check 'stops the browser descendant' "$(stopped "$dir/control/browser-child.pid")"
  fi
  check 'keeps launch-boundary diagnostics' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"
done

for mode in sampler-stubborn sampler-stubborn-failure; do
  echo "case: $mode bounds sampler cleanup without changing the suite status"
  dir=$(fixture "$mode")
  start_suite "$dir" "$mode" full
  finish_suite "$dir"
  expected=0
  [ "$mode" != sampler-stubborn-failure ] || expected=42
  check 'keeps the original suite status' "$(is "$status" "$expected")"
  check 'kills the sampler that ignores TERM' "$(stopped "$dir/control/sampler.pid")"
  check 'names the bounded cleanup' "$(contains "$out" 'sampler did not stop within 5 s')"
  check 'stops its owned store' "$(stopped "$dir/control/store.pid")"
  check 'keeps cleanup diagnostics' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"
done

for mode in store-delayed store-delayed-failure store-delayed-signal store-stubborn store-stubborn-failure store-stubborn-signal; do
  echo "case: $mode is stopped at once, with no graceful stop to wait for"
  dir=$(fixture "$mode")
  start_suite "$dir" "$mode" full
  case "$mode" in
    *-signal)
      await_file "$dir/control/browser.ready"
      kill -TERM "$(cat "$dir/control/wrapper.pid")"
      ;;
  esac
  finish_suite "$dir"
  expected=0
  case "$mode" in
    *-failure) expected=42 ;;
    *-signal) expected=143 ;;
  esac
  check 'keeps the suite or signal status, which the store'"'"'s stop never changes' "$(is "$status" "$expected")"
  check 'stops its owned store' "$(stopped "$dir/control/store.pid")"
  check 'asks the store for no graceful stop' "$([ ! -e "$dir/control/store.stopping" ] && echo true || echo false)"
  check 'keeps the final no-growth check result' \
    "$(contains "$(cat "$dir/outputs/dispatch-e2e-record/file-store-check.txt")" '^status=0$')"
  check 'keeps store diagnostics' "$([ -s "$dir/outputs/dispatch-e2e-record/weed.log" ] && echo true || echo false)"
  check 'removes the cleaned runtime' "$([ ! -d "$(cat "$dir/control/runtime")" ] && echo true || echo false)"
done

summary 'dispatch-browser-shard-suite.sh lifecycle and readiness'
