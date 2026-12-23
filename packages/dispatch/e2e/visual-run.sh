#!/bin/sh
# The one command of the visual review layer, run by CI and by a person alike, from
# packages/dispatch:
#
#   e2e/visual-run.sh                      # compare every baseline
#   e2e/visual-run.sh --update-snapshots   # take them again
#
# Every argument except the internal --bazel selector is passed on to Playwright.
# Bazel supplies Chromium and its runtime; the manual command uses the pinned image.
#
# A baseline comes from this command alone. A machine with no container, an issue pod among
# them, takes one from a CI run of //packages/dispatch:e2e_visual instead: ci.yaml's test-x86_64
# leg whose part (parts/test-x86_64-<leg>.txt in the run's ci-targets artifact) names that target.
# Bazel keeps the target's comparison results, new baselines and logs in its test outputs
# (e2e/visual-sandbox.sh):
#
#   1. gh run download <run id> --repo <owner>/<repo> --name bazel-bep-test-x86_64-<leg>
#   2. Under ordinary/testlogs/packages/dispatch/e2e_visual/test.outputs/ in the download, a
#      failed row's -actual.png is under test-results/, at the path this script names on a failed
#      run below e2e/test-results/e2e_visual, and a baseline that was missing from the checkout is
#      under __screenshots__/.
#   3. Copy it over e2e/__screenshots__/<project>/<route>-<scheme>.png only if every pixel that
#      moved was meant to and a second attempt gave the same bytes (else the page is not settled),
#      and say why in the commit message. A ci.yaml leg's second attempt is that one job (gh run
#      rerun <run id> --job <job id>), whose upload replaces the first attempt's artifact of the
#      same name, so download the first before it.
#
# ONE SEED, NO WRITES. One seed serves the whole run, so a page that writes state as it draws
# would change what every row after it compares. The review seed writes each read mark a page of
# the shot set writes before any row runs (`seedReviewRoutes`, e2e/review-seed.ts), and every
# other write a row's page tries is stopped and fails that row by name (e2e/visual-guard.ts).
#
# Start and seed one stack before Playwright. Every row uses that seed, so Playwright must not
# provision another stack. `e2e/harness-up.ts` prints the connection settings and ends with
# DISPATCH_E2E_REUSE_SERVERS=1. `e2e/visual-seed.ts` writes the corpus IDs to a JSON file.
#
# For a manual image run, the stack and seeder stay outside the container because they need
# PostgreSQL's psql. The container shares their loopback so the page has a secure context.
# Mount the workspace root so the package's node_modules links reach the Bun store. Mount
# a store or web build outside the root at its own path. Use TEST_TMPDIR for the shared files
# when set, since the Docker daemon might not see the script's /tmp.
#
# The digest must be literal so .github/scripts/check-ci-images.sh can match it to the registry.
# A manual run may use a loaded copy via LEGION_TEST_PLAYWRIGHT_IMAGE. The tag must end in the
# first eight hex digits of that digest.
set -eu

# CDPATH is emptied for each `cd` so a value in the caller's environment cannot land this
# somewhere else and print that directory's path.
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
package=$(CDPATH='' cd -- "$here/.." && pwd)
root=$(CDPATH='' cd -- "$package/../.." && pwd)
cd "$package"

bazel=false
if [ "${1:-}" = --bazel ]; then
  bazel=true
  shift
  : "${PLAYWRIGHT_BROWSERS_PATH:?Bazel must supply Chromium}"
fi

image=ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f
if [ -n "${LEGION_TEST_PLAYWRIGHT_IMAGE:-}" ]; then
  short=$(printf '%.8s' "${image##*:}")
  case $LEGION_TEST_PLAYWRIGHT_IMAGE in
    *-"$short") image=$LEGION_TEST_PLAYWRIGHT_IMAGE ;;
    *)
      echo "e2e/visual-run.sh: LEGION_TEST_PLAYWRIGHT_IMAGE is $LEGION_TEST_PLAYWRIGHT_IMAGE, which does not end in -$short, the start of the digest of $image: it names another image than the one the baselines are compared in." >&2
      exit 1
      ;;
  esac
fi

if [ "$bazel" = true ]; then
  mounts=${TMPDIR:-/tmp}
