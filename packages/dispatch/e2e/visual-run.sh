#!/bin/sh
# The one command of the visual review layer, run by CI and by a person alike, from
# packages/dispatch:
#
#   e2e/visual-run.sh                      # compare every baseline
#   e2e/visual-run.sh --update-snapshots   # take them again
#
# Every argument it is given is passed on to Playwright, so the update path is the same command
# with one more flag: a baseline a person takes and a baseline CI compares come out of the same
# run of the same binaries in the same image, which is the whole point of the layer.
#
# A baseline comes from this command alone. A machine with no container, an issue pod among
# them, takes one from the full lane's run in CI instead:
#
#   1. gh run download <failed full-lane run id> --repo <owner>/<repo> \
#        --name dispatch-browser-visual-<attempt>
#   2. A failed row's -actual.png is under the results directory this script names on a failed
#      run, at the same path inside the download.
#   3. Copy it over e2e/__screenshots__/<project>/<route>-<scheme>.png only if every pixel that
#      moved was meant to and a second run gave the same bytes (else the page is not settled),
#      and say why in the commit message.
#
# ONE SEED, NO WRITES. One seed serves the whole run, so a page that writes state as it draws
# would change what every row after it compares. The review seed writes each read mark a page of
# the shot set writes before any row runs (`seedReviewRoutes`, e2e/review-seed.ts), and every
# other write a row's page tries is stopped and fails that row by name (e2e/visual-guard.ts).
#
# WHY THE SEED RUNS ON THE HOST AND THE SHOTS IN THE CONTAINER. `e2e/psql.ts` spawns the `psql`
# binary, and both `resetDatabase()` (e2e/reset.ts) and the delivery fixtures
# (e2e/delivery-seed.ts) reach it; the pinned Playwright image carries no `psql`. So the stack and
# the seed stay on the host, `e2e/visual-seed.ts` writes the corpus's ids to a JSON file, and the
# container runs the Playwright command alone, reading that file.
#
# WHY THE CONTAINER HAS NO NETWORK. Chromium fails every request that is waiting for a connection
# with `net::ERR_NETWORK_CHANGED` when the network namespace it runs in gains or loses an
# address, and a host that starts and stops docker networks does that all day, so a browser on
# the host's own network fails pages for no fault of theirs. The container therefore runs with
# `--network none`: its namespace holds a loopback device and nothing the host changes. The stack
# below binds the host's 127.0.0.1, and a page has to reach it at 127.0.0.1 too, since only a
# loopback origin is the secure context this application needs (`navigator.locks`,
# `crypto.randomUUID`). So `e2e/visual-relay.ts` bridges the two: on the host it carries a Unix
# socket per harness port to that port, and in the container it listens on 127.0.0.1 at the same
# ports and carries each connection to its socket, through a directory both sides mount.
#
# WHY THE STACK IS STARTED HERE AND NOT BY PLAYWRIGHT. Every other run of this suite starts its
# stacks from Playwright's own `globalSetup` (e2e/global-setup.ts), which builds the server with
# Go and seeds through `psql`. The image below has node and neither, so the run inside it can
# start nothing: this script starts the one stack on the host through `e2e/harness-up.ts`,
# applies the variables that script prints, and the run inside the container reads
# `DISPATCH_E2E_REUSE_SERVERS=1` among them and starts none of its own.
#
# WHY THE REPOSITORY ROOT IS THE MOUNT. The workspace's packages are reached through bun's
# symlinks, and those point at the REPOSITORY ROOT's `node_modules/.bun/...`
# (packages/dispatch/node_modules/@playwright/test is one). A mount of packages/dispatch alone
# would be a directory of dangling links, so the root is mounted at its own absolute path - the
# paths are then the same inside the container and out, which is also what makes a stack trace
# and a baseline's path readable - and the work directory is that root's packages/dispatch.
#
# WHY `node` AND NOT `bun`. The image has node and no bun. Node runs this suite: it resolves
# @playwright/test through the symlinks above, lists the same 1036 tests and reports the same
# 1.64.1 the host does. The one command below is therefore Playwright's own CLI entry point
# under node, not `bunx playwright`.
#
# The image is the pinned CI copy, named once below as a digest, which
# .github/scripts/check-ci-images.sh reads out of this file (its REACH list names it).
set -eu

# CDPATH is emptied for each `cd` so a value in the caller's environment cannot land this
# somewhere else and print that directory's path.
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
package=$(CDPATH='' cd -- "$here/.." && pwd)
root=$(CDPATH='' cd -- "$package/../.." && pwd)
cd "$package"

