#!/bin/sh
set -eu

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
mounts=${TEST_TMPDIR:-${TMPDIR:-/tmp}}
store=
if store_path=$(realpath -e -- "$root/node_modules/.bun" 2>/dev/null); then
  case $store_path/ in
    "$(realpath -e -- "$root")"/*) ;;
    *) store=$store_path ;;
  esac
fi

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


seed_json="$mounts/dispatch-visual-seed.$$.json"
seed_in_container=/tmp/dispatch-visual-seed.json
exports_fifo="${TMPDIR:-/tmp}/dispatch-visual-exports.$$"

harness=""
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
trap 'exit 130' INT
trap 'exit 143' TERM

# The baselines are the picture of the product as it ships, so this server runs each setting at
# the default the settings page gives it. run-server.sh starts the suite's servers with
# DISPATCH_INBOX_MUTE_ENABLED on, for the mute rows of inbox-dismiss.e2e.ts; with it on, every
# Inbox row holds a Mute control beside Dismiss, which narrows the row's title. Turn it back off
# here until the setting ships on, and shoot the rows at the width the baselines hold.
export DISPATCH_INBOX_MUTE_ENABLED=${DISPATCH_INBOX_MUTE_ENABLED:-off}

mkfifo -m 600 "$exports_fifo"
DISPATCH_E2E_REAL_BROKER=0 bun e2e/harness-up.ts > "$exports_fifo" &
harness=$!
exec 3< "$exports_fifo"
ready="export DISPATCH_E2E_REUSE_SERVERS=1"
started=""
while IFS= read -r line <&3; do
  case $line in
    export\ *) eval "$line" ;;
    *) printf '%s\n' "$line" ;;
  esac
  if [ "$line" = "$ready" ]; then
    started=1
    break
  fi
done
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

unset DISPATCH_E2E_CHROMIUM_NETLINK_OWNED
netlink_dir=$(mktemp -d "$mounts/dispatch-e2e-chromium-netlink-XXXXXX")
cc -shared -fPIC -O2 -o "$netlink_dir/chromium-netlink.so" e2e/chromium-netlink.c
export DISPATCH_E2E_CHROMIUM_NETLINK="$netlink_dir/chromium-netlink.so"

forward=""
for name in $(env | sed -n 's/^\(DISPATCH_E2E_[A-Za-z0-9_]*\)=.*/\1/p'); do
  if [ "$name" != DISPATCH_E2E_VISUAL_SEED ]; then
    forward="$forward -e $name"
  fi
done
for name in DEV_OIDC_ISSUER_PORT FAKE_BROKER_PORT FAKE_EMBEDDER_PORT FAKE_ENVOY_PORT \
  FAKE_GITHUB_PORT FAKE_MODEL_PORT PLAIN_HTTP_PORT REAL_BROKER_PORT PLAYWRIGHT_BASE_URL CI \
  GITHUB_RUN_ID GITHUB_RUN_ATTEMPT GITHUB_JOB RUNNER_NAME GITHUB_SHA; do
  forward="$forward -e $name"
done
if [ "${GITHUB_ACTIONS:-}" = true ]; then
  forward="$forward -e DISPATCH_E2E_MODULE_TIMING=1 -e DISPATCH_E2E_MODULE_TIMING_CI=1"
fi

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