else
# Find the Bun store if it lives outside the mounted workspace.
mounts=${TEST_TMPDIR:-${TMPDIR:-/tmp}}
store=
if store_path=$(realpath -e -- "$root/node_modules/.bun" 2>/dev/null); then
  case $store_path/ in
    "$(realpath -e -- "$root")"/*) ;;
    *) store=$store_path ;;
  esac
fi

# Mount a supplied web build at its resolved path if it lives outside the workspace.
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
fi

# The seed runs outside any Playwright worker and writes only to stack 0. Each project has one
# worker, and both use this stack; a second stack would have an empty database.

# The host's copy of the seed, under the directory of the run's mounted files, and the path the
# container sees it at: /tmp is the container's own and is writable there whatever the host's
# layout is.
seed_json="$mounts/dispatch-visual-seed.$$.json"
seed_in_container=/tmp/dispatch-visual-seed.json
# How the stack's variables arrive. `e2e/harness-up.ts` prints them as `export NAME=value` lines
# and then holds the stack up until it is signalled, so its stdout is a pipe this shell reads
# rather than a file it polls: the read below ends on the last line the stack prints, and it
# ends on the harness itself where that line never comes.
exports_fifo="${TMPDIR:-/tmp}/dispatch-visual-exports.$$"

# The stack goes down however this script ends, and this waits for it: its Postgres and its Go
# servers are that process's own children (e2e/harness-up.ts), so they are gone only once it is,
# and a stack left behind would hold its ports and its data directory against the next run.
harness=""
# The directory of the library the container's Chromium preloads (below), made by this run.
netlink_dir=""
cleanup() {
  if [ -n "$harness" ]; then
    kill "$harness" 2>/dev/null || true
    wait "$harness" 2>/dev/null || true
  fi
  rm -f "$exports_fifo" "$seed_json"
  if [ -n "$netlink_dir" ]; then rm -rf "$netlink_dir"; fi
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

status=0
if [ "$bazel" = true ]; then
  DISPATCH_E2E_VISUAL_SEED=$seed_json \
    node --require ./e2e/tools/module-timing-preload.cjs node_modules/@playwright/test/cli.js test --config e2e/playwright.config.ts \
    --project=visual --project=visual-phone "$@" || status=$?
else

# The library every Chromium of the suite preloads so no change of the host's network fails its
# requests (e2e/chromium-network.ts): the container runs on the host's network, so its Chromium
# needs it as much as any, and the image has no C compiler to build it. So it is built here, on
# the host, into a directory this run makes for this user alone (mktemp -d, mode 0700) under the
# directory of the run's mounted files, mounted read-only at the same path, and named to the run
# inside by DISPATCH_E2E_CHROMIUM_NETLINK, which the prefix sweep below forwards; the run inside
# uses a named library as given, and neither builds nor removes it. The container runs as this
# uid, so it can read the directory.
unset DISPATCH_E2E_CHROMIUM_NETLINK_OWNED
netlink_dir=$(mktemp -d "$mounts/dispatch-e2e-chromium-netlink-XXXXXX")
cc -shared -fPIC -O2 -o "$netlink_dir/chromium-netlink.so" e2e/chromium-netlink.c
export DISPATCH_E2E_CHROMIUM_NETLINK="$netlink_dir/chromium-netlink.so"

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
for name in $(env | sed -n 's/^\(DISPATCH_E2E_[A-Za-z0-9_]*\)=.*/\1/p'); do
  if [ "$name" != DISPATCH_E2E_VISUAL_SEED ]; then
    forward="$forward -e $name"
  fi
done
# The listeners whose names carry no `DISPATCH_E2E_` prefix (e2e/harness-ports.ts), the base URL
# a deployed run targets, CI (the config reads it for retry count), and the module-timing identity.
for name in DEV_OIDC_ISSUER_PORT FAKE_BROKER_PORT FAKE_EMBEDDER_PORT FAKE_ENVOY_PORT \
  FAKE_GITHUB_PORT FAKE_MODEL_PORT PLAIN_HTTP_PORT REAL_BROKER_PORT PLAYWRIGHT_BASE_URL CI \
  GITHUB_RUN_ID GITHUB_RUN_ATTEMPT GITHUB_JOB RUNNER_NAME GITHUB_SHA; do
  forward="$forward -e $name"