# A deployed server is out of this script's reach: its browser has no network but the relay to
# the stack below, which is the stack this script seeds.
if [ -n "${PLAYWRIGHT_BASE_URL:-}" ]; then
  echo "e2e/visual-run.sh compares the stack it starts itself, and its browser reaches nothing" \
    "else; unset PLAYWRIGHT_BASE_URL ($PLAYWRIGHT_BASE_URL)." >&2
  exit 2
fi

# Bazel's web directory can be outside the checkout mount. Resolve its runfile link on the host
# and mount the real directory at the same path, so the browser process can read the same dist.
dist_mount=$root
dist_mode=
if [ -n "${DISPATCH_E2E_WEB_DIST:-}" ]; then
  case "$DISPATCH_E2E_WEB_DIST" in
    /*) dist_path=$DISPATCH_E2E_WEB_DIST ;;
    *) dist_path="$root/packages/envoy/$DISPATCH_E2E_WEB_DIST" ;;
  esac
  dist_mount=$(realpath -e -- "$dist_path") || {
    echo "visual-run: cannot resolve web dist $dist_path" >&2
    exit 1
  }
  [ -d "$dist_mount" ] || { echo "visual-run: web dist is not a directory: $dist_mount" >&2; exit 1; }
  export DISPATCH_E2E_WEB_DIST="$dist_mount"
  dist_mode=:ro
fi

# WHY ONE STACK IS ENOUGH, AND WHY NO SECOND ONE CAN ARISE. The seed below runs on the host,
# outside any Playwright worker, so `TEST_PARALLEL_INDEX` is unset and `e2e/visual-seed.ts`
# writes the corpus into stack 0's database alone (e2e/harness-ports.ts), and the container's
# Playwright runs one project at a time, each of the two with a single worker of its own
# (e2e/playwright.config.ts). A second stack would be a database nothing seeded, and a row that
# opened it would fail nothing - a readiness locator such as the Inbox's heading is drawn by an
# empty page too - but would compare, or with `--update-snapshots` WRITE, a baseline of an empty
# corpus. That is what a one-stack guard stood here to refuse. It is now impossible rather than
# refused: this script starts exactly one stack, `e2e/harness-up.ts` starts no more than the one
# it is written for, and the run inside the container starts none at all.

# The host's copy of the seed, under this run's temporary directory, and the path the container
# sees it at: /tmp is the container's own and is writable there whatever the host's layout is.
seed_json="${TMPDIR:-/tmp}/dispatch-visual-seed.$$.json"
seed_in_container=/tmp/dispatch-visual-seed.json
# How the stack's variables arrive. `e2e/harness-up.ts` prints them as `export NAME=value` lines
# and then holds the stack up until it is signalled, so its stdout is a pipe this shell reads
# rather than a file it polls: the read below ends on the last line the stack prints, and it
# ends on the harness itself where that line never comes.
exports_fifo="${TMPDIR:-/tmp}/dispatch-visual-exports.$$"
# The relay's sockets, one per harness port, and the path the container sees them at. A socket's
# path is limited to about a hundred bytes, so each is named by its port alone.
sockets=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-visual-relay.XXXXXX")
sockets_in_container=/tmp/dispatch-visual-relay
relay_fifo="${TMPDIR:-/tmp}/dispatch-visual-relay.$$"
# A successful non-listing run must rewrite its record after this marker, without deleting the
# previous record --last-failed reads.
run_stamp=""

# The stack goes down however this script ends, and this waits for it: its Postgres and its Go
# servers are that process's own children (e2e/harness-up.ts), so they are gone only once it is,
# and a stack left behind would hold its ports and its data directory against the next run. The
# relay goes with it.
harness=""
relay=""
cleanup() {
  for pid in $relay $harness; do
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  rm -f "$exports_fifo" "$relay_fifo" "$seed_json"
  [ -z "$run_stamp" ] || rm -f "$run_stamp"
  rm -rf "$sockets"
}
trap cleanup EXIT
# A signal exits, and the exit runs the trap above. A cleanup bound to INT or TERM directly
# would stop the stack and let the script carry on into the run it was interrupted during.
trap 'exit 130' INT
trap 'exit 143' TERM

# The fifo carries the stack's variables, DATABASE_URL among them with any password it holds, so it
# is made for this user alone: under a umask of 022 a plain mkfifo would make it prw-r--r--, and any
# user of the machine could open it and read those lines.
mkfifo -m 600 "$exports_fifo"
# The stack starts without the real secrets broker and its dev OIDC issuer, so it builds no
# cipherd: a harness with no `playwright test` command line of its own starts both unless
# DISPATCH_E2E_REAL_BROKER is 0 (e2e/harness-real-broker.ts), and the run below names the
# `visual` and `visual-phone` projects alone, which select visual.e2e.ts and so never reach
# e2e/broker-approval.e2e.ts, the one spec that drives the pair (e2e/playwright.config.ts).
DISPATCH_E2E_REAL_BROKER=0 bun e2e/harness-up.ts > "$exports_fifo" &
harness=$!
# Opened for the rest of the script, not for the loop alone: the harness writes nothing on
# stdout after the last line below, and a reader that closed the pipe would kill it with SIGPIPE
# if it ever did. The open blocks until the harness opens its end, as its own open blocks until
# this one does.
exec 3< "$exports_fifo"
ready="export DISPATCH_E2E_REUSE_SERVERS=1"
started=""
while IFS= read -r line <&3; do
  # Applied to this shell, so the seed below reaches the stack's database and the sweep further
  # down forwards its ports to the container. Every line that script prints is an export of a
  # shell-quoted value; anything else is something it said, and is passed through to this run's
  # own output rather than run.
  case $line in
    export\ *) eval "$line" ;;
    *) printf '%s\n' "$line" ;;
  esac
  if [ "$line" = "$ready" ]; then
    started=1
    break
  fi
done
# The read ended with the harness: it failed to bring the stack up, and what it said about that
# is already on this run's stderr, where it wrote it.
[ -n "$started" ] || {
  echo "e2e/visual-run.sh: the stack stopped before it had printed its variables." >&2
  exit 1
}

bun e2e/visual-seed.ts "$seed_json"

# Every harness variable the container needs. `-e NAME` with no value forwards the host's, and
# forwards nothing when the host has none, so a listener added to e2e/harness-ports.ts later
# under a `DISPATCH_E2E_` name is carried by the prefix sweep without an edit here; one added
# under any other name is not, and goes in the list below. The sweep carries the stack's own
# names too - DISPATCH_E2E_REUSE_SERVERS, which is what tells the run inside to start nothing,
# and DISPATCH_E2E_STACK_COUNT, which only a server's own sizing reads (e2e/run-server.sh) and
# which no process in the container is. DISPATCH_E2E_VISUAL_SEED is the exception to the sweep:
# it names a path inside the container, so a host value for it is dropped and the container's
# is set below.
forward=""
forwarded=""
for name in $(env | sed -n 's/^\(DISPATCH_E2E_[A-Za-z0-9_]*\)=.*/\1/p'); do
  if [ "$name" != DISPATCH_E2E_VISUAL_SEED ]; then
    forwarded="$forwarded $name"
  fi
done
# The listeners whose names carry no `DISPATCH_E2E_` prefix (e2e/harness-ports.ts), CI (the
# config reads it for its retry count), the run record's path, and the module-timing identity.
forwarded="$forwarded DEV_OIDC_ISSUER_PORT FAKE_BROKER_PORT FAKE_EMBEDDER_PORT FAKE_ENVOY_PORT"
forwarded="$forwarded FAKE_GITHUB_PORT FAKE_MODEL_PORT PLAIN_HTTP_PORT REAL_BROKER_PORT CI"
forwarded="$forwarded PLAYWRIGHT_LAST_RUN_OUTPUT_FILE GITHUB_RUN_ID GITHUB_RUN_ATTEMPT GITHUB_JOB"
forwarded="$forwarded RUNNER_NAME GITHUB_SHA"
# The ports the relay carries: every forwarded variable a harness listener's port is named by
# (`harnessVariables`, e2e/harness-ports.ts, each ending `_PORT` or `_PORT_<process>`) that holds
# one. A port nothing listens on costs a socket nobody connects to.
ports=""
for name in $forwarded; do
  forward="$forward -e $name"
  case $name in
    *_PORT | *_PORT_*) ;;
    *) continue ;;
  esac
  eval "value=\${$name:-}"
  case $value in
    "" | *[!0-9]*) ;;
    *) ports="$ports $value" ;;
  esac
done
# GITHUB_ACTIONS also changes Playwright's metadata and color handling. Enable only timing.
if [ "${GITHUB_ACTIONS:-}" = true ]; then
  forward="$forward -e DISPATCH_E2E_MODULE_TIMING=1 -e DISPATCH_E2E_MODULE_TIMING_CI=1"
fi