done
# GITHUB_ACTIONS also changes Playwright's metadata and color handling. Enable only timing.
if [ "${GITHUB_ACTIONS:-}" = true ]; then
  forward="$forward -e DISPATCH_E2E_MODULE_TIMING=1 -e DISPATCH_E2E_MODULE_TIMING_CI=1"
fi

# `$forward` is a list of flags and must split into words, which is what the disable is for.
# The limits are docs/testing/containers-a-test-starts.md's rule for a container a test starts ("In a script, `docker
# run` takes `--cpus` and `--memory` before the image"), sized to this work: one worker per
# project and one project at a time, so one Chromium drawing one page, with the test process
# beside it. `--ipc=host` is Playwright's own recommendation for Chromium, whose shared memory
# would otherwise be the container's 64 MB /dev/shm. `--user` keeps every file the run writes -
# a new baseline, a diff, a trace - owned by the person who ran it, and `HOME=/tmp` gives that
# uid, which the image has no home for, a writable one. The store's mount is there only where the
# store is outside the root (above).
# shellcheck disable=SC2086
docker run --rm --network host --ipc=host --user "$(id -u):$(id -g)" \
  --cpus 2 --memory 4g \
  -v "$root:$root" \
  -v "$dist_mount:$dist_mount$dist_mode" \
  -v "$seed_json:$seed_in_container:ro" \
  -v "$netlink_dir:$netlink_dir:ro" \
  ${store:+-v "$store:$store:ro"} \
  -w "$root/packages/dispatch" \
  -e HOME=/tmp \
  $forward \
  -e "DISPATCH_E2E_VISUAL_SEED=$seed_in_container" \
  "$image" \
  node --require ./e2e/tools/module-timing-preload.cjs node_modules/@playwright/test/cli.js test --config e2e/playwright.config.ts \
  --project=visual --project=visual-phone "$@" || status=$?
fi

# A failed run says where a failed row's shots go, as what holds if a row ran and failed: the
# script cannot tell that a row ran.
# Playwright refuses an argument it cannot read (`-uG`, or an option it does not know) before it
# runs a row, and exits 1 as a failed row does, and a run that clears its results directory may
# still run no row (a `--grep` that matches none), so neither the status nor the directory says
# so; Playwright's own output above the lines does.
# Playwright writes a failed row's `-actual.png`, `-expected.png` and `-diff.png` under the run's
# output directory: `e2e/test-results` (e2e/playwright.config.ts's `outputDir`) unless `--output`
# names another. It is relative to this package, where the run works, so the line names it from
# the repository root, as a CI log's reader and the job's upload do
# (`packages/dispatch/e2e/test-results`); an absolute `--output` is printed as given.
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
# the options as `--` does.
# e2e/__tests__/visual-run.test.ts reads both lists against that help and fails when they differ.
# The status stays the container's however the lines go: a write to a closed stderr fails and is
# ignored, and a write to a pipe whose reader has gone would raise SIGPIPE and end this shell
# before the EXIT trap stopped the stack, so the signal is ignored from here on - after `docker`
# has returned, so neither the container nor the stack inherits that.
playwright_value_options=" --add-reporter --browser -c --config -g --grep -G --grep-invert --global-timeout -j --workers --last-failed-file --max-failures --output --project --repeat-each --reporter --retries --run-agents --shard --test-list --test-list-invert --timeout --trace --tsconfig --ui-host --ui-port --update-source-method "
playwright_optional_options=" --debug --only-changed --shuffle -u --update-snapshots "
if [ "$status" -ne 0 ]; then
  trap '' PIPE
  output=""
  next=""
  while [ "$#" -gt 0 ]; do
    arg=$1
    shift
    case $next in
      output) output=$arg ;;
    esac
    if [ -n "$next" ]; then
      next=""
      continue
    fi
    case $arg in
      --) break ;;
      --output=*) output=${arg#--output=} ;;
      --output) next=output ;;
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
  case $output in
    "") output=packages/dispatch/e2e/test-results ;;
    /*) ;;
    *) output=packages/dispatch/${output#./} ;;
  esac
  printf '%s\n' "e2e/visual-run.sh: the run failed. If a row ran and failed, its shots (-actual.png, -expected.png, -diff.png) are under ${output%/}/. Playwright's own output above says whether any row ran." >&2 || :
fi

exit "$status"