# The host half of the relay, read through a fifo as the harness's exports are, so the
# container starts only once every socket listens.
mkfifo "$relay_fifo"
# shellcheck disable=SC2086
bun e2e/visual-relay.ts host "$sockets" $ports > "$relay_fifo" &
relay=$!
exec 4< "$relay_fifo"
IFS= read -r line <&4 || line=""
[ "$line" = "visual-relay: ready" ] || {
  echo "e2e/visual-run.sh: the relay to the stack stopped before its sockets listened." >&2
  exit 1
}

# The run's output directory and LastRunReporter record, read before the container starts.
# Playwright 1.64.1 reads the previous record for --last-failed before clearing its output
# directory, then rewrites it onEnd, even when unchanged. --last-failed-file overrides the
# record's path (relative to this package), then PLAYWRIGHT_LAST_RUN_OUTPUT_FILE, else the first
# project's outputDir/.last-run.json. A --list run writes no record.
# The loop reads the arguments as Playwright's `test` command does: `--output=DIR` and `--output
# DIR`, the last one wins, an empty value names nothing, arguments after `--` are no options, and
# the word after an option that takes a value is that value, whatever it looks like - so
# `--grep-invert --output=x` names no output directory, as Playwright reads it. The two lists are
# the options of `playwright test` at the version the run uses (@playwright/test 1.64.1, the
# package.json pin; the image runs this tree's node_modules), copied from its own help (`bun
# node_modules/@playwright/test/cli.js test --help`): those written with `<value>`, which take the
# next word always, and those written with `[value]`, which take it only when it starts with no
# dash, so never an `--output`, and which end a cluster of short options. A short option that
# takes a value takes the rest of its cluster where there is one (`-Gx`), else the next word.
# After any other letter, a rest that begins with a dash is read again as a word of its own,
# `-<rest>`, as Playwright's parser does: `-x-output DIR` is `-x --output DIR`, and `-x-` ends
# the options as `--` does. The loop runs in a function, whose arguments are its own, so the
# words it reads again leave this script's arguments as they were given.
playwright_value_options=" --add-reporter --browser -c --config -g --grep -G --grep-invert --global-timeout -j --workers --last-failed-file --max-failures --output --project --repeat-each --reporter --retries --run-agents --shard --test-list --test-list-invert --timeout --trace --tsconfig --ui-host --ui-port --update-source-method "
playwright_optional_options=" --debug --only-changed --shuffle -u --update-snapshots "
output=""
last_failed_file=${PLAYWRIGHT_LAST_RUN_OUTPUT_FILE:-}
listing=""
read_arguments() {
  next=""
  while [ "$#" -gt 0 ]; do
    arg=$1
    shift
    case $next in
      output) output=$arg ;;
      last_failed_file) last_failed_file=$arg ;;
    esac
    if [ -n "$next" ]; then
      next=""
      continue
    fi
    case $arg in
      --) break ;;
      --output=*) output=${arg#--output=} ;;
      --output) next=output ;;
      --last-failed-file=*) last_failed_file=${arg#--last-failed-file=} ;;
      --last-failed-file) next=last_failed_file ;;
      --list) listing=1 ;;
      --*=*) ;;
      --*)
        case $playwright_value_options in
          *" $arg "*) next=value ;;
        esac
        ;;
      -?*)
        cluster=${arg#-}
        while [ -n "$cluster" ]; do
          letter=${cluster%"${cluster#?}"}
          cluster=${cluster#?}
          case $playwright_value_options in
            *" -$letter "*)
              [ -n "$cluster" ] || next=value
              break
              ;;
          esac
          case $playwright_optional_options in
            *" -$letter "*) break ;;
          esac
          case $cluster in
            -*)
              set -- "-$cluster" "$@"
              break
              ;;
          esac
        done
        ;;
    esac
  done
}
read_arguments "$@"
results=${output:-e2e/test-results}
record=${last_failed_file:-${results%/}/.last-run.json}
# Only the repository is mounted at the same path on both sides. Normalize paths (including
# existing symlinks) before accepting them: an output or record outside it would otherwise be
# written into the container's disposable filesystem, not the caller's directory.
for path in "$results" "$record"; do
  mounted=$(realpath -m -- "$path")
  case $mounted in
    "$root" | "$root"/*) ;;
    *)
      printf '%s\n' "e2e/visual-run.sh: output or last-failed file $path resolves outside the mounted repository $root; choose a path inside it." >&2
      exit 2
      ;;
  esac
done
case $record in
  /*) record_on_host=$record ;;
  *) record_on_host=$package/$record ;;
esac

# What the container runs: Playwright's own CLI on the two visual projects, with this script's
# arguments. Keep the previous record intact: --last-failed needs its failedTests as input. A
# marker distinguishes a record this run rewrote from one a container that ran nothing left
# untouched.
run_stamp=$(mktemp "$sockets/run-started.XXXXXX")
set -- --require ./e2e/tools/module-timing-preload.cjs node_modules/@playwright/test/cli.js test \
  --config e2e/playwright.config.ts --project=visual --project=visual-phone "$@"

# `$forward` and `$ports` are lists and must split into words, which is what the disable is for.
# The limits are docs/testing.md's rule for a container a test starts ("In a script, `docker
# run` takes `--cpus` and `--memory` before the image"), sized to this work: one worker per
# project and one project at a time, so one Chromium drawing one page, with the test process
# beside it. `--ipc=host` is Playwright's own recommendation for Chromium, whose shared memory
# would otherwise be the container's 64 MB /dev/shm; it shares no network. `--user` keeps every
# file the run writes - a new baseline, a diff, a trace - owned by the person who ran it, which
# is also the owner of the relay's sockets, and `HOME=/tmp` gives that uid, which the image has
# no home for, a writable one. `DISPATCH_E2E_BROWSER_NETWORK=host`, after the sweep so it wins
# over a host value, starts the container's Chromium as it is: it already has a namespace of its
# own, the container's, and the config makes none inside it (e2e/browser-namespace.ts).
# The control seam of INFRA-8090's rows-md 216, on its two control commits alone: under
# VISUAL_RUN_PROBE, the review's own `docker run` below runs that node script in Playwright's
# place, every argument before Playwright's CLI unchanged, and this script ends with its status.
if [ -n "${VISUAL_RUN_PROBE:-}" ]; then
  docker() {
    probe_kept=""
    for probe_arg in "$@"; do
      shift
      [ -z "$probe_kept" ] || continue
      if [ "$probe_arg" = node_modules/@playwright/test/cli.js ]; then
        probe_kept=1
        set -- "$@" "$VISUAL_RUN_PROBE"
      else
        set -- "$@" "$probe_arg"
      fi
    done
    command docker "$@"
    exit "$?"
  }
fi
status=0
# shellcheck disable=SC2086
docker run --rm --network none --ipc=host --user "$(id -u):$(id -g)" \
  --cpus 2 --memory 4g \
  -v "$root:$root" \
  -v "$dist_mount:$dist_mount$dist_mode" \
  -v "$seed_json:$seed_in_container:ro" \
  -v "$sockets:$sockets_in_container" \
  -w "$root/packages/dispatch" \
  -e HOME=/tmp \
  $forward \
  -e "DISPATCH_E2E_VISUAL_SEED=$seed_in_container" \
  -e DISPATCH_E2E_BROWSER_NETWORK=host \
  ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f \
  node e2e/visual-relay.ts container "$sockets_in_container" $ports -- node "$@" || status=$?

# The status stays the container's however the lines below go, but for the record's refusal: a
# write to a closed stderr fails and is ignored, and a write to a pipe whose reader has gone would
# raise SIGPIPE and end this shell before the EXIT trap stopped the stack, so the signal is
# ignored from here on - after `docker` has returned, so neither the container nor the stack
# inherits that.
trap '' PIPE
if [ "$status" -eq 0 ] && [ -z "$listing" ] && \
  [ -z "$(find "$record_on_host" -newer "$run_stamp" -type f -print 2>/dev/null)" ]; then
  printf '%s\n' "e2e/visual-run.sh: Playwright exited 0 without writing $record." >&2 || :
  status=1
fi
# A failed run says where a failed row's shots go, as what holds if a row ran and failed: the
# script cannot tell that a row ran.
# Playwright refuses an argument it cannot read (`-uG`, or an option it does not know) before it
# runs a row, and exits 1 as a failed row does, and a run that clears its results directory may
# still run no row (a `--grep` that matches none), so neither the status nor the directory says
# so; Playwright's own output above the lines does. The directory is the one read before the run,
# named from the repository root, as a CI log's reader and the job's upload do
# (`packages/dispatch/e2e/test-results`); an absolute `--output` is printed as given.
if [ "$status" -ne 0 ]; then
  case $results in
    /*) shots=$results ;;
    *) shots=packages/dispatch/${results#./} ;;
  esac
  printf '%s\n' "e2e/visual-run.sh: the run failed. If a row ran and failed, its shots (-actual.png, -expected.png, -diff.png) are under ${shots%/}/. Playwright's own output above says whether any row ran." >&2 || :
fi

exit "$status"
